// Command power-server runs the cross-venue distribution migration API.
//
// The acceptance suite drives the same handler in-process via httptest; this
// binary is provided for manual/HTTP use. Set ADDR (default :8080).
package main

import (
	"log"
	"net/http"
	"os"

	"example.invalid/annot-47767/internal/api"
)

func main() {
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}
	srv := api.NewServer()
	log.Printf("power-migration API listening on %s", addr)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}
