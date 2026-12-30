package launcher

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestPGDiskUnixSocketStartsInAPathWithSpaces(t *testing.T) {
	t.Parallel()
	r := newStoppedPGDiskRigWithRolesDir(t, "with space")
	r.unpackCluster(t, r.dir)
	r.port = 5432
	r.dsn = strings.ReplaceAll(r.databaseDSN("legion_test"), "+", "%20")
	r.cfg.testPG.dsn = r.dsn
	if err := runTestPG(context.Background(), r.cfg, r.roleLog(), &pidGuard{}, ensureRun(r.cfg)); err != nil {
		server, readErr := os.ReadFile(testPGLog(r.cfg.RolesDir))
		t.Fatalf("ensure did not start PostgreSQL in %s: %v\n%s\nserver log (%v):\n%s", r.dir, err, r.log, readErr, server)
	}
	if got, err := r.psql("select current_database()", r.dsn); err != nil || got != "legion_test" {
		t.Errorf("the socket in %s served database %q (%v), want legion_test", r.dir, got, err)
	}
}
