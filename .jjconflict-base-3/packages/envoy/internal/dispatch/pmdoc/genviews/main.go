package main

import (
	"fmt"
	"os"
)

const (
	manifestFile = "internal/dispatch/pmdoc/schema/blocks.json"
	outputFile   = "internal/dispatch/pmdoc/block_views_generated.go"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "genviews:", err)
		os.Exit(1)
	}
}

func run() error {
	manifest, err := os.ReadFile(manifestFile)
	if err != nil {
		return err
	}
	views, err := generate(manifest)
	if err != nil {
		return fmt.Errorf("generate from %s: %w", manifestFile, err)
	}
	return os.WriteFile(outputFile, views, 0644)
}
