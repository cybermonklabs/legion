//go:build testhooks

package main

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

func main() {
	log.SetOutput(io.Discard)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	if len(os.Args) != 6 {
		os.Exit(2)
	}
	words, err := os.ReadFile(os.Args[3])
	if err != nil {
		os.Exit(3)
	}
	failures, err := os.OpenFile(os.Args[5], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(4)
	}
	if err := run(string(words)); err != nil {
		if searchkit.NewCopyOutput(string(words), failures).Encode(searchkit.CopyFailureLine(err)) != nil {
			os.Exit(5)
		}
		os.Exit(1)
	}
}

func run(words string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	started := time.Now()
	searches, err := searchkit.ReadCopySearches(os.Args[1], os.Args[2], 42)
	if err != nil {
		return err
	}
	if os.Getenv("DATABASE_URL") == "" || len(searches) < 12 {
		return errors.New("no database or too few searches")
	}
	file, err := os.OpenFile(os.Args[4], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	reader, err := searchkit.OpenCopyReader(ctx, os.Getenv("DATABASE_URL"), searchkit.NewCopyOutput(words, file))
	if err != nil {
		return err
	}
	defer reader.Close(ctx)
	if err := reader.Read(ctx, searches, started.Add(18*time.Minute)); err != nil {
		return err
	}
	return reader.Walks(ctx, searches[2:10], started.Add(24*time.Minute))
}
