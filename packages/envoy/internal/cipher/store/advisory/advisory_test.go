package advisory

//ci:reads packages/envoy/internal/cipher/**/*.go !**/*_test.go TestNoCipherFileButTheHelperTakesAnAdvisoryLock parses non-test Go string literals, including storetest
//ci:reads packages/envoy/cmd/cipherd/*.go !**/*_test.go TestNoCipherFileButTheHelperTakesAnAdvisoryLock parses non-test Go string literals
//ci:reads packages/envoy/cmd/cipher/*.go !**/*_test.go TestNoCipherFileButTheHelperTakesAnAdvisoryLock parses non-test Go string literals
//ci:reads packages/envoy/cmd/cipher-helper/*.go !**/*_test.go TestNoCipherFileButTheHelperTakesAnAdvisoryLock parses non-test Go string literals
//ci:reads packages/envoy/internal/cipherclient/*.go !**/*_test.go TestNoCipherFileButTheHelperTakesAnAdvisoryLock parses non-test Go string literals

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNoCipherFileButTheHelperTakesAnAdvisoryLock(t *testing.T) {
	t.Parallel()
	root := filepath.Clean("../../../..")
	for _, dir := range []string{"internal/cipher", "cmd/cipherd", "cmd/cipher", "cmd/cipher-helper", "internal/cipherclient"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || filepath.Dir(path) == "." {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if strings.HasPrefix(filepath.ToSlash(rel), "internal/cipher/store/advisory/") {
				return nil
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Error(err)
					return true
				}
				text = strings.ToLower(text)
				if strings.Contains(text, "pg_advisory") || strings.Contains(text, "pg_try_advisory") {
					t.Errorf("%s: advisory SQL belongs in internal/cipher/store/advisory", set.Position(literal.Pos()))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestNoTwoLockClassesShareAKeyOrPrefix(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool)
	all := Classes()
	if len(all) != 10 {
		t.Fatalf("classes = %d, want ten: migrate, serving, launcher-key, pending-names, session, person-subject, project-standing, storetest-template, migration-runner and onepassword-budget", len(all))
	}
	for i, a := range all {
		if seen[a.Name] {
			t.Errorf("duplicate class %s", a.Name)
		}
		seen[a.Name] = true
		if a.Kind != Bigint && a.Kind != Text && a.Kind != JSON {
			t.Errorf("%s: unrecognized kind %q", a.Name, a.Kind)
		}
		for _, b := range all[i+1:] {
			if a.Kind == Bigint && b.Kind == Bigint && a.Expression == b.Expression {
				t.Errorf("%s and %s share bigint %s", a.Name, b.Name, a.Expression)
			}
			if a.Prefix != "" && b.Prefix != "" && (strings.HasPrefix(a.Prefix, b.Prefix) || strings.HasPrefix(b.Prefix, a.Prefix)) {
				t.Errorf("%s and %s share prefixes %q and %q", a.Name, b.Name, a.Prefix, b.Prefix)
			}
		}
		for _, prefix := range reservedPrefixes {
			if a.Prefix != "" && (strings.HasPrefix(prefix, a.Prefix) || strings.HasPrefix(a.Prefix, prefix)) {
				t.Errorf("%s overlaps reserved namespace %s", a.Name, prefix)
			}
		}
	}
	// The first JSON element is the distinguishing namespace, not the rest
	// of the tuple. Pending names begin with an enrollment UUID, never session.
	if classes[pendingNamesClass].Kind != JSON || classes[pendingNamesClass].Prefix != "[\"<enrollment UUID>\"," || classes[sessionClass].Kind != JSON || classes[sessionClass].Prefix != "[\"session\"," {
		t.Fatal("JSON classes no longer distinguish UUID from literal session")
	}
	all[0].Expression = "changed by caller"
	if Classes()[0].Expression != "8330001" {
		t.Fatal("Classes exposes the mutable registry")
	}
}

func database(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("BROKER_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required for real advisory-key proof")
	}
	return testdb.DatabaseOn(t, raw, "", "broker_advisory")
}

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestEachExistingClassKeepsItsKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn := connect(t, database(t))
	const enrollment = "59c30d9f-1f4b-4e82-99eb-33e2cfe80d34"
	// These are the deployed expressions, independent of the registry. Keep the
	// original compact Go JSON encoding, including unusual escaped input.
	for _, input := range []string{"plain", "quote\" slash\\ newline\n", "<>&\u2028\u2029", "雪"} {
		pending, _ := json.Marshal([]string{enrollment, input})
		session, _ := json.Marshal([]string{"session", input, "person:ada@example.com"})
		rows := []struct {
			key  Key
			old  string
			args []any
		}{
			{Migrate(), "$1::bigint", []any{int64(8330001)}},
			{Serving(), "$1::bigint", []any{int64(8330019)}},
			{LauncherKey(input), "hashtextextended('launcher-key ' || $1, 0)", []any{input}},
			{PendingNames(enrollment, input), "hashtextextended($1, 0)", []any{string(pending)}},
			{Session(input, "person:ada@example.com"), "hashtextextended($1, 0)", []any{string(session)}},
			{PersonSubject(input), "hashtextextended('person-subject:' || $1, 0)", []any{input}},
			{ProjectStandingMissing(), "hashtextextended($1, 0)", []any{"project-standing:missing"}},
			{StoretestTemplate(), "hashtext($1)", []any{"envoy broker storetest template"}},
			{MigrationRunner(), "hashtextextended('cipher-migration-runner:', 0)", nil},
			{OnePasswordBudget(), "$1::bigint", []any{int64(8330042)}},
		}
		seen := make(map[int64]string)
		for _, row := range rows {
			var got, want int64
			if err := conn.QueryRow(ctx, "select ("+row.key.class.Expression+")::bigint", row.key.args...).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, "select ("+row.old+")::bigint", row.args...).Scan(&want); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s(%q) key = %d, deployed SQL key = %d", row.key.class.Name, input, got, want)
			}
			if other := seen[got]; other != "" {
				t.Errorf("%s and %s collide on PostgreSQL key %d", other, row.key.class.Name, got)
			}
			seen[got] = row.key.class.Name
		}
	}
}

