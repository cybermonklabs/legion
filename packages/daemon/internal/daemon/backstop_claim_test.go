package daemon

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func openBackstopTokens(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select claim from pod_wake_backstops where issue = $1 and not fired order by claim`, issue)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func seedStepWorker(t *testing.T, pool *store.Pool, issue string, role claim.Role, token claim.Token) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into phases (issue, role, claim, handoff_commit, rounds, pass, verdict, summary, step_task, step_place)
		values ($1, $2, $3, '', 0, 0, '', '', 'a', 1)`, issue, string(role), string(token)); err != nil {
		t.Fatalf("record the working claim: %v", err)
	}
}

func TestAWakeOrAStopOfAnotherClaimOfTheRoleLeavesTheWorkersBackstop(t *testing.T) {
	t.Parallel()
	const key, role = "LEGION-208", claim.RoleImplementer
	for _, act := range []string{"wake", "stop"} {
		t.Run(act, func(t *testing.T) {
			ctx := t.Context()
			var logs bytes.Buffer
			runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &outboxPublisher{}, slog.New(slog.NewTextHandler(&logs, nil)))
			runner.backstop = time.Hour
			st := runner.trees.(*store.Store)
			other := recordedReleasedClaim(t, runner, role).Claim()
			worker := other
			worker.Token = mustClaimToken(t, key, claim.RoleTester)
			worker.Session = "ses-worker"
			if _, _, err := sup.Create(ctx, worker, ""); err != nil {
				t.Fatal(err)
			}
			if err := st.PutClaim(ctx, worker); err != nil {
				t.Fatal(err)
			}
			seedStepWorker(t, pool, key, role, worker.Token)
			issue, err := runner.issue(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if err := runner.armBackstops(ctx, issue); err != nil {
				t.Fatal(err)
			}
			want := []string{string(worker.Token)}
			if got := openBackstopTokens(t, pool, key); !slices.Equal(got, want) {
				t.Fatalf("armed backstops = %q, want only the worker %q", got, want)
			}
			if got := logs.String(); !strings.Contains(got, "the claim does not work the step") || strings.Contains(got, "owes that step nothing") {
				t.Fatalf("armBackstops logs = %q, want the non-worker line and not the owes-nothing line", got)
			}
			if act == "wake" {
				if taken, err := st.TakePodWake(ctx, "legion", key, other.Token, pods.WakeAgentMessage, time.Now(), 0); err != nil || !taken {
					t.Fatalf("take the other claim's wake = %t, %v; want it taken", taken, err)
				}
			} else if err := runner.execute(ctx, mustOutboxRow(t, key, record.SuperviseRequest{Op: "suspend", Tree: key,
				Role: role, Claim: other.Token, Generation: 1, Reason: "parked"}, time.Now())); err != nil {
				t.Fatal(err)
			}
			if got := openBackstopTokens(t, pool, key); !slices.Equal(got, want) {
				t.Fatalf("backstops after the other claim's %s = %q, want the worker's %q", act, got, want)
			}
		})
	}
}

func TestAPauseStopOfAStepsWorkerArmsItsBackstop(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	other := r.claim(claim.RoleImplementer, supervise.StateSuspended)
	worker := r.claim(claim.RoleTester, supervise.StateSuspended)
	worker.Role = other.Role
	r.putClaim(other)
	r.putClaim(worker)
	seedStepWorker(t, r.pool, pauseIssue, worker.Role, worker.Token)
	held := r.pauseLegion()
	r.mustStop(other, supervise.PauseStop{Pause: held.ID})
	if got := openBackstopTokens(t, r.pool, pauseIssue); len(got) != 0 {
		t.Fatalf("backstops after the nonworker's stop = %q, want none", got)
	}
	r.mustStop(worker, supervise.PauseStop{Pause: held.ID})
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, []string{string(worker.Token)}) {
		t.Fatalf("backstops after the worker's stop = %q, want only %q", got, worker.Token)
	}
}
