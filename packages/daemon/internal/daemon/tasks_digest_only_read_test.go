package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAnUpgradedDaemonJudgesAReadThatHoldsItsDigestAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		others bool
	}{
		{name: "the digest of the inputs the read found"},
		{name: "the digest of other inputs", others: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			st.Pool().UseProject("LEGION")
			git := fixturegit.Isolated(t, t.TempDir())
			repo := githubtest.GitRepository(t, "acme", "widgets", "main")
			work := repo.Commit(t, "main", map[string]string{"work.txt": "implementation\n"}, "implementation")
			git.Run(repo.Dir(), "git", "branch", "audit", work)
			review := repo.Commit(t, "audit", map[string]string{"review.txt": "attested input\n"}, "reviewed input")
			branch := claim.TaskBranch(ancestryImportIssue, "d")
			git.Run(repo.Dir(), "git", "branch", branch, review)
			head := repo.Commit(t, branch, map[string]string{"joined.txt": "joined work\n"}, "dependent work")
			seedAncestryImport(t, st, branch, work, review, head, false)

			exact := map[string]string{"a": work, "c": review}
			compared := maps.Clone(exact)
			if tc.others {
				compared["a"] = strings.Repeat("0", len(work))
			}
			encoded, err := json.Marshal(compared)
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
			saved := maps.Clone(exact)
			saved["head:d"], saved["read:d"] = head, digest
			writeInputs := func(inputs map[string]string) {
				t.Helper()
				tag, err := st.Pool().Exec(ctx, `update plan_tasks set joined_inputs = $2::jsonb
					where issue = $1 and generation = 1 and task = 'd'`, ancestryImportIssue, inputs)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("write the saved read of d: %s, %v", tag, err)
				}
			}
			readInputs := func() map[string]string {
				t.Helper()
				var inputs map[string]string
				if err := st.Pool().QueryRow(ctx, `select joined_inputs from plan_tasks
					where issue = $1 and generation = 1 and task = 'd'`, ancestryImportIssue).Scan(&inputs); err != nil {
					t.Fatalf("read the saved inputs of d: %v", err)
				}
				return inputs
			}
			writeInputs(saved)
			if got := readInputs(); !maps.Equal(got, saved) {
				t.Fatalf("the saved read is %v, want %v with no compared inputs", got, saved)
			}

			var requests atomic.Int32
			var imported atomic.Pointer[dispatch.TaskWorkflowImport]
			dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				route := req.Method + " " + req.URL.Path
				requests.Add(1)
				switch route {
				case "POST /api/v2/issues/" + ancestryImportIssue + "/workflow/prepared-pull-check":
					var proof dispatch.PreparedPullCheck
					if err := json.NewDecoder(req.Body).Decode(&proof); err != nil || proof.Repository != ancestryRepo ||
						proof.Branch != branch || proof.Head != head || !maps.Equal(proof.Inputs, exact) {
						t.Errorf("prepared pull check = %+v, %v, want %s at %s containing %v", proof, err, branch, head, exact)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					for _, source := range proof.Inputs {
						if out, err := git.Try(repo.Dir(), "git", "merge-base", "--is-ancestor", source, proof.Head); err != nil {
							t.Errorf("%s is not in the recorded head %s: %s (%v)", source, proof.Head, out, err)
							writeOutsideTaskTestJSON(t, w, dispatch.PreparedPullAnswer{Reason: "input_missing"})
							return
						}
					}
					writeOutsideTaskTestJSON(t, w, dispatch.PreparedPullAnswer{Reason: "prepared", PreparedPlacementSupported: true,
						Pull: &dispatch.PreparedPull{Repository: ancestryRepo, Number: ancestryPullNumber, Branch: branch, Head: head, Base: "main"}})
				case "PUT /api/v2/issues/" + ancestryImportIssue + "/workflow/import":
					var input dispatch.TaskWorkflowImport
					if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.Plan == nil {
						t.Errorf("read the import: %+v, %v", input, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					imported.Store(&input)
					writeOutsideTaskTestJSON(t, w, dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
				case "GET /api/v2/issues/" + ancestryImportIssue + "/workflow":
					input := imported.Load()
					if input == nil {
						t.Error("Dispatch readback preceded the import")
						w.WriteHeader(http.StatusNotFound)
						return
					}
					writeOutsideTaskTestJSON(t, w, importedWorkflowReadback(ancestryImportIssue, "LEGION", *input))
				default:
					t.Errorf("unexpected Dispatch request %s", route)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(dispatchServer.Close)
			runtime := func() *workflowRuntime {
				return &workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(dispatchServer.URL, api.DaemonAPIVersion(), nil), engine: new(workflow.Engine)}
			}
			if err := runtime().prepareTaskWorkflow(ctx, ancestryImportIssue); err == nil ||
				err.Error() != "prepare retained task d of "+ancestryImportIssue+": stale_inputs" || requests.Load() != 0 {
				t.Fatalf("a digest without compared inputs = %v, %d requests, want stale_inputs before any request", err, requests.Load())
			}
			if row, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), ancestryImportIssue); err != nil || row.Payload != nil || row.Imported {
				t.Fatalf("the digest-only read stored an import: %+v (%v)", row, err)
			}
			if got := readInputs(); !maps.Equal(got, saved) {
				t.Fatalf("the refused read changed the saved inputs: %v, want %v", got, saved)
			}

			writeInputs(exact)
			if err := runtime().prepareTaskWorkflow(ctx, ancestryImportIssue); err != nil || requests.Load() != 3 {
				t.Fatalf("import after recording the exact inputs = %v, %d requests, want a proof, write and readback", err, requests.Load())
			}
			row, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), ancestryImportIssue)
			var recorded dispatch.TaskWorkflowImport
			if err != nil || !row.Imported || json.Unmarshal(row.Payload, &recorded) != nil {
				t.Fatalf("read the committed import: %+v (%v)", row, err)
			}
			dependent := selectedPreparedAttempt(&recorded, "d")
			want := []dispatch.WorkflowInput{{Attempt: ancestryWork}, {Attempt: ancestryReview}}
			if dependent == nil || dependent.PreparedPlacement == nil || dependent.PreparedPlacement.Revision != head ||
				len(dependent.Inputs) != len(want) || !slices.Contains(dependent.Inputs, want[0]) || !slices.Contains(dependent.Inputs, want[1]) {
				t.Fatalf("the committed dependent = %+v, want joined head %s and inputs %v", dependent, head, want)
			}
			if got := readInputs(); !maps.Equal(got, exact) {
				t.Fatalf("the committed import changed the proved inputs: %v, want %v", got, exact)
			}
			if err := runtime().prepareTaskWorkflow(ctx, ancestryImportIssue); err != nil || requests.Load() != 3 {
				t.Fatalf("reopening the committed import = %v, %d requests, want no repeated proof", err, requests.Load())
			}
		})
	}
}
