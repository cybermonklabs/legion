package api

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The projects of the records family's states: matrixRecords, public, which holds no
// architecture source; matrixRecordsPrivate, private and owned by brokerTestPerson, whose first
// issue is the parent of matrixSharedCheck; and matrixRecordsSourced, which holds one source.
const (
	matrixRecords        = "MXREC"
	matrixRecordsPrivate = "MXRECP"
	matrixRecordsSourced = "MXRECA"
)

// The issues the records family's fill files in matrixRecords, by their number there.
const (
	matrixResults = iota + 1
	matrixSharedCheck
	matrixHandoffs
	matrixClosedHandoffs
	matrixLenses
	matrixPrivateCheckResults
)

// matrixRecord is the key of the issue numbered number in matrixRecords.
func matrixRecord(number int) string {
	return fmt.Sprintf("%s-%d", matrixRecords, number)
}

// The results the records family's fill records on matrixResults' check k1, as a session no
// credential class acts as: a pass to retract, and a fail the browser sign-in's person retracted
// with matrixRetractedReason, each looked up by what tells them apart.
const (
	matrixFreshResult     = `select id::text from check_results where issue_key = 'MXREC-1' and verdict = 'pass'`
	matrixRetractedResult = `select id::text from check_results where issue_key = 'MXREC-1' and verdict = 'fail'`
	matrixRetractedReason = "Recorded at the wrong commit."
	matrixResultRecorder  = "ses_matrix_recorder"
)

// matrixPrivateResult is the pass the records family's fill records on k1 of matrixSharedCheck's
// private parent as matrixResultRecorder, as it records its other results: a class that cannot
// read that project is answered as for a missing result, before the retraction asks who may
// retract it.
const matrixPrivateResult = `select id::text from check_results where issue_key = 'MXRECP-1'`

// matrixPrivateCheckResult is the pass the records family's fill records as matrixResultRecorder on
// matrixPrivateCheckResults, an issue of public matrixRecords whose own documents hold no check k1,
// against k1 of its private parent. A result is read through its check's issue's project
// (requireReadResultV2), so a class that cannot read the parent is answered as for a missing result
// though it reads the result's own issue.
const matrixPrivateCheckResult = `select id::text from check_results where issue_key = 'MXREC-6'`

// The lenses the records family's fill writes on matrixLenses' spec as brokerTestPerson: one
// reserved for its author, and one the person then took gone. matrixMissingLens is a lens no node
// holds.
const (
	matrixAuthorLens  = "7265636f-7264-4000-8000-000000000011"
	matrixGoneLens    = "7265636f-7264-4000-8000-000000000012"
	matrixMissingLens = "7265636f-7264-4000-8000-000000000013"
)

// matrixLensSpec is the address of matrixLenses' spec, and matrixDeletedNotes of a document of it
// an earlier build's delete marked.
var (
	matrixLensSpec     = "dispatch://" + matrixRecord(matrixLenses) + "/spec"
	matrixDeletedNotes = "dispatch://" + matrixRecord(matrixLenses) + "/artifact/notes-md"
)

// matrixRecordsAssignee is the person who has signed in that the project creates name as their
// default assignee.
const matrixRecordsAssignee = "matrix-records-assignee@example.com"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "records",
	private: matrixRecordsPrivate,
	public:  matrixRecords,
	options: func(t *testing.T) testServerOptions {
		return matrixRecordsServers(t, nil)
	},
	fill:  fillCapabilityMatrixRecords,
	cases: capabilityMatrixRecordsCases,
})

func TestCapabilityMatrixRecords(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "records")
	// Whether a repository holds a commit is GitHub's to say, which only the call asks
	// (recordDeploy, refuseUnknownCommit): no check of a deploy or of a result's record, by any
	// class, makes a request of it.
	t.Run("github", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int64
		family := capabilityMatrixFamilies["records"]
		family.options = func(t *testing.T) testServerOptions {
			return matrixRecordsServers(t, &calls)
		}
		rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), family, "browser")
		for _, class := range rig.classes {
			for _, each := range capabilityMatrixRecordsCases {
				if each.tool != "dispatch_deploy" && (each.tool != "dispatch_result" || each.targets["issue"] == "") {
					continue
				}
				before := calls.Load()
				if answered := rig.send(t, class, capabilityRequest(class, each.tool, each.targets, each.policy), nil); answered.response.Code != http.StatusOK {
					t.Errorf("%s on %s as %s: the check answered %d %s, want 200", each.tool, each.state, class.name, answered.response.Code, answered.response.Body)
				}
				if made := calls.Load() - before; made != 0 {
					t.Errorf("%s on %s as %s: the check made %d requests of GitHub, want none", each.tool, each.state, class.name, made)
				}
			}
		}
	})
}

