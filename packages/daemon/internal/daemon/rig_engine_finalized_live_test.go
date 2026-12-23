//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("finalized", testEngineFinalized) }

func testEngineFinalized(t *testing.T) {
	r := startEngineContract(t)
	github := newDoneByChecksGitHub(t)
	d := r.startDispatchWithGitHub(github.url)
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base, "legion")
	dispatchCall(t, d.base, http.MethodPut, "/api/v1/projects/LEGION/default-repository", map[string]any{"repo": liveRepo}, nil)
	dispatchCall(t, d.base, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, nil)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set mode='a2',status='in_progress' where key=$1`, key); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key
	dispatchCall(t, d.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "backlog"}, nil)
	var parkedEpoch int64
	if err := db.QueryRow(t.Context(), `select run_epoch from issues where key=$1 and status='backlog'`, key).Scan(&parkedEpoch); err != nil || parkedEpoch != 2 {
		t.Fatalf("issue did not stop at epoch 2: epoch=%d err=%v", parkedEpoch, err)
	}
	rows := []struct {
		number            int
		base, head, merge string
		protected         bool
	}{
		{41, "main", strings.Repeat("1", 40), strings.Repeat("2", 40), true},
		{42, "infra-x/branch", strings.Repeat("3", 40), strings.Repeat("4", 40), false},
	}
	issueSubject := "notifications.dispatch.issue.LEGION." + key + ".pull_request.finalized"
	publish := func(number int, action string) {
		t.Helper()
		pull, ok := github.pullRequest(number)
		if !ok {
			t.Fatalf("missing fixture PR %d", number)
		}
		subject, payload := rigPullEvent(t, pull.rigGitHubPull, key+" original work", key, action)
		publishEnvelopeOn(t, r.nats.js, subject, "github", fmt.Sprintf("e6-finalized-%d-%s", number, action), payload)
	}
	for _, row := range rows {
		github.openOn(row.number, fmt.Sprintf("engine-finalized/%d", row.number), row.head, row.base)
		publish(row.number, "opened")
		github.merge(row.number, row.merge)
		publish(row.number, "closed")
		var eventID string
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "finalized pull request", func() bool {
			return db.QueryRow(t.Context(), `select payload->>'event_id' from events where issue_key=$1 and type='pull_request.finalized'
				and (payload->'payload'->>'number')::bigint=$2 and payload->'payload'->>'outcome'='merged'`, key, row.number).Scan(&eventID) == nil
		})
		observed := tap.await(issueSubject, eventID)
		if observed.EventID != eventID {
			t.Fatalf("finalized PR %d was not published", row.number)
		}
	}
	dispatchCall(t, d.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "todo"}, nil)
	status, wire := dispatchAnswerWith(t, d.base, http.MethodGet, path+"/work-record", nil, r.token("runtime", "LEGION"))
	var record engineevent.EngineWorkRecord
	if err := json.Unmarshal(wire, &record); status != http.StatusOK || err != nil || record.RunEpoch != 2 || len(record.Finalized) != 2 {
		t.Fatalf("retained finalizations: HTTP %d %s (%v)", status, wire, err)
	}
	for i, row := range rows {
		item := record.Finalized[i]
		if item.Number != int64(row.number) || item.BaseRef == nil || *item.BaseRef != row.base || item.ProtectedBase == nil ||
			*item.ProtectedBase != row.protected || item.MergedCommit == nil || *item.MergedCommit != row.merge || item.ObligationID == nil {
			t.Fatalf("incorrect retained merge for PR %d: %+v", row.number, item)
		}
	}
}
