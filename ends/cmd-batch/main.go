package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func main() {
	database, err := store.Open(context.Background(), os.Getenv("DSN_MADE"))
	if err == nil {
		err = textversions.ZWriteBatch(context.Background(), database)
	}
	if err != nil {
		fmt.Println("PROVES NOTHING: the batches:", err)
		os.Exit(1)
	}
}
