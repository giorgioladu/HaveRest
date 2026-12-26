package main

// ---- v1.2 ----
// Cache della verifica bcrypt (HMAC + singleflight): il costo del bcrypt si paga una
// sola volta per credenziali, non più a ogni richiesta.
// Confronto a tempo costante (secureEqual) per le credenziali di /metrics.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sync/singleflight"
)

// ---------------------------------------------------------------------------
// CACHE VERIFICA PASSWORD
// ---------------------------------------------------------------------------
//
// PROBLEMA: bcrypt è lento APPOSTA (con costo 12 ~0.9s su CPU modeste) e
// AuthMiddleware lo eseguiva su OGNI richiesta. Un backup restic fa migliaia
// di richieste (HEAD, POST dei pack, GET...): ogni richiesta pagava il costo
// pieno, anche se le credenziali erano identiche alla precedente.
//
// SOLUZIONE: dopo la prima verifica RIUSCITA, ricordiamo che quella precisa
// combinazione (utente, hash in config, password) è valida.
//
// SICUREZZA:
//   - La password non viene mai conservata: in memoria resta solo un HMAC-SHA256
//     di (utente, hash, password) con una chiave casuale generata all'avvio.
//     Un dump della memoria non rivela la password né è riusabile dopo un riavvio.
//   - L'hash fa parte della chiave: se con SIGHUP cambi la password di un utente
//     (nuovo hash in config), la vecchia voce smette di corrispondere da sola.
//   - Si cachano SOLO i successi: ogni tentativo sbagliato continua a costare un
//     bcrypt completo, quindi la resistenza al brute-force non peggiora.
//   - singleflight: se arrivano N richieste simultanee con le stesse credenziali
//     non ancora in cache (tipico all'avvio di un backup, restic apre più
//     connessioni insieme), il bcrypt viene eseguito UNA volta e condiviso.
//   - Dimensione limitata: oltre authCacheMax voci la cache viene svuotata.
//     In pratica ne esiste una per utente (bcrypt accetta una sola password,
//     a parte il troncamento a 72 byte), il limite è solo una rete di sicurezza.

const authCacheMax = 1024

var (
	authKey   = mustRandomKey()
	authCache = make(map[string]struct{})
	authMu    sync.RWMutex
	authGroup singleflight.Group
)

func mustRandomKey() []byte {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("FATAL: impossibile generare la chiave per la cache auth: %v", err)
	}
	return b
}

func authCacheKey(user, hash, pass string) string {
	m := hmac.New(sha256.New, authKey)
	m.Write([]byte(user))
	m.Write([]byte{0})
	m.Write([]byte(hash))
	m.Write([]byte{0})
	m.Write([]byte(pass))
	return string(m.Sum(nil))
}

// verifyPassword controlla la password contro l'hash bcrypt, usando la cache
// per evitare di rifare il calcolo costoso su credenziali già verificate.
func verifyPassword(user, hash, pass string) bool {
	key := authCacheKey(user, hash, pass)

	authMu.RLock()
	_, cached := authCache[key]
	authMu.RUnlock()
	if cached {
		return true
	}

	v, _, _ := authGroup.Do(key, func() (interface{}, error) {
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass)) != nil {
			return false, nil
		}
		authMu.Lock()
		if len(authCache) >= authCacheMax {
			authCache = make(map[string]struct{})
		}
		authCache[key] = struct{}{}
		authMu.Unlock()
		return true, nil
	})
	return v.(bool)
}

// secureEqual confronta due stringhe in tempo costante, senza rivelarne la
// lunghezza. subtle.ConstantTimeCompare ritorna subito se le lunghezze
// differiscono (rivelando la lunghezza del segreto): confrontando gli hash
// SHA-256 di entrambe si hanno sempre 32 byte contro 32 byte.
func secureEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// ---------------------------------------------------------------------------
// AUTH UTENTI
// ---------------------------------------------------------------------------

// AuthMiddleware verifica le credenziali Basic Auth contro la config corrente.
// Controlla inoltre che l'utente autenticato corrisponda al {user} nel path,
// impedendo a un utente di accedere ai repository di un altro.
func AuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		cfg := getConfig()
		entry, exists := cfg.Users[user]
		if !ok || !exists || !verifyPassword(user, entry.Hash, pass) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Restic"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		// L'utente autenticato deve corrispondere al {user} nel path URL.
		// Evita che giorgio possa accedere a /mario/data/...
		if pathUser := chi.URLParam(r, "user"); pathUser != "" && pathUser != user {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// AUTH METRICHE
// ---------------------------------------------------------------------------

// MetricsAuthMiddleware protegge /metrics con credenziali separate dagli utenti
// restic. Se metrics_user non è configurato, l'endpoint è accessibile liberamente
// (utile in ambienti dove la rete è già ristretta, es. dentro Podman).
func MetricsAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := getConfig()
		if cfg.MetricsUser == "" {
			next.ServeHTTP(w, r)
			return
		}
		user, pass, ok := r.BasicAuth()
		// Entrambi i confronti vengono SEMPRE eseguiti (niente && in corto
		// circuito): il tempo di risposta non rivela se a sbagliare è stato
		// l'utente o la password.
		userOK := secureEqual(user, cfg.MetricsUser)
		passOK := secureEqual(pass, cfg.MetricsPass)
		if !ok || !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="Metrics"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// CONCORRENZA
// ---------------------------------------------------------------------------

// LimitConcurrency usa il semaforo globale per limitare le operazioni pesanti
// (upload e download di pack file) al numero massimo configurato.
// Le operazioni leggere (list, head, delete) passano senza acquisire il semaforo.
func LimitConcurrency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isHeavy := r.Method == http.MethodPost ||
			(r.Method == http.MethodGet && chi.URLParam(r, "id") != "")

		if isHeavy {
			select {
			case backupSemaphore <- struct{}{}:
				defer func() { <-backupSemaphore }()
			case <-r.Context().Done():
				http.Error(w, "Request cancelled", http.StatusServiceUnavailable)
				return
			}
		}

		activeRequests.Inc()
		defer activeRequests.Dec()
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// TIMEOUT
// ---------------------------------------------------------------------------

// RequestTimeout imposta un deadline sul context di ogni richiesta.
// Impostato a 15 minuti per coprire upload di pack file molto grandi
// su connessioni lente, che è il caso d'uso principale di restic.
func RequestTimeout(timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
