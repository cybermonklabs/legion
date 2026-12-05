//go:build capture

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestCaptureRoleHoldersForbidden writes Dispatch's 403 ROLE_HOLDER_FORBIDDEN of a publication of
// an issue's role holders to the dispatch client's saved answers (internal/dispatch/testdata,
// role_holders_forbidden.http, whose README names it), whole in the form `curl --include` prints,
// from the rig's real scratch Dispatch, which this checkout builds: the publication the daemon
// sends (PUT /api/v1/issues/{key}/role-holders) under the scratch server's agent token, with an
// actor that names a session other than the issue's project's daemon, as a token that does not
// prove that session gets once R26's refusal is on (putIssueRoleHolders in
// packages/envoy/internal/dispatch/api/issue_role_holders.go). The daemon's outbox reads it as it
// reads a status write's LEGION_STATUS_SCOPE_REQUIRED (decision 12 of dispatch://INFRA-4730).
//
// It runs only by hand, and needs the Postgres LEGION_TEST_PG_DSN names:
//
//	go -C packages/daemon test -tags capture -count=1 -run '^TestCaptureRoleHoldersForbidden$' ./internal/daemon/
func TestCaptureRoleHoldersForbidden(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	key := createScratchDispatchIssue(t, d.base)
	body, err := json.Marshal(map[string]any{
		"holders": []any{},
		"actor":   map[string]string{"kind": "session", "id": "ses-not-the-daemon"},
	})
	if err != nil {
		t.Fatalf("encode the publication: %v", err)
	}
	response, raw, err := captureAnswer(d, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/role-holders", body, time.Minute, nil)
	if err != nil {
		t.Fatalf("publish the role holders of %s: %v", key, err)
	}
	if response.StatusCode != http.StatusForbidden || !bytes.Contains(raw, []byte(`"ROLE_HOLDER_FORBIDDEN"`)) {
		t.Fatalf("the publication of %s answered:\n%s\nwant 403 ROLE_HOLDER_FORBIDDEN", key, raw)
	}
	saveAnswer(t, "role_holders_forbidden.http", raw)
}

// TestCaptureStatusScopeRequired writes Dispatch's 403 LEGION_STATUS_SCOPE_REQUIRED of a status
// write to the dispatch client's saved answers (internal/dispatch/testdata,
// status_scope_required.http, whose README names it), whole in the form `curl --include` prints,
// from the rig's real scratch Dispatch, which this checkout builds, started with R26's refusal on
// (legionStatusScope, as TestADaemonWriteWithoutTheStatusScopeIsKeptAgainstScratchDispatch starts
// it). The person labels a seeded issue legion, which makes it a Legion issue; then the status
// write the daemon's outbox sends (HTTPClient.SetStatusAt: PATCH /api/v1/issues/{key}, fenced on
// the sequence the label left, its actor the daemon's session) goes under the scratch server's
// agent token, which holds neither the person scope nor legion-status, as a daemon under
// dispatch_token_file writes (refuseLegionStatusWrite in
// packages/envoy/internal/dispatch/api/legion_status_scope.go). `bun run dispatch:local` cannot
// give this answer: packages/dispatch/e2e/run-server.sh drops every inherited DISPATCH_ setting,
// this one among them (decision 12 of dispatch://INFRA-4730).
//
// It runs only by hand, and needs the Postgres LEGION_TEST_PG_DSN names:
//
//	go -C packages/daemon test -tags capture -count=1 -run '^TestCaptureStatusScopeRequired$' ./internal/daemon/
func TestCaptureStatusScopeRequired(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{legionStatusScope + "=on"}})
	key := createScratchDispatchIssue(t, d.base)
	// A person's credential holds the person scope, so Dispatch takes the label with the refusal on.
	var labelled scratchIssue
	dispatchCallAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+url.PathEscape(key), map[string]any{"labels": []string{"legion"}}, &labelled, asPerson)
	body, err := json.Marshal(map[string]any{
		"status":            "todo",
		"expected_sequence": labelled.LastSeq,
		"actor":             map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)},
	})
	if err != nil {
		t.Fatalf("encode the status write: %v", err)
	}
	response, raw, err := captureAnswer(d, http.MethodPatch, "/api/v1/issues/"+url.PathEscape(key), body, time.Minute, nil)
	if err != nil {
		t.Fatalf("write the status of %s: %v", key, err)
	}
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
		t.Fatalf("the status write of %s answered:\n%s\nwhose body is no JSON: %v", key, raw, err)
	}
	if response.StatusCode != http.StatusForbidden || refusal.Code != statusScopeCode {
		t.Fatalf("the status write of %s answered:\n%s\nwant 403 %s", key, raw, statusScopeCode)
	}
	t.Logf("PATCH %s status todo expected_sequence %d under the agent token: %d %s", key, labelled.LastSeq, response.StatusCode, refusal.Code)
	saveAnswer(t, "status_scope_required.http", raw)
}
