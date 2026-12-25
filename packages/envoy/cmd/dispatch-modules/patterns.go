package main

import (
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func runPatterns(dir string, args []string, stdout io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: patterns takes no argument, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	patterns, err := loadingPatterns(repo)
	if err != nil {
		return err
	}
	for _, pattern := range patterns {
		fmt.Fprintln(stdout, pattern)
	}
	return nil
}

func loadingPatterns(repo repository) ([]string, error) {
	committed, err := tables.ReadLintPackages(repo.fsys)
	if err != nil {
		return nil, err
	}
	return tables.LoadingPatterns(repo.fsys, committed)
}
