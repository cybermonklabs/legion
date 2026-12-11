// The production check a merge opens follows the plan the issue ran: the role the project checks
// production with takes the check's look in the session that worked the task where the plan ran
// that role, and in a fresh session where it did not. Each test boots the whole daemon over the
// real Dispatch of this package's tests and walks each issue from its owner's plan to its merge
// (ownerStepsRig, owner_steps_rig_test.go).
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A production check after one merge: under `production_check: tester`, an issue whose plan is
// `implementer tester` waits in verifying at its merge, and the check of its merge gives its first
// look to the tester's own session, the one that tested the task: the claim takes it where its pane
// still runs, and a resume of that session where an idle release has stopped it. An issue whose
// plan is `implementer` runs no tester, and the check's first look opens on a fresh tester session,
// a spawn that resumes none. Each issue waits in verifying while its check is open, and each check
// ends with the tester's report. The control is `production_check: off`, under which the same walk
// opens no check.
func TestAProductionCheckFollowsAPlan(t *testing.T) {
	t.Parallel()
	t.Run("a plan with a tester and a plan with none", func(t *testing.T) {
		t.Parallel()
		r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 2,
			config.Project{ProductionCheck: claim.RoleTester})
		r.givePlan("implementer", "tester")
		r.openGate(phase.Implementing)
		r.walkSteps([]string{"implementer", "tester"})
		tester := r.worker(claim.RoleTester)
		session := tester.session
		opened, lookID := r.lookOpens(tester)
		if got := r.d.claim(tester.token).Session; got != session {
			t.Fatalf("%s's tester holds the session %q at the check's look, want %q, the one that tested the task", r.key, got, session)
		}
		r.reportLook(tester, opened, lookID)

		r.on(r.issues[1].key)
		r.givePlan("implementer")
		r.openGate(phase.Implementing)
		r.walkSteps([]string{"implementer"})
		fresh := r.worker(claim.RoleTester)
		if launches := r.launchesOfRole(claim.RoleTester); len(launches) != 1 || launches[0] != "Spawn" || lastLaunch(t, r.rt, fresh.token).ResumeSessionFile != "" {
			t.Fatalf("%s's tester was launched %v, want one Spawn that resumes no session: no tester ran on the plan implementer, so the check opens on a fresh session", r.key, launches)
		}
		freshOpened, freshLookID := r.lookOpens(fresh)
		r.reportLook(fresh, freshOpened, freshLookID)
	})

	t.Run("control: production_check off opens none", func(t *testing.T) {
		t.Parallel()
		r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
		r.givePlan("implementer", "tester")
		r.openGate(phase.Implementing)
		r.walkSteps([]string{"implementer", "tester"})
		// The merge fact that moves the issue to done (walkSteps' last wait) writes a check
		// openCheck opens in its own transaction, so a check opened under production_check: off is
		// in production_checks by now.
		if r.checkOpened() {
			t.Fatalf("%s's merge opened a production check under production_check: off", r.key)
		}
	})
}

