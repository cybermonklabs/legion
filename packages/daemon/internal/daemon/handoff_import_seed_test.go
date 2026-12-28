package daemon

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// importClaimForRouteCompletion retains a task import of the claim's issue whose one open run the
// live claim works, as the upgrade captures a running worker. A plain completion from that claim
// is then the report of its imported launch: the route stages it and answers 200.
func importClaimForRouteCompletion(t *testing.T, pool *store.Pool, held supervise.Claim) string {
	t.Helper()
	if held.Session == "" || held.Generation == 0 {
		t.Fatalf("the %s of %s has no session or process generation to import: %+v", held.Role, held.Issue, held)
	}
	attempt := uuid.NewSHA1(uuid.NameSpaceOID, []byte("route-import-attempt:"+string(held.Token))).String()
	run := store.LegacyTaskRun{Generation: 1, Task: "default", Kind: "step", Place: 1, Starts: 1,
		Claim: string(held.Token), Role: string(held.Role), State: "open"}
	run.Record.ID = attempt
	legacy, err := json.Marshal(store.LegacyTaskSource{
		Runs:   []store.LegacyTaskRun{run},
		Claims: []store.LegacyTaskClaim{{Token: string(held.Token), Session: held.Session, Generation: held.Generation}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := json.Marshal([]map[string]any{{"id": "retained", "generation": 1, "legacy_task": "default",
		"legacy_place": 1, "role": string(held.Role)}})
	if err != nil {
		t.Fatal(err)
	}
	importID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("route-import:"+held.Issue)).String()
	if _, err := pool.Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2::uuid, 1, $3::jsonb, $4::jsonb)`, held.Issue, importID, tasks, legacy); err != nil {
		t.Fatalf("retain the imported launch of %s's %s: %v", held.Issue, held.Role, err)
	}
	return attempt
}

type routeStagedReport struct {
	attempt string
	launch  int64
	session string
	facts   report.Facts
}

func routeStagedReports(t *testing.T, pool *store.Pool, issue string) []routeStagedReport {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select attempt::text, launch, session, facts from task_workflow_import_reports
		where issue = $1 order by attempt, launch`, issue)
	if err != nil {
		t.Fatalf("read the reports staged for %s: %v", issue, err)
	}
	defer rows.Close()
	var staged []routeStagedReport
	for rows.Next() {
		var kept routeStagedReport
		var facts []byte
		if err := rows.Scan(&kept.attempt, &kept.launch, &kept.session, &facts); err != nil {
			t.Fatalf("read a report staged for %s: %v", issue, err)
		}
		if err := json.Unmarshal(facts, &kept.facts); err != nil {
			t.Fatalf("decode a report staged for %s: %v", issue, err)
		}
		staged = append(staged, kept)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reports staged for %s: %v", issue, err)
	}
	return staged
}

func wantOneRouteStagedReport(t *testing.T, pool *store.Pool, held supervise.Claim, attempt string, want report.Facts) {
	t.Helper()
	staged := routeStagedReports(t, pool, held.Issue)
	if len(staged) != 1 || staged[0].attempt != attempt || staged[0].launch != int64(held.Generation) ||
		staged[0].session != held.Session || !staged[0].facts.SameAs(want) {
		t.Fatalf("the reports staged for %s = %+v, want the one report %+v of the %s's imported launch %s/%d in session %s",
			held.Issue, staged, want, held.Role, attempt, held.Generation, held.Session)
	}
}
