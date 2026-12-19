package main

import (
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// runPatterns is patterns: it prints, sorted, each pattern of the committed markers of
// internal/dispatch/tables/lint-packages that covers a package that go's ... wildcard loads
// (tables.LoadingPatterns), and leaves out a pattern whose root is absent or holds no such package,
// which go list would give as an error package or a warning. It runs no go list.
func runPatterns(dir string, args []string, stdout io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: patterns takes no argument, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	committed, err := tables.ReadLintPackages(os.DirFS(repo.root))
	if err != nil {
		return err
	}
	patterns, err := tables.LoadingPatterns(repo.root, committed)
	if err != nil {
		return err
	}
	for _, pattern := range patterns {
		fmt.Fprintln(stdout, pattern)
	}
	return nil
}
