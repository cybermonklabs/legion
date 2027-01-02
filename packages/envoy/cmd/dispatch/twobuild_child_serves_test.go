//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

type childServesNode struct {
	Address  string `json:"address"`
	Revision string `json:"revision"`
}

// This build links two checks of an issue below to a requirement of the issue above it, one beside a
// requirement of its own issue and one alone, and the rollback floor deletes that requirement from
// the issue above. Each build then takes a requirement of the issue below, takes a set of the check
// that serves both, which keeps both links, and reads the trees of both issues.
// If this test fails because it is brittle, delete it.
func TestBothBuildsWriteAnIssueBelowOnceTheRequirementAboveItsChecksServeIsGone(t *testing.T) {
	t.Parallel()
	b := newTwoBuildsOf(t, openRollbackFloorBuild(t))
	dispatchSlots.reserve(t, 2)
	floor, current := b.startPrevious(t, nil), b.startCurrent(t, nil)
	project := uniqueProjectKey(t, "CSO")
	current.createProject(t, project, "Checks below serving statements above")
	parent, _ := current.createIssueIn(t, project, "The issue above", "The quick brown fox jumps.\n")
	var child struct {
		Key string `json:"key"`
	}
	created := current.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": project, "title": "The issue below", "spec": "Its spec.\n", "parent": parent, "force": true,
	}), http.StatusCreated)
	if err := json.Unmarshal(created, &child); err != nil || child.Key == "" {
		t.Fatalf("create the issue below: %v: %s", err, created)
	}
	source := func(issue string) string {
		t.Helper()
		return "dispatch://" + issue + "/message/" + seededID(t, "the message", current.call(t, http.MethodPost,
			"/api/v1/issues/"+issue+"/messages", jsonBody(t, map[string]string{"body": "Every write keeps its order."}), http.StatusCreated))
	}
	write := func(what string, p *dispatchProcess, issue string, op map[string]any) (childServesNode, bool) {
		t.Helper()
		answer, err := p.tryCall(http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", jsonBody(t, map[string]any{"ops": []any{op}}), http.StatusOK)
		if err != nil {
			t.Errorf("%s through the %s: %v", what, b.buildName(p), err)
			return childServesNode{}, false
		}
		var written struct {
			Nodes []childServesNode `json:"nodes"`
		}
		if err := json.Unmarshal(answer, &written); err != nil || len(written.Nodes) != 1 {
			t.Errorf("%s through the %s answers %s, want the node it wrote: %v", what, b.buildName(p), answer, err)
			return childServesNode{}, false
		}
		return written.Nodes[0], true
	}
	made := func(what string, p *dispatchProcess, issue string, op map[string]any) childServesNode {
		t.Helper()
		op["op"] = "create"
		node, ok := write(what, p, issue, op)
		if !ok {
			t.FailNow()
		}
		return node
	}
	check := map[string]string{"when": "after_merge"}
	above := made("a requirement of the issue above", current, parent, map[string]any{
		"kind": "requirement", "text": "The statement above.", "under": source(parent)})
	childSource := source(child.Key)
	own := made("a requirement of the issue below", current, child.Key, map[string]any{
		"kind": "requirement", "text": "The statement below.", "under": childSource})
	both := made("a check of the issue below serving both statements", current, child.Key, map[string]any{
		"kind": "check", "text": "It runs.", "under": childSource, "serves": []string{above.Address, own.Address}, "fields": check})
	made("a check of the issue below serving the statement above alone", current, child.Key, map[string]any{
		"kind": "check", "text": "It runs too.", "under": childSource, "serves": []string{above.Address}, "fields": check})
	if _, ok := write("the issue above deletes the statement the checks below serve", floor, parent, map[string]any{
		"op": "delete", "node": above.Address, "revision": above.Revision}); !ok {
		t.FailNow()
	}

	revision := both.Revision
	for _, turn := range []struct {
		p    *dispatchProcess
		when string
	}{{floor, "default_branch"}, {current, "after_merge"}} {
		write("a requirement of the issue below after the statement above went", turn.p, child.Key, map[string]any{
			"op": "create", "kind": "requirement", "text": "A write below goes on.", "under": childSource})
		if set, ok := write("a set of the check below that keeps both links", turn.p, child.Key, map[string]any{
			"op": "set", "node": both.Address, "revision": revision,
			"serves": []string{own.Address, above.Address}, "fields": map[string]string{"when": turn.when},
		}); ok {
			revision = set.Revision
		}
		for _, issue := range []string{parent, child.Key} {
			if _, err := turn.p.tryCall(http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", "", http.StatusOK); err != nil {
				t.Errorf("the tree of %s through the %s: %v", issue, b.buildName(turn.p), err)
			}
		}
	}
}
