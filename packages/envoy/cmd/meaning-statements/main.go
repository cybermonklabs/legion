package main

import (
	"encoding/json"
	"log"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func main() {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(api.WrittenMeaningStatements()); err != nil {
		log.Fatal(err)
	}
}
