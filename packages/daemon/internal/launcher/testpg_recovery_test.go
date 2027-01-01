package launcher

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const pgDiskPage = 8192

func pgRecoveryPhase(t *testing.T, name string, began time.Time) time.Time {
	t.Helper()
	now := time.Now()
	t.Logf("pg recovery timing: %s %s", name, now.Sub(began))
	return now
}

func (r *pgDiskRig) asSuperuser(t *testing.T, sql string) string {
	t.Helper()
	out, err := r.psql(sql, r.superuserSocket()...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func newUnrecoverablePGDiskRig(t *testing.T) *pgDiskRig {
	t.Helper()
	phase := time.Now()
	r := newPGDiskRig(t)
	phase = pgRecoveryPhase(t, "initial cluster", phase)
	r.makeDatabases(t, "tpg_one")
	r.asSuperuser(t, "create table tpg_page (n integer) with (autovacuum_enabled = false)")
	r.asSuperuser(t, "insert into tpg_page values (1)")
	r.asSuperuser(t, "checkpoint")
	page := filepath.Join(r.dir, "data", r.asSuperuser(t, "select pg_relation_filepath('tpg_page')"))
	r.asSuperuser(t, "set synchronous_commit = on; insert into tpg_page values (2)")
	phase = pgRecoveryPhase(t, "seed and checkpoint", phase)
	r.stop(t)
	phase = pgRecoveryPhase(t, "stop", phase)
	if err := os.WriteFile(page, bytes.Repeat([]byte{0xa5}, pgDiskPage), 0o600); err != nil {
		t.Fatal(err)
	}
	pgRecoveryPhase(t, "corrupt page", phase)
	return r
}

func (r *pgDiskRig) assertReplaced(t *testing.T) string {
	t.Helper()
	if made := r.made(t); len(made) != 0 {
		t.Errorf("the server still holds the databases %v, want a new cluster", made)
	}
	r.answers(t)
	if broken := filepath.Join(r.dir, pgDiskBrokenName); pgDiskExists(t, broken) {
		t.Errorf("%s is still there, want the damaged cluster deleted", broken)
	}
	begins := testPGProgram + ": the crash recovery of the cluster in " + filepath.Join(r.dir, "data") +
		" failed, so a new cluster replaced it and the databases it held are lost"
	var lines []string
	for _, line := range strings.Split(r.serverLog(t), "\n") {
		if strings.HasPrefix(line, begins) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the server's log holds %d lines that begin %q, want one:\n%s", len(lines), begins, r.serverLog(t))
	}
	return lines[0]
}

func TestPGDiskAClusterWhoseCrashRecoveryFailsIsReplaced(t *testing.T) {
	t.Parallel()
	r := newUnrecoverablePGDiskRig(t)
	phase := time.Now()
	if err := os.MkdirAll(filepath.Join(r.dir, pgDiskBrokenName, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.ensure(); err != nil {
		t.Fatalf("ensure over a cluster that cannot recover: %v\n%s\n%s", err, r.log, r.serverLog(t))
	}
	phase = pgRecoveryPhase(t, "replacing ensure", phase)
	line := r.assertReplaced(t)
	if !strings.Contains(line, "FATAL") || !strings.Contains(line, "invalid page in block 0") {
		t.Errorf("the line %q does not end with the server's reason, an invalid page in block 0", line)
	}
	if !strings.Contains(r.log.String(), line+"\n") {
		t.Errorf("the container's log does not hold %q:\n%s", line, r.log)
	}
	pgRecoveryPhase(t, "verify replacement", phase)
}

func TestPGDiskAReplacementCutDuringItsInitdbStillSaysWhatWasLost(t *testing.T) {
	t.Parallel()
	for name, cut := range map[string]func(*testing.T, *pgDiskRig){
		"the start is killed": func(t *testing.T, r *pgDiskRig) {
			r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.binWithInitdb(t, r.initdbThatKillsItsStart()))
			if err := r.ensure(); err == nil {
				t.Fatalf("ensure served, so nothing was cut\n%s", r.log)
			}
		},
		"the start outlives the ensure that ran it": func(t *testing.T, r *pgDiskRig) {
			gate := t.TempDir()
			began, goOn := filepath.Join(gate, "began"), filepath.Join(gate, "go-on")
			initdb := "#!/bin/sh\n: > '" + began + "'\ni=0\n" +
				"while [ ! -e '" + goOn + "' ] && [ \"$i\" -lt 600 ]; do sleep 0.1; i=$((i + 1)); done\n" +
				"exec '" + filepath.Join(r.bin, "initdb") + "' \"$@\"\n"
			r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.binWithInitdb(t, initdb))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- runTestPG(ctx, r.cfg, r.roleLog(), &pidGuard{}, ensureRun(r.cfg)) }()
			testwait.Eventually(t, "the replacement to start initdb", func() bool {
				select {
				case err := <-ended:
					t.Fatalf("ensure ended before a replacement started initdb: %v\n%s", err, r.log)
				default:
				}
				return pgDiskExists(t, began)
			})
			cancel()
			if err := testwait.Receive(t, "the cut ensure to return", ended); err == nil {
				t.Fatalf("ensure served, so nothing was cut\n%s", r.log)
			}
			if err := os.WriteFile(goOn, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnrecoverablePGDiskRig(t)
			cut(t, r)
			r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.bin)
			if err := r.ensure(); err != nil {
				t.Fatalf("the ensure after the cut: %v\n%s\n%s", err, r.log, r.serverLog(t))
			}
			r.assertReplaced(t)
		})
	}
}

func TestPGDiskAStartThatFailsForAnotherReasonKeepsTheCluster(t *testing.T) {
	t.Parallel()
	phase := time.Now()
	r := newPGDiskRig(t)
	phase = pgRecoveryPhase(t, "initial cluster", phase)
	r.makeDatabases(t, "tpg_one")
	phase = pgRecoveryPhase(t, "seed", phase)
	r.stop(t)
	phase = pgRecoveryPhase(t, "stop", phase)
	earlier := r.serverLog(t) + "LOG:  shutting down due to startup process failure\n"
	if err := os.WriteFile(testPGLog(r.cfg.RolesDir), []byte(earlier), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(r.dir, "data", "postgresql.auto.conf")
	held, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, append(bytes.Clone(held), "no_such_setting = 1\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	phase = pgRecoveryPhase(t, "plant bad settings and earlier failure log", phase)
	if err := r.ensure(); err == nil {
		t.Fatal("ensure served a cluster whose settings the server refuses")
	} else {
		t.Logf("pg recovery timing: refused ensure returned %v", err)
	}
	if log := r.serverLog(t); !strings.Contains(log, "no_such_setting") {
		t.Fatalf("the start failed for another reason than its settings:\n%s", log)
	}
	phase = pgRecoveryPhase(t, "refused ensure", phase)

	if err := os.WriteFile(settings, held, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.ensure(); err != nil {
		t.Fatalf("ensure once the settings are repaired: %v\n%s", err, r.log)
	}
	phase = pgRecoveryPhase(t, "repaired ensure", phase)
	if made := r.made(t); len(made) != 1 || made[0] != "tpg_one" {
		t.Errorf("after the failed start the server holds the databases %v, want tpg_one", made)
	}
	pgRecoveryPhase(t, "verify kept database", phase)
}
