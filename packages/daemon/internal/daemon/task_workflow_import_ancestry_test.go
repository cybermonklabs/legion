package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
	ancestryLaterWork   = "fa7e4dd8-cfd2-4c56-a082-410fe284cfb2"
	ancestryRepo        = "acme/widgets"
	ancestryPullNumber  = 47
)

func TestTaskImportKeepsOnlyExactPositiveAncestry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		contains  bool
		repeated  bool
		wantError string
	}{
		{name: "exact input reports are ancestors of the report that stands", contains: true},
		{name: "the current branch tip does not prove the older report", wantError: "input_missing"},
		{name: "two original attempts name the same source head", contains: true, repeated: true},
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
			branch := claim.TaskBranch(ancestryImportIssue, "d")
			git.Run(repo.Dir(), "git", "branch", branch, work)
			early := repo.Commit(t, branch, map[string]string{"dependent.txt": "the dependent's work\n"}, "dependent started early")
			mergedTree := git.Run(repo.Dir(), "git", "merge-tree", "--write-tree", early, review)
			merged := git.Run(repo.Dir(), "git", "commit-tree", mergedTree, "-p", early, "-p", review, "-m", "keep both exact inputs")
			git.Run(repo.Dir(), "git", "update-ref", "refs/heads/"+branch, merged, early)
			head := early
			if tc.contains {
				head = merged
			}
			seedAncestryImport(t, st, branch, work, review, head, tc.repeated)

			wantHeads := map[string]string{"a": work, "c": review}
			type capturedImport struct {
				raw   []byte
				input dispatch.TaskWorkflowImport
			}
			var mu sync.Mutex
			var imports []capturedImport
			var proofs, reads int
			var held dispatch.WorkflowSnapshot
			observed := func() ([]capturedImport, int, int) {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(imports), proofs, reads
			}
			dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch req.Method + " " + req.URL.Path {
				case "POST /api/v2/issues/" + ancestryImportIssue + "/workflow/prepared-pull-check":
					proofs++
					proof, err := readPreparedPullCheck(req.Body)
					if err != nil || proof.Repository != ancestryRepo ||
						proof.Branch != branch || proof.Head != head || proof.Task != "d" || proof.Generation != 1 || proof.Attempt != 2 ||
						proof.Number != 0 || !maps.Equal(proof.Inputs, wantHeads) {
						t.Errorf("Dispatch did not receive the exact saved join and inputs: %+v, %v, want branch %s, head %s and inputs %v", proof, err, branch, head, wantHeads)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					for _, source := range []string{proof.Inputs["a"], proof.Inputs["c"]} {
						base, err := git.Try(repo.Dir(), "git", "merge-base", proof.Head, source)
						if err != nil {
							t.Errorf("read the merge base of %s and %s: %v (%s)", proof.Head, source, err, base)
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						if strings.TrimSpace(base) != source {
							writeOutsideTaskTestJSON(t, w, dispatch.PreparedPullAnswer{Reason: "input_missing"})
							return
						}
					}
					writeOutsideTaskTestJSON(t, w, dispatch.PreparedPullAnswer{
						Reason: "prepared", PreparedPlacementSupported: true,
						Pull: &dispatch.PreparedPull{Repository: ancestryRepo, Branch: branch, Number: ancestryPullNumber, Head: head, BaseRef: "main"},
					})
				case "PUT /api/v2/issues/" + ancestryImportIssue + "/workflow/import":
					raw, readErr := io.ReadAll(req.Body)
					var input dispatch.TaskWorkflowImport
					if readErr != nil {
						t.Errorf("read the import: %v", readErr)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if err := json.Unmarshal(raw, &input); err != nil || input.ID != ancestryImportID || input.Plan == nil {
						t.Errorf("unexpected import: %+v, %v", input, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					imports = append(imports, capturedImport{raw: raw, input: input})
					if len(imports) == 1 {
						held = importedWorkflowReadback(ancestryImportIssue, "LEGION", input)
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					writeOutsideTaskTestJSON(t, w, dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
				case "GET /api/v2/issues/" + ancestryImportIssue + "/workflow":
					reads++
					if held.Plan == nil {
						t.Error("workflow readback preceded the import")
						w.WriteHeader(http.StatusNotFound)
						return
					}
					writeOutsideTaskTestJSON(t, w, held)
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(dispatchServer.Close)
			w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(dispatchServer.URL, api.DaemonAPIVersion(), nil),
				engine: new(workflow.Engine)}
			err = w.prepareTaskWorkflow(t.Context(), ancestryImportIssue)
			sent, checked, readbacks := observed()
			if tc.wantError != "" {
				if err == nil || err.Error() != "prepare retained task d of "+ancestryImportIssue+": "+tc.wantError ||
					len(sent) != 0 || checked != 1 || readbacks != 0 {
					t.Fatalf("unresolved ancestry = %v, %d import writes, %d proofs and %d workflow reads; want %s, one proof and no import",
						err, len(sent), checked, readbacks, tc.wantError)
				}
				stage, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), ancestryImportIssue)
				if err != nil || stage.Payload != nil || stage.Imported {
					t.Fatalf("unresolved import froze a payload: %+v, %v", stage, err)
				}
				return
			}
			if err == nil || len(sent) != 1 || checked != 1 || readbacks != 0 {
				t.Fatalf("lost import reply = %v, %d import writes, %d proofs and %d workflow reads; want one proof and one import",
					err, len(sent), checked, readbacks)
			}
			first := sent[0]
			frozen, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), ancestryImportIssue)
			if err != nil || frozen.Imported || len(frozen.Payload) == 0 {
				t.Fatalf("ancestry proof did not freeze before awaiting import reply: %+v, %v", frozen, err)
			}
			dependent := findImportAttempt(first.input.Attempts, ancestryDependent)
			earlier := []dispatch.WorkflowInput{{Attempt: ancestryWork}}
			if dependent == nil || dependent.Current || dependent.Report == nil || dependent.Report.Commit != head ||
				dependent.Report.HandoffID != ancestryHandoff || dependent.Decision != "pass" || !slices.Equal(dependent.Inputs, earlier) {
				t.Fatalf("earlier dependent = %+v, want original report and decision with exact inputs %v", dependent, earlier)
			}
			reviewer := findImportAttempt(first.input.Attempts, ancestryReview)
			if reviewer == nil || reviewer.Report == nil || reviewer.Report.Commit != review ||
				!slices.Equal(reviewer.Inputs, []dispatch.WorkflowInput{{Attempt: ancestryWork, Attests: true}}) {
				t.Fatalf("earlier review = %+v, want the review at %s attesting the original implementation", reviewer, review)
			}
			workAttempt := ancestryWork
			if tc.repeated {
				workAttempt = ancestryLaterWork
				original := findImportAttempt(first.input.Attempts, ancestryWork)
				current := findImportAttempt(first.input.Attempts, ancestryLaterWork)
				if original == nil || original.Current || original.Report == nil || original.Report.Commit != work ||
					current == nil || !current.Current || current.Previous != ancestryWork || current.Report == nil || current.Report.Commit != work {
					t.Fatalf("same-head work attempts = %+v and %+v, want both identities and the later one current", original, current)
				}
			}
			prepared := selectedPreparedAttempt(&first.input, "d")
			want := []dispatch.WorkflowInput{{Attempt: ancestryReview}, {Attempt: workAttempt}}
			placement := report.Placement{Workspace: "issue", PlaceKey: ancestryImportIssue, Repository: ancestryRepo, Revision: head, PullRequest: ancestryPullNumber}
			if prepared == nil || prepared.ID == ancestryDependent || prepared.Previous != ancestryDependent || prepared.Report != nil ||
				len(prepared.Launches) != 0 || prepared.PreparedPlacement == nil || *prepared.PreparedPlacement != placement ||
				len(prepared.Inputs) != len(want) || !slices.Contains(prepared.Inputs, want[0]) || !slices.Contains(prepared.Inputs, want[1]) {
				t.Fatalf("prepared dependent = %+v, want previous attempt %s, placement %+v and exact inputs %+v", prepared, ancestryDependent, placement, want)
			}
			err = w.prepareTaskWorkflow(t.Context(), ancestryImportIssue)
			sent, checked, readbacks = observed()
			if err != nil || len(sent) != 2 || checked != 1 || readbacks != 1 {
				t.Fatalf("retry = %v, %d import writes, %d proofs and %d workflow reads; want a retry and one readback",
					err, len(sent), checked, readbacks)
			}
			if !bytes.Equal(sent[1].raw, first.raw) {
				t.Fatalf("retry sent different proof: %s, want %s", sent[1].raw, first.raw)
			}
			err = w.prepareTaskWorkflow(t.Context(), ancestryImportIssue)
			sent, checked, readbacks = observed()
			if err != nil || len(sent) != 2 || checked != 1 || readbacks != 1 {
				t.Fatalf("committed import ran again: %v, %d import writes, %d proofs and %d workflow reads",
					err, len(sent), checked, readbacks)
			}
		})
	}
}

