package api

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// issueStepProbes are the probes of the routes of itemCheckedFirst in this file's group
// (itemProbe). A plan, a step and the role holders are the Legion daemon's to write, so their
// probes are sent on the shared token as the issue's daemon (asTheIssuesDaemon); a result and a
// keep take a check and a decision of the issue the path names, which the probe writes there
// (withAVerificationDocument, withADecision).
var issueStepProbes = map[string]itemProbe{
	"PUT /api/v1/issues/{key}/plans/{id}": {
		wildcards: map[string]string{"id": probePlan}, prepare: asTheIssuesDaemon,
		body: `{"generation":1,"source":"default","tasks":[{"id":"default","steps":["planner","implementer","tester","reviewer","acceptance:owner"]}]}`,
	},
	"POST /api/v1/issues/{key}/results":         {body: probeResult, prepare: withAVerificationDocument},
	"POST /api/v1/issues/{key}/results/dry-run": {body: probeResult, prepare: withAVerificationDocument},
	"PUT /api/v1/issues/{key}/role-holders":     {body: `{"holders":[]}`, prepare: asTheIssuesDaemon},
	"POST /api/v1/issues/{key}/status-change":   {body: `{"status":"in_progress","dry_run":true}`},
	"PUT /api/v1/issues/{key}/steps/{id}": {
		wildcards: map[string]string{"id": probeStep}, prepare: asTheIssuesDaemon,
		body: `{` + probeStepIdentity + `,"agent":"legion-probe-implementer","started_at":"2026-11-16T10:00:00Z"}`,
	},
	"PUT /api/v1/issues/{key}/steps/{id}/experiment": {
		wildcards: map[string]string{"id": probeExperiment}, prepare: asTheIssuesDaemon,
		body: `{` + probeStepIdentity + `,"experiment":"planning","variant":"b"}`,
	},
	"PUT /api/v1/issues/{key}/steps/{id}/rating": {
		wildcards: map[string]string{"id": probeRetro}, prepare: asTheIssuesDaemon,
		body: `{"task":"default","step":0,"kind":"retro","role":"implementer","generation":1,"rating":4,"rating_reason":"The plan fit the work."}`,
	},
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}": {body: `{"actor":{"kind":"session","id":"s1"}}`, prepare: onTheSharedToken},
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": {
		wildcards: map[string]string{"block_id": probeDecision}, prepare: withADecision,
		body: `{"state":"kept","text_sha256":"` + strings.Repeat("0", 64) + `"}`,
	},
}

const (
	// probePlan, probeStep, probeExperiment and probeRetro are the ids of the plan and the runs the
	// probes write, one each, so no probe's write meets another's record.
	probePlan       = "9a1773a7-7476-48ba-89a2-ee5c22c8c53e"
	probeStep       = "4d22d785-41fd-4ab4-b679-d3469bb4fc8c"
	probeExperiment = "143960ef-a6c8-45ed-9ee5-6ad7136a827d"
	probeRetro      = "6322d844-767a-43ed-8693-75abf076433d"
	// probeStepIdentity is the identity of a run of the implementing step, as the daemon's first
	// write of a run names it.
	probeStepIdentity = `"task":"default","step":2,"kind":"step","role":"implementer","type":"implementation","generation":1`
	// probeResult is a pass of twoChecks' check k1 at headCommit, with the negative control a pass
	// of a before_merge check states.
	probeResult = `{"check":"k1","verdict":"pass","commit":"` + headCommit + `","negative_control":"Broke what the check proves and the run failed."}`
	// probeDecision is the block of the decision withADecision writes.
	probeDecision = "keep-the-probe-short"
)

// onTheSharedToken sends request on the deployment's shared token in place of the unlisted
// person's browser. That token acts for no person and lists no project, so it reads no private
// project's item.
func onTheSharedToken(t *testing.T, _ *privateItemRig, request *http.Request) {
	t.Helper()
	request.Header.Del("X-Dispatch-User")
	request.Header.Set("Authorization", "Bearer agent-token")
}

// rewriteProbeBody decodes request's body as a JSON object, lets change change it and makes the
// object's encoding the body.
func rewriteProbeBody(t *testing.T, request *http.Request, change func(body map[string]any)) {
	t.Helper()
	read, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read the probe's body: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(read, &body); err != nil {
		t.Fatalf("decode the probe's body %s: %v", read, err)
	}
	change(body)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the probe's body: %v", err)
	}
	replaceBody(request, encoded)
}

// asTheIssuesDaemon sends request on the shared token (onTheSharedToken) naming as its actor the
// session of the Legion daemon of the project of the issue the path names, the one writer of an
// issue's records such a credential writes as (isIssueDaemon).
func asTheIssuesDaemon(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	onTheSharedToken(t, rig, request)
	rewriteProbeBody(t, request, func(body map[string]any) {
		body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(probedIssue(request))}
	})
}

// withAVerificationDocument uploads twoChecks as the Verification document of the issue the path
// names, where the rig holds that issue: so the check a result names stands on the issue it is
// sent to, the private project's included. The document stays when the subtest ends, since a
// Verification document plays its role for good and no route deletes it (409
// ARTIFACT_NOT_DELETABLE); the next upload replaces it as a new version.
func withAVerificationDocument(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	issue, held := heldIssue(rig, request)
	if !held {
		return
	}
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
}

// withADecision writes a document holding the decision probeDecision on the issue the path names,
// where the rig holds that issue, as the private project's owner, deleting it when the subtest
// ends, and writes that decision's text_sha256 into request's body: so the keep names a decision
// of the issue it is sent to, the private project's included, as its reader read it.
func withADecision(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	issue, held := heldIssue(rig, request)
	if !held {
		return
	}
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "choices.md",
		":::decision{#"+probeDecision+"}\nThe probe keeps one decision.\n:::\n").Artifact.ID
	t.Cleanup(func() {
		deleted := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/artifacts/"+document, nil, brokerTestPerson)
		if deleted.Code != http.StatusNoContent {
			t.Errorf("delete choices.md of %s: status=%d body=%s", issue, deleted.Code, deleted.Body.String())
		}
	})
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/decisions", nil, brokerTestPerson)
	requireTaken(t, "read the decisions of "+issue, read, http.StatusOK)
	decisions := decodeBody[issueDecisions](t, read).Decisions
	at := slices.IndexFunc(decisions, func(decision displaymodel.Decision) bool { return decision.BlockID == probeDecision })
	if at < 0 {
		t.Fatalf("the decisions of %s are %+v, want %s among them", issue, decisions, probeDecision)
	}
	rewriteProbeBody(t, request, func(body map[string]any) { body["text_sha256"] = decisions[at].TextSHA256 })
}
