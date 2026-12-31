package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	retroClosedClause     = "This issue is closed"
	retroBesideMergeWords = "This issue is not closed: the merger merges its pull request beside this retro."
)

func retroTaskText(message string, closed bool) bool {
	return strings.Contains(message, "Phase: retro.") && (!closed || strings.Contains(message, retroClosedClause))
}

func retroTaskOfTheMerge(t *testing.T, who, task string) {
	t.Helper()
	if !retroTaskText(task, false) || !strings.Contains(task, retroBesideMergeWords) {
		t.Fatalf("the %s's task = %q, want the task of the retro beside the merge", who, task)
	}
}

func (r *ownerStepsRig) endIdleWorker(c *stepClaimant) {
	t := r.t
	t.Helper()
	c.waitState(supervise.StateIdle)
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "nothing of "+r.key+" on its way before the end of its implementer's session", func() bool {
		return r.unfinishedRows(record.OutboxKindSupervise) == 0 && r.d.claim(c.token).Pending == nil && r.d.claim(architect.token).Pending == nil
	})
	architect.awaitAlone(architect.workedAlone())
	delete(r.claims, c.token)
	r.restartWith(func() {
		r.exec(`update claims set state = $2, locator = null where token = $1`,
			string(c.token), string(supervise.StateQueued))
	})
	if held := r.d.claim(c.token); !claimHeldIn(held, supervise.StateQueued, nil) ||
		held.Locator != nil || held.Pending != nil {
		t.Fatalf("the implementer after the end of its session = %s, process %v, holding %+v; want it queued with no process and no task",
			held.State, held.Locator, held.Pending)
	}
}

func (r *ownerStepsRig) heldRetroTask(c *stepClaimant) api.DeliveryView {
	r.t.Helper()
	var held api.DeliveryView
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the retro's task on "+string(c.token)+"'s claim", func() bool {
		pending := r.d.claim(c.token).Pending
		if pending == nil || !retroTaskText(pending.Task, false) {
			return false
		}
		held = *pending
		return true
	})
	return held
}
