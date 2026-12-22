package pg

import (
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

// daemonModule is every package of the daemon module, loaded with its syntax and types, the
// module's directory and the repository's, which a finding is named from. A load that fails, that
// finds no package, or that holds a package error fails the test as UNKNOWN: such a scan reads
// nothing. The type walks of this package call it, and BUILD.bazel runs each of them in a part
// that declares the go tool and the module's tree.
func daemonModule(t *testing.T) (loaded []*packages.Package, module, repository string) {
	t.Helper()
	module = testcheckout.In(t, "../../..")
	repository = filepath.Dir(filepath.Dir(module))
	loaded, err := packages.Load(&packages.Config{
		Dir:  module,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("UNKNOWN: load the daemon module's packages: %v (%d packages)", err, len(loaded))
	}
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("UNKNOWN: load %s: %v", pkg.PkgPath, pkg.Errors)
		}
	}
	return loaded, module, repository
}

// No production file of the daemon module outside platform/pg and internal/testpg names a driver
// function or method that opens a connection, or hands one out of a pgx pool: it reads each name's
// object from the type checker, so an alias, a function value or a method value counts, and a
// different function of the same name does not. Its control is the scan of platform/pg itself,
// which must find such names, so a scan that loaded nothing fails.
//
// Control: dial store.ProjectLock's session with pgx.ConnectConfig again: the test fails, naming
// packages/daemon/internal/store/project_lock.go.
func TestNoFileOutsidePlatformPgOpensAConnection(t *testing.T) {
	t.Parallel()
	loaded, module, repository := daemonModule(t)
	inside := 0
	for _, pkg := range loaded {
		for ident, object := range pkg.TypesInfo.Uses {
			fn, ok := object.(*types.Func)
			if !ok || !opensConnection(fn) {
				continue
			}
			at := pkg.Fset.Position(ident.Pos())
			rel, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.ToSlash(rel)
			switch {
			case strings.HasSuffix(rel, "_test.go") || strings.Contains("/"+rel, "/testdata/"):
			case strings.HasPrefix(rel, "internal/platform/pg/"):
				inside++
			case !strings.HasPrefix(rel, "internal/testpg/"):
				shown, err := filepath.Rel(repository, at.Filename)
				if err != nil {
					t.Fatal(err)
				}
				t.Errorf("%s:%d names %s, which opens a connection outside platform/pg", filepath.ToSlash(shown), at.Line, fn.FullName())
			}
		}
	}
	if inside == 0 {
		t.Fatal("UNKNOWN: the scan found no connection opener in platform/pg, so it read nothing")
	}
}

// pooledHandOuts are the methods of *pgxpool.Pool that take a connection out of the pool.
var pooledHandOuts = map[string]bool{
	"Acquire": true, "AcquireFunc": true, "AcquireAllIdle": true, "Begin": true, "BeginTx": true,
	"Exec": true, "Query": true, "QueryRow": true, "SendBatch": true, "CopyFrom": true, "Ping": true,
}

// opensConnection reports whether fn opens a connection to the server or takes one out of a pgx
// pool: a Connect function of pgx or pgconn, a constructor of pgxpool.Pool, or a hand-out of it.
func opensConnection(fn *types.Func) bool {
	if fn.Pkg() == nil {
		return false
	}
	name := fn.Name()
	switch fn.Pkg().Path() {
	case "github.com/jackc/pgx/v5", "github.com/jackc/pgx/v5/pgconn":
		return fn.Signature().Recv() == nil && strings.HasPrefix(name, "Connect")
	case "github.com/jackc/pgx/v5/pgxpool":
		recv := fn.Signature().Recv()
		if recv == nil {
			return strings.HasPrefix(name, "New")
		}
		pointer, ok := recv.Type().(*types.Pointer)
		if !ok {
			return false
		}
		named, ok := pointer.Elem().(*types.Named)
		return ok && named.Obj().Name() == "Pool" && pooledHandOuts[name]
	}
	return false
}
