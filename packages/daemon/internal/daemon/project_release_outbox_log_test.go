package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// releaseLogRow runs one start row of LEGION-208's implementer, a claim created queued on sup,
// once, through an outbox that logs JSON at Debug into the buffer it returns, the row having made
// attempts attempts before. The outbox holds no release mark, so the row runs: it stands for a row
// that began before the release marked. The row is kept to run again.
func releaseLogRow(t *testing.T, sup *supervisor, attempts int) *logtest.Buffer {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create the implementer's claim: %v", err)
	}
	logs := &logtest.Buffer{}
	now := time.Now().UTC()
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion",
		stateDir: t.TempDir(), now: func() time.Time { return now },
		log: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: claim.RoleImplementer, Generation: issue.Generation}, now))
	if _, err := pool.Exec(ctx, "update outbox set attempts = $1 where kind = $2", attempts, string(record.OutboxKindSupervise)); err != nil {
		t.Fatalf("age the start row to attempt %d: %v", attempts, err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if row, present := readHeldRow(t, pool, issue.Key); !present || row.attempts != attempts+1 {
		t.Fatalf("after the run the start row is present=%t with %s, want it kept to run again after %d attempts", present, row, attempts+1)
	}
	return logs
}

// A start row whose run meets the runtime's refusal of a start the project release holds, the
// release having marked after the start's launch check let it through (supervise's
// startWaitsForRelease), is retried, and settle writes its "outbox row failed" line at
// Debug: the refusal is routine and no wait, and nobody has to act on it, since the operator who
// released the project asked for it. Every other failure of the start is still written at Error
// (supervise.DecisionErrorLevel). At Error, each start in flight when the release marks would
// leave one Error line.
//
// The negative control is settle writing "outbox row failed" at Error for every error that is no
// wait: the release's refusal then writes it at Error.
func TestAnOutboxStartTheReleaseRefusesAtTheRuntimeLogsNoError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		level   string
	}{
		{"the release's refusal", fmt.Errorf("sandbox runtime: create sandbox: %w", runtime.ErrProjectReleased), "DEBUG"},
		{"any other refusal", errors.New("the runtime refused the launch"), "ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			refused := fake.SpawnResult{Err: tc.refusal}
			rt.ScriptSpawn(refused, refused)
			logs := releaseLogRow(t, sup, 0)
			failed := linesOf(t, logs, "outbox row failed")
			if len(failed) != 1 || failed[0]["level"] != tc.level || !strings.Contains(fmt.Sprint(failed[0]["error"]), tc.refusal.Error()) {
				t.Fatalf("the refused start logged %v, want one failed attempt at %s naming %q:\n%s", failed, tc.level, tc.refusal, logs.String())
			}
			if errorLines := loggedLines(t, logs.String(), `"level":"ERROR"`); tc.level == "DEBUG" && len(errorLines) != 0 {
				t.Fatalf("the start the release refused at the runtime logged %v at Error, want nothing", errorLines)
			}
		})
	}
}

// A start row that waits on the release's routine wait alone stays at Debug from attempt
// waitWarnAttempts on, as every routine wait does, while one whose wait carries a fault joined to
// it, a store that did not answer the launch check beside the release's wait, is logged as a
// warning there, as any other wait that has lasted is: settle reads a wait as routine only where
// every error in it is (wait.OnlyRoutine). A start's decision joins whatever it met (supervise's
// Machine.handle), so the release's wait in its error says nothing of the rest of it.
//
// The negative control is settle's rule finding the mark anywhere in the error:
// the wait with the fault joined to it then stays at Debug.
func TestAnOutboxWaitWithAFaultJoinedToTheReleasesWaitWarns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		level   string
	}{
		{"the release's wait alone", errProjectReleased, "DEBUG"},
		{"the release's wait joined to a fault", errors.Join(errProjectReleased, errors.New("the store did not answer the launch check")), "WARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Store = gateLaunch(&outboxClaimStore{}, &projectRelease{}, func(_ context.Context, c supervise.Claim) error {
				return fmt.Errorf("launch %s: %w", c.Token, tc.refusal)
			})
			logs := releaseLogRow(t, sup, waitWarnAttempts)
			waits := linesOf(t, logs, "outbox row waits")
			if len(waits) != 1 || waits[0]["level"] != tc.level || !strings.Contains(fmt.Sprint(waits[0]["error"]), api.ProjectReleaseHeldSentence) {
				t.Fatalf("the waiting start logged %v at attempt %d, want one wait at %s naming the release:\n%s", waits, waitWarnAttempts, tc.level, logs.String())
			}
			if spawns := len(rt.CallsOf("Spawn")); spawns != 0 {
				t.Fatalf("the start the launch check refused spawned %d times, want none", spawns)
			}
		})
	}
}
