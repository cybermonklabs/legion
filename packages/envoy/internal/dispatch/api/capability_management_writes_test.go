package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

type judgedManagementWriter struct {
	name  string
	as    legionCredential
	actor map[string]any
}

// taken is the step of a call that is taken: allowed, or at-call for the rule that waits for the
// write. A write that names none may be either.
type judgedManagementWrite struct {
	name  string
	taken *matrixWant
	shape treeShape
	issue func(managedTree) string
	body  func(managedTree) map[string]any
}

// TestAWriteOfLegionWorkIsJudgedAsItsCall: with a project's proven sessions on, the check of a move
// to triage, icebox, backlog or done of Legion work, or of its new parent, answers each writer as
// the call does, in a project that the parent-status rule lists and in one that it does not. The
// check writes nothing, so the call that follows it meets the same tree.
func TestAWriteOfLegionWorkIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	moves := func(status string) func(managedTree) map[string]any {
		return func(managedTree) map[string]any { return map[string]any{"status": status} }
	}
	allowed, waitPath := new(wantAllowed()), new(wantRuleAtCall("ISSUE_CYCLE"))
	writes := []judgedManagementWrite{
		{"triage of the child", allowed, workingChild, managedChild, moves("triage")},
		{"icebox of the child", allowed, workingChild, managedChild, moves("icebox")},
		{"backlog of the child", allowed, workingChild, managedChild, moves("backlog")},
		{"done of the child", nil, workingChild, managedChild, moves("done")},
		{"icebox of the closed child", nil, closedChild, managedChild, moves("icebox")},
		{"triage of the root", nil, rootOnly, managedRoot, moves("triage")},
		{"backlog of the root", nil, rootOnly, managedRoot, moves("backlog")},
		{"done of the root", nil, rootOnly, managedRoot, moves("done")},
		{"no parent", allowed, workingChild, managedChild, func(managedTree) map[string]any { return map[string]any{"parent": nil} }},
		{"a parent in its own tree", waitPath, wholeTree, managedChild, func(tree managedTree) map[string]any { return map[string]any{"parent": tree.sibling} }},
		{"a parent in another tree", waitPath, wholeTree, managedChild, func(tree managedTree) map[string]any { return map[string]any{"parent": tree.other} }},
		{"done of the root and its children", nil, workingChild, managedRoot, func(managedTree) map[string]any {
			return map[string]any{"status": "done", "include_children": true}
		}},
		{"no parent for the root's children", nil, workingChild, managedRoot, func(managedTree) map[string]any {
			return map[string]any{"status": "in_progress", "unlink_children": true}
		}},
	}
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			t.Parallel()
			rig := provenSessionsRigOn(t, project.serving)
			architect := map[string]any{"kind": "session", "id": childStatusArchitect}
			writers := []judgedManagementWriter{
				{"a plain session", rig.credential(t, legionSharedToken), sessionActor()},
				{"an unproven session naming the architect", unprovenArchitect(rig).as, architect},
				{"the managing architect", rig.provenSession(t, childStatusArchitect), nil},
				{"the architect of another tree", rig.provenSession(t, architectOfAnotherTree), nil},
				{"the project's daemon", rig.credential(t, legionDaemonToken), nil},
				{"the project's controller", rig.provenSession(t, childStatusController), nil},
				{"a person", rig.credential(t, "a personal token holding person"), sessionActor()},
			}
			for _, write := range writes {
				t.Run(write.name, func(t *testing.T) {
					refused := 0
					var tree managedTree
					for _, writer := range writers {
						if tree.root == "" {
							tree = rig.managedTree(t, write.shape)
						}
						if judgedManagementCall(t, writer, write, tree) {
							tree = managedTree{}
						} else {
							refused++
						}
					}
					if refused == 0 || refused == len(writers) {
						t.Errorf("the calls of %d of %d writers were refused, want some and not all", refused, len(writers))
					}
				})
			}
		})
	}
}

// judgedManagementCall says whether the call was taken.
func judgedManagementCall(t *testing.T, writer judgedManagementWriter, write judgedManagementWrite, tree managedTree) bool {
	t.Helper()
	key, body := write.issue(tree), write.body(tree)
	policy := mergeMap(body, nil)
	if writer.actor != nil {
		policy["actor"] = writer.actor
	}
	asked := writer.as.send(t, http.MethodPost, capabilityChecksPath, map[string]any{
		"command": "dispatch_issue_update", "targets": map[string]any{"issue": key}, "policy": policy,
	})
	if asked.Code != http.StatusOK {
		t.Fatalf("%s: the check answered %d %s", writer.name, asked.Code, asked.Body)
	}
	step := oneStep(t, writer.name, decodeBody[capabilityAnswerForTest](t, asked))
	answered := writer.as.send(t, http.MethodPatch, "/api/v2/issues/"+key, body)
	call := callResult{status: answered.Code, body: answered.Body.String()}
	taken := answered.Code == http.StatusOK
	if !taken {
		var refusal refusalAnswer
		if err := json.Unmarshal(answered.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("%s: the call answered %d %s: %v", writer.name, answered.Code, answered.Body, err)
		}
		call.code = refusal.Code
	}
	if !taken && step.Verdict != "denied" ||
		taken && write.taken != nil && (step.Verdict != write.taken.verdict || step.Reason != write.taken.reason || step.Code != write.taken.code) {
		t.Errorf("%s: the step is %s %s, and its call answered %d %s", writer.name, step.Verdict, step.Code, call.status, call.body)
		return taken
	}
	requireStepAsCall(t, writer.name, step, call, matrixWant{})
	return taken
}
