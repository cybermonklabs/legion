package sim

// TestTheSimulatorsPackagesImportNoNetworkAndNoStore reads the sources of every package under
// this one but the collector's.
//ci:reads packages/daemon/internal/sim/**/*.go !**/*_test.go TestTheSimulatorsPackagesImportNoNetworkAndNoStore walks internal/sim and parses each .go file it finds but the test files and those of internal/sim/collect, which it skips

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// daemonModule is the import path of the module the simulator is in.
const daemonModule = "github.com/sjawhar/legion/daemon"

// daemonPackages are the daemon's own packages that no package of the simulator imports: the
// store and the code that runs over it. The simulator keeps its state in memory, and the test of
// the spec that holds its admission rule to the daemon's lives in internal/admit and imports this
// package, so an import of internal/admit here would be a cycle.
var daemonPackages = []string{
	daemonModule + "/internal/store",
	daemonModule + "/internal/admit",
	daemonModule + "/internal/workflow",
	daemonModule + "/internal/daemon",
	daemonModule + "/internal/replay",
}

// The simulator keeps all of its state in memory and reaches no network: no file of its packages
// imports a network package, a database driver or one of the daemon's packages that run over the
// store. Only internal/sim/collect, which reads a recorded window over HTTP, is skipped. The
// test reads every file that is not a test, whatever its build constraints, so a file one build
// leaves out is held too. Go's tools skip a directory named testdata or starting with "." or "_",
// and so does this walk.
func TestTheSimulatorsPackagesImportNoNetworkAndNoStore(t *testing.T) {
	t.Parallel()
	files := token.NewFileSet()
	parsed := 0
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path == "collect" || (path != "." && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		parsed++
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if why := forbidden(imported); why != "" {
				t.Errorf("internal/sim/%s imports %s, %s", filepath.ToSlash(path), imported, why)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if parsed == 0 {
		t.Fatal("parsed no .go file under internal/sim, so no import was read")
	}
}

// forbidden says why no package of the simulator may import path, or answers "" when it may.
func forbidden(path string) string {
	switch {
	case path == "net" || strings.HasPrefix(path, "net/"):
		return "a network package"
	case path == "database/sql" || strings.HasPrefix(path, "database/sql/"):
		return "a database package"
	case strings.HasPrefix(path, "github.com/jackc/pgx"):
		return "a Postgres driver"
	case path == "github.com/sjawhar/envoy/mergewindowreplay":
		return "a merge-window bridge that links network and store packages"
	case slices.Contains(daemonPackages, path):
		return "a daemon package that runs over the store"
	}
	return ""
}
