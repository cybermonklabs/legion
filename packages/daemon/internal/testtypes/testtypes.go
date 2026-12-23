// Package testtypes tells a test that type-checks one package's source where the compiler left
// the types of everything that package imports, so the test reads those from the build cache
// instead of type-checking the whole dependency tree from source as well. admit's held-reason
// tests read the record package's words that way.
//
// It is an ordinary package rather than a _test.go file so every test package can import it; Go
// cannot share test-only code across packages.
package testtypes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/importer"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// lists is the go command's answer for each list of patterns asked of it in this process, keyed by
// the patterns one a line, each asked on first use.
var lists struct {
	mu        sync.Mutex
	byPattern map[string]func() (importer.Lookup, error)
}

// CompiledDependencies is the lookup of the types the compiler left for patterns and for each
// package they import: what importer.ForCompiler(fileset, "gc", lookup) opens when a test
// type-checks the source of the packages that import them. The go command reports the file of
// each from its build cache, building any the test binary's own build did not. A test reads those
// rather than type-checking the dependency tree from its source, which supervise's dependencies
// make tens of seconds of a test binary's run (the source read supervise's sealed makes, in its
// table_test.go, is the longest test in that package by itself); the record package imports
// supervise, so its tree holds all of that.
//
// patterns are import paths or patterns, which the go command resolves from the process's working
// directory: a test's is its package's own, inside this module. A test that type-checks many
// packages' source names what those packages import, rather than the packages themselves, so the
// go command builds no package whose own types no check reads. The go command is asked once per
// list of patterns for the life of the process however many tests ask, and every caller gets that
// one answer, or that one failure. It takes no *testing.T, so the caller decides how to fail.
func CompiledDependencies(patterns ...string) (importer.Lookup, error) {
	key := strings.Join(patterns, "\n")
	lists.mu.Lock()
	list, found := lists.byPattern[key]
	if !found {
		list = sync.OnceValues(func() (importer.Lookup, error) { return listExports(patterns) })
		if lists.byPattern == nil {
			lists.byPattern = make(map[string]func() (importer.Lookup, error))
		}
		lists.byPattern[key] = list
	}
	lists.mu.Unlock()
	return list()
}

// listExports asks the go command where the compiler left the types of patterns and of each
// package they import, and answers the lookup that opens them by import path.
func listExports(patterns []string) (importer.Lookup, error) {
	named := strings.Join(patterns, " ")
	if len(patterns) > 1 {
		named = fmt.Sprintf("%s and %d more", patterns[0], len(patterns)-1)
	}
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	list := exec.Command("go", append([]string{"list", "-deps", "-export", "-json=ImportPath,Export"}, patterns...)...)
	list.Dir = dir
	listed, err := testgo.Output(list)
	if err != nil {
		return nil, fmt.Errorf("ask the go command where the dependencies of %s were compiled: %w", named, err)
	}
	exports := make(map[string]string)
	decoder := json.NewDecoder(bytes.NewReader(listed))
	for decoder.More() {
		var dependency struct{ ImportPath, Export string }
		if err := decoder.Decode(&dependency); err != nil {
			return nil, fmt.Errorf("read the go command's answer for %s: %w", named, err)
		}
		if dependency.Export != "" {
			exports[dependency.ImportPath] = dependency.Export
		}
	}
	return func(path string) (io.ReadCloser, error) {
		export, found := exports[path]
		if !found {
			return nil, fmt.Errorf("the go command reported no compiled types for %s", path)
		}
		return os.Open(export)
	}, nil
}
