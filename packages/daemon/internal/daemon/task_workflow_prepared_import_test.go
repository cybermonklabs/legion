package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"
)

const preparedImportInputRun = "2276f97a-0aaf-4a9b-9d2b-62edc7aa549a"
const preparedImportLocalProject = "legion"

func TestPreparedTaskImportFreezesOnlyTheObservedDurableJoin(t *testing.T) {
	const issue = "LEGION-208"
	const repo = "acme/widgets"
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const inputHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const changedHead = "cccccccccccccccccccccccccccccccccccccccc"
	const workHead = "dddddddddddddddddddddddddddddddddddddddd"
	branch := claim.TaskBranch(issue, "d")
	for _, tc := range []struct {
		name                 string
		move                 bool
		readmitFirst         bool
		observeAfterHandover bool
		readmitOnRetry       bool
		moveAuthority        bool
		foreignImport        bool
		moveCarriedHead      bool
		moveDuringProof      bool
		advanceOnly          bool
		missingOriginalTask  bool
		provedWorkHead       string
		unsupported          bool
		strip                bool
		stripDefinition      bool
		wantError            string
	}{
		{name: "listed-only proof of the unreported work head freezes and retries byte for byte", provedWorkHead: workHead},
		{name: "the unreported work head cannot be checked", wantError: "input_unavailable"},
		{name: "the pull contains another work head", provedWorkHead: changedHead, wantError: "input_missing"},
		{name: "dependency changes during proof and refuses the freeze", provedWorkHead: workHead, move: true, wantError: "stale_inputs"},
		{name: "old proof response omits the receiver capability", provedWorkHead: workHead, unsupported: true, wantError: "prepared_placement_unsupported"},
		{name: "a replica acknowledges import but loses placement", provedWorkHead: workHead, strip: true, wantError: "prepared_placement_missing"},
		{name: "readback omits the native pull assignment", provedWorkHead: workHead, stripDefinition: true, wantError: "prepared_placement_missing"},
		{name: "readmitted orphan preserves the prepared import and its original input", readmitFirst: true, provedWorkHead: workHead},
		{name: "readmitted orphan preserves its prepared input after Dispatch reports in progress", readmitFirst: true, observeAfterHandover: true, provedWorkHead: workHead},
		{name: "a reply lost before handover keeps its original import after handover", readmitOnRetry: true, provedWorkHead: workHead},
		{name: "a readmitted orphan rechecks current repository authority at the seal", readmitFirst: true, moveAuthority: true, provedWorkHead: workHead, wantError: "stale_inputs"},
		{name: "a readmitted orphan cannot use another project's prepared import", readmitFirst: true, foreignImport: true, provedWorkHead: workHead, wantError: store.ErrTaskWorkflowImportSourceChanged.Error()},
		{name: "a readmitted orphan cannot prepare a different carried input under the old import", readmitFirst: true, moveCarriedHead: true, provedWorkHead: workHead, wantError: "stale_inputs"},
		{name: "a readmitted orphan cannot replace a missing original task with its carried task", readmitFirst: true, missingOriginalTask: true, provedWorkHead: workHead, wantError: "stale_inputs"},
		{name: "a readmitted orphan cannot seal an input changed during proof", readmitFirst: true, moveDuringProof: true, provedWorkHead: workHead, wantError: "stale_inputs"},
		{name: "a generation change alone cannot authorize a carry", advanceOnly: true, provedWorkHead: workHead, wantError: store.ErrTaskWorkflowImportSourceChanged.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			st, err := store.Open(t.Context(), pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			st.Pool().UseProject(preparedImportLocalProject)
			seedPreparedTaskImport(t, st, issue, repo, branch, inputHead, workHead)
			var handover func()
			if tc.readmitFirst || tc.readmitOnRetry {
				handover = preparedImportHandover(t, pool, issue, repo, tc.observeAfterHandover)
			}
			if tc.readmitFirst {
				handover()
			}
			if tc.foreignImport {
				tag, err := st.Pool().Exec(t.Context(), `update task_workflow_imports set project = 'OTHER'
					where issue = $1 and generation = 1 and payload is null`, issue)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move the unsealed import to another project: %v (%v)", tag, err)
				}
			}
			if tc.moveCarriedHead {
				tag, err := st.Pool().Exec(t.Context(), `update plan_tasks set passed_head = $2
					where issue = $1 and generation = 2 and task = 'a'`, issue, changedHead)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the carried task's accepted input without touching the archived generation: %v (%v)", tag, err)
				}
			}
			if tc.missingOriginalTask {
				tag, err := st.Pool().Exec(t.Context(), `delete from plan_tasks
					where issue = $1 and generation = 1 and task = 'd'`, issue)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove the original task after its plan was carried: %v (%v)", tag, err)
				}
			}
			if tc.advanceOnly {
				tag, err := st.Pool().Exec(t.Context(), `update issues set generation = 2, tree_generation = 2
					where key = $1 and generation = 1`, issue)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("advance the issue generation without handover: %v (%v)", tag, err)
				}
			}
			var observations sync.Mutex
			var calls int
			var sent [][]byte
			var snapshot dispatch.WorkflowSnapshot
			read := func() (int, [][]byte) {
				observations.Lock()
				defer observations.Unlock()
				return calls, append([][]byte(nil), sent...)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				observations.Lock()
				defer observations.Unlock()
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v2/issues/" + issue + "/workflow/prepared-pull-check":
					var check struct {
						Repository, Branch, Head, Task string
						Number, Generation, Attempt    int
						Inputs                         map[string]string
					}
					calls++
					if err := json.NewDecoder(r.Body).Decode(&check); err != nil || check.Repository != repo || check.Branch != branch ||
						check.Task != "d" || check.Number != 0 || check.Head != "" || check.Generation != 1 || check.Attempt != 1 ||
						check.Inputs["a"] != inputHead {
						t.Errorf("invalid preparation proof input: %+v (%v)", check, err)
						http.Error(w, "wrong preparation basis", http.StatusBadRequest)
						return
					}
					if len(check.Inputs) != 2 || check.Inputs["work:a"] != workHead {
						t.Errorf("preparation checked inputs %v, want a at %s and work:a at %s", check.Inputs, inputHead, workHead)
					}
					if tc.move || tc.moveDuringProof {
						generation := 1
						if tc.moveDuringProof {
							generation = 2
						}
						if tag, err := st.Pool().Exec(r.Context(), `update plan_tasks set passed_head = $2
							where issue = $1 and generation = $3 and task = 'a'`, issue, changedHead, generation); err != nil || tag.RowsAffected() != 1 {
							t.Errorf("the dependency did not change while Dispatch held the read: %v (%v)", tag, err)
							http.Error(w, "dependency change failed", http.StatusInternalServerError)
							return
						}
					}
					if tc.moveAuthority {
						tag, err := st.Pool().Exec(r.Context(), `update issues set repo = $2, github_repo = $2 where key = $1 and generation = 2`, issue, "acme/moved")
						if err != nil || tag.RowsAffected() != 1 {
							t.Errorf("the current repository did not change during preparation: %v (%v)", tag, err)
							http.Error(w, "repository change failed", http.StatusInternalServerError)
							return
						}
					}
					w.Header().Set("Content-Type", "application/json")
					answer := dispatch.PreparedPullAnswer{Reason: "prepared", PreparedPlacementSupported: !tc.unsupported,
						Pull: &dispatch.PreparedPull{Repository: repo, Branch: branch, Number: 47, Head: head, Base: "main"}}
					if requested := check.Inputs["work:a"]; requested != "" {
						switch {
						case tc.provedWorkHead == "":
							answer = dispatch.PreparedPullAnswer{Reason: "input_unavailable"}
						case requested != tc.provedWorkHead:
							answer = dispatch.PreparedPullAnswer{Reason: "input_missing"}
						}
					}
					_ = json.NewEncoder(w).Encode(answer)
				case "PUT /api/v2/issues/" + issue + "/workflow/import":
					body, err := io.ReadAll(r.Body)
					var input dispatch.TaskWorkflowImport
					if err != nil || json.Unmarshal(body, &input) != nil || input.ID == "" || input.Plan == nil || input.Plan.ID == "" {
						t.Errorf("invalid workflow import (%v)", err)
						http.Error(w, "invalid workflow import", http.StatusBadRequest)
						return
					}
					sent = append(sent, body)
					source := findImportAttempt(input.Attempts, preparedImportInputRun)
					if source == nil || source.Task != "a" || !source.Current || source.Report == nil || source.Report.Commit != inputHead {
						t.Errorf("imported dependency = %+v, want current attempt %s at %s", source, preparedImportInputRun, inputHead)
					}
					var found bool
					snapshot = dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 1, Plan: &input.Plan.WorkflowPlan}
					for _, a := range input.Attempts {
						if a.Report != nil && a.Report.Commit == workHead {
							t.Errorf("the separately proved work head became a report on %s", a.Task)
						}
						actual := dispatch.WorkflowAttempt{
							ID: a.ID, Task: a.Task, TeamRun: a.TeamRun, PlanID: input.Plan.ID, Current: a.Current,
							PreparedPlacement: a.PreparedPlacement, LegacyReviewID: a.LegacyReviewID,
						}
						for _, launch := range a.Launches {
							actual.Launches = append(actual.Launches, launch.WorkflowLaunch)
						}
						if a.Task == "d" && a.Current && a.ID != "" && a.PreparedPlacement != nil && a.PreparedPlacement.Repository == repo &&
							a.PreparedPlacement.PullRequest == 47 && a.PreparedPlacement.Revision == head && len(a.Launches) == 0 && a.Report == nil {
							found = true
							if !slices.Equal(a.Inputs, []dispatch.WorkflowInput{{Attempt: preparedImportInputRun}}) {
								t.Errorf("prepared attempt inputs = %+v, want only the reported dependency", a.Inputs)
							}
							actual.Definition = dispatch.WorkflowTask{ID: "d", Repository: repo, PullRequest: 47}
							if tc.stripDefinition {
								actual.Definition.PullRequest = 0
							}
							if tc.strip {
								actual.PreparedPlacement = nil
							}
						}
						snapshot.Attempts = append(snapshot.Attempts, actual)
					}
					if !found {
						t.Error("prepared pull authority was not frozen on a native attempt without a fictitious launch or report")
					}
					if len(sent) == 1 && tc.wantError == "" {
						http.Error(w, "lose the first import reply", http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
				case "GET /api/v2/issues/" + issue + "/workflow":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(snapshot)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), engine: new(workflow.Engine)}
			err = w.prepareTaskWorkflow(t.Context(), issue)
			stage, readErr := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), issue)
			proofs, posts := read()
			wantProofs := 1
			if tc.moveCarriedHead || tc.missingOriginalTask || tc.advanceOnly || tc.foreignImport {
				wantProofs = 0
			}
			if readErr != nil || proofs != wantProofs || err == nil {
				t.Fatalf("prepare = %v, %d proof reads, stage read %v", err, proofs, readErr)
			}
			if tc.wantError != "" {
				accepted := tc.strip || tc.stripDefinition
				wantPosts := 0
				if accepted {
					wantPosts = 1
				}
				if !strings.Contains(err.Error(), tc.wantError) || len(posts) != wantPosts || (len(stage.Payload) != 0) != accepted || stage.Imported {
					t.Fatalf("changed preparation = %v, %d posts, saved payload = %t, imported = %t; want %s", err, len(posts), len(stage.Payload) != 0, stage.Imported, tc.wantError)
				}
				return
			}
			var wire bytes.Buffer
			if err := json.Compact(&wire, stage.Payload); err != nil {
				t.Fatalf("invalid saved payload after lost reply: %v", err)
			}
			if len(posts) != 1 || !bytes.Equal(posts[0], wire.Bytes()) || stage.Imported {
				t.Fatalf("lost reply left %d posts, saved payload = %t, imported = %t", len(posts), len(stage.Payload) != 0, stage.Imported)
			}
			if tc.readmitOnRetry {
				handover()
			}
			if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set passed_head = $2 where issue = $1 and generation = 1 and task = 'a'`, issue, changedHead); err != nil {
				t.Fatal(err)
			}
			err = w.prepareTaskWorkflow(t.Context(), issue)
			proofs, posts = read()
			if err != nil || len(posts) != 2 || proofs != 1 || !bytes.Equal(posts[0], posts[1]) {
				t.Fatalf("retry = %v, %d import writes and %d proof reads; want identical saved bytes and no new proof", err, len(posts), proofs)
			}
			settled, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), issue)
			if err != nil || !settled.Imported || settled.ID != stage.ID || settled.Generation != stage.Generation || !bytes.Equal(settled.Payload, stage.Payload) {
				t.Fatalf("retry must settle the original saved import %s at generation %d: %v", stage.ID, stage.Generation, err)
			}
		})
	}
}

func preparedImportHandover(t *testing.T, pool *store.Pool, issue, repo string, observeAfterHandover bool) func() {
	t.Helper()
	const root = "LEGION-207"
	ctx := t.Context()
	records := record.NewStore()
	lingerEnd := time.Now().UTC().Truncate(time.Second)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{
			Key: root, Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Tree: root,
			Project: preparedImportLocalProject, Title: "Root past its linger", Phase: phase.Done, Generation: 1,
			Status: "done", Rank: "A", LingerUntil: &lingerEnd, LastDispatchSeq: 1,
		}, phase.Done); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, issue, root)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			t.Errorf("seeded %d children for the handover, want one", tag.RowsAffected())
		}
		if _, err := tx.Exec(ctx, `update task_workflow_imports set legacy = jsonb_set(legacy, '{issue,tree}', to_jsonb($2::text))
			where issue = $1 and generation = 1 and payload is null`, issue, root); err != nil {
			return err
		}
		return records.PutHandover(ctx, tx, record.Handover{Issue: issue, Tree: root, Generation: 1})
	}); err != nil {
		t.Fatalf("stage a retained child and its handover: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: preparedImportLocalProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, preparedImportLocalProject, quietLogger())
	return func() {
		applyFact(t, pool, "dispatch", "handover:"+issue, intake.Handover{
			Issue: issue, Tree: root, Generation: 1, Seq: 2, TodoMoveSeq: 2,
		}, engine, admission)
		var tree, project, archivedProject string
		var generation, carried int64
		if err := pool.QueryRow(ctx, `select i.tree, i.generation, i.project, source.project,
			(select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation)
			from issues i join task_workflow_imports source on source.issue = i.key and source.generation = 1
			where i.key = $1`, issue).Scan(&tree, &generation, &project, &archivedProject, &carried); err != nil {
			t.Fatal(err)
		}
		if tree != issue || generation != 2 || carried != 2 || project != preparedImportLocalProject || archivedProject != project {
			t.Fatalf("handover of %s to tree %s at generation %d carried %d tasks in project %q with archive project %q",
				issue, tree, generation, carried, project, archivedProject)
		}
		if observeAfterHandover {
			stored := readIssue(t, pool, issue)
			move := asTheIssueWorkerReads(t, pool, intake.DispatchIssue{
				Key: issue, Seq: stored.LastDispatchSeq + 1, Type: "issue.updated", Status: "in_progress",
				StatusChanged: true, Title: stored.Title, Parent: intake.ParentKey(stored.Parent), Rank: stored.Rank,
				HandedOver: stored.HandedOver, Labels: []string{"legion"}, ResolvedRepo: repo,
			})
			applyFact(t, pool, "dispatch", "in-progress:"+issue, move, engine, admission)
			var shown string
			var todoMove, readmittedSeq int64
			if err := pool.QueryRow(ctx, `select dispatch_status, todo_move_seq, readmitted_seq from issues where key = $1`,
				issue).Scan(&shown, &todoMove, &readmittedSeq); err != nil || shown != "in_progress" || todoMove != 0 || readmittedSeq != 2 {
				t.Fatalf("ordinary observation should keep readmission 2 and clear the Todo move: status %q, Todo %d, readmitted %d, error %v",
					shown, todoMove, readmittedSeq, err)
			}
		}
	}
}

func TestPreparedTaskFirstBindingRejectsConflictingPullObservations(t *testing.T) {
	const repo = "acme/widgets"
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	attempt := dispatch.WorkflowAttempt{
		Definition:        dispatch.WorkflowTask{ID: "d", Repository: repo, PullRequest: 47},
		PreparedPlacement: &report.Placement{Repository: repo, PullRequest: 47, Revision: head},
	}
	for _, tc := range []struct {
		name  string
		pulls []dispatch.WorkflowPull
		want  string
	}{
		{name: "first request before any pull observation", want: head},
		{name: "an exact open observation stands", pulls: []dispatch.WorkflowPull{{Repository: repo, Number: 47, Head: head, State: "open"}}, want: head},
		{name: "an observed move refuses the first request", pulls: []dispatch.WorkflowPull{{Repository: repo, Number: 47, Head: strings.Repeat("c", 40), State: "open"}}},
		{name: "a closed observation refuses without falling back", pulls: []dispatch.WorkflowPull{{Repository: repo, Number: 47, Head: head, State: "closed"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding, err := taskLaunchBinding(dispatch.WorkflowSnapshot{Issue: "LEGION-208", PullRequests: tc.pulls},
				attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "reviewer")
			if err != nil || binding.Repository != repo || binding.PullRequest != 47 || binding.Revision != tc.want {
				t.Fatalf("the first binding = %+v (%v), want %s#47 at %q", binding, err, repo, tc.want)
			}
		})
	}
}

func TestPreparedTaskImportKeepsTheRecordedPullAcrossARename(t *testing.T) {
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const oldRepo = "acme/older-widgets"
	const repo = "acme/widgets"
	const branch = "port-review"
	renames, err := ghrepo.NewRenames([]ghrepo.Rename{{From: ghrepo.MustParse(oldRepo), To: ghrepo.MustParse(repo)}})
	if err != nil {
		t.Fatal(err)
	}
	store := newRepositories("LEGION", renames)
	var basis preparedImportBasis
	raw := []byte(`{"issue":{"repo":"acme/widgets"},"pull_requests":[
		{"repo":"acme/older-widgets","number":47,"branch":"port-review","generation":1,"state":"closed","head_sha":"` + head + `"},
		{"repo":"acme/widgets","number":48,"branch":"port-review","generation":1,"state":"open","head_sha":"` + head + `"}
	]}`)
	if err := json.Unmarshal(raw, &basis); err != nil {
		t.Fatal(err)
	}
	task := retainedAncestryTask{ID: "d", Generation: 1, JoinAttempt: 1, Branch: branch, JoinedHead: head,
		StartPullKnown: true, StartPullRepository: oldRepo, StartPullNumber: 47}
	check, err := basis.preparedCheck("LEGION-208", task, store)
	if err != nil || check.Repository != repo || check.Number != 47 || check.Head != head {
		t.Fatalf("renamed prepared pull = %+v (%v), want the current repository and the saved #47 head", check, err)
	}
	if _, err := basis.preparedCheck("LEGION-208", task, nil); err == nil || !strings.Contains(err.Error(), "invalid_saved_pull") {
		t.Fatalf("an unrecognized saved repository must not become a listed-only check: %v", err)
	}
}

func TestPreparedTaskStartsAfterItsPriorResultAndKeepsDistinctInputs(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	const importID = "23235608-075f-4dd0-a818-439fa38f99b9"
	implementation := strings.Repeat("a", 40)
	checked := strings.Repeat("b", 40)
	inherited := strings.Repeat("c", 40)
	prepared := strings.Repeat("d", 40)
	definitions := []legacyTaskDefinition{
		{WorkflowTask: dispatch.WorkflowTask{ID: "i", Type: "implementation"}, LegacyTask: "i", Place: 1, Generation: 1},
		{WorkflowTask: dispatch.WorkflowTask{ID: "r", Type: "implementation"}, LegacyTask: "r", Place: 1, Generation: 1},
		{WorkflowTask: dispatch.WorkflowTask{ID: "r-check", Type: "review", Needs: []string{"r"}}, LegacyTask: "r", Place: 2, Generation: 1},
		{WorkflowTask: dispatch.WorkflowTask{ID: "d", Type: "review", Needs: []string{"r-check"}, Attests: []string{"r"}}, LegacyTask: "d", Place: 2, Generation: 1},
	}
	passing := func(id, task, head string) dispatch.TaskImportAttempt {
		return dispatch.TaskImportAttempt{ID: id, Task: task, Current: true, Decision: "pass",
			Report: &report.Receipt{Facts: report.Facts{Verdict: "pass", Commit: head}}}
	}
	for _, tc := range []struct {
		name                             string
		implementationReport, workReport string
		previous                         bool
		wantError                        string
	}{
		{name: "a prior completed step keeps its identity and result", previous: true, implementationReport: implementation, workReport: checked},
		{name: "final work and implementation use their own heads", implementationReport: implementation, workReport: checked},
		{name: "the saved implementation head cannot satisfy the selected work input", implementationReport: implementation, workReport: implementation, wantError: "stale_inputs for r-check"},
		{name: "refuse the right heads on the wrong imported attempts", implementationReport: checked, workReport: implementation, wantError: "stale_inputs for r-check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := dispatch.TaskWorkflowImport{Plan: &dispatch.TaskImportPlan{Tasks: []dispatch.TaskImportPlanTask{
				{WorkflowTask: definitions[3].WorkflowTask},
			}}, Attempts: []dispatch.TaskImportAttempt{
				passing("upstream-implementation", "i", inherited),
				passing("direct-implementation", "r", tc.implementationReport),
				passing("direct-work", "r-check", tc.workReport),
			}}
			previous := ""
			if tc.previous {
				previous = "previous-review"
				input.Attempts = append(input.Attempts, passing(previous, "d", strings.Repeat("e", 40)))
			}
			heads := map[string]string{"i": inherited, "r": implementation, "work:r": checked}
			pull := dispatch.PreparedPull{Repository: repo, Number: 47, Head: prepared}
			err := attachImportedPreparedPlacement(issue, "team", importID, 2, &input, definitions[3], definitions, heads, pull, tc.previous)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || selectedPreparedAttempt(&input, "d") != nil {
					t.Fatalf("attach prepared placement = %v, want %s and no dependent attempt", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("prepare the saved next join: %v", err)
			}
			got := selectedPreparedAttempt(&input, "d")
			want := []dispatch.WorkflowInput{{Attempt: "direct-work"}, {Attempt: "direct-implementation", Attests: true}}
			if got == nil || got.ID == previous || got.Previous != previous || got.Report != nil || len(got.Launches) != 0 ||
				got.PreparedPlacement == nil || got.PreparedPlacement.Revision != prepared || !slices.Equal(got.Inputs, want) {
				t.Fatalf("prepared attempt = %+v; want new attempt after %q, exact inputs %v, and no reused report or launch", got, previous, want)
			}
			if tc.previous && (input.Attempts[3].ID != previous || input.Attempts[3].Current || input.Attempts[3].Report == nil) {
				t.Fatalf("the old result did not survive the selected replacement: %+v", input.Attempts[3])
			}
		})
	}
}

func TestPreparedTaskKeepsTheOnePositionReviewAndSeparatelyProvedWork(t *testing.T) {
	implementation := strings.Repeat("1", 40)
	reviewed := strings.Repeat("2", 40)
	work := strings.Repeat("3", 40)
	definitions := []legacyTaskDefinition{
		{WorkflowTask: dispatch.WorkflowTask{ID: "i", Type: "implementation"}, LegacyTask: "i", Place: 1, Generation: 1},
		{WorkflowTask: dispatch.WorkflowTask{ID: "r", Type: "review", Needs: []string{"i"}, Attests: []string{"i"}}, LegacyTask: "r", Place: 1, Generation: 1},
		{WorkflowTask: dispatch.WorkflowTask{ID: "d", Type: "review", Needs: []string{"r"}}, LegacyTask: "d", Place: 1, Generation: 1},
	}
	for _, tc := range []struct {
		name, reportHead string
		allowed          bool
	}{
		{name: "the single reviewer reports the saved passed head", reportHead: reviewed, allowed: true},
		{name: "a report of only the work head cannot stand for the review", reportHead: work},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := []dispatch.TaskImportAttempt{
				{ID: "earlier-implementation", Task: "i", Current: true, Decision: "pass",
					Report: &report.Receipt{Facts: report.Facts{Commit: implementation}}},
				{ID: "earlier-review", Task: "r", Current: true, Decision: "pass",
					Report: &report.Receipt{Facts: report.Facts{Commit: tc.reportHead}}},
			}
			heads := map[string]string{"i": implementation, "r": reviewed, "work:r": work}
			edges, err := importedPreparedInputs(&dispatch.TaskWorkflowImport{Attempts: attempts}, definitions[2], definitions, heads)
			if !tc.allowed {
				if err == nil || len(edges) != 0 {
					t.Fatalf("the alternate old work head was used as the report: inputs %+v, err=%v", edges, err)
				}
				return
			}
			if err != nil || !slices.Equal(edges, []dispatch.WorkflowInput{{Attempt: attempts[1].ID}}) {
				t.Fatalf("one old review gave inputs %+v, err=%v; want only its exact reviewed result", edges, err)
			}
		})
	}
}

func TestPreparedTaskKeepsOnlyTheExactPendingLegacyApproval(t *testing.T) {
	const issue, repo, reviewer, session = "LEGION-208", "acme/widgets", "original-review", "original-reviewer-session"
	head := strings.Repeat("2", 40)
	definitions := []legacyTaskDefinition{
		{WorkflowTask: dispatch.WorkflowTask{ID: "r", Role: "reviewer", Type: "review"}, LegacyTask: "r", Place: 1, Generation: 1},
		{WorkflowTask: dispatch.WorkflowTask{ID: "d", Type: "review", Needs: []string{"r"}}, LegacyTask: "d", Place: 1, Generation: 1},
	}
	for _, tc := range []struct {
		name          string
		breakApproval func(*dispatch.TaskImportAttempt)
	}{
		{name: "the original historical receipt is ready for Dispatch to judge"},
		{name: "a historical report without the original approval", breakApproval: func(a *dispatch.TaskImportAttempt) { a.LegacyReviewID = 0 }},
		{name: "wrong saved checkout", breakApproval: func(a *dispatch.TaskImportAttempt) { a.Launches[0].Placement.Revision = strings.Repeat("3", 40) }},
		{name: "wrong reporting session", breakApproval: func(a *dispatch.TaskImportAttempt) { a.Launches[0].Session = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := dispatch.TaskImportAttempt{ID: reviewer, Task: "r", Role: "reviewer", Current: true,
				LegacyTask: "r", LegacyPlace: 1, LegacyReviewID: 37,
				Report: &report.Receipt{ID: "retained-report", Issue: issue, Run: reviewer, Launch: 1,
					Session: session, HandoffID: "original-handoff", HandoffVersion: 1, Status: report.Historical,
					Facts: report.Facts{Verdict: "pass", Commit: head, PullRequest: &report.ResultPullRequest{Repository: repo, Number: 47}}},
				Launches: []dispatch.TaskImportLaunch{{WorkflowLaunch: dispatch.WorkflowLaunch{Number: 1, Session: session, Retired: true,
					Placement: &report.Placement{Repository: repo, PullRequest: 47, Revision: head}}}},
			}
			if tc.breakApproval != nil {
				tc.breakApproval(&original)
			}
			input := dispatch.TaskWorkflowImport{Attempts: []dispatch.TaskImportAttempt{original}}
			edges, err := importedPreparedInputs(&input, definitions[1], definitions, map[string]string{"r": head})
			if tc.breakApproval != nil {
				if err == nil || len(edges) != 0 {
					t.Fatalf("incomplete older approval provided inputs %+v, err=%v", edges, err)
				}
				return
			}
			if err != nil || !slices.Equal(edges, []dispatch.WorkflowInput{{Attempt: reviewer}}) ||
				input.Attempts[0].Decision != "" || input.Attempts[0].Report.Status != report.Historical {
				t.Fatalf("pending approval was not kept for Dispatch: edges %+v, receipt %+v, err=%v", edges, input.Attempts[0], err)
			}
		})
	}
}

func TestPreparedTaskImportRechecksAfterAnOverlappingLegacyWriter(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(preparedImportLocalProject)
	head := strings.Repeat("a", 40)
	branch := claim.TaskBranch(issue, "d")
	seedPreparedTaskImport(t, st, issue, repo, branch, head, strings.Repeat("b", 40))
	stage, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	stage.PreparedBasis, err = store.ReadTaskImportPreparedBasis(ctx, st.Pool(), issue, stage.Generation)
	if err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	writer := make(chan error, 1)
	go func() {
		writer <- store.TransactScoped(ctx, st.Pool(), "insert a current pull during legacy reconciliation", treelock.ForTrees(issue), func(ctx context.Context, tx pgx.Tx) error {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{
				Issue: issue, Repo: repo, Number: 48, Branch: branch, Generation: 1,
				State: record.PullRequestOpen, HeadSHA: head,
			})
		})
	}()
	select {
	case <-held:
	case err := <-writer:
		t.Fatalf("take the old writer's barrier: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	sealed := make(chan error, 1)
	go func() {
		_, err := store.KeepTaskWorkflowImport(ctx, st.Pool(), issue, stage, json.RawMessage(`{"import_id":"23235608-075f-4dd0-a818-439fa38f99b9"}`))
		sealed <- err
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for waiting := false; !waiting; {
		select {
		case err := <-sealed:
			t.Fatalf("the import sealed while the existing tree writer held a new pull: %v", err)
		case <-tick.C:
			err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory')`).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	if err := <-writer; err != nil {
		t.Fatal(err)
	}
	if err := <-sealed; err == nil || !strings.Contains(err.Error(), "stale_inputs") {
		t.Fatalf("seal after the old writer committed a different pull = %v, want stale_inputs", err)
	}
	stage, err = store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
	if err != nil || len(stage.Payload) != 0 {
		t.Fatalf("new pull altered the durable input but the import was saved: %s (%v)", stage.Payload, err)
	}
}