func readPreparedPullCheck(body io.Reader) (dispatch.PreparedPullCheck, error) {
	var sent report.PreparedPullCheckInput
	err := json.NewDecoder(body).Decode(&sent)
	return dispatch.PreparedPullCheck{
		Repository: sent.Repository, Branch: sent.Branch, Number: orZero(sent.Number), Head: orZero(sent.Head), Task: sent.Task,
		Generation: uint64(sent.Generation), Attempt: orZero(sent.Attempt), Inputs: sent.Inputs,
	}, err
}

func seedAncestryImport(t *testing.T, st *store.Store, branch, work, review, held string, repeated bool) {
	t.Helper()
	started := time.Now().UTC()
	runs := []map[string]any{
		ancestryImportRun("a", "implementer", "main", ancestryWork, work, 4, 1, started),
		ancestryImportRun("d", "implementer", branch, ancestryDependent, held, 8, 1, started.Add(time.Second)),
		ancestryImportRun("c", "reviewer", "audit", ancestryReview, review, 7, 1, started.Add(2*time.Second)),
	}
	runs[1]["record"].(map[string]any)["report"] = ancestryHandoff
	if repeated {
		runs = append(runs, ancestryImportRun("a", "implementer", "main", ancestryLaterWork, work, 5, 2, started.Add(3*time.Second)))
	}
	tasks := []map[string]any{
		{"task": "a", "generation": 1, "block_id": "block-a", "state": "done", "does_not_merge": true, "running_kind": "step", "position": 1, "passed_head": work, "joined_head": work},
		{"task": "c", "generation": 1, "block_id": "block-c", "state": "done", "does_not_merge": true, "running_kind": "step", "position": 1, "passed_head": review, "joined_head": review, "needs": []string{"a"}},
		{"task": "d", "generation": 1, "plan_version": 1, "block_id": "block-d", "state": "running",
			"does_not_merge": true, "running_kind": "step", "position": 1, "branch": branch, "joined_head": held,
			"join_attempt": 2, "step_wait": "join", "needs": []string{"a", "c"}},
	}
	steps := []map[string]any{
		{"task": "a", "generation": 1, "position": 1, "role": "implementer", "type": "implementation"},
		{"task": "c", "generation": 1, "position": 1, "role": "reviewer", "type": "review"},
		{"task": "d", "generation": 1, "position": 1, "role": "implementer", "type": "implementation"},
	}
	definitions := []map[string]any{
		{"id": "a", "role": "implementer", "type": "implementation", "generation": 1, "legacy_task": "a", "legacy_place": 1, "needs": []string{}, "merges": false},
		{"id": "c", "role": "reviewer", "type": "review", "generation": 1, "legacy_task": "c", "legacy_place": 1, "needs": []string{"a"}, "attests": []string{"a"}, "merges": false},
		{"id": "d", "role": "implementer", "type": "implementation", "generation": 1, "legacy_task": "d", "legacy_place": 1, "needs": []string{"a", "c"}, "merges": false},
	}
	legacy, err := json.Marshal(map[string]any{
		"issue": map[string]any{"repo": ancestryRepo, "github_repo": ancestryRepo},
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
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
		values ($1, 'LEGION', $1, 'A workflow with a retained ancestry read', 'testing', 1, 'in_progress', 'A', 1, $2, $2, 'main')`,
		ancestryImportIssue, ancestryRepo)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'default', '', 'legion', $2)`, ancestryImportIssue, started)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, block_id, does_not_merge,
			state, running_kind, progress, needs, branch, passed_head, joined_head, join_attempt, step_wait, step_wait_since,
			legacy_join_evidence, joined_inputs)
		values ($1, 1, 'a', 1, 'Implement a.', 'block-a', true, 'done', 'step', row(1, '{}'::integer[], 0), '{}', 'main', $2, $2, 0, '', null, '', '{}'),
		       ($1, 1, 'c', 1, 'Check a.', 'block-c', true, 'done', 'step', row(1, '{}'::integer[], 0), '{a}', 'audit', $3, $3, 0, '', null, '', '{}'),
		       ($1, 1, 'd', 1, 'Join the work and review.', 'block-d', true, 'running', 'step', row(1, '{}'::integer[], 0), '{a,c}', $4, '', $5,
		        2, 'join', $6, 'archived', jsonb_build_object('a', $2::text, 'c', $3::text))`,
		ancestryImportIssue, work, review, branch, held, started.Add(4*time.Second))
	exec(`insert into retained_task_roles (issue, generation, task, member, role, type, agent_key, agent)
		values ($1, 1, 'a', row(1, false), 'implementer', 'implementation', '', 'implementer'),
		       ($1, 1, 'c', row(1, false), 'reviewer', 'review', '', 'reviewer'),
		       ($1, 1, 'd', row(1, false), 'implementer', 'implementation', '', 'implementer')`, ancestryImportIssue)
	exec(`insert into step_starts (issue, generation, task, kind, attempt, entry, started_at, claim, role, branch, run, end_commit, record)
		select $1, generation, task, kind, row(place, starts)::retained_attempt, entry, started_at, claim, role, branch, run, end_commit, record
		from jsonb_to_recordset($2::jsonb->'runs') as saved(generation bigint, task text, kind text, place int, starts bigint,
			entry bigint, started_at timestamptz, claim text, role text, branch text, run text, end_commit text, record jsonb)`,
		ancestryImportIssue, legacy)
	exec(`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2::uuid, 1, $3::jsonb, $4::jsonb)`, ancestryImportIssue, ancestryImportID, definitions, legacy)
}

func ancestryImportRun(task, role, branch, attempt, head string, entry, starts int, at time.Time) map[string]any {
	return map[string]any{"generation": 1, "task": task, "kind": "step", "place": 1, "starts": starts, "entry": entry,
		"role": role, "claim": "legion-legion-legion-208-" + task, "branch": branch, "run": "ended", "started_at": at, "end_commit": head,
		"record": map[string]any{"id": attempt, "result": "passed", "session": "session-" + task, "endCommit": head}}
}
