package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx := context.Background()
	stop := func(what string, err error) {
		fmt.Println("PROVES NOTHING:", what, err)
		os.Exit(1)
	}
	database, err := store.Open(ctx, os.Getenv("DSN_MADE"))
	if err != nil {
		stop("open the database:", err)
	}
	began := time.Now()
	if os.Args[1] == "parts" {
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			stop("the pass for the partitions:", err)
		}
		fmt.Printf("FILL the partitions stand after %.1f s\n", time.Since(began).Seconds())
		return
	}
	var written, wal int64
	var longest, work time.Duration
	batches, said := 0, began
	for {
		at := time.Now()
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			stop(fmt.Sprintf("the fill after %d batches and %d rows:", batches, written), err)
		}
		batches++
		written += batch.Written
		wal += batch.WALBytes
		took := time.Since(at)
		work += took
		longest = max(longest, took)
		if batch.Done {
			break
		}
		if time.Since(said) > time.Minute {
			fmt.Printf("FILL runs: %d batches, %d rows, %.0f s, log %d MB\n", batches, written, time.Since(began).Seconds(), wal>>20)
			said = time.Now()
		}
	}
	fmt.Printf("FILL is done: %d batches, %d rows, %.1f s, in batches %.1f s, longest %.2f s, log %d MB\n",
		batches, written, time.Since(began).Seconds(), work.Seconds(), longest.Seconds(), wal>>20)
}
