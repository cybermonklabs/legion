package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Only a person and the project's registered controller take the legion label off an issue
// (INFRA-3570 design row 31): taking it off stops Legion's work on the issue and on every issue
// below it. An agent session's write that takes it off is refused 403 LEGION_LABEL_WRITER and
// changes nothing; the same session's write that keeps the label is taken, and the controller's
// and a person's removals are taken.
func TestOnlyAPersonOrTheControllerTakesTheLegionLabelOff(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project = brokerTestProject
	rig.saySession("controller", project, brokerTestSession)
	rig.saySession("agent", project, "agent-session")
	requireTaken(t, "publish the controller", rig.publish(t, project, new(brokerTestSession), 1), http.StatusOK)
	labelled := func(title string) model.Issue {
		return rig.issue(t, project, title, map[string]any{"labels": []string{"legion", "frontend"}})
	}
	labelsOf := func(key string) []string {
		read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
		requireTaken(t, "read "+key, read, http.StatusOK)
		return decodeBody[model.Issue](t, read).Labels
	}
	off := map[string]any{"labels": []string{"frontend"}}

	refusedIssue := labelled("an agent takes the label off")
	refused := rig.send(t, "agent", http.MethodPatch, "/api/v1/issues/"+refusedIssue.Key, off)
	requireRefused(t, refused, http.StatusForbidden, apicode.LegionLabelWriter.V1Name())
	if got := labelsOf(refusedIssue.Key); !slices.Contains(got, "legion") {
		t.Fatalf("labels after the agent's refused removal = %v, want the legion label kept", got)
	}

	kept := rig.send(t, "agent", http.MethodPatch, "/api/v1/issues/"+refusedIssue.Key, map[string]any{"labels": []string{"legion", "backend"}})
	requireTaken(t, "an agent's label edit that keeps the legion label", kept, http.StatusOK)

	for _, taker := range []struct {
		name string
		send func(path string) int
	}{
		{name: "the controller", send: func(path string) int { return rig.send(t, "controller", http.MethodPatch, path, off).Code }},
		{name: "a person", send: func(path string) int { return rig.asPerson(t, http.MethodPatch, path, off).Code }},
	} {
		issue := labelled(taker.name + " takes the label off")
		if code := taker.send("/api/v1/issues/" + issue.Key); code != http.StatusOK {
			t.Fatalf("%s's removal of the legion label answered %d, want 200", taker.name, code)
		}
		if got := labelsOf(issue.Key); slices.Contains(got, "legion") {
			t.Fatalf("labels after %s's removal = %v, want the legion label gone", taker.name, got)
		}
	}
}
