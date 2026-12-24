package daemon

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func TestAPersonsStopOfARunningIssueReleasesItsAgentsAndLeavesALabelledIssueRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop map[string]any
	}{
		{"a move to the backlog", map[string]any{"status": "backlog"}},
		{"the removal of its legion label", map[string]any{"labels": []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			natsURL := workflowNATS(t)
			r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 2, config.Project{})
			implementers := map[string]*stepClaimant{}
			for _, issue := range r.issues {
				r.on(issue.key)
				r.givePlan("implementer", "reviewer")
				r.openGate(phase.Implementing)
				implementer := r.worker(claim.RoleImplementer)
				implementer.take()
				implementers[issue.key] = implementer
			}
			stopped, running := r.issues[0].key, r.issues[1].key
			stopped0, released := processEnds(r.rt, implementers[stopped].token)

			r.person(http.MethodPatch, "/api/v1/issues/"+stopped, tc.stop, http.StatusOK, nil)

			testwait.Eventually(t, "the release of "+stopped+"'s implementer", func() bool {
				_, releases := processEnds(r.rt, implementers[stopped].token)
				return releases > released
			})
			r.waitPhaseOf(stopped, phase.Done)
			if stops, _ := processEnds(r.rt, implementers[stopped].token); stops != stopped0 {
				t.Fatalf("%s's implementer saw %d process stops after %s, want its process ended only by the release that stops its writers", stopped, stops-stopped0, tc.name)
			}
			if got := r.d.claim(implementers[stopped].token); got.State != string(supervise.StateQueued) || got.Session == "" {
				t.Fatalf("%s's implementer after %s = %s with session %q, want it queued with its session kept", stopped, tc.name, got.State, got.Session)
			}
			if stops, releases := processEnds(r.rt, implementers[running].token); stops != 0 || releases != 0 {
				t.Fatalf("%s's implementer saw %d stops and %d releases after %s of %s, want none: it is still labelled and running", running, stops, releases, tc.name, stopped)
			}
			if got := r.d.claim(implementers[running].token); got.State == string(supervise.StateQueued) {
				t.Fatalf("%s's implementer after %s of %s is queued, want it running", running, tc.name, stopped)
			}
		})
	}
}

func (r *ownerStepsRig) childAtWork(parent, title string) (string, *stepClaimant) {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title, "parent": parent}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo"}, http.StatusOK, nil)
	return child.Key, r.workerOf(child.Key, claim.RoleArchitect)
}

func TestAStoppedTreeStaysStoppedAcrossARestartAndItsRootsResumeUntilEachIssuesOwnTodo(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
	root := r.key
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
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
	if status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: implementer.session, Secret: implementer.secret, Tree: implementer.tree, Issue: implementer.issue}, false); status != http.StatusForbidden {
		t.Fatalf("the stopped implementer's late report asked for a grant and got %d %s, want 403: an ended launch reports nothing", status, body)
	}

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
	for _, agent := range []*stepClaimant{childArchitect, grandchildArchitect} {
		if launches := launchesOf(r.rt, agent.token); len(launches) != 0 {
			t.Fatalf("%s was launched %+v after the restart, want no launch: a restart and a parent's resume start no stopped descendant", agent.token, launches)
		}
	}

	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.Eventually(t, "the re-entry of "+child+" on its own todo", func() bool {
		got, ok := r.d.state().Issues[child]
		return ok && got.Phase != phase.Done
	})
	if got := r.d.state().Issues[grandchild]; got.Phase != phase.Done {
		t.Fatalf("%s after its parent's own todo stands in %s, want it still stopped until its own todo", grandchild, got.Phase)
	}
}
