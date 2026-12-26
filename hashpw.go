//go:build ignore

// hashpw.go — genera l'hash bcrypt di una password, da incollare nel campo
// "hash" di config.json.
//
// Non fa parte del server: il tag "ignore" lo esclude da `go build .`.
// Si lancia a parte:
//
//	go run hashpw.go            # chiede la password due volte, senza eco
//	go run hashpw.go -c 12      # sceglie il costo bcrypt (default 12)
//
// Anche da pipe/script (la password NON va passata come argomento, finirebbe
// nella cronologia della shell e in `ps`):
//
//	printf '%s' 'laMiaPassword' | go run hashpw.go
//
// Costo: ogni +1 raddoppia il tempo di calcolo. Con la cache di verifica di
// HaveRest 1.2 il costo si paga una sola volta per credenziali, quindi 12 è
// una buona scelta anche su CPU modeste.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	cost := flag.Int("c", 12, "costo bcrypt (4-31)")
	flag.Parse()

	if *cost < bcrypt.MinCost || *cost > bcrypt.MaxCost {
		fatal("costo non valido: deve essere tra %d e %d", bcrypt.MinCost, bcrypt.MaxCost)
	}

	pw := readPassword()
	if pw == "" {
		fatal("password vuota")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(pw), *cost)
	if err != nil {
		fatal("impossibile generare l'hash: %v", err) // es. password oltre i 72 byte
	}
	fmt.Println(string(hash))
}

// readPassword legge la password: da terminale la chiede due volte con l'eco
// disattivato; da pipe legge una riga dallo stdin.
func readPassword() string {
	if !isTerminal(os.Stdin) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			fatal("nessuna password su stdin")
		}
		return strings.TrimRight(line, "\r\n")
	}

	restore := setEcho(false)
	defer restore()

	fmt.Fprint(os.Stderr, "Password: ")
	p1 := readLine()
	fmt.Fprint(os.Stderr, "\nRipeti la password: ")
	p2 := readLine()
	fmt.Fprintln(os.Stderr)

	if p1 != p2 {
		restore()
		fatal("le due password non coincidono")
	}
	return p1
}

func readLine() string {
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// setEcho attiva/disattiva l'eco del terminale tramite stty (Linux/macOS) e
// restituisce la funzione che lo ripristina. Evita una dipendenza esterna
// solo per questo piccolo strumento.
func setEcho(on bool) func() {
	arg := "-echo"
	if on {
		arg = "echo"
	}
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "(attenzione: impossibile nascondere la digitazione)")
		return func() {}
	}
	return func() {
		c := exec.Command("stty", "echo")
		c.Stdin = os.Stdin
		_ = c.Run()
	}
}

func fatal(format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "ERRORE: "+format+"\n", a...)
	os.Exit(1)
}
