//go:build e2e

package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const liveCustodyOutageHold = 2 * time.Second

// TestComposedTaskCustodyOtherProjectLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that while the daemon of one project is down, work of the other project goes on:
// its started process runs on, Dispatch accepts the report its worker sends, and its daemon starts the next
// task of that work. The daemon that was down starts none of that work after it returns.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyOtherProjectLive(t *testing.T) {
	liveCustodySelected(t)
	var unrelated scratchIssue
	c := newLiveCustodyRigWith(t, "custody-other-project", func(f *composedOutside) {
		unrelated = f.issue(f.other, "Unrelated work of the other project", "backlog", "")
		f.selectAs("unrelated-plan", composedTeam{rig: f.other}, unrelated.Key, uuid.NewString(),
			composedPlanBody("owner", f.document(unrelated.Key, "work", "check"), 1,
				composedOutsideTask("work"), composedTaskAs("check", "tester", "work")), http.StatusOK)
	})
	c.admitWithApprovedSpec(c.other, unrelated)
	work := c.awaitExec(c.other, "the unrelated work to start", func(e liveCustodyExec) bool {
		return e.Source == unrelated.Key && e.Attempt != "" && e.Role == claim.RoleImplementer
	})
	worker, launch := c.connectTaskWorker("other-project: the unrelated work", composedTeam{rig: c.other, issue: unrelated.Key},
		unrelated.Key, work.Attempt, work)

	home := c.home.cfg.Project
	c.home.d.stop()
	if c.answers(c.home) {
		t.Fatalf("other-project: the daemon of %s still answers at %s after it stopped", home, c.home.d.base)
	}
	if testwait.Holds(liveCustodyOutageHold, testwait.Poll, func() bool { return !work.running() }) {
		t.Fatalf("other-project: the unrelated work %s stopped during the outage of %s", work, home)
	}
	head := c.gitOther.Commit(t, "unrelated-work", map[string]string{"unrelated.txt": "done\n"}, "Finish the unrelated work")
	receipt := c.report(worker, report.Facts{Summary: "Unrelated work finished during the outage", Commit: head, Body: `{}`})
	if receipt.Status != report.Accepted || !receipt.ForLaunch(unrelated.Key, work.Attempt, uint64(launch.Number), worker.start.Session) {
		t.Fatalf("other-project: Dispatch answered the report of the unrelated work during the outage of %s with %+v, want it accepted for launch %d",
			home, receipt, launch.Number)
	}
	next := c.awaitExec(c.other, "the next unrelated task to start during the outage", func(e liveCustodyExec) bool {
		return e.Source == unrelated.Key && e.Attempt != "" && e.Role == claim.RoleTester
	})
	if c.answers(c.home) {
		t.Fatalf("other-project: the daemon of %s answered before the rig restarted it", home)
	}
	t.Logf("during the outage of %s, the unrelated work %s ran on, Dispatch accepted its report %s and the daemon of %s started %s",
		home, work, receipt.ID, c.other.cfg.Project, next)

	c.home.restart()
	c.settle("other-project: after the restart", unrelated.Key)
	if started := c.taskExecs(c.home, unrelated.Key); len(started) != 0 {
		t.Fatalf("other-project: the daemon of %s started %d processes of the unrelated work after it returned (%s)", home, len(started), liveCustodyTrace(started))
	}
}

func (c *liveCustodyRig) answers(r *personHandoverRig) bool {
	response, err := pollClient.Get(r.d.base + "/healthz")
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return true
}

func (c *liveCustodyRig) awaitExec(r *personHandoverRig, what string, match func(liveCustodyExec) bool) liveCustodyExec {
	c.t.Helper()
	var found liveCustodyExec
	testwait.WithinPolling(c.t, liveCustodyStartBound, testwait.Poll, what, func() bool {
		for _, started := range c.execs[r].all() {
			if match(started) {
				found = started
				return true
			}
		}
		return false
	})
	return found
}
