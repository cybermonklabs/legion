//go:build e2e

package daemon

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// statesCIFailureTold is the daemon's line where it queues the implementer's message of a failed
// CI job (workflow's tellCIFailure), written from that message's row: its pull request, check,
// head and job's case.
const statesCIFailureTold = "workflow: the implementer is told of a failed CI job"

// ci-failure-tells: k3 of the issue is a check whose ci_check names statesCIJob. With its pull
// request staged in Dispatch at its head and the issue in testing, the case publishes the CI
// settlement of that head (notifications.github.<repo>.pr.<n>.checks) on the run's own broker, the
// job failed. Dispatch's handler of a settlement marks the issue owed, its settle reads the job's
// run at the head from the run's fake GitHub (statesProof.checks: completed, failure), and it
// publishes k3's state, no for fail with the CI case failure. Within 10 seconds of the publish the
// daemon queues the implementer's one message of that failure, whose row names the pull request,
// k3, the head and the case failure, as its line written from that row says; it starts no
// implementer and gives it no task, and GET /legion/v1/state shows the issue still in testing. The
// outbox finishes the row once it has run it, so the case reads the line the daemon writes from the
// row as the row commits; a read that finds no line says UNKNOWN and what it could not read.
func (r *statesProof) ciFailureTells() {
	issue := r.issues["ci-failure-tells"][0]
	r.readyTester(issue)
	r.stageHead(issue)
	implementer := r.token(issue.key, claim.RoleImplementer)
	published := time.Now()
	r.publishSettlementOf(issue.number, issue.head, 1, []string{"build"}, []string{statesCIJob})
	r.note("published the CI settlement of #%d at %s: build passed, %s failed", issue.number, issue.head, statesCIJob)
	var told *loggedRecord
	for deadline := published.Add(statesLate); told == nil && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		told = r.lastLog(func(l loggedRecord) bool { return l.Message == statesCIFailureTold && l.Attrs["issue"] == issue.key })
	}
	if told == nil {
		held := r.lastLog(func(l loggedRecord) bool {
			return l.Message == statesHeld && l.Attrs["issue"] == issue.key && l.Attrs["check"] == "k3"
		})
		r.fail("told", "UNKNOWN: the daemon's log holds no %q line for %s %s after the settlement (the newest state of k3 it holds: %v), so no message to the implementer can be read",
			statesCIFailureTold, issue.key, statesLate, held)
	}
	if took := told.at.Sub(published); took < 0 || took > statesWithin {
		r.fail("told-within", "the daemon queued the implementer's message of %s at %s, %s after the settlement, outside the bound of %s",
			issue.key, told.at.UTC().Format(time.RFC3339Nano), took.Round(time.Millisecond), statesWithin)
	}
	if told.Attrs["check"] != "k3" || told.Attrs["head"] != issue.head || told.Attrs["ci_case"] != "failure" || told.Attrs["pull_request"] != float64(issue.number) {
		r.fail("message-fields", "the implementer's message of %s names %v, want k3, the head %s, the case failure and #%d", issue.key, told.Attrs, issue.head, issue.number)
	}
	if lines := r.logs(func(l loggedRecord) bool { return l.Message == statesCIFailureTold && l.Attrs["issue"] == issue.key }); len(lines) != 1 {
		r.fail("message-once", "the daemon queued %d messages of a failed CI job for %s, want one", len(lines), issue.key)
	}
	r.note("read back: the daemon queued %s's implementer (%s) one message, %s after the settlement: check %v, head %v, case %v, #%v",
		issue.key, implementer, told.at.Sub(published).Round(time.Millisecond), told.Attrs["check"], told.Attrs["head"], told.Attrs["ci_case"], told.Attrs["pull_request"])
	if got := r.phaseOf(issue, "stays-testing"); got != phase.Testing {
		r.fail("stays-testing", "GET /legion/v1/state shows %s in %s after the failed CI job, want %s: the message moves nothing", issue.key, got, phase.Testing)
	}
	r.noImplementerTask(issue)
	r.note("read back: %s stays in %s, and its implementer was given no task and not started", issue.key, phase.Testing)
}
