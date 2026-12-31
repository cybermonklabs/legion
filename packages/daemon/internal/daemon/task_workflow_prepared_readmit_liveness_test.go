package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// INFRA-9487 liveness probe (scratch, not for merge). A native task-workflow import is staged and
// still unsealed at generation 1 of a carried child (LEGION-208 under the finished root LEGION-207),
// with a step that waits for its join, so the import reads a prepared basis. The child then moves to
// generation 2. The basis query reads the issue row at the staged generation
// (store/task_workflow_prepared_basis.go:24-26, :44-46), so the prediction is that every retry of
// prepareTaskWorkflow ends at keepPreparedTaskBranches (task_workflow_prepared_import.go:107) with
// ErrTaskWorkflowImportSourceChanged before any Dispatch request, and that nothing at runtime
// moves the staged row: the import stalls for good and stays owed.
func TestPreparedImportLivenessAcrossAReadmission(t *testing.T) {
	const root, issue, repo = "LEGION-207", "LEGION-208", "acme/widgets"
	const retries = 12
	inputHead, workHead, pullHead := strings.Repeat("a", 40), strings.Repeat("d", 40), strings.Repeat("b", 40)
	branch := claim.TaskBranch(issue, "d")
	handover := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		records := record.NewStore()
		engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
		admission := admit.New(records, engine, 2, "legion", quietLogger())
		applyFact(t, pool, "dispatch", "handover:"+issue,
			intake.Handover{Issue: issue, Tree: root, Generation: 1, Seq: 2, TodoMoveSeq: 2}, engine, admission)
	}
	bump := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		if tag, err := pool.Exec(t.Context(), `update issues set generation = generation + 1 where key = $1`, issue); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("bump the generation of %s as admit.go:1687 does: %v (%v)", issue, tag, err)
		}
	}
	for _, tc := range []struct {
		name    string
		readmit func(*testing.T, *store.Pool)
		seals   bool
	}{
		{name: "control_no_readmission_seals_and_reaches_Dispatch", seals: true},
		{name: "orphan_readmission_by_the_roots_handover", readmit: handover},
		{name: "generation_bump_alone", readmit: bump},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			st.Pool().UseProject("LEGION")
			seedPreparedTaskImport(t, st, issue, repo, branch, inputHead, workHead)
			// Make the staged issue a handed-over child of a finished root whose linger has ended.
			records := record.NewStore()
			lingerEnd := time.Now().UTC().Truncate(time.Second)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
					Tree: root, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A",
					LingerUntil: &lingerEnd, LastDispatchSeq: 1}, phase.Done); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, issue, root)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("moved %d rows of %s under %s", tag.RowsAffected(), issue, root)
				}
				return records.PutHandover(ctx, tx, record.Handover{Issue: issue, Tree: root, Generation: 1})
			}); err != nil {
				t.Fatalf("seed the finished root and its staged child: %v", err)
			}
			readIssue := func() (int64, string) {
				t.Helper()
				var generation int64
				var tree string
				if err := pool.QueryRow(ctx, `select generation, tree from issues where key = $1`, issue).Scan(&generation, &tree); err != nil {
					t.Fatalf("read %s: %v", issue, err)
				}
				return generation, tree
			}
			readImport := func() (int64, string, bool) {
				t.Helper()
				var generation int64
				var payload string
				var sealed bool
				if err := pool.QueryRow(ctx, `select generation, coalesce(payload::text, ''), imported_at is not null
					from task_workflow_imports where issue = $1`, issue).Scan(&generation, &payload, &sealed); err != nil {
					t.Fatalf("read the import row of %s: %v", issue, err)
				}
				return generation, payload, sealed
			}
			if generation, payload, sealed := readImport(); generation != 1 || payload != "" || sealed {
				t.Fatalf("staged import before the move = generation %d, payload %q, sealed %t; want an unsealed stage at 1", generation, payload, sealed)
			}
			if tc.readmit != nil {
				tc.readmit(t, pool)
			}
			issueGeneration, tree := readIssue()
			var carried int
			if err := pool.QueryRow(ctx, `select count(*) from plan_tasks where issue = $1 and generation = 2`, issue).Scan(&carried); err != nil {
				t.Fatalf("count the plan rows at generation 2: %v", err)
			}
			wantGeneration := int64(1)
			if tc.readmit != nil {
				wantGeneration = 2
			}
			if issueGeneration != wantGeneration {
				t.Fatalf("%s after the move = generation %d (tree %s); want %d", issue, issueGeneration, tree, wantGeneration)
			}
			stagedGeneration, _, _ := readImport()
			t.Logf("LIVENESS %s: before the import retries, %s stands at generation %d in tree %s with %d plan rows at 2; the import row stands at %d",
				tc.name, issue, issueGeneration, tree, carried, stagedGeneration)

			var mu sync.Mutex
			var proofs, posts, readbacks int
			var unexpected []string
			var snapshot dispatch.WorkflowSnapshot
			base := "/api/v2/issues/" + issue + "/workflow"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Path {
				case "POST " + base + "/prepared-pull-check":
					proofs++
					var check dispatch.PreparedPullCheck
					if err := json.NewDecoder(r.Body).Decode(&check); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					number := check.Number
					if number == 0 {
						number = 47
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(dispatch.PreparedPullAnswer{Reason: "prepared", PreparedPlacementSupported: true,
						Pull: &dispatch.PreparedPull{Repository: check.Repository, Branch: check.Branch, Number: number,
							Head: cmp.Or(check.Head, pullHead), Base: "main"}})
				case "PUT " + base + "/import":
					body, err := io.ReadAll(r.Body)
					var input dispatch.TaskWorkflowImport
					if err != nil || json.Unmarshal(body, &input) != nil || input.Plan == nil {
						http.Error(w, "invalid workflow import", http.StatusBadRequest)
						return
					}
					posts++
					snapshot = dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 1, Plan: &input.Plan.WorkflowPlan}
					for _, a := range input.Attempts {
						actual := dispatch.WorkflowAttempt{ID: a.ID, Task: a.Task, TeamRun: a.TeamRun, PlanID: input.Plan.ID, Current: a.Current,
							PreparedPlacement: a.PreparedPlacement, LegacyReviewID: a.LegacyReviewID}
						for _, launch := range a.Launches {
							actual.Launches = append(actual.Launches, launch.WorkflowLaunch)
						}
						if p := a.PreparedPlacement; p != nil {
							actual.Definition = dispatch.WorkflowTask{ID: a.Task, Repository: p.Repository, PullRequest: p.PullRequest}
						}
						snapshot.Attempts = append(snapshot.Attempts, actual)
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
				case "GET " + base:
					readbacks++
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(snapshot)
				default:
					unexpected = append(unexpected, r.Method+" "+r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), engine: new(workflow.Engine)}
			var errs []error
			for range retries {
				err := w.prepareTaskWorkflow(ctx, issue)
				errs = append(errs, err)
				if err == nil {
					break
				}
			}
			generation, payload, sealed := readImport()
			pending, pendingErr := st.PendingTaskWorkflowImports(ctx, "LEGION")
			mu.Lock()
			gotProofs, gotPosts, gotReadbacks, gotUnexpected := proofs, posts, readbacks, slices.Clone(unexpected)
			mu.Unlock()
			t.Logf("LIVENESS %s: %d attempts; first error %v; last error %v; Dispatch saw %d prepared-pull checks, %d import writes, %d readbacks, other %v; "+
				"import row generation %d, payload saved %t, sealed %t; still owed %t (%v)",
				tc.name, len(errs), errs[0], errs[len(errs)-1], gotProofs, gotPosts, gotReadbacks, gotUnexpected,
				generation, payload != "", sealed, slices.Contains(pending, issue), pendingErr)
			if tc.seals {
				if errs[len(errs)-1] != nil || !sealed || gotPosts != 1 || gotProofs != 1 {
					t.Fatalf("CONTROL BROKEN: with no readmission the import = %v after %d attempts, sealed %t, %d import writes, %d proofs; "+
						"want it sealed after one write to Dispatch", errs[len(errs)-1], len(errs), sealed, gotPosts, gotProofs)
				}
				return
			}
			if sealed || gotPosts != 0 || payload != "" {
				t.Fatalf("SEALED: after %s moved to generation %d the import staged at %d sealed %t, saved payload %t and reached Dispatch with %d import writes "+
					"(%d attempts, last error %v); the prediction was that it never seals",
					issue, issueGeneration, generation, sealed, payload != "", gotPosts, len(errs), errs[len(errs)-1])
			}
			if len(errs) != retries || gotProofs != 0 || gotReadbacks != 0 || len(gotUnexpected) != 0 {
				t.Fatalf("the stalled import made %d attempts, %d proofs, %d readbacks and other requests %v; want %d failed attempts and no Dispatch request",
					len(errs), gotProofs, gotReadbacks, gotUnexpected, retries)
			}
			for i, err := range errs {
				if !errors.Is(err, store.ErrTaskWorkflowImportSourceChanged) {
					t.Fatalf("attempt %d ended with %v; want ErrTaskWorkflowImportSourceChanged from the basis read at the staged generation", i+1, err)
				}
			}
			if generation != 1 || pendingErr != nil || !slices.Contains(pending, issue) {
				t.Fatalf("the stalled import row stands at generation %d, owed in %v (%v); want it left at 1 and still owed, so the roster offers it again",
					generation, pending, pendingErr)
			}
		})
	}
}
