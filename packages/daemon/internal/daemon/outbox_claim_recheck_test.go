package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnArchitectRecheckRetriesOnlyTheFailedLaunchItNames(t *testing.T) {
	for _, tc := range []struct {
		name               string
		state              supervise.ClaimState
		launch             uint64
		pause              bool
		pauseDuringPodRead bool
		wantStarts         int
	}{
		{name: "matching failure", state: supervise.StateFailed, launch: 2, wantStarts: 1},
		{name: "newer failure", state: supervise.StateFailed, launch: 3},
		{name: "project paused", state: supervise.StateFailed, launch: 2, pause: true},
		{name: "project paused during the pod read", state: supervise.StateFailed, launch: 2, pauseDuringPodRead: true},
		{name: "retired", state: supervise.StateRetired, launch: 2},
		{name: "suspended", state: supervise.StateSuspended, launch: 2},
		{name: "no claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			runner, sup, rt, issue := podWaitRunner(t, nil)
			token := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if tc.state != "" {
				c := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
					Role: claim.RoleArchitect, State: tc.state, Generation: tc.launch}
				if tc.state == supervise.StateSuspended {
					c.SuspendedBy = supervise.SuspendedByOperator
				}
				if _, _, err := createPinnedForTest(t, sup, ctx, c, ""); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			var paused bool
			pauseProject := func() {
				if _, err := runner.pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', $1, 'operator', 'pause the project')`, now); err != nil {
					t.Fatal(err)
				}
				paused = true
			}
			if tc.pause {
				pauseProject()
			}
			if tc.pauseDuringPodRead {
				sup.deps.Runtime = recheckPodReadRuntime{Runtime: rt, read: pauseProject}
			}
			launch := uint64(2)
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
				Generation: issue.TreeRun(), RecheckFailedLaunch: &launch}, now)
			enqueueOutbox(t, runner.pool, runner.records, row)
			id := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.pauseDuringPodRead && !paused {
				t.Fatal("the recheck never read the pod, so the test did not open the pause during the read")
			}
			if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != tc.wantStarts {
				t.Fatalf("recheck caused %d runtime starts, want %d", got, tc.wantStarts)
			}
			if tc.pause {
				var matching, untouched bool
				err := runner.pool.QueryRow(ctx, `select payload = $4::jsonb,
					attempts = 0 and lease_token = '' and lease_until is null and last_error = '' and next_at = $5
					from outbox where id = $1 and issue = $2 and kind = $3`,
					id, row.Issue, string(row.Kind), string(row.Payload), row.NextAt).Scan(&matching, &untouched)
				if got := outboxRows(t, runner.pool); err != nil || got != 1 || !matching || !untouched {
					t.Fatalf("paused recheck left %d rows, matching=%t untouched=%t err=%v; want only the original unleased start", got, matching, untouched, err)
				}
			} else if got := outboxRows(t, runner.pool); got != 0 {
				t.Fatalf("recheck left %d outbox rows, want none", got)
			}
		})
	}
}

type recheckPodReadRuntime struct {
	runtime.Runtime
	read func()
}

func (r recheckPodReadRuntime) PodLacks(string, claim.Agent, claim.Role) (string, runtime.PodLack) {
	r.read()
	return "", runtime.PodLack{}
}
