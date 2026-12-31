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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "artifactId": spec, "version": 1}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register_gate of %s = %d %s, want 200", r.key, status, body)
	}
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

func taskPhaseOf(t *testing.T, prompt shimwire.Prompt) phase.Phase {
	t.Helper()
	_, body, ok := strings.Cut(prompt.Message, "\n\nTask report identity: ")
	var identity reportTaskIdentity
	if !ok || json.Unmarshal([]byte(body), &identity) != nil {
		t.Fatalf("the prompt %q starts no task with a report identity", prompt.Message)
	}
	return identity.Phase
}

func TestAStoppedTreeStaysStoppedAcrossARestartAndItsRootsResumeUntilEachIssuesOwnTodo(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
	t.Cleanup(func() {
		r57LogDaemon(t, r)
		if t.Failed() {
			r57LogUnsettledCycle(r)
		}
	})
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	r.openTaskGate()
	implementer := r.launched(r.taskLaunchOf(root, claim.RoleImplementer, 0), root, claim.RoleImplementer, false)
	if first := taskPhaseOf(t, implementer.take()); first != phase.Implementing {
		t.Fatalf("%s's gate opened and its first task runs in %s, want %s", root, first, phase.Implementing)
	}
	r57Task(r, root, "initial launch")
	child, childArchitect := r.childAtWork(root, "A child at work under the root")
	grandchild, grandchildArchitect := r.childAtWork(child, "A grandchild at work under the child")
	agents := []*stepClaimant{implementer, childArchitect, grandchildArchitect}

	r57Move(r, root, "backlog")

	for _, agent := range agents {
		testwait.Eventually(t, "the release of "+string(agent.token), func() bool {
			_, releases := processEnds(r.rt, agent.token)
			return releases > 0
		})
	}
	r.waitPhaseOf(child, phase.Done)
	r.waitPhaseOf(grandchild, phase.Done)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: implementer.session, Secret: implementer.secret, Tree: implementer.tree, Issue: implementer.issue}, false); status != http.StatusForbidden {
		t.Fatalf("the stopped implementer's late report asked for a grant and got %d %s, want 403: an ended launch reports nothing", status, body)
	}
	r57Task(r, root, "after Backlog, before daemon shutdown")

	r.d.stop()
	r57Move(r, root, "todo")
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
	status, answer := r.d.request(http.MethodPost, "/legion/v1/roots/close",
		map[string]any{"grantId": architect.grant(), "issue": root, "reason": "the change is moot"}, false)
	// close_root queues a verified close request and judges no child itself (contract
	// 20261225061236). Dispatch is the one judge of the close: it refuses CLOSE_CHILD_OPEN naming the
	// stopped child, the root stays open, and the outbox tells the root's architect (close-refused).
	if status != http.StatusOK {
		t.Fatalf("close_root of %s while its stopped child %s is open = %d %s, want 200: the verified close request is queued and Dispatch decides", root, child, status, answer)
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch's refusal of the verified close of "+root+", told to its architect", func() bool {
		for _, line := range loggedMessages(t, r.logs.String(), closeRefusedLine) {
			if line["issue"] == root {
				return strings.Contains(fmt.Sprint(line["error"]), "CLOSE_CHILD_OPEN")
			}
		}
		return false
	})
	var closeState struct {
		State   string `json:"state"`
		Request *struct {
			Outcome string  `json:"outcome"`
			Code    *string `json:"code"`
			Reason  string  `json:"reason"`
		} `json:"request"`
	}
	if err := r.personRead("/api/v2/issues/"+root+"/close", &closeState); err != nil {
		t.Fatalf("read Dispatch's close of %s: %v", root, err)
	}
	if closeState.State != "open" || closeState.Request == nil || closeState.Request.Outcome != "refused" || closeState.Request.Code == nil ||
		*closeState.Request.Code != "CLOSE_CHILD_OPEN" || !strings.Contains(closeState.Request.Reason, child) {
		t.Fatalf("Dispatch's close of %s while its stopped child %s is open = %+v, want it open and the request refused CLOSE_CHILD_OPEN naming %s", root, child, closeState, child)
	}
	if got := r.d.state().Issues[root]; got.Phase == phase.Done {
		t.Fatalf("%s after Dispatch refused its close stands at done, want it open: nothing closes before Dispatch does", root)
	}
	r.openTaskGate()
	r.taskLaunchOf(root, claim.RoleImplementer, 0)
	r57Task(r, root, "after offline Todo and its implementer launch")
	r57CountLaunches(r, root, 0, 1)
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
	if resumed.Method != "Resume" || resumed.Spec.ResumeSessionFile != sessionFile(childArchitect.session) {
		t.Fatalf("%s's architect was launched by %s with session file %q, want its session %q resumed: the stop kept its work",
			child, resumed.Method, resumed.Spec.ResumeSessionFile, sessionFile(childArchitect.session))
	}
	if got := r.d.state().Issues[grandchild]; got.Phase != phase.Done || len(launchesOf(r.rt, grandchildArchitect.token)) != 0 {
		t.Fatalf("%s after its parent's own todo stands in %s with launches %+v, want it still stopped until its own todo", grandchild, got.Phase,
			launchesOf(r.rt, grandchildArchitect.token))
	}
}
