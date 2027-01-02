package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func processEnds(rt *fake.Runtime, token claim.Token) (stops, releases int) {
	for _, call := range rt.Calls() {
		switch {
		case call.Method == "Stop" && call.Locator.Claim == token:
			stops++
		case call.Method == "Release" && call.Released.Claim == token:
			releases++
		}
	}
	return stops, releases
}

func (r *ownerStepsRig) childAtWork(parent, title string) (string, *stepClaimant) {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title, "parent": parent}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	return child.Key, r.workerOf(child.Key, claim.RoleArchitect)
}

func implementedThenReviewed(issue string) string {
	a := "dispatch://" + issue + "/artifact/plan-md#b-a"
	return ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview the change.\n:::\n", a)
}

func (r *ownerStepsRig) openTaskGate() {
	r.t.Helper()
	spec := r.specs[r.key]
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
}

func (r *ownerStepsRig) taskLaunchOf(issue string, role claim.Role, from int) claim.Token {
	r.t.Helper()
	var token claim.Token
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the daemon's launch of the "+string(role)+" of "+issue, func() bool {
		for _, call := range r.rt.Calls()[from:] {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == role {
				token = call.Spec.Claim
				return true
			}
		}
		return false
	})
	return token
}

func TestAStoppedTreeStaysStoppedAcrossARestartAndItsRootsResumeUntilEachIssuesOwnTodo(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged}), 1, config.Project{})
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	r.openTaskGate()
	r.taskLaunchOf(root, claim.RoleImplementer, 0)
	implementer := r.workerOf(root, claim.RoleImplementer)
	implementer.attach(lastLaunch(t, r.rt, implementer.token))
	implementer.startTurn()
	child, childArchitect := r.childAtWork(root, "A child at work under the root")
	grandchild, grandchildArchitect := r.childAtWork(child, "A grandchild at work under the child")
	agents := []*stepClaimant{implementer, childArchitect, grandchildArchitect}

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog"}, http.StatusOK, nil)

	for _, agent := range agents {
		testwait.Eventually(t, "the release of "+string(agent.token), func() bool {
			_, releases := processEnds(r.rt, agent.token)
			return releases > 0
		})
	}
	r.waitPhaseOf(child, phase.Done)
	r.waitPhaseOf(grandchild, phase.Done)
	r.d.stop()
	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "todo"}, http.StatusOK, nil)
	r.reboot()
	testwait.Eventually(t, "the re-admission of "+root, func() bool {
		got, ok := r.d.state().Issues[root]
		return ok && got.Phase != phase.Done
	})
	r.awaitLaunch(r.tokenOf(root, claim.RoleArchitect))
	for _, key := range []string{child, grandchild} {
		if got := r.d.state().Issues[key]; got.Phase != phase.Done {
			t.Fatalf("%s after the restart and its root's resume stands in %s, want it still stopped", key, got.Phase)
		}
	}
	architect := r.worker(claim.RoleArchitect)
	architect.attach(lastLaunch(t, r.rt, architect.token))
	r.openTaskGate()
	r.taskLaunchOf(root, claim.RoleImplementer, 0)
	if got := r.d.state().Issues[root]; got.Phase == phase.Done {
		t.Fatalf("%s after its architect registered its gate again stands at done, want its own work running while its stopped child is open", root)
	}
	if testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
		return len(launchesOf(r.rt, childArchitect.token)) > 0 || len(launchesOf(r.rt, grandchildArchitect.token)) > 0 ||
			r.d.state().Issues[child].Phase != phase.Done || r.d.state().Issues[grandchild].Phase != phase.Done
	}) {
		t.Fatalf("within 5 s of its root's tree running again a descendant ran: %s at %s with launches %+v, %s at %s with launches %+v; "+
			"want each stopped until its own todo", child, r.d.state().Issues[child].Phase, launchesOf(r.rt, childArchitect.token),
			grandchild, r.d.state().Issues[grandchild].Phase, launchesOf(r.rt, grandchildArchitect.token))
	}

	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.Eventually(t, "the re-entry of "+child+" on its own todo", func() bool {
		got, ok := r.d.state().Issues[child]
		return ok && got.Phase != phase.Done
	})
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool { return len(launchesOf(r.rt, childArchitect.token)) > 0 }) {
		t.Fatalf("%s's own todo launched no agent of it while its tree runs, want its architect launched to resume its work; %s stands at %s",
			child, child, r.d.state().Issues[child].Phase)
	}
	resumed := launchesOf(r.rt, childArchitect.token)[0]
	if resumed.Method != "Resume" || resumed.Spec.ResumeSession != childArchitect.session {
		t.Fatalf("%s's architect was launched by %s with session %q, want its session %q resumed: the stop kept its work",
			child, resumed.Method, resumed.Spec.ResumeSession, childArchitect.session)
	}
	if got := r.d.state().Issues[grandchild]; got.Phase != phase.Done || len(launchesOf(r.rt, grandchildArchitect.token)) != 0 {
		t.Fatalf("%s after its parent's own todo stands in %s with launches %+v, want it still stopped until its own todo", grandchild, got.Phase,
			launchesOf(r.rt, grandchildArchitect.token))
	}
}
