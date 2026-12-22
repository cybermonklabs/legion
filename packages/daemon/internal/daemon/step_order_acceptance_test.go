package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// walkTwoAcceptances walks task, which runs twoAcceptances, from its gate to its retro. A sign-off
// that names no place, as a plugin of an earlier contract sends it and its restart retry sends the
// same body again, is refused at each acceptance, naming the place the task stands at, and moves
// nothing; so are the first acceptance's sign-off sent again at the last, and an explicit place 0.
func walkTwoAcceptances(r *tasksRig, task string) {
	t := r.t
	t.Helper()
	r.openGate(phase.Accepting)
	r.waitPhase(phase.Accepting)
	assertOrderedPlace(r, task, 1)
	placeless := r.signOffBody(nil)
	r.signOffRefused("the sign-off that names no place", placeless, http.StatusBadRequest, "PLACE_REQUIRED", "stands at step 1 now")
	assertOrderedPlace(r, task, 1)
	first := r.signOffRequest(1)
	implementer, step := expectOrderedStep(r, task, 2, phase.Implementing)
	r.implement(implementer, step)
	reviewer, step := expectOrderedStep(r, task, 3, phase.Reviewing)
	r.review(reviewer, step)
	r.waitPhase(phase.Accepting)
	assertOrderedPlace(r, task, 4)
	r.signOffRefused("the first acceptance's sign-off sent again", first, http.StatusConflict, "SIGNOFF_STALE_ENTRY",
		fmt.Sprintf("names step 1 of task %s of %s", task, r.key))
	r.signOffRefused("the sign-off that names no place sent again", placeless, http.StatusBadRequest, "PLACE_REQUIRED", "stands at step 4 now")
	r.signOffRefused("a sign-off that names place 0", r.signOffBody(0), http.StatusBadRequest, "INVALID_PLACE", "from 1")
	assertOrderedPlace(r, task, 4)
	if stands := r.d.state().Issues[r.key].Phase; stands != phase.Accepting {
		t.Fatalf("%s stands in %s after the refused sign-offs, want accepting", r.key, stands)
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
	if into := r.signOffAt(4); into != phase.Merging {
		t.Fatalf("the last acceptance's sign-off moved %s into %s, want merging", r.key, into)
	}
	finishOrderedRetro(r, implementer)
	checkOrderedRetro(r, implementer, "implementer")
}

// signOffBody is the body of the architect's sign-off of the walk's issue naming place, none where
// place is nil, with a grant minted in a turn of its own.
func (r *tasksRig) signOffBody(place any) map[string]any {
	r.t.Helper()
	c := r.worker(claim.RoleArchitect)
	c.ownTurn()
	req := map[string]any{"grantId": c.grant(), "issue": r.key}
	if place != nil {
		req["place"] = place
	}
	return req
}

// signOffRequest is the architect's sign-off of the acceptance at place of the walk's issue, in a
// turn of its own, which the daemon must take. It answers the request, so the walk can send the
// same request again.
func (r *tasksRig) signOffRequest(place int) map[string]any {
	r.t.Helper()
	req := r.signOffBody(place)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", req, false); status != http.StatusOK {
		r.t.Fatalf("the architect's sign-off of %s's acceptance at place %d = %d %s, want 200", r.key, place, status, body)
	}
	return req
}

// signOffAt is signOffRequest, and the phase the walk's issue stands in once it has left accepting.
func (r *tasksRig) signOffAt(place int) phase.Phase {
	r.t.Helper()
	r.signOffRequest(place)
	var into phase.Phase
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave accepting at its sign-off", func() bool {
		into = r.d.state().Issues[r.key].Phase
		return into != "" && into != phase.Accepting
	})
	return into
}

// signOffRefused sends req, a sign-off the daemon must refuse with status and code, its sentence
// saying says; what names the sign-off in a failure.
func (r *tasksRig) signOffRefused(what string, req map[string]any, status int, code, says string) {
	r.t.Helper()
	var refusal api.Failure
	got, body := r.d.request(http.MethodPost, "/legion/v1/signoff", req, false)
	if got != status || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != code || !strings.Contains(refusal.Error, says) {
		r.t.Fatalf("%s of %s = %d %s, want %d %s saying %q", what, r.key, got, body, status, code, says)
	}
}
