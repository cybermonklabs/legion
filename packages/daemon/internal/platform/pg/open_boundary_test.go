package pg

import (
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

func TestNoFileOutsidePlatformPgOpensAConnection(t *testing.T) {
	t.Parallel()
	module := testcheckout.In(t, "../../..")
	repository := filepath.Dir(filepath.Dir(module))
	loaded, err := packages.Load(&packages.Config{
		Dir:  module,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("UNKNOWN: load the daemon module's packages: %v (%d packages)", err, len(loaded))
	}
	inside := 0
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("UNKNOWN: load %s: %v", pkg.PkgPath, pkg.Errors)
		}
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

var pooledHandOuts = map[string]bool{
	"Acquire": true, "AcquireFunc": true, "AcquireAllIdle": true, "Begin": true, "BeginTx": true,
	"Exec": true, "Query": true, "QueryRow": true, "SendBatch": true, "CopyFrom": true, "Ping": true,
}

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
