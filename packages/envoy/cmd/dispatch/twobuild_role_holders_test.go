//go:build twobuild

// The role-holder half of the two-build suite: the role holders this tree publishes, and what the
// previous build's checks read of them on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with). This tree's publication
// marks no project (project_role_holder_marks) and writes daemon_proven false on every pair; the
// previous build reads both, and the by-session set (issue_role_session_holders) that both builds
// write alike.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

// roleHolderAgent is the header of a session's request on the shared agent token, which holds no
// person scope, so the previous build's spec-writer check judges its writes.
func roleHolderAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

// roleHolderBody is body with actor naming session, as an agent on the shared token names it.
func roleHolderBody(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	named := map[string]any{"actor": map[string]string{"kind": "session", "id": session}}
	for key, value := range body {
		named[key] = value
	}
	return jsonBody(t, named)
}

// publishRoleHolders publishes issue's role holders through p as the daemon of project, on the
// shared token (PUT /api/v1/issues/{key}/role-holders), and requires 200.
func publishRoleHolders(t *testing.T, p *dispatchProcess, project, issue string, holders []map[string]string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders",
		roleHolderBody(t, "legion-daemon:"+project, map[string]any{"holders": holders}), roleHolderAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("the daemon of %s publishes %v on %s: %s", project, holders, issue, answer)
	}
}

// createLegionIssue creates an issue of project titled title, under parent when it is not "", with
// labels, as the test's person, and answers its key and its spec's id.
func createLegionIssue(t *testing.T, p *dispatchProcess, project, title, parent string, labels []string) (string, string) {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "spec": "The spec of " + title + ".\n", "force": true, "labels": labels}
	if parent != "" {
		body["parent"] = parent
	}
	var created struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, body), http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("create %q: %v", title, err)
	}
	return created.Key, created.PrimaryArtifactID
}

// specEdit is session's edit of the spec spec through p (POST /api/v1/artifacts/{id}/edits).
func specEdit(t *testing.T, p *dispatchProcess, session, spec string) httpAnswer {
	t.Helper()
	return p.send(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", roleHolderBody(t, session, map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A paragraph " + session + " wrote.\n"}},
	}), roleHolderAgent())
}

// closeAs is session's close of issue through p (PATCH /api/v1/issues/{key} with status done).
func closeAs(t *testing.T, p *dispatchProcess, session, issue string) httpAnswer {
	t.Helper()
	return p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, roleHolderBody(t, session, map[string]any{"status": "done"}), roleHolderAgent())
}

// requireAnswer fails the test unless answer has status and, for a refusal, code.
func requireAnswer(t *testing.T, what string, answer httpAnswer, status int, code string) {
	t.Helper()
	if answer.status != status || (code != "" && answer.code() != code) {
		t.Errorf("%s: %s, want %d %s", what, answer, status, code)
	}
}

