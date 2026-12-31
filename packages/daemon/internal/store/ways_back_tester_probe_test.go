package store

// Tester r3 probes (scratch, not for the PR): each one asks of the runner a behaviour that a planted
// fault left green, to show whether a test can tell the fault apart.

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

func probeSession(t *testing.T, st *Store, application string) *pgx.Conn {
	t.Helper()
	config := st.Pool().Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func probeStore(t *testing.T) (*Store, waysback.Manifest) {
	t.Helper()
	st := migratedStore(t)
	recordtest.Seed(t, st.Pool(), record.Issue{Key: "LEGION-1", Project: "LEGION", Tree: "LEGION-1", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Title: "rolls back", Generation: 1, Status: "todo"}, phase.Admitted)
	return st, runnerManifest(runnerVersions(t, func(v int) bool { return v != 20261230032324 }))
}

// T07: a lock HoldDaemonsOff could not take must refuse the run before any way back runs, not at
// the recheck before the commit.
func TestTesterProbeALockHolderIsRefusedBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	st, manifest := probeStore(t)
	conn := probeSession(t, st, "psql")
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock(hashtextextended('legion.daemon:LEGION', 0))`); err != nil {
		t.Fatal(err)
	}
	result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "refused: a daemon runs: ") || !strings.Contains(out, "psql") || strings.Contains(out, "ran the way back") {
		t.Fatalf("the runner exited %d; want 3, refused with \"a daemon runs\" naming psql before any way back ran", result.Code)
	}
}

// T06: a session named as a daemon's hold that holds no lock yet must refuse the run before any way
// back runs.
func TestTesterProbeAHoldSessionWithoutItsLockIsRefusedBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	st, manifest := probeStore(t)
	_ = probeSession(t, st, "legion OTHER boot 1 pid 4242 host probe")
	result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "refused: a daemon runs: ") || !strings.Contains(out, "OTHER's daemon hold") || strings.Contains(out, "ran the way back") {
		t.Fatalf("the runner exited %d; want 3, refused with \"a daemon runs\" naming OTHER's daemon hold before any way back ran", result.Code)
	}
}

// T41: the census reads the project of each issue key step_starts holds, which names no project
// column of its own.
func TestTesterProbeTheCensusReadsAProjectThatOnlyStepStartsNames(t *testing.T) {
	t.Parallel()
	st, manifest := probeStore(t)
	conn := probeSession(t, st, "probe")
	forms := []string{
		`insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, run, entry, branch, role)
			values ('ZED-1', 1, 'default', 'step', 1, 1, 'legion-zed-zed-1-implementer', 'ended', 0, 'legion/ZED-1', 'implementer')`,
		`insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, started_at, run, record, entry, branch, role)
			values ('ZED-1', 1, 'default', 'step', 1, 1, 'legion-zed-zed-1-implementer', timestamptz '2026-12-09T10:00:00Z', 'open',
				jsonb_build_object('task', 'default', 'kind', 'step', 'step', 1, 'generation', 1), 0, 'legion/ZED-1', 'implementer')`,
	}
	var errs []string
	inserted := false
	for _, form := range forms {
		if _, err := conn.Exec(t.Context(), form); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		inserted = true
		break
	}
	if !inserted {
		t.Fatalf("UNKNOWN: no form put a step_starts row of ZED-1 in: %q", errs)
	}
	result, _ := runTheRunner(t, st, waysback.Options{Manifest: manifest, Plan: true})
	if !slices.Contains(result.Projects, "ZED") || !slices.Contains(result.Projects, "LEGION") {
		t.Fatalf("plan exited %d with projects %q; want LEGION and ZED, the project of step_starts' ZED-1", result.Code, result.Projects)
	}
}
