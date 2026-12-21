//go:build e2e

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// identifierTreeFiles is one test's dump files on one side, by their path.
type identifierTreeFiles struct{ tables, requests string }

// readIdentifierTreeDumpDir is each test's files under root, by the test's name: its path under
// root without the suffix.
func readIdentifierTreeDumpDir(root string) (map[string]identifierTreeFiles, error) {
	out := map[string]identifierTreeFiles{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if name, ok := strings.CutSuffix(rel, ".tables.json"); ok {
			files := out[name]
			files.tables = path
			out[name] = files
		} else if name, ok := strings.CutSuffix(rel, ".requests.json"); ok {
			files := out[name]
			files.requests = path
			out[name] = files
		}
		return nil
	})
	return out, err
}

// readIdentifierTreeSide reads one side's files; a test that opened no database wrote no tables
// file, and its side has no dump and so no run window.
func readIdentifierTreeSide(role string, files identifierTreeFiles) (identifierTreeSide, error) {
	side := identifierTreeSide{Role: role}
	if files.tables != "" {
		raw, err := os.ReadFile(files.tables)
		if err != nil {
			return side, err
		}
		if err := json.Unmarshal(raw, &side.Dump); err != nil {
			return side, fmt.Errorf("%s: %w", files.tables, err)
		}
	}
	if files.requests != "" {
		raw, err := os.ReadFile(files.requests)
		if err != nil {
			return side, err
		}
		if err := json.Unmarshal(raw, &side.Requests); err != nil {
			return side, fmt.Errorf("%s: %w", files.requests, err)
		}
		if side.Requests == nil {
			side.Requests = []githubtest.Exchange{}
		}
	}
	return side, nil
}

// identifierTreeDumpEnv names, for B's run and H's, the directory its owner tests wrote their dumps
// under: IDENTIFIER_TREE_DUMP_DIR of each test package's run, one subdirectory per package.
var identifierTreeDumpEnv = [2]string{"IDENTIFIER_TREE_DUMP_B", "IDENTIFIER_TREE_DUMP_H"}

func readIdentifierTreeDumps(t *testing.T) [2]map[string]identifierTreeFiles {
	t.Helper()
	b, h := os.Getenv(identifierTreeDumpEnv[0]), os.Getenv(identifierTreeDumpEnv[1])
	if b == "" && h == "" {
		t.Fatalf("%s and %s name no owner tree dumps", identifierTreeDumpEnv[0], identifierTreeDumpEnv[1])
	}
	var dumps [2]map[string]identifierTreeFiles
	for i, dir := range []string{b, h} {
		if dir == "" {
			t.Fatalf("%s is unset beside %s", identifierTreeDumpEnv[i], identifierTreeDumpEnv[1-i])
		}
		read, err := readIdentifierTreeDumpDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		if len(read) == 0 {
			t.Fatalf("%s holds no dump", dir)
		}
		dumps[i] = read
	}
	return dumps
}

// Each owner tree test's database and stand-in exchanges on H are B's but where H stores GitHub's
// text with each lone CR a line feed, and each comparator control fails on those dumps (controls).
func TestIdentifierTreeDumpsCompareBToH(t *testing.T) {
	t.Parallel()
	dumps := readIdentifierTreeDumps(t)
	names := sortedMapKeys(dumps[0], dumps[1])
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sides, err := identifierTreePair(name, dumps)
			if err != nil {
				t.Fatal(err)
			}
			res := compareIdentifierTreeDumps(sides[0], sides[1], identifierTreeOwnerConfig(name, sides[0], sides[1]))
			res.Bindings = append(res.Bindings, wtobWB43Records(slices.Collect(maps.Keys(sides[0].Dump.Tables)))...)
			kinds := map[string]int{}
			for _, binding := range res.Bindings {
				kinds[binding.Kind]++
			}
			t.Logf("tree-compare %s equal=%t bindings=%v differences=%d", name, res.Equal, kinds, len(res.Differences))
			for _, binding := range res.Bindings {
				if binding.Kind == "taken-out" || binding.Kind == "w-absence" || strings.HasPrefix(binding.Kind, "r4-") {
					t.Logf("tree-compare %s %s %s: %s", name, binding.Kind, binding.Path, binding.Source)
				}
			}
			if !res.Equal {
				t.Errorf("B and H differ beyond R4:\n  %s", strings.Join(res.Differences, "\n  "))
			}
		})
	}
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		runIdentifierTreeControls(t, names, func(name string) ([2]identifierTreeSide, error) { return identifierTreePair(name, dumps) })
	})
}

// identifierTreePair reads name's dumps on both sides; a file one side holds and the other lacks is
// an error naming it.
func identifierTreePair(name string, dumps [2]map[string]identifierTreeFiles) ([2]identifierTreeSide, error) {
	var sides [2]identifierTreeSide
	var missing []string
	for i, role := range []string{"B", "H"} {
		files, other := dumps[i][name], dumps[1-i][name]
		if files.tables == "" && other.tables != "" {
			missing = append(missing, fmt.Sprintf("%s holds no %s.tables.json", role, name))
		}
		if files.requests == "" && other.requests != "" {
			missing = append(missing, fmt.Sprintf("%s holds no %s.requests.json", role, name))
		}
	}
	if len(missing) > 0 {
		return sides, errors.New(strings.Join(missing, "; "))
	}
	for i, role := range []string{"B", "H"} {
		var err error
		if sides[i], err = readIdentifierTreeSide(role, dumps[i][name]); err != nil {
			return sides, err
		}
	}
	return sides, nil
}
