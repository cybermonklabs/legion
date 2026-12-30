package launcher

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pgDiskPage = 8192

func (r *pgDiskRig) asSuperuser(t *testing.T, sql string) string {
	t.Helper()
	out, err := r.psql(sql, r.superuserSocket()...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *pgDiskRig) ensureAgain() error {
	return runTestPG(context.Background(), r.cfg, r.roleLog(), &pidGuard{}, ensureRun(r.cfg))
}

func (r *pgDiskRig) serverLog(t *testing.T) string {
	t.Helper()
	held, err := os.ReadFile(testPGLog(r.cfg.RolesDir))
	if err != nil {
		t.Fatal(err)
	}
	return string(held)
}

func TestPGDiskAClusterWhoseCrashRecoveryFailsIsReplaced(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one")
	r.asSuperuser(t, "create table tpg_page (n integer) with (autovacuum_enabled = false)")
	r.asSuperuser(t, "insert into tpg_page values (1)")
	r.asSuperuser(t, "checkpoint")
	page := filepath.Join(r.dir, "data", r.asSuperuser(t, "select pg_relation_filepath('tpg_page')"))
	r.asSuperuser(t, "insert into tpg_page values (2)")
	r.stop(t)
	if err := os.WriteFile(page, bytes.Repeat([]byte{0xa5}, pgDiskPage), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(r.dir, "data.broken")
	if err := os.MkdirAll(filepath.Join(broken, "base"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := r.ensureAgain(); err != nil {
		t.Fatalf("ensure over a cluster that cannot recover: %v\n%s\n%s", err, r.log, r.serverLog(t))
	}
	if made := r.made(t); len(made) != 0 {
		t.Errorf("the server still holds the databases %v, want a new cluster", made)
	}
	r.answers(t)
	if pgDiskExists(t, broken) {
		t.Errorf("%s is still there, want the damaged cluster and what an earlier replacement left deleted", broken)
	}
	line := testPGProgram + ": the crash recovery of the cluster in " + filepath.Join(r.dir, "data") +
		" failed, so a new cluster replaced it and the databases it held are lost\n"
	if held := r.serverLog(t); strings.Count(held, line) != 1 {
		t.Errorf("the server's log does not hold %q once:\n%s", line, held)
	}
	if !strings.Contains(r.log.String(), line) {
		t.Errorf("the container's log does not hold %q:\n%s", line, r.log)
	}
}

func TestPGDiskAStartThatFailsForAnotherReasonKeepsTheCluster(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one")
	r.stop(t)
	settings := filepath.Join(r.dir, "data", "postgresql.auto.conf")
	held, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, append(bytes.Clone(held), "no_such_setting = 1\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureAgain(); err == nil {
		t.Fatal("ensure served a cluster whose settings the server refuses")
	}
	if log := r.serverLog(t); !strings.Contains(log, "no_such_setting") {
		t.Fatalf("the start failed for another reason than its settings:\n%s", log)
	}

	if err := os.WriteFile(settings, held, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureAgain(); err != nil {
		t.Fatalf("ensure once the settings are repaired: %v\n%s", err, r.log)
	}
	if made := r.made(t); len(made) != 1 || made[0] != "tpg_one" {
		t.Errorf("after the failed start the server holds the databases %v, want tpg_one", made)
	}
}