// marksAndProven reads whether project_role_holder_marks holds project, and how many of the fold's
// pairs of issue carry daemon_proven true and false.
func marksAndProven(t *testing.T, builds *twoBuilds, project, issue string) (marked bool, proven, unproven int) {
	t.Helper()
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from project_role_holder_marks where project_key = $1),
			(select count(*) from issue_role_holders where issue_key = $2 and daemon_proven),
			(select count(*) from issue_role_holders where issue_key = $2 and not daemon_proven)
	`, project, issue).Scan(&marked, &proven, &unproven); err != nil {
		t.Fatalf("read the mark of %s and the daemon_proven of %s's pairs: %v", project, issue, err)
	}
	return marked, proven, unproven
}

// The previous build's checks that read role holders keep their answers while this tree publishes
// them, with DISPATCH_LEGION_STATUS_SCOPE unset, as production runs it. This tree's publication
// writes the by-session set as the previous build does, marks no project and leaves every pair's
// daemon_proven false.
//
// In project M, which the previous build's publication marked, this tree replaces R's architect
// ses-old with ses-new. On the previous build, ses-new's edit of the spec of C, under R, and its
// close of C are taken; ses-old's edit and close of C2, also under R, are refused 403
// DOCUMENT_WRITER_NOT_ARCHITECT, so that build's check reads this tree's publication. A previous
// build started with DISPATCH_LEGION_STATUS_SCOPE=on refuses ses-new's close of C2 403
// LEGION_STATUS_SCOPE_REQUIRED: the status-write refusal, which alone reads daemon_proven, runs only
// with the setting on.
//
// In project F, which only this tree publishes, F stays unmarked and R2's pairs unproven, and the
// previous build takes a non-architect's edit of C3's spec, as it takes every write on an
// unmarked project. Once the previous build publishes R2's same set (a rollback), F is marked, and
// that build refuses the same edit and takes the architect's.
//
// This tree reads the set the previous build published for R before its own publication.
//
// The row is about a previous build whose checks read the mark: one whose publication marks the
// project, as legion-envoy-v36.7.0's does. A previous build whose publication marks nothing, this
// tree in CI's same-build job or a release after it, holds no such check, so the row skips there,
// once that publication has shown it.
func TestThisTreesRoleHoldersKeepThePreviousBuildsChecks(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 3)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	legion := []string{"legion"}

	marked := uniqueProjectKey(t, "RHM")
	current.createProject(t, marked, "A project the previous build marked")
	root, _ := createLegionIssue(t, current, marked, "R", "", legion)
	child, childSpec := createLegionIssue(t, current, marked, "C", root, nil)
	sibling, siblingSpec := createLegionIssue(t, current, marked, "C2", root, nil)

	publishRoleHolders(t, previous, marked, root, []map[string]string{{"role": "architect", "session": "ses-old"}})
	var read struct {
		Holders []struct {
			Role    string `json:"role"`
			Session string `json:"session"`
		} `json:"holders"`
	}
	if err := json.Unmarshal(current.call(t, http.MethodGet, "/api/v1/issues/"+root+"/role-holders", "", http.StatusOK), &read); err != nil ||
		len(read.Holders) != 1 || read.Holders[0].Role != "architect" || read.Holders[0].Session != "ses-old" {
		t.Errorf("%s reads %s's role holders as %+v (%v), want the previous build's architect ses-old", builds.currentName(), root, read.Holders, err)
	}
	if isMarked, _, _ := marksAndProven(t, builds, marked, root); !isMarked {
		t.Skipf("the %s's publication on %s left %s unmarked: it marks no project, as this tree does, so it holds no check that reads the mark or daemon_proven for this row to judge",
			builds.previousName(), root, marked)
	}

	publishRoleHolders(t, current, marked, root, []map[string]string{{"role": "architect", "session": "ses-new"}})
	if isMarked, proven, unproven := marksAndProven(t, builds, marked, root); !isMarked || proven != 0 || unproven != 1 {
		t.Fatalf("after this tree's publication %s marked = %t and %s holds %d proven and %d unproven pairs, want marked and 0 and 1",
			marked, isMarked, root, proven, unproven)
	}
	requireAnswer(t, "ses-new's edit of "+child+"'s spec on the "+builds.previousName(), specEdit(t, previous, "ses-new", childSpec), http.StatusOK, "")
	requireAnswer(t, "ses-old's edit of "+sibling+"'s spec on the "+builds.previousName(), specEdit(t, previous, "ses-old", siblingSpec),
		http.StatusForbidden, "DOCUMENT_WRITER_NOT_ARCHITECT")
	requireAnswer(t, "ses-old's close of "+sibling+" on the "+builds.previousName(), closeAs(t, previous, "ses-old", sibling),
		http.StatusForbidden, "DOCUMENT_WRITER_NOT_ARCHITECT")
	requireAnswer(t, "ses-new's close of "+child+" on the "+builds.previousName(), closeAs(t, previous, "ses-new", child), http.StatusOK, "")

	scoped := builds.startPrevious(t, map[string]string{"DISPATCH_LEGION_STATUS_SCOPE": "on"})
	requireAnswer(t, "ses-new's close of "+sibling+" on the "+builds.previousName()+" with DISPATCH_LEGION_STATUS_SCOPE=on",
		closeAs(t, scoped, "ses-new", sibling), http.StatusForbidden, "LEGION_STATUS_SCOPE_REQUIRED")

	fresh := uniqueProjectKey(t, "RHF")
	current.createProject(t, fresh, "A project only this tree publishes")
	freshRoot, _ := createLegionIssue(t, current, fresh, "R2", "", legion)
	freshChild, freshSpec := createLegionIssue(t, current, fresh, "C3", freshRoot, nil)
	architect := []map[string]string{{"role": "architect", "session": "ses-fresh-architect"}}
	publishRoleHolders(t, current, fresh, freshRoot, architect)
	if isMarked, proven, unproven := marksAndProven(t, builds, fresh, freshRoot); isMarked || proven != 0 || unproven != 1 {
		t.Fatalf("after this tree's publication %s marked = %t and %s holds %d proven and %d unproven pairs, want unmarked and 0 and 1",
			fresh, isMarked, freshRoot, proven, unproven)
	}
	requireAnswer(t, "a non-architect's edit of "+freshChild+"'s spec on the "+builds.previousName()+" while "+fresh+" is unmarked",
		specEdit(t, previous, "ses-fresh-worker", freshSpec), http.StatusOK, "")

	publishRoleHolders(t, previous, fresh, freshRoot, architect)
	if isMarked, _, _ := marksAndProven(t, builds, fresh, freshRoot); !isMarked {
		t.Fatalf("the previous build's publication on %s left %s unmarked, want it marked", freshRoot, fresh)
	}
	requireAnswer(t, "a non-architect's edit of "+freshChild+"'s spec on the "+builds.previousName()+" once its publication marked "+fresh,
		specEdit(t, previous, "ses-fresh-worker", freshSpec), http.StatusForbidden, "DOCUMENT_WRITER_NOT_ARCHITECT")
	requireAnswer(t, "the architect's edit of "+freshChild+"'s spec on the "+builds.previousName()+" once its publication marked "+fresh,
		specEdit(t, previous, "ses-fresh-architect", freshSpec), http.StatusOK, "")
}
