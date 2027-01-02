// Package gofiles gives the Go files of the server to a check that stands in a directory of packages/envoy/checks.
package gofiles

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Each calls read with the name and the source of each Go file that is no test, of packages/envoy and of the module
// dispatch/internal. A name is the path below packages/envoy, and that of a file of dispatch/internal starts with
// internal/dispatch, as its import path does. Each leaves out the directories that without names.
func Each(read func(name string, source []byte), without ...string) error {
	for root, below := range map[string]string{"../..": "", "../../../../dispatch/internal": "internal/dispatch"} {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			name = path.Join(below, filepath.ToSlash(name))
			if entry.IsDir() && (entry.Name() == "node_modules" || slices.Contains(without, name)) {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			source, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			read(name, source)
			return nil
		})
		if err != nil {
			return fmt.Errorf("read the Go files of %s: %w", root, err)
		}
	}
	return nil
}
