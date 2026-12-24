package api

import (
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestE1AgentsDeliveryOrderControl(t *testing.T) {
	rig, caller, key, revision := newWorkLedgerRig(t)
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `update projects set default_repo='acme/widgets' where key='WORK'`); err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	path := "/api/v2/issues/" + key + "/work-record"
	bind := func(current int) {
		set := deliverySetWire(revision, "repository")
		set["expected_record_revision"] = current
		set["pull_requests"] = []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: 31, TaskID: "ship", CarrierIssue: key}}
		requireTaken(t, "bind delivery", rig.serve(caller.presenting(t, http.MethodPut, path+"/delivery-set", "architect", set)), http.StatusOK)
	}
	request := func(current int, role string) {
		body := workLedgerBody(revision)
		body["expected_record_revision"] = current
		body["actions"] = []any{map[string]any{
			"action_id": uuid.NewString(), "kind": "session_request", "task_id": "ship",
			"role": role, "model": nil, "work_label": "Continue work", "agent_key": nil,
			"brief": "Continue the delivery.", "inputs": []string{},
			"checkout": map[string]any{"repo": repo, "ref": "main", "commit": nil, "base": nil, "copy_key": nil, "pod_key": nil},
		}}
		requireTaken(t, "request "+role, rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", body)), http.StatusOK)
	}
	if os.Getenv("E1_TEST_BIND_FIRST") == "1" {
		bind(0)
		request(1, "retro")
		request(2, "merger")
	} else {
		request(0, "retro")
		request(1, "merger")
		bind(2)
	}
	var bound int64
	var invalidated *int64
	if err := rig.database.Pool.QueryRow(ctx, `select record_revision,invalidated_at_revision from work_delivery_sets where issue_key=$1`, key).Scan(&bound, &invalidated); err != nil {
		t.Fatal(err)
	}
	if invalidated != nil {
		t.Fatalf("delivery bound at revision %d became obsolete at revision %d", bound, *invalidated)
	}
	if bound != 3 {
		t.Fatalf("delivery bound at revision %d, want revision 3 after both requests", bound)
	}
}
