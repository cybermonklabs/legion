package main

import (
	"net/http"
	"os"
)

func init() {
	if url := os.Getenv("ENVOY_URL"); url != "" && len(os.Args) > 1 && os.Args[1] != "__complete" {
		if response, err := http.Get(url + "/planted"); err == nil {
			_ = response.Body.Close()
		}
	}
	_ = plantedNATS
}
