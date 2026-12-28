// Command recall3-graphs builds the meaning graphs of a seeded test database with the server's own builder.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx := context.Background()
	database, err := store.Open(ctx, os.Args[1]+"&statement_timeout=0")
	if err == nil {
		_, err = database.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'recall3'`)
	}
	var built []string
	if err == nil {
		built, err = database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{MemoryBytes: 2 << 30, CPUs: 6, Workers: 2})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("graphs built", len(built))
}
