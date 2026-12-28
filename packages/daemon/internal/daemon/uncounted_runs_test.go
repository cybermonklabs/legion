package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	predecessorRunIssue   = "LEGION-209"
	predecessorRunID      = "33329ee8-44d4-43cb-93f9-fa5122f3942e"
	predecessorRunClaim   = claim.Token("legion-legion-legion-209-planner")
	predecessorRunSession = "session-predecessor-planner"
)

func TestABootOpensTheRunTheReleaseBeforeStartedSoItsAgentsCompletionWaitsForItsStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		starts int
	}{
		{name: "the release recorded a counted run", starts: 1},
		{name: "the release left an uncounted open entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, _ := seedPredecessorRunImport(t, tc.starts)
			ctx := t.Context()
			stage, err := store.ReadTaskWorkflowImport(ctx, pool, predecessorRunIssue)
			if err != nil || stage.ID == "" || stage.Imported {
				t.Fatalf("read the staged predecessor run: %+v, %v", stage, err)
			}
			var source legacyTaskWorkflow
			if err := json.Unmarshal(stage.Legacy, &source); err != nil || len(source.Runs) != 1 {
				t.Fatalf("read the old entry, including uncounted entries: %+v, %v", source.Runs, err)
			}
			if run := source.Runs[0]; run.ID(predecessorRunIssue) != predecessorRunID || run.Starts != int64(tc.starts) || run.State != "open" {
				t.Fatalf("staged entry = %+v, want the predecessor's open entry with count %d", run, tc.starts)
			}
			facts := report.Facts{Summary: "The predecessor finished planning.", Body: "{}"}
			matched, err := store.StageLegacyTaskWorkflowReport(ctx, pool, predecessorRunIssue, predecessorRunClaim, predecessorRunSession, 3, facts)
			if err != nil || matched != (tc.starts > 0) {
				t.Fatalf("retain predecessor report at count %d = %t, %v", tc.starts, matched, err)
			}
			queued, err := store.ReadTaskWorkflowReports(ctx, pool, predecessorRunIssue)
			if err != nil || len(queued) != tc.starts {
				t.Fatalf("the retained reports at count %d = %+v, %v", tc.starts, queued, err)
			}
			if matched {
				got := queued[0]
				if got.Attempt != predecessorRunID || got.Launch != 3 || got.Session != predecessorRunSession || !got.Facts.SameAs(facts) {
					t.Fatalf("retained predecessor report lost its run, launch, session or content: %+v", got)
				}
			}
		})
	}
}

func TestABootThatRunsAgainCountsNothingAgain(t *testing.T) {
	t.Parallel()
	pool, at := seedPredecessorRunImport(t, 1)
	var mu sync.Mutex
	var held dispatch.WorkflowSnapshot
	var writes, readbacks atomic.Int32
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+predecessorRunIssue+"/workflow" {
			readbacks.Add(1)
			if held.Plan == nil {
				t.Error("workflow readback preceded the import")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(held)
			return
		}
		if req.Method != http.MethodPut || req.URL.Path != "/api/v2/issues/"+predecessorRunIssue+"/workflow/import" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input dispatch.TaskWorkflowImport
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.Plan == nil {
			t.Errorf("import did not carry the prior plan: %+v, %v", input, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if writes.Add(1) == 1 {
			held = importedWorkflowReadback(predecessorRunIssue, "LEGION", input)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
	}))
	t.Cleanup(board.Close)
	prepare := func() store.TaskWorkflowImportStage {
		t.Helper()
		w := workflowRuntime{pool: pool, dispatch: dispatch.New(board.URL, api.DaemonAPIVersion(), nil), outbox: &outbox{},
			engine: new(workflow.Engine), dispatchProject: "LEGION"}
		if err := w.prepareTaskWorkflow(t.Context(), predecessorRunIssue); err != nil {
			t.Fatalf("prepare predecessor import: %v", err)
		}
		stage, err := store.ReadTaskWorkflowImport(t.Context(), pool, predecessorRunIssue)
		if err != nil || !stage.Imported || len(stage.Payload) == 0 {
			t.Fatalf("the accepted import did not settle: %+v, %v", stage, err)
		}
		return stage
	}
	first := prepare()
	if readbacks.Load() != 1 {
		t.Fatalf("the first boot read the imported workflow %d times, want one read", readbacks.Load())
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(first.Payload, &input); err != nil || len(input.Attempts) != 1 {
		t.Fatalf("the imported planner's attempts are %+v, %v, want one original run", input.Attempts, err)
	}
	got := input.Attempts[0]
	if got.ID != predecessorRunID || !got.Current || got.StartedAt == nil || !got.StartedAt.Equal(at) || got.Report != nil ||
		len(got.Launches) != 1 || got.Launches[0].Session != predecessorRunSession || got.Launches[0].Agent != string(predecessorRunClaim) || got.Launches[0].Number != 3 {
		t.Fatalf("the imported planner lost its exact open run or original launch: %+v", got)
	}
	if again := prepare(); writes.Load() != 1 || !bytes.Equal(again.Payload, first.Payload) {
		t.Fatalf("recovery wrote %d imports or changed the stored payload: first %s, second %s", writes.Load(), first.Payload, again.Payload)
	}
	if readbacks.Load() != 1 {
		t.Fatalf("the repeated boot read the imported workflow again: %d total reads", readbacks.Load())
	}
}

func seedPredecessorRunImport(t *testing.T, starts int) (*store.Pool, time.Time) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(t.Context(), `
		insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Planning at the previous release', 'planning', 1, 'in_progress', 'A', 1)`, predecessorRunIssue); err != nil {
		t.Fatalf("seed the predecessor's issue: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', '4c54696b-24bb-44ac-94ae-aeeb4b55da4f', 1,
		  '[{"id":"default","role":"planner","generation":1,"legacy_task":"default","legacy_place":1,"merges":false}]',
		  jsonb_build_object(
		    'claims', jsonb_build_array(jsonb_build_object('token', $2::text, 'session', $3::text, 'generation', 3)),
		    'runs', jsonb_build_array(jsonb_build_object('task', 'default', 'kind', 'step', 'place', 1,
		      'starts', $4::int, 'generation', 1, 'run', 'open', 'role', 'planner', 'claim', $2::text,
		      'started_at', $5::timestamptz, 'record', jsonb_build_object('id', $6::text)))));
	`, predecessorRunIssue, predecessorRunClaim, predecessorRunSession, starts, at, predecessorRunID); err != nil {
		t.Fatalf("seed the predecessor's stored proof: %v", err)
	}
	return pool, at
}
