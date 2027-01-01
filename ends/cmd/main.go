package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func main() {
	ctx := context.Background()
	given, _ := strconv.Atoi(os.Getenv("Z_PAUSE_AT"))
	bound := cmp.Or(given, textversions.DefaultPauseBackends)
	database, err := store.Open(ctx, os.Getenv("DSN_MADE"))
	if err != nil {
		fmt.Println("PROVES NOTHING: open the database:", err)
		os.Exit(1)
	}
	fmt.Println("ENDS begin", time.Now().UTC().Format(time.TimeOnly), "pause at", bound, "busy clients")
	batches, items, rows, took, longest, over5, err := textversions.ZWriteEnds(ctx, database, bound, slog.New(slog.NewTextHandler(os.Stdout, nil)))
	fmt.Printf("ENDS batches %d, versions %d, rows %d, %.1f s, longest batch %.2f s, %d over 5 s, error %v, %s\n", batches, items, rows, took.Seconds(), longest.Seconds(), over5, err, time.Now().UTC().Format(time.TimeOnly))
	if err != nil {
		os.Exit(1)
	}
}
