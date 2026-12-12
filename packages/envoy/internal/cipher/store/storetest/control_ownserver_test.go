//go:build control_ownserver

package storetest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/controlonly/lifecycle"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// lockWaitChildURL is lockwait_test.go's one constant main_test.go reads. This source set leaves
// that file and its template suite out, so the child it names never runs here.
const lockWaitChildURL = "STORETEST_LOCK_WAIT_CHILD_URL"

// The repair's TestOwnServerRunsThePinnedPostgres: serverPrograms answers initdb and postgres under
// the runfiles, side by side, and the server ownServer starts from them answers 18xxxx. A missing
// program fails here, where the existing target skips outside CI: this target always has the
// archive.
func TestOwnServerRunsThePinnedPostgres(t *testing.T) {
	initdb, postgres, err := serverPrograms()
	if err != nil {
		t.Fatal(err)
	}
	root := os.Getenv("RUNFILES_DIR")
	if root == "" {
		root = os.Getenv("TEST_SRCDIR")
	}
	for _, program := range []string{initdb, postgres} {
		if root == "" || !strings.HasPrefix(program, root+string(filepath.Separator)) {
			t.Errorf("serverPrograms answered %s, which is not under the test's runfiles %s", program, root)
		}
	}
	if filepath.Dir(initdb) != filepath.Dir(postgres) || filepath.Base(initdb) != "initdb" || filepath.Base(postgres) != "postgres" {
		t.Errorf("serverPrograms answered initdb %s and postgres %s, want the two programs side by side", initdb, postgres)
	}
	if ownServerErr != nil {
		t.Fatal(ownServerErr)
	}
	process := lifecycle.Observe(t, "postgres")
	server := ownServer(t)
	process.Ready(testdb.Endpoint(server.String()), "", "unix_socket_directories="+server.Query().Get("host"))
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server.String())
	if err != nil {
		t.Fatalf("connect to the test's own Postgres server: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var version int
	if err := conn.QueryRow(ctx, "select current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatalf("read the server's server_version_num: %v", err)
	}
	if version/10000 != 18 {
		t.Errorf("the test's own server answers server_version_num %d, want 18xxxx, the pinned PostgreSQL 18", version)
	}
	process.Used("read server_version_num")
}
