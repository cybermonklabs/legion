package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// runPatterns is patterns: it prints, in the list's order, each pattern of the committed
// lint-packages.txt that covers a package that go's ... wildcard loads, by tables.SameCoverage's
// rule (tables.CoverageOf), and leaves out a pattern whose root is absent or holds no such package,
// which go list would give as an error package or a warning. It runs no go list.
func runPatterns(dir string, args []string, stdout io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: patterns takes no argument, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(repo.envoy, filepath.FromSlash(lintPackagesFile)))
	if err != nil {
		return err
	}
	coverage, err := tables.CoverageOf(repo.root, listPatterns(data))
	if err != nil {
		return err
	}
	for _, pattern := range coverage {
		if pattern.Loads {
			fmt.Fprintln(stdout, pattern.Pattern)
		}
	}
	return nil
}
