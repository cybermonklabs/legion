package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
)

// twoAcceptances is a task whose owner accepts it before its implementation and again as its last
// step, with an independent review between: R14 asks for the owner's acceptance last, not for one.
var twoAcceptances = []string{"acceptance:owner", "implementer", "reviewer", "acceptance:owner"}

// The owner's sign-off is bound to the acceptance place the task stands at, through the plan's
// register_plan and through the project's default_steps alike. The first sign-off moves the task
// on to its implementation. Sent again once the task stands at its last acceptance, it completes
// nothing. Only the sign-off of the last acceptance, after the review of the final head, starts
// the retro and the merge.
func TestEachOwnerAcceptanceSignsOffAtItsOwnPlace(t *testing.T) {
	t.Parallel()
	t.Run("register_plan", func(t *testing.T) {
		t.Parallel()
		r := newTasksRig(t, false)
		r.givePlan(twoAcceptances...)
		walkTwoAcceptances(r, "a")
	})
	t.Run("default_steps", func(t *testing.T) {
		t.Parallel()
		defaults, err := planwords.ParseSteps(strings.Join(twoAcceptances, " "))
		if err != nil {
			t.Fatal(err)
		}
		walkTwoAcceptances(newTasksRigWith(t, false, config.Project{DefaultSteps: defaults}), "default")
	})
}

// walkTwoAcceptances walks task, which runs twoAcceptances, from its gate to its retro.
func walkTwoAcceptances(r *tasksRig, task string) {
	t := r.t
	t.Helper()
	r.openGate(phase.Accepting)
	r.waitPhase(phase.Accepting)
	assertOrderedPlace(r, task, 1)
	first := r.signOffRequest(1)
	implementer, step := expectOrderedStep(r, task, 2, phase.Implementing)
	r.implement(implementer, step)
	reviewer, step := expectOrderedStep(r, task, 3, phase.Reviewing)
	r.review(reviewer, step)
	r.waitPhase(phase.Accepting)
	assertOrderedPlace(r, task, 4)
	var refusal api.Failure
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", first, false); status != http.StatusConflict ||
		json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "SIGNOFF_STALE_ENTRY" {
		t.Fatalf("the first acceptance's sign-off sent again while task %s stands at its last acceptance = %d %s, want 409 SIGNOFF_STALE_ENTRY", task, status, body)
	}
	assertOrderedPlace(r, task, 4)
	if stands := r.d.state().Issues[r.key].Phase; stands != phase.Accepting {
		t.Fatalf("%s stands in %s after the first sign-off was sent again, want accepting", r.key, stands)
	}
	r.waitSteps("the first acceptance ended at its own place and the last one open", func(read stepRecordsRead) error {
		one, last := read.find("step", 1, 1), read.find("step", 4, 1)
		if one.EndedAt == nil {
			return fmt.Errorf("the first acceptance's record has not ended: %+v", one)
		}
		if last.ID == "" || last.EndedAt != nil {
			return fmt.Errorf("the last acceptance's record is not open: %+v", last)
		}
		if retro := read.find("retro", 0, 1); retro.ID != "" {
			return fmt.Errorf("a retro started before the last acceptance's sign-off: %+v", retro)
		}
		return nil
	})
	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("the last acceptance's sign-off moved %s into %s, want merging", r.key, into)
	}
	finishOrderedRetro(r, implementer)
	checkOrderedRetro(r, implementer, "implementer")
}

// signOffRequest is the architect's sign-off of the acceptance at place of the walk's issue, in a
// turn of its own, which the daemon must take. It answers the request, so the walk can send the
// same request again.
func (r *tasksRig) signOffRequest(place int) map[string]any {
	r.t.Helper()
	c := r.worker(claim.RoleArchitect)
	c.ownTurn()
	req := map[string]any{"grantId": c.grant(), "issue": r.key, "place": place}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", req, false); status != http.StatusOK {
		r.t.Fatalf("the architect's sign-off of %s's acceptance at place %d = %d %s, want 200", r.key, place, status, body)
	}
	return req
}
