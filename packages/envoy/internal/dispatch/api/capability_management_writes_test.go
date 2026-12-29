package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	body := write.body(tree)
	step, call := judgedIssueUpdate(t, writer, write.issue(tree), body, body)
	taken := call.status == http.StatusOK
	if !taken && step.Verdict != "denied" ||
		taken && write.taken != nil && (step.Verdict != write.taken.verdict || step.Reason != write.taken.reason || step.Code != write.taken.code) {
		t.Errorf("%s: the step is %s %s, and its call answered %d %s", writer.name, step.Verdict, step.Code, call.status, call.body)
		return taken
	}
	requireStepAsCall(t, writer.name, step, call, matrixWant{})
	return taken
}

// judgedIssueUpdate asks the check about dispatch_issue_update with arguments, and then makes its
// call, whose body the command writes from them.
func judgedIssueUpdate(t *testing.T, writer judgedManagementWriter, key string, arguments, body map[string]any) (capabilityStepForTest, callResult) {
	t.Helper()
	policy := mergeMap(arguments, nil)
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
	if answered.Code != http.StatusOK {
		var refusal refusalAnswer
		if err := json.Unmarshal(answered.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("%s: the call answered %d %s: %v", writer.name, answered.Code, answered.Body, err)
		}
		call.code = refusal.Code
	}
	return step, call
}

// TestAFoldOfAChildIsJudgedAsItsCall: the check of a close that folds a child into another issue
// answers as the call does. The rows of one list share a tree, so those after a taken fold send it again.
func TestAFoldOfAChildIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, listedProject.serving)
	const hiddenProject = "FOLDHID"
	requireTaken(t, "create the project the architect may not read", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": hiddenProject, "name": "Hidden"}), http.StatusCreated)
	filed := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": hiddenProject, "title": "Hidden carrier", "force": true})
	requireTaken(t, "file the carrier the architect may not read", filed, http.StatusCreated)
	hidden := decodeBody[model.Issue](t, filed).Key
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.deps.Store, "make "+hiddenProject+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, hiddenProject, brokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, hiddenProject, model.ProjectPrivate, by)
		return err
	})

	architect := judgedManagementWriter{"the parent's architect", rig.provenSession(t, childStatusArchitect), nil}
	person := judgedManagementWriter{"a person", rig.credential(t, "a personal token holding person"), sessionActor()}
	other := judgedManagementWriter{"the architect of another tree", rig.provenSession(t, architectOfAnotherTree), nil}
	type fold struct {
		name    string
		writer  judgedManagementWriter
		change  map[string]any
		without string
		closed  bool
		want    matrixWant
	}
	for _, folds := range [][]fold{
		{{name: "by a person", writer: person, want: wantDenied("STATUS_WRITE_NOT_PERMITTED")}},
		{{name: "by the architect of another tree", writer: other, want: wantDenied("STATUS_WRITE_NOT_PERMITTED")}},
		{{name: "into an issue the architect may not read", writer: architect, change: map[string]any{"folded_into": hidden}, want: wantDenied("INVALID_ISSUE")}},
		{{name: "into an issue nobody filed", writer: architect, change: map[string]any{"folded_into": brokerTestProject + "-99999"}, want: wantDenied("INVALID_ISSUE")}},
		{{name: "with a blank reason", writer: architect, change: map[string]any{"reason": "  "}, want: wantDenied("INVALID_ISSUE")}},
		{{name: "beside another edit", writer: architect, change: map[string]any{"title": "Renamed by the fold"}, want: wantDenied("INVALID_ISSUE")}},
		{{name: "with no sequence", writer: architect, without: "expected_sequence", want: wantRuleAtCallAnswering("INVALID_ISSUE", http.StatusBadRequest)}},
		{{name: "at an older sequence", writer: architect, change: map[string]any{"expected_sequence": 1}, want: wantDenied("ISSUE_CHANGED")}},
		{{name: "of a child that an ordinary close ended", writer: architect, closed: true, want: wantDenied("ISSUE_CLOSED")}},
		{
			{name: "by the parent's architect", writer: architect, want: wantAllowed()},
			{name: "sent again", writer: architect, want: wantAllowed()},
			{name: "sent again for another reason", writer: architect, change: map[string]any{"reason": "A different reason."}, want: wantDenied("ISSUE_CLOSED")},
			{name: "sent again at another sequence", writer: architect, change: map[string]any{"expected_sequence": 1}, want: wantDenied("ISSUE_CHANGED")},
			{name: "sent again by a person", writer: person, want: wantDenied("ISSUE_CLOSED")},
		},
	} {
		tree := rig.managedTree(t, wholeTree)
		settlePendingDocuments(t, rig.database, rig.served)
		if folds[0].closed {
			setChildStatusAsPerson(t, rig, tree.child, "done")
		}
		sequence := issueLastSeq(t, rig.database, tree.child)
		for _, each := range folds {
			t.Run(each.name, func(t *testing.T) {
				arguments := mergeMap(map[string]any{
					"status": "done", "folded_into": tree.sibling, "reason": "The sibling carries the rest of the work.", "expected_sequence": sequence,
				}, each.change)
				delete(arguments, each.without)
				body := maps.Clone(arguments)
				body["fold_reason"] = body["reason"]
				delete(body, "reason")
				step, call := judgedIssueUpdate(t, each.writer, tree.child, arguments, body)
				if step.Verdict != each.want.verdict || step.Reason != each.want.reason || step.Code != each.want.code {
					t.Fatalf("the step is %+v, want %s; its call answered %d %s", step, each.want, call.status, call.body)
				}
				requireStepAsCall(t, each.name, step, call, each.want)
			})
		}
	}
}

