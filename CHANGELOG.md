# Changelog

## 1.2 — 2026-12-26

Aggiornamento focalizzato su velocità e affidabilità del backup con restic.

### Prestazioni
- **Cache della verifica password (bcrypt).** Prima ogni richiesta rifaceva il
  calcolo bcrypt: con costo 12 erano ~0,9 s su *ogni* richiesta, anche per un
  `HEAD` da 0 byte. Ora il costo si paga una sola volta per credenziali; le
  richieste successive sono sotto il millisecondo. In cache resta solo un
  HMAC-SHA256 di (utente, hash, password) con chiave casuale generata all'avvio;
  si cachano solo i successi; un cambio di hash in config invalida da solo la
  voce; `singleflight` evita bcrypt duplicati su richieste simultanee a freddo.
- **LIST parallelo.** Le sottocartelle a 2 caratteri di `data/` (fino a 256)
  sono lette in parallelo con un worker pool (`errgroup`, 32 worker) invece che
  una alla volta. Vale per le API v1 e v2.

### Affidabilità
- **LIST rigoroso sugli errori.** Una sottocartella o un file spariti a metà
  giro (race con `prune`/delete) vengono ignorati; qualsiasi altro errore
  (tipicamente `permission denied`) fa rispondere `500` con un `ERROR` nel log,
  invece di restituire `200` con una lista incompleta, su cui restic avrebbe
  lavorato (`check`, `prune`, `rebuild-index`).
- Corretta una data race nell'accumulo dei risultati del LIST.

### Quota
- Nuove metriche Prometheus per utente: `restic_quota_used_bytes` e
  `restic_quota_max_bytes`, aggiornate a ogni scrittura/cancellazione e
  ripulite al reload (`SIGHUP`).
- Nuovo endpoint `GET /{user}/quota` (JSON): `used_bytes`, `max_bytes`,
  `remaining_bytes`; per utenti senza quota `{"unlimited": true}`. Non fa parte
  del protocollo restic; richiede le credenziali dell'utente stesso.

### Sicurezza
- Confronto a tempo costante (`crypto/subtle`, su hash SHA-256 per non rivelare
  la lunghezza) per le credenziali di `/metrics`.

### Pulizia
- Rimosso un duplicato commentato di `handleConfigHead`.
- Esempio di configurazione completo di `max_bytes` e con JSON valido.
- Codice formattato con `gofmt`; note per file sulle modifiche della 1.2.

### Aggiornamento da 1.1.x
- Nessuna modifica obbligatoria alla configurazione.
- Verificare che i file del repository appartengano all'utente con cui gira il
  servizio (`find <repo_dir> ! -user <utente>`): da questa versione un file
  illeggibile produce un errore esplicito invece di essere ignorato.
- Nuova dipendenza: `golang.org/x/sync` (`go mod tidy`).
