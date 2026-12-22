package pg

import (
	"context"
	"errors"
	"go/ast"
	gobuild "go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestEnvoysPoolAndTheDaemonsPoolRefuseANestedAcquireThroughOneGuard(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	raw, err := pgxpool.New(ctx, testdb.Database(t, "legion_pg_guard"))
	if err != nil {
		t.Fatal(err)
	}
	pool := Wrap(raw)
	t.Cleanup(pool.Close)
	tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if second, err := pool.BeginRaw(ctx, pgx.TxOptions{}); !errors.Is(err, poolguard.ErrNestedAcquire) {
		if second != nil {
			_ = second.Rollback(context.Background())
		}
		t.Fatalf("second acquire = %v, want ErrNestedAcquire", err)
	}
	var n int
	if err := pool.QueryRowText(ctx, "select 1").Scan(&n); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("query row while holding a connection = %v, want ErrNestedAcquire", err)
	}
	if _, err := pool.ExecText(ctx, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("exec while holding a connection = %v, want ErrNestedAcquire", err)
	}

	// Envoy's store from its source: the non-test files the go command builds, chosen by their build
	// constraints (go/build's ImportDir), their imports, and the names they declare at package level,
	// which are its package scope. It runs no go command, so it compiles nothing.
	dir := testcheckout.In(t, "../../../../envoy/internal/dispatch/store")
	store, err := gobuild.ImportDir(dir, 0)
	if err != nil {
		t.Fatalf("load Envoy store: %v", err)
	}
	if !slices.Contains(store.Imports, "github.com/sjawhar/envoy/poolguard") {
		t.Fatal("Envoy store does not import the shared pool guard")
	}
	declared, err := packageScope(dir, append(slices.Clone(store.GoFiles), store.CgoFiles...))
	if err != nil {
		t.Fatalf("load Envoy store: %v", err)
	}
	if declared["ErrNestedAcquire"] {
		t.Fatal("Envoy store declares a second nested-acquire error")
	}
}

// packageScope is the names the files of dir declare at package level: each constant, variable,
// type and function, a method aside, which a type check puts in the package's scope.
func packageScope(dir string, files []string) (map[string]bool, error) {
	declared := make(map[string]bool)
	fset := token.NewFileSet()
	for _, name := range files {
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					declared[decl.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							declared[name.Name] = true
						}
					case *ast.TypeSpec:
						declared[spec.Name.Name] = true
					}
				}
			}
		}
	}
	if len(declared) == 0 {
		return nil, errors.New("UNKNOWN: no package-level declaration found")
	}
	return declared, nil
}
