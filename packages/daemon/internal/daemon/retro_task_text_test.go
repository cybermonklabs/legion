package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func (r *ownerStepsRig) releaseIdlePod(c *stepClaimant) {
	t := r.t
	t.Helper()
	c.waitState(supervise.StateIdle)
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "nothing of "+r.key+" on its way before its pod's release", func() bool {
		return r.unfinishedRows(record.OutboxKindSupervise) == 0 && r.d.claim(c.token).Pending == nil && r.d.claim(architect.token).Pending == nil
	})
	architect.awaitAlone(architect.workedAlone())
	delete(r.claims, c.token)
	r.restartWith(func() {
		r.exec(`update claims set state = $2, suspended_by = $3, locator = null where token = $1`,
			string(c.token), string(supervise.StateSuspended), string(supervise.SuspendedByReleased))
	})
	if held := r.d.claim(c.token); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) ||
		held.Locator != nil || held.Pending != nil {
		t.Fatalf("the implementer after its pod's release = %s by %q, process %v, holding %+v; want it released with no process and no task",
			held.State, held.SuspendedBy, held.Locator, held.Pending)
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