func TestTryHoldNeverWaitsAndReleasesWhatItTook(t *testing.T) {
	// Serial: this assertion measures a wall-clock nonblocking bound.
	ctx := testwait.Context(t)
	dsn := database(t)
	holder, caller := connect(t, dsn), connect(t, dsn)
	free, err := Hold(ctx, holder, MigrationRunner())
	if err != nil {
		t.Fatal(err)
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	started := time.Now()
	release, acquired, err := TryHold(call, caller, MigrationRunner())
	elapsed := time.Since(started)
	cancel()
	if err != nil || acquired || release != nil {
		t.Fatalf("contended TryHold = release:%t acquired:%t err:%v; want nil,false,nil (not a blocking statement's timeout)", release != nil, acquired, err)
	}
	if elapsed >= time.Second {
		t.Fatalf("contended TryHold took %s; want less than 1s", elapsed)
	}
	if err := free(ctx); err != nil {
		t.Fatal(err)
	}
	release, acquired, err = TryHold(ctx, caller, MigrationRunner())
	if err != nil || !acquired || release == nil {
		t.Fatalf("uncontended TryHold = %t,%v", acquired, err)
	}
	locks := func() int {
		t.Helper()
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from pg_locks where locktype='advisory' and pid=$1 and granted", int32(caller.PgConn().PID())).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := locks(); n != 1 {
		t.Fatalf("caller backend %d holds %d advisory locks, want 1", caller.PgConn().PID(), n)
	}
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	if n := locks(); n != 0 {
		t.Fatalf("released caller still holds %d locks", n)
	}
	if err := release(ctx); err == nil {
		t.Fatal("repeated release answered success when PostgreSQL holds no lock")
	}
	_, acquired, err = TryHold(ctx, holder, MigrationRunner())
	if err != nil || !acquired {
		t.Fatalf("release did not make the class available: %t,%v", acquired, err)
	}
}