// checkOpened is whether the walk's issue has a production check in the daemon's store.
func (r *ownerStepsRig) checkOpened() bool {
	r.t.Helper()
	var open bool
	if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from production_checks where issue = $1)`, r.key).Scan(&open); err != nil {
		r.t.Fatalf("read whether %s has a production check: %v", r.key, err)
	}
	return open
}

// lookOpens waits for the merge of the walk's issue to open its production check, the first look
// open for the tester while the issue stands in verifying, its close waiting for the check, and
// for c, the tester's claimant, to be told that look, which its turn then takes up. It answers the
// check's opening time and the look's id, each as the look's task gives it. A launch of c's claim
// after the one its pane came up in is the look's start resuming the claim, which the close had
// suspended: that launch must resume c's own session, and its pane comes up in it (reattach).
func (r *ownerStepsRig) lookOpens(c *stepClaimant) (time.Time, string) {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the merge to open "+r.key+"'s production check", r.checkOpened)
	if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.Role != claim.RoleTester || check.Looks != 1 || !check.LookOpen || !check.Open() {
		t.Fatalf("the check the merge of %s opened is %+v, want look 1 open for the tester", r.key, check)
	}
	if got := string(r.d.state().Issues[r.key].Phase); got != string(phase.Verifying) {
		t.Fatalf("%s stands in %s while its production check is open, want verifying: its close waits for the check", r.key, got)
	}
	prompt, told := c.receiveWithin(stepRecordsWait, r.reattach)
	if !told {
		held := r.d.claim(c.token)
		t.Fatalf("%s's tester was told nothing within %s: its claim is %s, and the daemon launched it %v",
			r.key, stepRecordsWait, held.State, r.launchesOfRole(claim.RoleTester))
	}
	// A resumed session is first told why its process ended, and the check's task follows.
	if lead := "Production check of " + r.key + ":"; !strings.HasPrefix(prompt.Message, lead) && !strings.Contains(prompt.Message, "\n\n"+lead) {
		t.Fatalf("%s's tester was told %q, want the first look of the production check", r.key, prompt.Message)
	}
	c.answer()
	c.startTurn(prompt)
	opened, err := checkOpenedAt(prompt.Message)
	if err != nil {
		t.Fatalf("the production check task %v: %s", err, prompt.Message)
	}
	lookID, err := lookIDOf(prompt.Message)
	if err != nil {
		t.Fatalf("the production check task %v: %s", err, prompt.Message)
	}
	return opened, lookID
}

// lookIDOf is the look id that the task of a look of a production check gives (intake.LookIDLine),
// which the look's report gives back, or why the task gives none.
func lookIDOf(task string) (string, error) {
	_, value, found := strings.Cut(task, intake.LookIDLineOpen)
	id, _, closed := strings.Cut(value, intake.LookIDLineClose)
	if !found || !closed || id == "" {
		return "", errors.New("gives no look id")
	}
	return id, nil
}

// checkOpenedAt is the check's opening that the task of a look of a production check names
// (check_opened_at), which the look's report names, or why the task names none.
func checkOpenedAt(task string) (time.Time, error) {
	_, value, found := strings.Cut(task, "check_opened_at `")
	value, _, closed := strings.Cut(value, "`")
	if !found || !closed {
		return time.Time{}, errors.New("names no check_opened_at")
	}
	opened, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("names a check_opened_at that is no RFC 3339 instant: %w", err)
	}
	return opened, nil
}

// reattach is c's pane coming up in its claim's latest launch (attach), which must resume c's own
// session.
func (r *ownerStepsRig) reattach(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	if file := "/sessions/" + c.session + ".jsonl"; launch.ResumeSessionFile != file {
		t.Fatalf("the daemon launched %s again with the session file %q, want a resume of %s, its own session's", c.token, launch.ResumeSessionFile, file)
	}
	c.attach(launch)
}

// reportLook is c's report of pass on the look its turn took up, which ends the check, and the wait
// for the check to end and for the read of the checks its close queues to close the issue. opened
// and lookID are the check's opening time and the look's id, as the look's task gives them.
func (r *ownerStepsRig) reportLook(c *stepClaimant, opened time.Time, lookID string) {
	t := r.t
	t.Helper()
	if status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "production holds every requirement", Verdict: "pass", CheckOpenedAt: &opened, LookID: lookID}); status != http.StatusOK {
		t.Fatalf("the tester's report on %s's look = %d %s, want 200", r.key, status, body)
	}
	c.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the report to end "+r.key+"'s production check", func() bool {
		return !readProductionCheck(t, r.st.Pool(), r.records, r.key).Open()
	})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the read after the check's close to close "+r.key, func() bool {
		return string(r.d.state().Issues[r.key].Phase) == string(phase.Done)
	})
}
