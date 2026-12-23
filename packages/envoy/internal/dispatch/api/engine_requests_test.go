package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func newWorkLedgerRig(t *testing.T) (*brokerTokenRig, *brokerCaller, string, int64) {
	t.Helper()
	return newWorkLedgerRigOn(t, testServerOptions{})
}

func newWorkLedgerRigOn(t *testing.T, options testServerOptions) (*brokerTokenRig, *brokerCaller, string, int64) {
	t.Helper()
	rig := newBrokerTokenRigOn(t, options)
	key := createTestIssue(t, rig.handler, "WORK", "Engine work")
	caller := newBrokerCaller(t)
	for _, session := range []string{"architect", "worker"} {
		token := liveNamedToken(caller.jkt)
		token.Session, token.Projects = session, []string{"WORK"}
		rig.broker.Says(session, token)
	}
	var revision int64
	if err := rig.database.Pool.QueryRow(t.Context(), `update issues set mode = 'a2',
		claimed_by = '{"kind":"session","id":"architect"}', claimed_at = now()
		where key = $1 returning last_seq`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return rig, caller, key, revision
}

func workLedgerBody(revision int64) map[string]any {
	return map[string]any{
		"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1,
		"expected_revision": revision, "authority_epoch": 1, "expected_record_revision": 0,
		"obligation_ids": []string{}, "defer": []any{}, "actions": []any{},
	}
}

func TestEngineDecisionFencesHaveSuccessTwins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ reason, who, field string }{
		{"not_custodian", "worker", ""},
		{"run_epoch_stale", "architect", "run_epoch"},
		{"mode_epoch_stale", "architect", "mode_epoch"},
		{"record_revision_moved", "architect", "expected_record_revision"},
	} {
		t.Run(row.reason, func(t *testing.T) {
			rig, caller, key, revision := newWorkLedgerRig(t)
			path := "/api/v2/issues/" + key + "/work-record/decisions"
			bad := workLedgerBody(revision)
			if row.field != "" {
				bad[row.field] = 2
			}
			refused := rig.serve(caller.presenting(t, http.MethodPost, path, row.who, bad))
			var answer engineevent.EngineHTTPAnswer
			if err := json.Unmarshal(refused.Body.Bytes(), &answer); err != nil || answer.Answer != "refused" || answer.Reason == nil || *answer.Reason != row.reason {
				t.Fatalf("want %s; status=%d body=%s", row.reason, refused.Code, refused.Body)
			}
			var stored int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from engine_requests where request_id=$1 and reason=$2`,
				bad["request_id"], row.reason).Scan(&stored); err != nil || stored != 1 {
				t.Fatalf("refusal not durable: %d, %v", stored, err)
			}
			good := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", workLedgerBody(revision)))
			if err := json.Unmarshal(good.Body.Bytes(), &answer); good.Code != http.StatusOK || err != nil || answer.Answer != "committed" {
				t.Fatalf("current holder: status=%d body=%s", good.Code, good.Body)
			}
		})
	}
}

func TestADecisionCommitsOnceAndItsActionsKeepTheirIDsAcrossARetry(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key + "/work-record/decisions"
	body := workLedgerBody(revision)
	body["actions"] = []any{map[string]any{
		"action_id": uuid.NewString(), "kind": "session_request", "task_id": "implementation",
		"role": "implementer", "model": nil, "work_label": "Build", "agent_key": nil,
		"brief": "Private launch brief", "inputs": []string{},
		"checkout": map[string]any{"repo": "test/example", "ref": "main", "commit": nil, "base": nil, "copy_key": "shared", "pod_key": "isolated"},
	}}
	bad := workLedgerBody(revision)
	bad["actions"] = body["actions"]
	early := rig.serve(caller.presenting(t, http.MethodPost, path, "worker", bad))
	if early.Code != http.StatusForbidden {
		t.Fatalf("worker submitted holder's body: status=%d body=%s", early.Code, early.Body)
	}
	first := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", body))
	if first.Code != http.StatusOK {
		t.Fatalf("first decision: status=%d body=%s", first.Code, first.Body)
	}
	retry := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", body))
	var a engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(first.Body.Bytes(), &a); err != nil || a.Answer != "committed" {
		t.Fatalf("first answer: %s", first.Body)
	}
	if retry.Code != http.StatusOK || retry.Body.String() != first.Body.String() {
		t.Fatalf("retry status=%d body=%s; first=%s", retry.Code, retry.Body, first.Body)
	}
	foreign := rig.serve(caller.presenting(t, http.MethodPost, path, "worker", body))
	if foreign.Code == http.StatusOK {
		t.Fatalf("other session received a replay: %s", foreign.Body)
	}
	body["actions"] = []any{}
	changed := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", body))
	if err := json.Unmarshal(changed.Body.Bytes(), &a); changed.Code != http.StatusConflict || err != nil ||
		a.Reason == nil || *a.Reason != "request_id_reused" {
		t.Fatalf("different payload did not get request_id_reused: %s", changed.Body)
	}
	var actions, requests, answers, facts int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from work_actions where issue_key = $1),
		(select count(*) from work_session_requests where issue_key = $1),
		(select count(*) from engine_requests where issue_key = $1),
		(select count(*) from events where issue_key = $1 and type = 'request.answered')`, key).Scan(&actions, &requests, &answers, &facts); err != nil {
		t.Fatal(err)
	}
	if actions != 1 || requests != 1 || answers != 2 || facts != 2 {
		t.Fatalf("actions=%d requests=%d answers=%d answer facts=%d, want one action and two durable answers", actions, requests, answers, facts)
	}
}
