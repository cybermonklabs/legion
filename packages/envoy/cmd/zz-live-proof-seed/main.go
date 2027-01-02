// Command live-proof-seed writes a seed in the form of going/eval/seed.json, read from a
// directory, into a Dispatch database, migrating it first. up.sh copies it into the tree, builds
// it, and removes it again.
//
// Usage: live-proof-seed <dir holding seed.json> <database url>
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: live-proof-seed <dir holding seed.json> <database url>")
		os.Exit(2)
	}
	if err := run(context.Background(), os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "live-proof-seed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir, databaseURL string) error {
	loaded, err := eval.LoadSeed(os.DirFS(dir))
	if err != nil {
		return err
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return err
	}
	wrote, err := eval.WriteSeed(ctx, database, loaded)
	if err != nil {
		return err
	}
	if wrote {
		fmt.Println("live-proof-seed: wrote the seed")
	} else {
		fmt.Println("live-proof-seed: the database holds the seed already")
	}
	return nil
}
