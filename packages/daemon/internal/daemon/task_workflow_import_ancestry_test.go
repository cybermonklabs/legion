package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	ancestryImportIssue = "LEGION-208"
	ancestryImportID    = "97fa6285-f3ce-499d-875e-dc80b460dc4b"
	ancestryWork        = "736957ea-3ec2-4864-ad25-9db87f446923"
	ancestryReview      = "1023f123-f6ff-4b65-b29d-dfde5e2b4013"
	ancestryDependent   = "387dcac7-975f-4d21-a68f-a389830c927c"
	ancestryHandoff     = "71cdc7fa-331c-48d3-94e7-fc0f4e841380"
)

func TestTaskImportKeepsOnlyExactPositiveAncestry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		contains  bool
		ambiguous bool
		wantError string
	}{
		{name: "exact input reports are ancestors of the report that stands", contains: true},
		{name: "the current branch tip does not prove the older report", wantError: "does not contain"},
		{name: "two original attempts name the same source head", contains: true, ambiguous: true, wantError: "more than one imported attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			st, err := store.Open(t.Context(), pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			st.Pool().UseProject("LEGION")
			git := fixturegit.Isolated(t, t.TempDir())
			repo := githubtest.GitRepository(t, "acme", "widgets", "main")
			work := repo.Commit(t, "main", map[string]string{"input.txt": "from the original input\n"}, "original implementation")
			git.Run(repo.Dir(), "git", "branch", "audit", work)
			review := repo.Commit(t, "audit", map[string]string{"review.txt": "additional input confirmed by the reviewer\n"}, "reviewed input")
			git.Run(repo.Dir(), "git", "branch", "early", work)
			early := repo.Commit(t, "early", map[string]string{"dependent.txt": "the dependent's work\n"}, "dependent started early")
			mergedTree := git.Run(repo.Dir(), "git", "merge-tree", "--write-tree", early, review)
			merged := git.Run(repo.Dir(), "git", "commit-tree", mergedTree, "-p", early, "-p", review, "-m", "keep both exact inputs")
			git.Run(repo.Dir(), "git", "update-ref", "refs/heads/early", merged, early)
			head := early
			if tc.contains {
				head = merged
			}
			seedAncestryImport(t, st, work, review, head, tc.ambiguous)

			var compares atomic.Int64
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/compare/") {
					compares.Add(1)
				}
				if !repo.Handler(w, r) {
					githubtest.Unexpected(t, w, r)
				}
			}})
			type capturedImport struct {
				raw   []byte
				input dispatch.TaskWorkflowImport
			}
			imports := make(chan capturedImport, 2)
			var submitted atomic.Int64
			var accepted sync.Mutex
			var snapshot dispatch.WorkflowSnapshot
			dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+ancestryImportIssue+"/workflow" {
					// The import reads its accepted attempts back (69e05734a25); this answers with what the import sent.
					accepted.Lock()
					defer accepted.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(snapshot)
					return
				}
				if req.Method != http.MethodPut || req.URL.Path != "/api/v2/issues/"+ancestryImportIssue+"/workflow/import" {
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				raw, err := io.ReadAll(req.Body)
				var input dispatch.TaskWorkflowImport
				if err != nil {
					t.Errorf("read the import: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if err := json.Unmarshal(raw, &input); err != nil || input.Plan == nil {
					t.Errorf("unexpected import: %+v, %v", input, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				imports <- capturedImport{raw: raw, input: input}
				accepted.Lock()
				snapshot = dispatch.WorkflowSnapshot{Issue: ancestryImportIssue, Project: "LEGION", Revision: 1, Plan: &input.Plan.WorkflowPlan}
				for _, a := range input.Attempts {
					actual := dispatch.WorkflowAttempt{
						ID: a.ID, Task: a.Task, TeamRun: a.TeamRun, PlanID: input.Plan.ID, Current: a.Current,
						PreparedPlacement: a.PreparedPlacement, LegacyReviewID: a.LegacyReviewID,
					}
					for _, launch := range a.Launches {
						actual.Launches = append(actual.Launches, launch.WorkflowLaunch)
					}
					snapshot.Attempts = append(snapshot.Attempts, actual)
				}
				accepted.Unlock()
				if submitted.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
			}))
			t.Cleanup(dispatchServer.Close)
			w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(dispatchServer.URL, api.DaemonAPIVersion(), nil),
				engine: new(workflow.Engine), outbox: &outbox{tokens: roleTokens{}, githubAPI: github}}
			err = w.prepareTaskWorkflow(t.Context(), ancestryImportIssue)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || len(imports) != 0 {
					t.Fatalf("import with unresolved ancestry = %v, %d Dispatch writes, want error containing %q and no write", err, len(imports), tc.wantError)
				}
				if !tc.ambiguous && compares.Load() == 0 {
					t.Fatal("the negative case never compared the reported head")
				}
				stage, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), ancestryImportIssue)
				if err != nil || stage.Payload != nil || stage.Imported {
					t.Fatalf("unresolved import froze a payload: %+v, %v", stage, err)
				}
				return
			}
			if err == nil || len(imports) != 1 || compares.Load() != 2 {
				t.Fatalf("lost import reply = %v, %d writes, %d directional comparisons; want one import and two comparisons", err, len(imports), compares.Load())
			}
			first := <-imports
			frozen, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), ancestryImportIssue)
			if err != nil || frozen.Imported || len(frozen.Payload) == 0 {
				t.Fatalf("ancestry proof did not freeze before awaiting import reply: %+v, %v", frozen, err)
			}
			dependent := findImportAttempt(first.input.Attempts, ancestryDependent)
			want := []dispatch.WorkflowInput{{Attempt: ancestryReview}, {Attempt: ancestryWork}}
			if dependent == nil || dependent.Report == nil || dependent.Report.Commit != head || dependent.Report.HandoffID != ancestryHandoff ||
				dependent.Decision != "pass" || len(dependent.Inputs) != len(want) ||
				!slices.Contains(dependent.Inputs, want[0]) || !slices.Contains(dependent.Inputs, want[1]) {
				t.Fatalf("imported dependent = %+v, want the original report and decision with exact inputs %+v", dependent, want)
			}
			if err := w.prepareTaskWorkflow(t.Context(), ancestryImportIssue); err != nil || len(imports) != 1 || compares.Load() != 2 {
				t.Fatalf("retry reinterpreted frozen evidence: %v, %d additional writes, %d comparisons", err, len(imports), compares.Load())
			}
			if again := <-imports; !bytes.Equal(again.raw, first.raw) {
				t.Fatalf("retry sent different proof: %s, want %s", again.raw, first.raw)
			}
			if err := w.prepareTaskWorkflow(t.Context(), ancestryImportIssue); err != nil || len(imports) != 0 || compares.Load() != 2 {
				t.Fatalf("committed import ran again: %v, %d additional writes, %d comparisons", err, len(imports), compares.Load())
			}
		})
	}
}

