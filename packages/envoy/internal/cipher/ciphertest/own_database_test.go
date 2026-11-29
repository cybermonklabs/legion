package ciphertest

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// ownDatabaseChildEnv, set, runs this test binary as the child of
// TestARigOnADatabaseOfItsOwnLeavesRunNothingToDrop: TestMain then runs the tests through no
// storetest.Main, so a rig that made its schema in the binary's own database fails its test there
// (testdb.ProcessDatabaseOn).
const ownDatabaseChildEnv = "CIPHERTEST_OWN_DATABASE_CHILD"

// A Rig given WithDatabaseOfItsOwn keeps its store in a database that is gone once the test that
// made it has ended, and makes nothing in the binary's own database, so storetest.Run has nothing
// left to drop after the tests. The row runs this test binary again as its child, whose TestMain
// runs no Main, so any schema in the binary's database fails the child's test. The child serves
// healthz from a rig made in a subtest, then reads pg_database for that rig's database once the
// subtest has ended.
//
// Controls: have WithDatabaseOfItsOwn open storetest.Open and the child fails, as its TestMain
// runs no Main; take the drop out of testdb.DatabaseOn and the child finds the database on the
// server.
func TestARigOnADatabaseOfItsOwnLeavesRunNothingToDrop(t *testing.T) {
	if os.Getenv(ownDatabaseChildEnv) != "" {
		ownDatabaseChild(t)
		return
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Skip(storetest.DatabaseURLEnv + " must be set to run Postgres-backed broker tests")
	}
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), ownDatabaseChildEnv+"=1")
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("the child, whose TestMain runs no storetest.Main, failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()+"/rig (") {
		t.Fatalf("the child's rig did not run and pass:\n%s", out)
	}
}

// ownDatabaseChild is the child's side of TestARigOnADatabaseOfItsOwnLeavesRunNothingToDrop.
func ownDatabaseChild(t *testing.T) {
	ctx := context.Background()
	var database string
	t.Run("rig", func(t *testing.T) {
		rig := NewRig(t, WithDatabaseOfItsOwn())
		if status, body := rig.Req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
			t.Fatalf("GET /healthz = %d %s, want 200", status, body)
		}
		if err := rig.Store.Pool.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
			t.Fatalf("read the rig's database: %v", err)
		}
	})
	if database == "" {
		t.Fatal("the rig's subtest read no database (above)")
	}
	server := os.Getenv(storetest.DatabaseURLEnv)
	config, err := pgx.ParseConfig(server)
	if err != nil {
		t.Fatal("parse " + storetest.DatabaseURLEnv + " with pgx") // its error can quote the URL, which carries a credential
	}
	if database == config.Database {
		t.Fatalf("the rig's store is in the server's own database %s, not one of the test's own", database)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the Postgres server at %s: %v", config.Host, err)
	}
	defer conn.Close(ctx)
	var left bool
	if err := conn.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", database).Scan(&left); err != nil {
		t.Fatalf("read pg_database: %v", err)
	}
	if left {
		t.Errorf("the rig's database %s is still on the server once the test that made it ended", database)
	}
}
