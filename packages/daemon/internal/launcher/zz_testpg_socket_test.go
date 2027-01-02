package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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

func TestPGDiskRestartsResetsAndStopsWithAnUnusableTMPDIR(t *testing.T) {
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_before")
	pidfile := filepath.Join(r.dir, "data", "postmaster.pid")
	stale, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	r.stop(t)
	if r.listening() {
		t.Fatal("the server still answers before the restart")
	}
	if err := os.WriteFile(pidfile, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(r.dir, "unusable-tmp")
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.cfg.testPG.env = append(r.cfg.testPG.env, "TMPDIR="+tmp)
	if err := r.ensure(); err != nil {
		t.Fatalf("restart with unusable TMPDIR: %v\n%s\n%s", err, r.log, r.serverLog(t))
	}
	if made := r.made(t); len(made) != 1 || made[0] != "tpg_before" {
		t.Fatalf("the restart changed the existing cluster: %v", made)
	}
	r.check(pgDiskUnder)
	r.assertReset(t)
	r.script(t, "stop")
	if r.listening() {
		t.Fatal("the server still answers after stop with unusable TMPDIR")
	}
}

func TestPGDiskResetReplacesTheDataSymlinkAndKeepsItsTarget(t *testing.T) {
	r := newPGDiskRig(t)
	r.script(t, "stop")
	data := filepath.Join(r.dir, "data")
	target := filepath.Join(r.dir, "linked-data")
	if alternate := os.Getenv("LEGION_TEST_PG_LINK_TARGET_ROOT"); alternate != "" {
		root, err := os.MkdirTemp(alternate, "pg-link-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			r.stop(t)
			if err := os.RemoveAll(root); err != nil {
				t.Error(err)
			}
		})
		local, err := os.Stat(data)
		if err != nil {
			t.Fatal(err)
		}
		other, err := os.Stat(root)
		if err != nil {
			t.Fatal(err)
		}
		if local.Sys().(*syscall.Stat_t).Dev == other.Sys().(*syscall.Stat_t).Dev {
			t.Fatalf("cross-device test needs separate filesystems for %s and %s", data, root)
		}
		t.Logf("data directory device %d, link target device %d", local.Sys().(*syscall.Stat_t).Dev, other.Sys().(*syscall.Stat_t).Dev)
		target = filepath.Join(root, "data")
		if out, err := exec.Command("cp", "-a", "--", data, target).CombinedOutput(); err != nil {
			t.Fatalf("copy the cluster across devices: %v: %s", err, out)
		}
		if err := os.RemoveAll(data); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Rename(data, target); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(target, "keep")
	if err := os.WriteFile(marker, []byte("old cluster"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, data); err != nil {
		t.Fatal(err)
	}
	if err := r.ensure(); err != nil {
		t.Fatalf("start through the data link: %v\n%s\n%s", err, r.log, r.serverLog(t))
	}
	r.makeDatabases(t, "tpg_before")
	r.check(pgDiskUnder)
	info, err := os.Lstat(data)
	if err != nil || !info.IsDir() {
		t.Fatalf("reset did not replace the data link with a directory: %v (%v)\n%s", info, err, r.log)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "old cluster" {
		t.Fatalf("reset changed the cluster pointed to by the old link: %q (%v)", got, err)
	}
	if pgDiskExists(t, filepath.Join(target, "postmaster.pid")) {
		t.Fatal("reset did not stop the postmaster in the old target")
	}
	r.assertReset(t)
}

func TestPGDiskPreservesAClusterLinkedIntoTheResetStage(t *testing.T) {
	r := newPGDiskRig(t)
	r.script(t, "stop")
	data := filepath.Join(r.dir, "data")
	stage := filepath.Join(r.dir, testPGSetAsideName)
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(stage, "cluster")
	if err := os.Rename(data, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, data); err != nil {
		t.Fatal(err)
	}
	r.check(pgDiskUnder)
	if !pgDiskExists(t, filepath.Join(target, "global", "pg_control")) {
		t.Fatalf("the disk check deleted the cluster behind its data link:\n%s", r.log)
	}
	if !strings.Contains(r.log.String(), "overlaps a cluster staging path") {
		t.Fatalf("the disk check did not refuse the staging overlap:\n%s", r.log)
	}
}