func seedAncestryImport(t *testing.T, st *store.Store, work, review, held string, ambiguous bool) {
	t.Helper()
	started := time.Now().UTC()
	runs := []map[string]any{
		ancestryImportRun("a", "implementer", ancestryWork, work, 4, 1, started),
		ancestryImportRun("d", "implementer", ancestryDependent, held, 8, 1, started.Add(time.Second)),
		ancestryImportRun("c", "reviewer", ancestryReview, review, 7, 1, started.Add(2*time.Second)),
	}
	runs[1]["record"].(map[string]any)["report"] = ancestryHandoff
	if ambiguous {
		runs = append(runs, ancestryImportRun("a", "implementer", "fa7e4dd8-cfd2-4c56-a082-410fe284cfb2", work, 5, 2, started.Add(3*time.Second)))
	}
	tasks := []map[string]any{
		{"task": "a", "generation": 1, "block_id": "block-a", "state": "done", "does_not_merge": true, "running_kind": "step", "position": 1, "passed_head": work, "joined_head": work},
		{"task": "c", "generation": 1, "block_id": "block-c", "state": "done", "does_not_merge": true, "running_kind": "step", "position": 1, "passed_head": review, "joined_head": review, "needs": []string{"a"}},
		{"task": "d", "generation": 1, "block_id": "block-d", "state": "passed", "does_not_merge": true, "running_kind": "step", "position": 1, "joined_head": held, "passed_head": held, "join_attempt": 2, "needs": []string{"a"}},
	}
	steps := []map[string]any{
		{"task": "a", "generation": 1, "position": 1, "role": "implementer", "type": "implementation"},
		{"task": "c", "generation": 1, "position": 1, "role": "reviewer", "type": "review"},
		{"task": "d", "generation": 1, "position": 1, "role": "implementer", "type": "implementation"},
	}
	definitions := []map[string]any{
		{"id": "a", "role": "implementer", "type": "implementation", "generation": 1, "legacy_task": "a", "legacy_place": 1, "needs": []string{}, "merges": false},
		{"id": "c", "role": "reviewer", "type": "review", "generation": 1, "legacy_task": "c", "legacy_place": 1, "needs": []string{"a"}, "attests": []string{"a"}, "merges": false},
		{"id": "d", "role": "implementer", "type": "implementation", "generation": 1, "legacy_task": "d", "legacy_place": 1, "needs": []string{"a"}, "merges": false},
	}
	legacy, err := json.Marshal(map[string]any{
		"issue": map[string]any{"repo": "acme/widgets", "github_repo": "acme/widgets"},
		"tasks": tasks,
		"steps": steps,
		"runs":  runs,
		"attestations": []map[string]any{
			{"generation": 1, "task": "a", "attester": "c", "position": 1, "entry": 7, "source_head": work, "read_head": review,
				"task_block_id": "block-a", "attester_block_id": "block-c", "step_id": ancestryReview, "verdict": "pass"},
		},
		"outbox": []map[string]any{
			{"id": 19, "kind": "task_attestation_read", "issue": ancestryImportIssue, "payload": map[string]any{
				"generation": 1, "task": "d", "attempt": 2, "attestationPosition": 1, "attestationEntry": 8,
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(t.Context(), `
		insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'A workflow with a retained ancestry read', 'testing', 1, 'in_progress', 'A', 1)`, ancestryImportIssue); err != nil {
		t.Fatalf("seed the surviving issue: %v", err)
	}
	if _, err := st.Pool().Exec(t.Context(), `
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2::uuid, 1, $3::jsonb, $4::jsonb)`, ancestryImportIssue, ancestryImportID, definitions, legacy); err != nil {
		t.Fatalf("seed the legacy import snapshot: %v", err)
	}
}

func ancestryImportRun(task, role, attempt, head string, entry, starts int, at time.Time) map[string]any {
	return map[string]any{"generation": 1, "task": task, "kind": "step", "place": 1, "starts": starts, "entry": entry,
		"role": role, "claim": "legion-legion-legion-208-" + task, "branch": "early", "run": "ended", "started_at": at, "end_commit": head,
		"record": map[string]any{"id": attempt, "result": "passed", "session": "session-" + task, "endCommit": head}}
}
