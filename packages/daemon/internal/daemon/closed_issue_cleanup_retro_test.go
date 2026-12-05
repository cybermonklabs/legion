package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A closed issue's own cleanup (cleanupClosedIssue) waits while a retro after a close holds the
// issue (retroHold): a retro after the issue's own close that is open, or one after the close of
// an issue it is gate root of on the Dispatch chain, open or ended within the hour Envoy keeps a
// finding's message. While the hold stands it reserves nothing and touches no claim. Once the hold
// has ended it reserves the cleanup, retires each claim of the issue that runs nothing, suspended
// or failed, with its session kept (retireStoppedClaims), and confirms. A claim brought back after
// the close and stopped again would otherwise keep the cleanup waiting for good, since the cleanup
// waits for every claim of the issue to retire. The two such claims:
//   - the architect of a closed gate root, which a finding of the retro after its child's close
//     woke and the close of its left pod then suspended as the daemon's own;
//   - the architect of a closed issue, which an operator resumed after the close and which then
//     failed, while the issue's own retro after its close held it.
func TestAClosedIssuesCleanupRetiresAClaimBroughtBackAfterItsClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// child gives the root a closed child on the Dispatch chain whose retro after its close
		// holds the root; without it the root's own retro after its close holds it.
		child bool
		state supervise.ClaimState
		by    supervise.SuspendSource
	}{
		{name: "a gate root's architect a retro's finding woke, suspended by the close of its left pod", child: true,
			state: supervise.StateSuspended, by: supervise.SuspendedByDaemon},
		{name: "an architect an operator resumed after its issue's close, which then failed", state: supervise.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			issues, held := []record.Issue{root}, root
			if tc.child {
				held = retroClosedChild()
				held.Tree = held.Key
				issues = append(issues, held)
			}
			r := newRetroOutboxRig(t, issues)
			architect, _ := r.claimOfSession(root, claim.RoleArchitect, tc.state, tc.by, retroArchitectSession)
			run := r.openRetroAfterClose(held, mustClaimToken(t, held.Key, claim.RoleImplementer))
			row := record.OutboxRow{ID: 91, Kind: record.OutboxKindIssueSuspend, Issue: root.Key}
			suspension := record.IssueSuspend{Tree: root.Tree, Generation: root.Generation, TreeGeneration: root.Generation}
			cleanup := func() (started, confirmed bool) {
				t.Helper()
				if err := r.pool.QueryRow(r.ctx, `select coalesce(bool_or(cleanup_started), false), coalesce(bool_or(cleanup_confirmed_at is not null), false)
					from issue_lifecycles where project = 'legion' and issue = $1`, root.Key).Scan(&started, &confirmed); err != nil {
					t.Fatalf("read the lifecycle of %s: %v", root.Key, err)
				}
				return started, confirmed
			}
			waits := func(what string) {
				t.Helper()
				if err := r.runner.cleanupClosedIssue(r.ctx, row, suspension); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the cleanup of %s %s = %v, want a wait", root.Key, what, err)
				}
				if started, confirmed := cleanup(); started || confirmed {
					t.Fatalf("the cleanup of %s %s: reserved %t, confirmed %t; want nothing reserved", root.Key, what, started, confirmed)
				}
				if got := architect.Claim(); got.State != tc.state || got.SuspendedBy != tc.by {
					t.Fatalf("the architect of %s %s = %s by %q, want it left %s by %q", root.Key, what, got.State, got.SuspendedBy, tc.state, tc.by)
				}
			}

			waits("while the retro after the close of " + held.Key + " is open")
			r.endRetroAfterCloseAt(held, run, time.Now().Add(-30*time.Minute), record.RetroOutcomePassed, record.RetroEndReport)
			waits("within the hour after the retro after the close of " + held.Key + " ended")
			if _, err := r.pool.Exec(r.ctx, `update run_retros set ended_at = now() - interval '61 minutes' where issue = $1 and generation = $2`,
				held.Key, int64(run)); err != nil {
				t.Fatalf("move the end of the retro of %s an hour back: %v", held.Key, err)
			}

			if err := r.runner.cleanupClosedIssue(r.ctx, row, suspension); err != nil {
				t.Fatalf("the cleanup of %s once the hold has ended = %v, want it reserved, its stopped claims retired and confirmed", root.Key, err)
			}
			if started, confirmed := cleanup(); !started || !confirmed {
				t.Fatalf("the cleanup of %s once the hold has ended: reserved %t, confirmed %t; want both", root.Key, started, confirmed)
			}
			if got := architect.Claim(); got.State != supervise.StateRetired || got.Session != retroArchitectSession ||
				got.SessionFile != sessionFileOf(retroArchitectSession) {
				t.Fatalf("the architect of %s after the cleanup = %s, session %q (%q), want it retired with its session %q kept",
					root.Key, got.State, got.Session, got.SessionFile, retroArchitectSession)
			}
		})
	}
}