// matrixRecordsServers is the records family's servers' options: a GitHub App on a stand-in GitHub
// that answers every request 404, so a call that asks whether a repository holds a commit is
// answered that no repository can be read, counting each request in calls where calls is not nil.
func matrixRecordsServers(t *testing.T, calls *atomic.Int64) testServerOptions {
	t.Helper()
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		http.NotFound(w, r)
	}})
	return testServerOptions{app: &auth.AppConfig{ClientID: "Iv1.matrix-records", PEM: fixtureAppPEM(t)}, githubAPIBase: github}
}

// fillCapabilityMatrixRecords files the records family's states: the three projects, the issues
// of matrixRecords in the order of their constants, the Verification documents that make k1 a
// check of both matrixSharedCheck and its private parent, the two results of matrixResults, the
// one of the private parent and the one on matrixPrivateCheckResults against the parent's check,
// the default repository of matrixRecords, so a record's call asks GitHub of its commit, the
// delivery-rank setting no project holds, the source, the signed-in assignee, the lenses and the
// deleted document, and then matrixRecordsPrivate made private.
func fillCapabilityMatrixRecords(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixRecords, matrixRecordsPrivate, matrixRecordsSourced} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	parent := createdIssue(t, "file the private parent", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixRecordsPrivate, "title": "A private parent whose check k1 a child shares", "force": true,
	}))
	for number, issue := range []map[string]any{
		matrixResults:             {"title": "An issue whose results the matrix retracts"},
		matrixSharedCheck:         {"title": "A child whose check k1 its private parent shares", "parent": parent.Key},
		matrixHandoffs:            {"title": "An issue the matrix writes handoffs on"},
		matrixClosedHandoffs:      {"title": "A closed issue the matrix writes a handoff on"},
		matrixLenses:              {"title": "An issue the matrix invokes lenses on", "spec": "An opening paragraph.\n"},
		matrixPrivateCheckResults: {"title": "A child of the private parent that holds no check of its own", "parent": parent.Key},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixRecords, true
		if created := createdIssue(t, "file "+matrixRecord(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixRecord(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixRecord(number))
		}
	}
	for _, key := range []string{matrixRecord(matrixResults), matrixRecord(matrixSharedCheck), parent.Key} {
		uploadDocument(t, fill.handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
	}
	recordResultAsSession(t, fill.handler, matrixRecord(matrixResults), matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	retracted := recordResultAsSession(t, fill.handler, matrixRecord(matrixResults), matrixResultRecorder, resultBody("k1", "fail", headCommit, nil))
	requireTaken(t, "retract a result", fill.asPerson(t, http.MethodPut, "/api/v2/results/"+retracted.ID+"/state", map[string]any{
		"state": "retracted", "reason": matrixRetractedReason,
	}), http.StatusOK)
	recordResultAsSession(t, fill.handler, parent.Key, matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	recordResultAsSession(t, fill.handler, matrixRecord(matrixPrivateCheckResults), matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	requireTaken(t, "close "+matrixRecord(matrixClosedHandoffs), fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixRecord(matrixClosedHandoffs), map[string]any{"status": "done"}), http.StatusOK)
	notes := uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixLenses), "notes.md", "# Notes\n\nA document an earlier build deleted.\n")
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"the default repository of " + matrixRecords, `update projects set default_repo = 'acme/matrix-records' where key = $1`, []any{matrixRecords}},
		{"a delivery-rank setting no project holds", `insert into project_rank_orders (project_key) values ('MXRECS')`, nil},
		{"the signed-in assignee", `insert into people (email) values ($1) on conflict do nothing`, []any{matrixRecordsAssignee}},
		{"an architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ($1, 'acme/matrix-architecture', 'main', 1, $2::jsonb)`,
			[]any{matrixRecordsSourced, `{"kind": "user", "id": "` + brokerTestPerson + `"}`}},
		{"the deleted mark of a document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), $2::jsonb)`,
			[]any{notes.Artifact.ID, `{"kind": "user", "id": "` + brokerTestPerson + `"}`}},
	} {
		if err := fill.exec(statement.what, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	if err := writeMatrixLenses(t, fill); err != nil {
		return err
	}
	requireTaken(t, "take a lens gone", fill.asPerson(t, http.MethodPost, statePath(matrixRecord(matrixLenses), lensAddress(matrixGoneLens), "state"), map[string]any{"state": "gone"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixRecordsPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixRecordsPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixRecordsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

// writeMatrixLenses writes, as brokerTestPerson, the two lenses on matrixLenses' spec under the
// ids the cases name, through the write the lens route makes (writeReasoningNodes).
func writeMatrixLenses(t *testing.T, fill capabilityMatrixFill) error {
	t.Helper()
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	person, key := model.Actor{Kind: "user", ID: brokerTestPerson}, matrixRecord(matrixLenses)
	_, on, err := findEndUnderIssue(fill.ctx, tx, person, key, matrixLensSpec)
	if err != nil {
		return err
	}
	kind, err := lensKindNamed(fill.ctx, tx, person, "trade-off")
	if err != nil {
		return err
	}
	at, err := transactionNow(fill.ctx, tx)
	if err != nil {
		return err
	}
	for id, visibility := range map[string]string{matrixAuthorLens: graphstore.VisibilityAuthor, matrixGoneLens: graphstore.VisibilityProject} {
		if _, err := writeReasoningNodes(fill.ctx, tx, reasoningWrite{
			reasoningCaller: reasoningCaller{proving: person, recorded: person}, issue: key, at: at,
			nodes: []reasoningNode{newLens(id, kind.ID, on, visibility, nil)},
		}); err != nil {
			return fmt.Errorf("write the lens %s: %w", id, err)
		}
	}
	return tx.Commit(fill.ctx)
}

// matrixRecordsGate is the denial of each class that a layer of every records write refuses
// before its handler, by the class's name.
var matrixRecordsGate = map[string]matrixWant{
	"read-only-broker":   wantDenied("READ_ONLY_TOKEN"),
	"cut":                wantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": wantDenied("READ_ONLY_TOKEN"),
	"results-only":       wantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       wantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     wantDenied("SIGN_IN_REQUIRED"),
}

// matrixDeploymentGate is the refusal of the class whose credential names one project, which a
// write of a deployment-wide fact refuses (scopeDeployment).
var matrixDeploymentGate = map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE_DEPLOYMENT")}

// matrixRecordsWant is the records family's want of class: its layer's denial where a layer
// refuses it, else its own want in the first of byClass that names it, else writer.
func matrixRecordsWant(writer matrixWant, byClass ...map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if gate, gated := matrixRecordsGate[class.name]; gated {
			return gate
		}
		for _, wants := range byClass {
			if want, named := wants[class.name]; named {
				return want
			}
		}
		return writer
	}
}

// matrixOtherPersons is the want of each class whose credential holds the person scope but the
// browser sign-in's, which refuseRetractionBy admits and which did not set the retraction.
var matrixOtherPersons = map[string]matrixWant{
	"person-broker": wantDenied("RESULT_RETRACTED"), "box-sign-in": wantDenied("RESULT_RETRACTED"),
	"writing-personal": wantDenied("RESULT_RETRACTED"),
}

// matrixAtBrowser is a cookie caller's refusal of a handoff, which only an agent session writes.
var matrixAtBrowser = map[string]matrixWant{"browser": wantDenied("HANDOFF_FORBIDDEN")}

// matrixLensAuthor is the at-call of each class whose credential proves brokerTestPerson, the
// author of matrixAuthorLens, who alone reads that lens: a project lens on it is wider than it.
var matrixLensAuthor = map[string]matrixWant{
	"browser": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"), "person-broker": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
	"project-scoped": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"), "box-sign-in": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
	"writing-personal": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
}

// capabilityMatrixRecordsCases are the records family's cases: a result and its retraction, a
// deploy, a project, an architecture sync, a handoff and a lens, each on the states the census's
// rules of their routes refuse on.
var capabilityMatrixRecordsCases = []capabilityMatrixCase{
	{tool: "dispatch_result", state: "retract-a-recorded-result",
		lookup: map[string]string{"retract": matrixFreshResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantDenied("RETRACTION_FORBIDDEN"), matrixPersonScoped)},
	{tool: "dispatch_result", state: "setters-repeat",
		lookup: map[string]string{"retract": matrixRetractedResult}, policy: map[string]any{"reason": matrixRetractedReason},
		want: matrixRecordsWant(wantDenied("RETRACTION_FORBIDDEN"), map[string]matrixWant{"browser": wantAllowed()}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "setters-repeat-without-the-reason",
		lookup:   map[string]string{"retract": matrixRetractedResult},
		withheld: map[string]any{"reason": "Another reason altogether."},
		want:     matrixRecordsWant(wantDenied("RETRACTION_FORBIDDEN"), map[string]matrixWant{"browser": wantRuleAtCall("RESULT_RETRACTED")}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "retract-a-missing-result",
		targets: map[string]string{"retract": capabilityMissingID}, policy: map[string]any{"reason": "No run recorded it."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-private-result",
		lookup: map[string]string{"retract": matrixPrivateResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-result-of-a-private-check",
		lookup: map[string]string{"retract": matrixPrivateCheckResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "unknown-check",
		targets: map[string]string{"issue": matrixRecord(matrixResults)}, policy: map[string]any{"check": "k9", "verdict": "fail", "commit": headCommit},
		want: matrixRecordsWant(wantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-check-its-private-parent-shares",
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)}, policy: map[string]any{"check": "k1", "verdict": "fail", "commit": headCommit},
		want: matrixRecordsWant(wantDenied("CHECK_AMBIGUOUS"), map[string]matrixWant{"project-scoped": wantRuleAtCall("CHECK_PROVED_BY_CI")}),
		// resolveCheckRows counts a check of each private project its token lists, and the unseen
		// class's token lists the parent's.
		unseen: new(wantDenied("CHECK_AMBIGUOUS"))},
	{tool: "dispatch_result", state: "record",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy:  map[string]any{"check": "k1", "verdict": "pass", "commit": headCommit, "negative_control": "Removed the guard and the test failed."},
		want:    matrixRecordsWant(wantRuleAtCall("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy:  map[string]any{"check": "k2", "verdict": "fail", "commit": headCommit, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(wantRuleAtCall("CHECK_PROVED_BY_CI"), matrixProvingSession)},

	{tool: "dispatch_deploy", state: "deploy",
		policy: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": headCommit},
		want:   matrixRecordsWant(wantRuleAtCall("DEPLOY_COMMIT_UNKNOWN"), matrixDeploymentGate)},

	{tool: "dispatch_project", state: "new-key",
		policy: map[string]any{"key": "MXRECN", "name": "A project the matrix creates", "default_assignee": matrixRecordsAssignee},
		want:   matrixRecordsWant(wantAllowed(), matrixDeploymentGate)},
	{tool: "dispatch_project", state: "held-key",
		policy: map[string]any{"key": matrixRecords, "name": "A project whose key is held", "default_assignee": matrixRecordsAssignee},
		want:   matrixRecordsWant(wantDenied("PROJECT_EXISTS"), matrixDeploymentGate)},
	{tool: "dispatch_project", state: "key-of-a-delivery-rank-setting",
		policy: map[string]any{"key": "MXRECS", "name": "A project whose key a setting holds", "default_assignee": matrixRecordsAssignee},
		want:   matrixRecordsWant(wantDenied("PROJECT_EXISTS"), matrixDeploymentGate)},
	{tool: "dispatch_project", state: "assignee-not-allowed",
		policy: map[string]any{"key": "MXRECX", "name": "A project for a login nobody allowed", "default_assignee": "matrix-nobody-allowed"},
		want:   matrixRecordsWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate)},
	{tool: "dispatch_project", state: "no-default-assignee",
		policy: map[string]any{"key": "MXRECD", "name": "A project that names no default assignee"},
		want: matrixRecordsWant(wantAllowed(), matrixDeploymentGate, map[string]matrixWant{
			"shared-agent": wantDenied("INVALID_PROJECT"), "service-token": wantDenied("INVALID_PROJECT"),
		})},
	{tool: "dispatch_project", state: "actor-of-another-session",
		policy: map[string]any{"key": "MXRECO", "name": "A project naming another session", "default_assignee": matrixRecordsAssignee, "actor": matrixOtherSession},
		added:  map[string]any{"actor": matrixOtherSession},
		want:   matrixRecordsWant(wantAllowed(), matrixDeploymentGate, matrixProvingSession)},

	{tool: "dispatch_architecture_sync", state: "no-source",
		targets: map[string]string{"project": matrixRecords},
		want:    matrixRecordsWant(wantDenied("SOURCE_NOT_FOUND"))},
	{tool: "dispatch_architecture_sync", state: "a-source",
		targets: map[string]string{"project": matrixRecordsSourced},
		want:    matrixRecordsWant(wantAllowed())},
	{tool: "dispatch_architecture_sync", state: "a-named-source",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "acme/matrix-architecture"},
		want: matrixRecordsWant(wantAllowed())},
	{tool: "dispatch_architecture_sync", state: "a-source-the-project-lacks",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "acme/matrix-elsewhere"},
		want: matrixRecordsWant(wantDenied("SOURCE_NOT_FOUND"))},
	{tool: "dispatch_architecture_sync", state: "a-repo-of-no-owner",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "matrix-no-owner"},
		want:       matrixRecordsWant(wantDenied("SOURCE_INPUT")),
		restricted: matrixBodyBeforeTheTarget("SOURCE_INPUT")},
	{tool: "dispatch_architecture_sync", state: "missing-project",
		targets: map[string]string{"project": "MXNONE"},
		want:    matrixRecordsWant(wantTargetNotReadable(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},

	{tool: "dispatch_handoff_write", state: "handoff",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "implement"},
		withheld: map[string]any{"body": `{"note": "The matrix's handoff."}`},
		want:     matrixRecordsWant(wantAllowed(), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "closed-issue",
		targets: map[string]string{"issue": matrixRecord(matrixClosedHandoffs)}, policy: map[string]any{"phase": "implement"},
		withheld: map[string]any{"body": `{"note": "A handoff on a closed issue."}`},
		want:     matrixRecordsWant(wantDenied("ISSUE_CLOSED"), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "body-of-no-object",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "implement", "body": "[1]"},
		want:       matrixRecordsWant(wantDenied("HANDOFF_INPUT"), matrixAtBrowser),
		restricted: matrixBodyBeforeTheTarget("HANDOFF_INPUT")},
	{tool: "dispatch_handoff_write", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "review", "actor": matrixOtherSession},
		withheld: map[string]any{"body": `{"note": "A handoff naming another session."}`},
		added:    map[string]any{"actor": matrixOtherSession},
		want:     matrixRecordsWant(wantAllowed(), matrixAtBrowser, matrixProvingSession)},

	{tool: "dispatch_lens", state: "on-the-spec",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
		want: matrixRecordsWant(wantAllowed())},
	{tool: "dispatch_lens", state: "unknown-kind",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "matrix-no-such-kind"},
		want: matrixRecordsWant(wantDenied("INVALID_POINTER"))},
	{tool: "dispatch_lens", state: "missing-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": lensAddress(matrixMissingLens), "kind": "trade-off"},
		want: matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "missing-trigger",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "triggered_by": lensAddress(matrixMissingLens)},
		want:    matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "gone-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": lensAddress(matrixGoneLens), "kind": "trade-off"},
		want: matrixRecordsWant(wantDenied("NODE_GONE"))},
	{tool: "dispatch_lens", state: "on-a-deleted-document",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixDeletedNotes, "kind": "trade-off"},
		want: matrixRecordsWant(wantDenied("ARTIFACT_DELETED"))},
	{tool: "dispatch_lens", state: "project-lens-on-an-author-only-lens",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": lensAddress(matrixAuthorLens), "kind": "inversion", "visibility": graphstore.VisibilityProject},
		want:    matrixRecordsWant(wantTargetNotReadable(), matrixLensAuthor),
		// An author-only lens is its author's alone, and the unseen class's person is not its author.
		unseen: &matrixUnseenTarget},
	{tool: "dispatch_lens", state: "author-only",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "botec", "visibility": graphstore.VisibilityAuthor},
		want:    matrixRecordsWant(wantAllowed(), map[string]matrixWant{"shared-agent": wantDenied("AUTHOR_NAMES_NOBODY")})},
	{tool: "dispatch_lens", state: "blank-finding",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "trade-off", "findings": []any{"   "}},
		want:       matrixRecordsWant(wantDenied("LENS_INPUT")),
		restricted: matrixBodyBeforeTheTarget("LENS_INPUT")},
	{tool: "dispatch_lens", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(wantAllowed(), matrixProvingSession)},
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{"dispatch_result/actor-of-another-session", "dispatch_project/actor-of-another-session",
		"dispatch_handoff_write/actor-of-another-session", "dispatch_lens/actor-of-another-session"}},
	"api.checkIssueProject": {noFixture: "it refuses a check's issue that no row holds, and a check's issue is the issue a stored result " +
		"or a check block names, which no route of this server deletes"},
	"api.refuseRetractionOfUncoveredCheck": {noFixture: "the route's project scope refused a check of a private project the credential does not " +
		"name before the handler (projectOfRetractedCheck), and the check reads both on one snapshot, so only a project made private " +
		"between the write's two reads makes it refuse"},
	"api.server.refuseRetractionBy": {cases: []string{"dispatch_result/retract-a-recorded-result"}},
	"api.resultRetractionRefusal":   {cases: []string{"dispatch_result/setters-repeat", "dispatch_result/setters-repeat-without-the-reason"}},
	"api.server.resolveCheckRows":   {cases: []string{"dispatch_result/unknown-check", "dispatch_result/a-check-its-private-parent-shares"}},
	"api.refuseUncoveredCheck": {noFixture: "resolveCheckRows leaves out a check of a private project the credential does not name before " +
		"it counts, and the check reads both on one snapshot, so only a project made private between the write's two reads makes it refuse"},
	"api.claimingSession": {noFixture: "it reads the claim of the issue a stored result names, which the result's foreign key holds " +
		"and no route of this server deletes, so its read always finds the row"},
	"api.standingRetraction": {noFixture: "it reads the retraction of a result that resultIsRetracted found standing under the check " +
		"issue's owner lock, or, past the write, the one the route found standing or wrote and committed, and no route of this server " +
		"deletes a retraction"},
	"api.projectDefaultAssigneeOf": {cases: []string{"dispatch_project/no-default-assignee"}},
	"api.allowedActingPerson": {noFixture: "every credential class that acts for a person acts for brokerTestPerson, who has signed in, " +
		"and no class's credential names a person who has not"},
	"api.allowedLogin":          {cases: []string{"dispatch_project/assignee-not-allowed"}},
	"api.heldProjectKeyRefusal": {cases: []string{"dispatch_project/held-key", "dispatch_project/key-of-a-delivery-rank-setting"}},
	"api.projectSourcesRefusal": {cases: []string{"dispatch_architecture_sync/no-source"}},
	"api.sourceHeldRefusal":     {cases: []string{"dispatch_architecture_sync/a-source-the-project-lacks"}},
	"api.refuseClosed":          {cases: []string{"dispatch_handoff_write/closed-issue"}},
	"api.handoffCallerRefusal":  {cases: []string{"dispatch_handoff_write/handoff"}},
	"api.handoffStepSession": {noInput: "dispatch_handoff_write declares no step_session, so its binding of POST /api/v2/issues/{key}/handoffs " +
		"never sends the member that runs the rule"},
	"POST /api/v2/issues/{key}/handoffs api.artifactDeletedError": {noFixture: "a handoff's owner is its issue, never a document, " +
		"so the owner's read on this route reads no deleted mark"},
	"api.artifactDeletedError": {cases: []string{"dispatch_lens/on-a-deleted-document"}},
	"api.blockIndexOwed": {noFixture: "a version's block index is owed only until the index pass after its write runs, " +
		"which has run for every version of the filled template before any case"},
	"refs.OwedBlockNode": {noFixture: "it answers pgx.ErrNoRows, a block of a document whose block index is not owed, as owed " +
		"false with no error, so it returns no not-found, and its other errors are stored authors that do not decode"},
	"api.findWrittenNode": {cases: []string{"dispatch_lens/gone-on"}},
	"api.lensKindNamed":   {cases: []string{"dispatch_lens/unknown-kind"}},
	"api.refuseGoneNode": {noFixture: "it reads again, under the issue's owner lock, the parent of a lens that findWrittenNode found live, " +
		"and the check reads both on one snapshot, so only another writer taking it gone between the write's two reads makes it refuse"},
	"api.refuseDeletedStandingDocument": {cases: []string{"dispatch_lens/on-a-deleted-document"}},
	"api.refuseGoneFarEnds": {noFixture: "it reads again, under the issue's owner lock, the trigger that readLensInvocation found live, " +
		"and the check reads both on one snapshot, so only another writer taking it gone between the write's two reads makes it refuse"},
	"graphstore.VisibilityFor": {cases: []string{"dispatch_lens/author-only"}},
}
