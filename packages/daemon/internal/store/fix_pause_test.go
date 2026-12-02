package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// fixWorkers is the workers of an issue's open phase as workflow.OpenRolesOf names them for the
// phases these tests use: the reviewer while the issue reviews, and the implementer beside it
// where a fix runs.
func fixWorkers(p phase.Phase, fixRunning bool) []claim.Role {
	var roles []claim.Role
	if p == phase.Reviewing {
		roles = append(roles, claim.RoleReviewer)
	}
	if fixRunning {
		roles = append(roles, claim.RoleImplementer)
	}
	return roles
}

// cancelPauseOf is what a cancel made while the project is paused is handed: the moment, the
// backstop, roles as the workflow's rule of the workers of an issue's open phase, and the stand-in
// of the daemon's rule of whether such a worker gets a backstop (getsBackstop).
func cancelPauseOf(at time.Time, backstop time.Duration, roles func(phase.Phase, bool) []claim.Role) ReleaseCancelPause {
	return ReleaseCancelPause{At: at, Backstop: backstop, OpenRoles: roles, GetsBackstop: getsBackstop}
}

// The idle view of a cancel made while the project is paused reads, beside the issue's phase,
// whether a fix runs beside its step (migrations.RunningFixSQL), and hands both to the workflow's
// rule of the open phase's workers, so the stop it records of the fix's implementer arms that
// role's backstop as the reviewer's stop arms the reviewer's. The control, kept: a fix that still
// reads its failed job runs at no entry, and the reviewer's backstop is armed alone.
func TestAPauseBackstopArmsForTheFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		state       string
		implementer int
	}{
		{name: "a fix runs beside the review", state: "running", implementer: 1},
		{name: "the control: a fix that reads its job runs at no entry", state: "reading", implementer: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := migratedStore(t)
			openRunningTree(t, st)
			if _, err := st.Pool().Exec(ctx, `update issues set phase = 'reviewing' where key = $1`, rootIssue); err != nil {
				t.Fatalf("stand %s in reviewing: %v", rootIssue, err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into task_fixes (issue, generation, task, fix, state, check_id, head, place, entry)
				values ($1, 1, 'a', 1, $2, 'k-ci', 'c0de', 1, 3)`, rootIssue, tc.state); err != nil {
				t.Fatalf("seed fix 1 of %s %s: %v", rootIssue, tc.state, err)
			}
			servingReleasedClaim(t, st, claim.RoleImplementer)
			servingReleasedClaim(t, st, claim.RoleReviewer)
			markRelease(t, st, 18, 20, 22, 0, claim.RoleImplementer, claim.RoleReviewer)
			pause, _ := pauseLegion(t, st, pausedAt)
			at := pausedAt.Add(time.Minute)

			cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, cancelPauseOf(at, time.Hour, fixWorkers))
			if err != nil {
				t.Fatalf("cancel the release while paused: %v", err)
			}
			if cancelled.Pause != pause.ID || len(cancelled.Resumed) != 0 ||
				!slices.Equal(cancelled.Stopped, []claim.Role{claim.RoleImplementer, claim.RoleReviewer}) {
				t.Fatalf("the cancel = %+v; want pause %d, no role resumed and both stopped", cancelled, pause.ID)
			}
			if n := pauseCount(t, st, `select count(*) from pod_wake_backstops where issue = $1 and role = 'reviewer'
				and not fired and due_at = $2`, rootIssue, at.Add(time.Hour)); n != 1 {
				t.Fatalf("the reviewer's backstops due an hour after the cancel = %d, want 1", n)
			}
			if n := pauseCount(t, st, `select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer'
				and not fired and due_at = $2`, rootIssue, at.Add(time.Hour)); n != tc.implementer {
				t.Fatalf("the implementer's backstops due an hour after the cancel = %d, want %d", n, tc.implementer)
			}
		})
	}
}

// Until D1 ReleaseCancelPause keeps #6589's OpenPhaseRole and five-argument GetsBackstop shapes
// beside OpenRoles and the six-argument shape so callers above S1 compile and arm backstops as
// main does.
func TestCancelIssueReleaseWithOldPauseRules(t *testing.T) {
	t.Parallel()
	t.Run("old OpenPhaseRole and five-argument GetsBackstop arm backstop as main does", func(t *testing.T) {
		ctx := context.Background()
		st := migratedStore(t)
		openRunningTree(t, st)
		if _, err := st.Pool().Exec(ctx, `update issues set phase = 'reviewing' where key = $1`, rootIssue); err != nil {
			t.Fatalf("stand %s in reviewing: %v", rootIssue, err)
		}
		servingReleasedClaim(t, st, claim.RoleImplementer)
		servingReleasedClaim(t, st, claim.RoleReviewer)
		markRelease(t, st, 18, 20, 22, 0, claim.RoleImplementer, claim.RoleReviewer)
		pause, _ := pauseLegion(t, st, pausedAt)
		at := pausedAt.Add(time.Minute)

		var calls int
		var gotPhase phase.Phase
		var gotGen uint64
		oldPaused := ReleaseCancelPause{
			At:       at,
			Backstop: time.Hour,
			OpenPhaseRole: func(p phase.Phase) claim.Role {
				if p == phase.Reviewing {
					return claim.RoleReviewer
				}
				return ""
			},
			GetsBackstop: func(_ context.Context, _ pgx.Tx, p phase.Phase, generation uint64, _ supervise.Claim) (bool, error) {
				calls++
				gotPhase, gotGen = p, generation
				return true, nil
			},
		}
		cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, oldPaused)
		if err != nil {
			t.Fatalf("cancel the release with old pause rules: %v", err)
		}
		if cancelled.Pause != pause.ID || calls != 1 || gotPhase != phase.Reviewing || gotGen != 1 {
			t.Fatalf("old pause cancel = %+v, calls=%d (%s, %d); want pause %d, 1 call (reviewing, 1)", cancelled, calls, gotPhase, gotGen, pause.ID)
		}
		if n := pauseCount(t, st, `select count(*) from pod_wake_backstops where issue = $1 and role = 'reviewer'
			and not fired and due_at = $2`, rootIssue, at.Add(time.Hour)); n != 1 {
			t.Fatalf("the reviewer's backstops = %d, want 1", n)
		}
		if n := pauseCount(t, st, `select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer'`, rootIssue); n != 0 {
			t.Fatalf("the implementer's backstops = %d, want 0", n)
		}
	})

	t.Run("empty OpenPhaseRole answers nil", func(t *testing.T) {
		p := ReleaseCancelPause{OpenPhaseRole: func(phase.Phase) claim.Role { return "" }}
		if got := p.openRolesOf(phase.Accepting, false); len(got) != 0 {
			t.Fatalf("openRolesOf with empty OpenPhaseRole = %q, want empty", got)
		}
	})

	t.Run("unknown non-nil GetsBackstop shape panics naming both shapes", func(t *testing.T) {
		p := ReleaseCancelPause{GetsBackstop: "wrong"}
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("getsBackstopOf did not panic on wrong GetsBackstop type")
			}
			msg, _ := r.(string)
			if !strings.Contains(msg, "bool, uint64") || !strings.Contains(msg, "phase.Phase, uint64") {
				t.Fatalf("panic %q does not name both GetsBackstop shapes", msg)
			}
		}()
		_, _ = p.getsBackstopOf(context.Background(), nil, phase.Reviewing, false, 1, supervise.Claim{})
	})
}
