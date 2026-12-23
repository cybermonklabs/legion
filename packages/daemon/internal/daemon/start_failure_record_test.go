package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The booted daemon records a failed start of a step's worker against that step's live obligation,
// through the machines' Deps that openSupervision builds. The planner's completion starts the
// implementer's step, which the workflow core owes. The runtime refuses that worker's first spawn
// and holds its second, and while the second is held the store holds the refusal as the start error
// of the implementer step's owed start (core_start_errors), which the alert point and the outage
// issue quote. A machine whose Deps.RecordStartFailure is nil records nothing there.
func TestTheDaemonRecordsAFailedStartAgainstTheStepsLiveObligation(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	implementer := r.token(claim.RoleImplementer)
	refusal := errors.New("the launcher refused the implementer's pod")
	held, let := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(let) })
	t.Cleanup(release)
	// The fake records each Spawn before it runs this hook, so the newest call is the one asking. The
	// planner's launch and every other claim's pass through.
	var tries atomic.Int32
	hold := func(ctx context.Context) error {
		if calls := r.rt.CallsOf("Spawn"); calls[len(calls)-1].Spec.Claim != implementer {
			return nil
		}
		switch tries.Add(1) {
		case 1:
			return refusal
		case 2:
			close(held)
			select {
			case <-let:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	r.spawnHold.Store(&hold)
	r.plan()
	testwait.Receive(t, "the implementer's second spawn, after the refused first", held)

	// The machine records the failure before it tries the launch again, so the row stands by the
	// second spawn; the bound only allows for a first write the store did not take.
	var recorded string
	envoytestwait.WithinPolling(t, stepRecordsWait, envoytestwait.Poll, "the refused spawn recorded against the implementer step's live obligation", func() bool {
		err := r.st.Pool().QueryRow(context.Background(), `select s.last_error from core_start_errors s
			join core_live_obligations o on o.core = 'workflow' and o.project = s.project and o.issue = s.issue
				and o.generation = s.generation and o.episode = s.owed_effect
			where s.issue = $1 and o.kind = 'step' and o.subject like $2`, r.key, r.key+"/%/implementer/%").Scan(&recorded)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("read the start error of %s's implementer step: %v", r.key, err)
		}
		return true
	})
	if recorded != refusal.Error() {
		t.Fatalf("the implementer step's start error reads %q, want the runtime's refusal %q", recorded, refusal)
	}
}