func TestThePreparedBasisCarriesTheSavedJoinEvidence(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(preparedImportLocalProject)
	head := strings.Repeat("a", 40)
	seedPreparedTaskImport(t, st, issue, repo, claim.TaskBranch(issue, "d"), head, strings.Repeat("b", 40))
	if _, err := st.Pool().Exec(ctx, `update plan_tasks set legacy_join_evidence = 'contradictory' where issue = $1 and task = 'd'`, issue); err != nil {
		t.Fatal(err)
	}
	basis, err := store.ReadTaskImportPreparedBasis(ctx, st.Pool(), issue, 1)
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		Tasks []map[string]json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(basis, &read); err != nil {
		t.Fatal(err)
	}
	d := slices.IndexFunc(read.Tasks, func(row map[string]json.RawMessage) bool { return string(row["task"]) == `"d"` })
	if d < 0 || string(read.Tasks[d]["legacy_join_evidence"]) != `"contradictory"` {
		t.Fatalf("the prepared basis tasks = %v, want d with its contradictory checkpoint", read.Tasks)
	}
}

func seedPreparedTaskImport(t *testing.T, st *store.Store, issue, repo, branch, inputHead, workHead string) {
	t.Helper()
	const planID = "02bc3744-25c8-4d07-8d5f-df8410607089"
	const importID = "23235608-075f-4dd0-a818-439fa38f99b9"
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
		values ($1, $3, $1, 'Older branch preparation', 'reviewing', 1, 'in_progress', 'A', 1, $2, $2, 'main')`, issue, repo, preparedImportLocalProject)
	exec(`insert into issue_plans (issue, generation, version, artifact_id, source, given_by, given_at)
		values ($1, 1, 1, $2, 'owner', 'owner', now())`, issue, planID)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, progress, branch, passed_head, joined_head, needs)
		values ($1, 1, 'a', 1, 'Implement a.', 'done', 'step', row(1, '{}'::integer[], 0), '', $2, $4, '{}'),
		       ($1, 1, 'd', 1, 'Review the port.', 'running', 'step', row(1, '{}'::integer[], 0), $3, '', '', '{a}')`, issue, inputHead, branch, workHead)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedLegacyJoinWait(ctx, tx, issue, 1, "d", time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	exec(`insert into retained_task_roles (issue, generation, task, member, role, type, agent_key, agent)
		values ($1, 1, 'a', row(1, false), 'implementer', 'implementation', '', 'implementer'),
		       ($1, 1, 'd', row(1, false), 'reviewer', 'review', '', 'reviewer')`, issue)
	defs := json.RawMessage(`[
		{"id":"a","generation":1,"legacy_task":"a","legacy_place":1,"role":"implementer","type":"implementation","body":"Implement a."},
		{"id":"d","generation":1,"legacy_task":"d","legacy_place":1,"role":"reviewer","type":"review","body":"Review the port.","needs":["a"]}
	]`)
	legacy, err := json.Marshal(map[string]any{
		"issue": map[string]any{"repo": repo, "github_repo": repo},
		"tasks": []any{
			map[string]any{"task": "a", "generation": 1, "plan_version": 1, "state": "done", "running_kind": "step", "position": 1, "passed_head": inputHead, "joined_head": workHead},
			map[string]any{"task": "d", "generation": 1, "plan_version": 1, "state": "running", "running_kind": "step", "position": 1, "branch": branch, "step_wait": "join", "join_attempt": 1, "needs": []string{"a"}},
		},
		"runs": []any{map[string]any{"task": "a", "generation": 1, "kind": "step", "place": 1, "starts": 1, "entry": 4,
			"run": "ended", "role": "implementer", "claim": "legion-legion-legion-208-implementer", "started_at": time.Now().UTC(), "end_commit": inputHead,
			"record": map[string]any{"id": preparedImportInputRun, "session": "original-implementation", "result": "passed", "endCommit": inputHead}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, $5, $2::uuid, 1, $3::jsonb, $4::jsonb)`, issue, importID, defs, legacy, preparedImportLocalProject)
	// The import was staged before recovery put the normalized map in the durable plan.
	exec(`update plan_tasks set joined_inputs = jsonb_build_object('a', $2::text, 'work:a', $3::text)
		where issue = $1 and generation = 1 and task = 'd'`, issue, inputHead, workHead)
}