// TestAResumeOfAParkedChildIsJudgedAsItsCall: the architect who parked a child resumes it, and the
// check of that move answers as the call does, while an issue the child waits for is open and once it is done.
func TestAResumeOfAParkedChildIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			t.Parallel()
			rig := provenSessionsRigOn(t, project.serving)
			architect := judgedManagementWriter{"the managing architect", rig.provenSession(t, childStatusArchitect), nil}
			child := rig.managedTree(t, workingChild).child
			blocker := rig.issue(t, nil, "", "in_progress")
			requireTaken(t, "the architect parks its child", architect.as.send(t, http.MethodPatch, "/api/v2/issues/"+child,
				map[string]any{"status": "backlog"}), http.StatusOK)
			requireTaken(t, "a person makes the parked child wait", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
			for _, want := range []matrixWant{wantDenied("STATUS_WRITE_NOT_PERMITTED"), wantAllowed()} {
				if want.verdict == "allowed" {
					setChildStatusAsPerson(t, rig, blocker, "done")
				}
				resume := map[string]any{"status": "todo"}
				step, call := judgedIssueUpdate(t, architect, child, resume, resume)
				if step.Verdict != want.verdict || step.Code != want.code {
					t.Fatalf("the step is %+v, want %s; its call answered %d %s", step, want, call.status, call.body)
				}
				requireStepAsCall(t, architect.name, step, call, want)
			}
		})
	}
}

// TestAReopenOfACancelledChildIsJudgedAsItsCall: only a person or the project's controller reopens a
// child that a fold cancelled, also where the parent-status rule does not list the project.
func TestAReopenOfACancelledChildIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, unlistedProject.serving)
	architect := judgedManagementWriter{"the parent's architect", rig.provenSession(t, childStatusArchitect), nil}
	person := judgedManagementWriter{"a person", rig.credential(t, "a personal token holding person"), sessionActor()}
	tree := rig.managedTree(t, wholeTree)
	requireTaken(t, "the architect folds the child", architect.as.send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{
		"status": "done", "folded_into": tree.sibling, "fold_reason": "The sibling carries the rest of the work.",
		"expected_sequence": issueLastSeq(t, rig.database, tree.child),
	}), http.StatusOK)
	for _, row := range []struct {
		writer judgedManagementWriter
		want   matrixWant
	}{{architect, wantDenied("STATUS_WRITE_NOT_PERMITTED")}, {person, wantAllowed()}} {
		reopen := map[string]any{"status": "in_progress"}
		step, call := judgedIssueUpdate(t, row.writer, tree.child, reopen, reopen)
		if step.Verdict != row.want.verdict || step.Code != row.want.code {
			t.Fatalf("%s: the step is %+v, want %s; its call answered %d %s", row.writer.name, step, row.want, call.status, call.body)
		}
		requireStepAsCall(t, row.writer.name, step, call, row.want)
	}
}
