package api

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAmbiguousAttestationFailureRecordsNothingAndCorrectedReportApplies(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) { testAmbiguousAttestationRole(t, role) })
	}
}

const attesterJoinedHead = "0123456789abcdef0123456789abcdef01234567"

func attestationHandoffFixture(t *testing.T, role claim.Role, adjust func(*Options)) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	return attestationHandoffFixtureForRun(t, role, false, adjust)
}

func attestationHandoffFixtureForRun(t *testing.T, role claim.Role, late bool, adjust func(*Options)) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	at, stepType, word, verdict := phase.Testing, plan.TypeTesting, "test", "fail"
	if role == claim.RoleReviewer {
		at, stepType, word, verdict = phase.Reviewing, plan.TypeReview, "review", ""
	}
	h, facts := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
		o.Completions = coreRunner(o.Pool, o.Record, handoffEngine())
		if adjust != nil {
			adjust(o)
		}
	})
	const key = "LEGION-211"
	seedIssueAt(t, h, key, at)
	records := record.NewStore()
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("implementer-" + id)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, Needs: []string{"a", "b"}, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(role), Type: stepType, Agent: claim.Agent(role)})
		if late {
			tasks[len(tasks)-1].Place.Position = 2
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 2,
				Role: string(claim.RoleReviewer), Type: plan.TypeReview, Agent: claim.Agent(claim.RoleReviewer)})
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if err := records.SetPassedHead(ctx, tx, key, 1, id, "source-"+id); err != nil {
				return err
			}
		}
		if role == claim.RoleReviewer {
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, StepTask: "c", StepPlace: 1,
				Decision: &record.ReviewDecision{State: "changes_requested", Head: attesterJoinedHead}}); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "c", attesterJoinedHead, map[string]string{"a": "source-a", "b": "source-b"})
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaim(t, h, key, role)
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, open := range seeded {
			if _, _, err := records.EndRun(ctx, tx, open.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, plan.DefaultTask), "the plan replaced it"); err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, key, 1, []string{plan.DefaultTask}); err != nil {
			return err
		}
		started := time.Now()
		start := func(id string, role claim.Role, token claim.Token, position int, entry string) (record.Run, error) {
			return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, id), record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{
				Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: entry},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
						Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(role),
						Agent: string(token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
		}
		for _, id := range []string{"a", "b"} {
			if _, err := start(id, claim.RoleImplementer, claim.Token("legion-legion-legion-211-implementer-"+id), 1, "Implement "+id+"."); err != nil {
				return err
			}
		}
		run, err = start("c", role, tester.token, 1, "Attest the work of A and B.")
		if err == nil && late {
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: at,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	req := HandoffCompleteRequest{Summary: "A failed; B passed", Verdict: verdict, Commit: attesterJoinedHead, Report: tester.report(word, 1)}
	return h, facts, tester, req
}

func testAmbiguousAttestationRole(t *testing.T, role claim.Role) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, role, nil)
	for _, bad := range [][]string{nil, {"c"}, {"a", "a"}} {
		req.FailedTasks, req.GrantID = bad, tester.grant(t)
		answer := h.complete(req)
		if answer.Code != http.StatusConflict || (!strings.Contains(answer.Body.String(), "FAILED_TASKS_REQUIRED") && !strings.Contains(answer.Body.String(), "FAILED_TASK_INVALID")) {
			t.Fatalf("failed inputs %v = %d %s", bad, answer.Code, answer.Body)
		}
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Fatalf("a refused report spent the completion identities %v", keys)
		}
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	completion(t, h.complete(req))
	keys := completionKeys(t, h, key)
	if last := lastCompletion(t, facts); len(keys) != 1 || !strings.HasSuffix(keys[0], `:failedTasks:["a"]`) || !slices.Equal(last.FailedTasks, []string{"a"}) {
		t.Fatalf("the corrected report did not get its own completion identity: %v, %+v", keys, last)
	}
}

func TestAttestationFailureOfInputsOnMainStandsAndRecordsTheirDefects(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		for _, merged := range []bool{true, false} {
			name := string(role) + ", inputs merged"
			if !merged {
				name = string(role) + ", control: nothing merged"
			}
			t.Run(name, func(t *testing.T) {
				const key = "LEGION-211"
				h, facts, attester, req := attestationHandoffFixture(t, role, nil)
				if merged {
					mergeTaskPullRequests(t, h, key, "a", "b")
				}
				req.FailedTasks, req.GrantID = []string{"a", "b"}, attester.grant(t)
				completion(t, h.complete(req))
				if keys := completionKeys(t, h, key); len(keys) != 1 {
					t.Fatalf("the completion identities are %v, want the failure's one", keys)
				}
				defects, tasks := defectRows(t, h, key), planTasksOf(t, h, key)
				if !merged {
					if len(defects) != 0 || noticesOfKindOn(t, h, key, "defect-reported") != 0 {
						t.Fatalf("the failure of unmerged inputs recorded the defects %+v, want none", defects)
					}
					for _, id := range []string{"a", "b"} {
						if input := tasks[id]; input.State != record.TaskRunning || input.Counts.Pass != 1 {
							t.Fatalf("input %s after the failure of unmerged inputs = %+v, want it returned once", id, input)
						}
					}
					return
				}
				handoff := lastCompletion(t, facts).HandoffRecord
				var got []string
				for _, d := range defects {
					if d.generation != 1 || d.kind != "defect" || d.role != string(role) || d.head != attesterJoinedHead || d.withdrawn {
						t.Errorf("defect %+v, want an open defect of generation 1 of the %s at %s", d, role, attesterJoinedHead)
					}
					got = append(got, d.text)
				}
				want := []string{
					"Step 1 (" + string(role) + ") of task c of LEGION-211 failed task a, whose work is already on main, so no return can take it back. " +
						"Its report (record " + handoff + "): A failed; B passed",
					"Step 1 (" + string(role) + ") of task c of LEGION-211 failed task b, whose work is already on main, so no return can take it back. " +
						"Its report (record " + handoff + "): A failed; B passed"}
				if !slices.Equal(got, want) {
					t.Fatalf("the defects' texts are %q, want %q", got, want)
				}
				if told := noticesOfKindOn(t, h, key, "defect-reported"); told != 2 {
					t.Fatalf("defect-reported notices = %d, want one to the owning architect for each defect", told)
				}
				var architectNotices int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
					where issue = $1 and kind = 'notice' and payload->>'kind' = 'defect-reported'
					and payload->>'role' = 'architect'`, key).Scan(&architectNotices); err != nil {
					t.Fatalf("read defect notices to the architect: %v", err)
				}
				if architectNotices != 2 {
					t.Fatalf("defect-reported notices to the architect = %d, want 2", architectNotices)
				}
				if c := tasks["c"]; c.State != record.TaskRunning || c.StepWait != record.StepWaitAttestation ||
					c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) ||
					c.PassedHead != req.Commit || c.Counts.Pass != 0 {
					t.Fatalf("c after the failure of inputs on main = %+v, want it at its merge gate with the reported head and no return", c)
				}
				for _, id := range []string{"a", "b"} {
					if input := tasks[id]; input.State != record.TaskPassed || input.Counts.Pass != 0 {
						t.Fatalf("input %s, whose work is on main, after the failure = %+v, want it passed and not returned", id, input)
					}
				}
			})
		}
	}
}

func TestALateTesterFailureOfMergedWorkReachesTheEndedStepAndDefect(t *testing.T) {
	t.Parallel()
	const comparedHead = "source-b2"
	for _, tc := range []struct {
		name       string
		ended      bool
		wait       bool
		samePlace  bool
		inputMoved bool
	}{
		{name: "open_run_refuses_the_old_head", inputMoved: true},
		{name: "unchanged_join", ended: true},
		{name: "current_step_waits_for_a_join", ended: true, wait: true},
		{name: "rejoin_returns_to_the_ended_tests_place", ended: true, wait: true, samePlace: true},
		{name: "current_input_passed_at_a_new_head", ended: true, inputMoved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-211"
			var compares atomic.Int64
			var adjust func(*Options)
			if tc.inputMoved {
				endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/compare/"+comparedHead+"..."+attesterJoinedHead {
						githubtest.Unexpected(t, w, r)
						return
					}
					compares.Add(1)
					_, _ = io.WriteString(w, `{"status":"behind","ahead_by":0,"behind_by":1}`)
				}})
				adjust = func(o *Options) { o.GitHubAPI = endpoint }
			}
			h, facts, tester, req := attestationHandoffFixtureForRun(t, claim.RoleTester, tc.ended, adjust)
			mergeTaskPullRequests(t, h, key, "a")
			records := record.NewStore()
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if tc.samePlace {
					id := storedTaskID(t, tx, records, key, 1, "c")
					if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
						return err
					}
					if err := records.SetPassedHead(ctx, tx, key, 1, "b", comparedHead); err != nil {
						return err
					}
				}
				if tc.wait {
					var attempt int
					return tx.QueryRow(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5, join_attempt = join_attempt + 1
						where issue = $1 and generation = $2 and task = $3 and state = 'running' returning join_attempt`,
						key, int64(1), "c", string(record.StepWaitJoin), time.Now()).Scan(&attempt)
				}
				if tc.inputMoved {
					return records.SetPassedHead(ctx, tx, key, 1, "b", comparedHead)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before := planTasksOf(t, h, key)
			req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
			answer := h.complete(req)
			if !tc.ended {
				refused(t, answer, http.StatusConflict, "ATTESTATION_OLD_HEAD")
				if compares.Load() != 1 || len(completionKeys(t, h, key)) != 0 || len(defectRows(t, h, key)) != 0 {
					t.Fatal("the open run must compare the new input and refuse without recording a completion or defect")
				}
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("the ended tester's completion = %d %s, want 200", answer.Code, answer.Body)
			}
			if got := compares.Load(); got != 0 {
				t.Errorf("the ended report compared today's input %d times, want none", got)
			}
			assertEndedTesterDefect(t, h, facts, req, before)
		})
	}
}

func assertEndedTesterDefect(t *testing.T, h *harness, facts *factRecorder, req HandoffCompleteRequest, before map[string]record.PlanTask) {
	t.Helper()
	const key = "LEGION-211"

	handoff := h.writtenRecord(req.Report).ID
	if fact := lastCompletion(t, facts); handoff == "" || fact.HandoffRecord != handoff || fact.Place != 1 {
		t.Fatalf("the ended step's completion names step %d and report %q, want step 1 and the stored report %q", fact.Place, fact.HandoffRecord, handoff)
	}
	var verdict, report string
	pool := h.store.Pool()
	if err := pool.QueryRow(t.Context(), `select verdict, handoff_record from retained_phases
		where issue = $1 and step_task = 'c' and step_place = 1 and role = 'tester'`, key).Scan(&verdict, &report); err != nil {
		t.Fatal(err)
	}
	if verdict != "fail" || report != handoff {
		t.Errorf("the ended step's row holds verdict %q and report %q; want fail and report %q", verdict, report, handoff)
	}
	var writes int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'step_record' and payload->>'id' = $2 and payload->>'report' = $3`,
		key, workflow.StepID(key, 1, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1}, 1), handoff).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Errorf("ended step report writes = %d, want one for %q", writes, handoff)
	}
	defects := defectRows(t, h, key)
	if len(defects) != 1 || defects[0].kind != "defect" || defects[0].role != "tester" || defects[0].head != req.Commit ||
		!strings.Contains(defects[0].text, "failed task a,") || !strings.Contains(defects[0].text, handoff) ||
		!strings.Contains(defects[0].text, req.Summary) {
		t.Errorf("defects = %+v, want one for task a with the tester's report %q", defects, handoff)
	}
	for id, after := range planTasksOf(t, h, key) {
		old := before[id]
		if after.Place != old.Place || after.State != old.State || after.Counts.Pass != old.Counts.Pass ||
			!maps.Equal(after.Counts.BackwardMoves, old.Counts.BackwardMoves) ||
			after.StepWait != old.StepWait || after.JoinAttempt != old.JoinAttempt || after.PassedHead != old.PassedHead ||
			after.JoinedHead != old.JoinedHead || !maps.Equal(after.JoinedInputs, old.JoinedInputs) {
			t.Errorf("task %s moved from %+v to %+v", id, old, after)
		}
	}
}

// A failure cannot return inputs when their stored evidence is from a later join.
// If the reporting task already merged, its own failure stands and the route keeps the report.
func TestMergedAttesterFallbackRecordsItsOwnFailure(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records := record.NewStore()
	before := planTasksOf(t, h, key)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50,
			Branch: branch, Base: "main", HeadSHA: attesterJoinedHead, State: record.PullRequestMerged, Failing: []string{}}); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1,
				Task: id, Attester: "c", Position: 1, Entry: 1, Attempt: before["c"].JoinAttempt + 1,
				SourceHead: "source-" + id, ReadHead: attesterJoinedHead, Verdict: "pass", Report: "later-report"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	req.GrantID, req.FailedTasks = tester.grant(t), []string{"a", "b"}
	if answer := h.complete(req); answer.Code != http.StatusOK {
		t.Fatalf("merged attester completion = %d %s, want 200", answer.Code, answer.Body)
	}
	report := lastCompletion(t, facts).HandoffRecord
	var kept, verdict string
	if err := h.store.Pool().QueryRow(t.Context(), `select handoff_record, verdict from retained_phases
		where issue=$1 and step_task='c' and step_place=1 and role='tester'`, key).Scan(&kept, &verdict); err != nil {
		t.Fatal(err)
	}
	defects := defectRows(t, h, key)
	if report == "" || kept != report || verdict != "fail" || len(defects) != 1 ||
		!strings.Contains(defects[0].text, "failed task c,") || !strings.Contains(defects[0].text, report) {
		t.Fatalf("stored report %q, verdict %q and defects %+v; want failed report %q and C's defect", kept, verdict, defects, report)
	}
	after := planTasksOf(t, h, key)
	for _, id := range []string{"a", "b"} {
		if after[id].Counts.Pass != before[id].Counts.Pass || after[id].State != before[id].State {
			t.Fatalf("the fallback returned input %s: before %+v, after %+v", id, before[id], after[id])
		}
	}
	var endsWithoutReturn int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where issue=$1 and kind='step_record' and payload->>'task'='c'
		and payload->>'report'=$2 and payload->>'result'='failed' and not (payload ? 'returned_to')`,
		key, report).Scan(&endsWithoutReturn); err != nil {
		t.Fatal(err)
	}
	if endsWithoutReturn != 1 {
		t.Fatalf("failed step receipts for C without a return = %d, want 1", endsWithoutReturn)
	}
}

func mergeTaskPullRequests(t *testing.T, h *harness, key string, tasks ...string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for i, id := range tasks {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, id))
			if err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 40 + i, Branch: branch,
				HeadSHA: "source-" + id, State: record.PullRequestMerged, Failing: []string{}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type attestationTokenCalls struct {
	handoffTokens
	mints atomic.Int64
}

func (c *attestationTokenCalls) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	c.mints.Add(1)
	return c.handoffTokens.Token(ctx, role, owner)
}

func TestAttestationFormAndReplayAreDecidedBeforeGitHub(t *testing.T) {
	t.Parallel()
	tokens := &attestationTokenCalls{}
	var compares atomic.Int64
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || (r.URL.Path != "/repos/acme/widgets/compare/source-a..."+headSHA &&
			r.URL.Path != "/repos/acme/widgets/compare/source-b..."+headSHA) {
			githubtest.Unexpected(t, w, r)
			return
		}
		compares.Add(1)
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
	}})
	var completeLegacy ReportCompleter
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) {
		o.Tokens, o.GitHubAPI = tokens, github
		engine := handoffEngineWithStepAgent(func(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
			held, err := store.ClaimTx(ctx, tx, token)
			if err != nil {
				return workflow.StepAgent{}
			}
			return workflow.StepAgent{Session: held.Session}
		})
		o.Completions = coreRunner(o.Pool, o.Record, engine)
		completeLegacy = NewReportCompleter(*o)
	})
	req.Commit, req.Verdict, req.FailedTasks = headSHA, "pass", nil
	invalid := req
	invalid.PlanRating, invalid.PlanReason, invalid.GrantID = new(0), new("invalid"), tester.grant(t)
	refused(t, h.complete(invalid), http.StatusBadRequest, "PLAN_RATING_INPUT")
	if tokens.mints.Load() != 0 || compares.Load() != 0 || len(facts.recorded()) != 0 {
		t.Fatal("invalid plan-rating form reached GitHub or recorded a fact")
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{
			Issue: tester.issue, Role: claim.RoleTester, StepTask: "c", StepPlace: 1,
		})
	}); err != nil {
		t.Fatalf("record the tester's phase before the positional writer takes its report: %v", err)
	}
	run := entryRunOf(t, h, tester.issue, claim.RoleTester)
	launch := giveLegacyHandoffLaunch(t, h, tester, run)
	receipt := report.Receipt{
		ID: "44c3fc5e-8c2e-49bf-b809-7f2552fb63b9", Issue: launch.Issue, Run: launch.Run,
		Launch: launch.Launch, Session: launch.Session, Status: report.Accepted, Facts: req.reportFacts(),
		HandoffID: "3de5ddd9-6b2f-43e0-8d58-015c6ee65542", HandoffVersion: 1,
	}
	if status, reason, err := completeLegacy(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
		t.Fatalf("the positional writer applied the first attestation: %q, %q, %v; want applied", status, reason, err)
	}
	if fact := lastCompletion(t, facts); fact.HandoffRecord != receipt.HandoffID || fact.Session != launch.Session ||
		fact.Task != "c" || fact.Entry != run.Entry.Entry || fact.AttestationRead == nil {
		t.Fatalf("the first completion did not record the tester's attestation of its original run: %+v", fact)
	}
	if tokens.mints.Load() != 1 || compares.Load() != 2 {
		t.Fatalf("the first attestation minted %d tokens and made %d compares, want 1 and 2", tokens.mints.Load(), compares.Load())
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(ctx, tx, tester.issue, 1, "c", "another-joined-head", nil)
	}); err != nil {
		t.Fatal(err)
	}
	recaptureLegacyHandoff(t, h, launch, receipt.HandoffID)
	req.GrantID = tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	changed := req
	changed.GrantID, changed.Summary = tester.grant(t), "a different attestation"
	refused(t, h.complete(changed), http.StatusConflict, retryChangedCode)
	if tokens.mints.Load() != 1 || compares.Load() != 2 || len(facts.recorded()) != 1 {
		t.Fatal("a replay reached GitHub or applied another completion")
	}
	// A phase row with identical facts but another handoff ID is not
	// the terminal report that the archived run links to.
	tag, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports
		set legacy = jsonb_set(legacy, '{phases}', (select jsonb_agg(
			case when body->>'handoff_record' = $2 then jsonb_set(body, '{handoff_record}', to_jsonb($3::text))
				else body end order by pos)
			from jsonb_array_elements(legacy->'phases') with ordinality as p(body, pos)))
		where issue = $1 and exists (select from jsonb_array_elements(legacy->'phases') p
			where p->>'handoff_record' = $2)`, tester.issue, receipt.HandoffID, "62b0f7c3-d6b8-4d60-95dc-2626220db40f")
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change only the archived phase's handoff identity: %s (%v)", tag, err)
	}
	if scoped, err := store.StageLegacyTaskWorkflowReport(t.Context(), h.store.Pool(), tester.issue,
		tester.token, launch.Session, launch.Launch, req.reportFacts()); err != nil || scoped {
		t.Fatalf("the mismatched archive consumed the report: scoped=%t, error=%v", scoped, err)
	}
	assertNoStagedHandoff(t, h, tester.issue)
}

func TestAnArchivedTesterReplayIsJudgedByTheRecordThatKeepsEachFact(t *testing.T) {
	t.Parallel()
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || (r.URL.Path != "/repos/acme/widgets/compare/source-a..."+headSHA &&
			r.URL.Path != "/repos/acme/widgets/compare/source-b..."+headSHA) {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
	}})
	var completeLegacy ReportCompleter
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) {
		o.Tokens, o.GitHubAPI = &attestationTokenCalls{}, github
		engine := handoffEngineWithStepAgent(func(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
			held, err := store.ClaimTx(ctx, tx, token)
			if err != nil {
				return workflow.StepAgent{}
			}
			return workflow.StepAgent{Session: held.Session}
		})
		o.Completions = coreRunner(o.Pool, o.Record, engine)
		completeLegacy = NewReportCompleter(*o)
	})
	req.Commit, req.Verdict, req.FailedTasks = headSHA, "pass", nil
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{
			Issue: tester.issue, Role: claim.RoleTester, StepTask: "c", StepPlace: 1,
		})
	}); err != nil {
		t.Fatalf("record the tester's phase before the positional writer takes its report: %v", err)
	}
	launch := giveLegacyHandoffLaunch(t, h, tester, entryRunOf(t, h, tester.issue, claim.RoleTester))
	receipt := report.Receipt{
		ID: "8a3f0c52-6d1e-4b7a-9f20-3c5e7d9b1a64", Issue: launch.Issue, Run: launch.Run,
		Launch: launch.Launch, Session: launch.Session, Status: report.Accepted, Facts: req.reportFacts(),
		HandoffID: "b41e9d07-2c6a-4f83-8e15-7a0d3f6c2b98", HandoffVersion: 1,
	}
	if status, reason, err := completeLegacy(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
		t.Fatalf("the positional writer applied the first attestation: %q, %q, %v; want applied", status, reason, err)
	}
	recaptureLegacyHandoff(t, h, launch, receipt.HandoffID)
	refusedAs := func(base HandoffCompleteRequest, code string, change func(*HandoffCompleteRequest)) {
		t.Helper()
		again := base
		again.GrantID, again.FailedTasks = tester.grant(t), slices.Clone(base.FailedTasks)
		if change != nil {
			change(&again)
		}
		refused(t, h.complete(again), http.StatusConflict, code)
	}
	failing := func(r *HandoffCompleteRequest) { r.FailedTasks = []string{"a"} }

	refusedAs(req, "HANDOFF_ALREADY_RECORDED", nil)
	// The archived receipt keeps neither returnTo nor failedTasks, and the
	// earlier writer took no completion that names them.
	refusedAs(req, "HANDOFF_NO_RUN", failing)
	refusedAs(req, "HANDOFF_NO_RUN", func(r *HandoffCompleteRequest) { r.ReturnTo = new(1) })
	refusedAs(req, retryChangedCode, func(r *HandoffCompleteRequest) { failing(r); r.Summary = "a different attestation" })
	refusedAs(req, retryChangedCode, func(r *HandoffCompleteRequest) { r.Verdict = "fail" })

	earlier := req
	failing(&earlier)
	seedPositionalHandoff(t, h, tester, claim.RoleTester, earlier)
	refusedAs(earlier, "HANDOFF_ALREADY_RECORDED", nil)
	refusedAs(earlier, retryChangedCode, func(r *HandoffCompleteRequest) { r.FailedTasks = []string{"b"} })
	refusedAs(earlier, retryChangedCode, func(r *HandoffCompleteRequest) { r.FailedTasks = nil })
	refusedAs(earlier, retryChangedCode, func(r *HandoffCompleteRequest) { r.Summary = "a different attestation" })

	// A request from a process the claim no longer names is not the archived launch.
	for _, move := range []string{
		`update claims set generation = generation + 1 where token = $1 and generation = $2`,
		`update claims set session = 'ses_another_process' where token = $1 and generation = $2`,
	} {
		moved := earlier
		moved.GrantID = tester.grant(t)
		tag, err := h.store.Pool().Exec(t.Context(), move, tester.token, launch.Launch)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the claim's persisted process: %s (%v)", tag, err)
		}
		refused(t, h.complete(moved), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
		if _, err := h.store.Pool().Exec(t.Context(), `update claims set generation = $2, session = $3 where token = $1`,
			tester.token, launch.Launch, launch.Session); err != nil {
			t.Fatalf("restore the claim's persisted process: %v", err)
		}
	}
	assertNoStagedHandoff(t, h, tester.issue)
}

type attestationKinds struct {
	handoffTokens
	mu           sync.Mutex
	mintKinds    []string
	compareKinds []string
}

func (c *attestationKinds) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	c.mu.Lock()
	c.mintKinds = append(c.mintKinds, githubrate.CallerOf(ctx))
	c.mu.Unlock()
	return c.handoffTokens.Token(ctx, role, owner)
}

func (c *attestationKinds) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/compare/") {
		c.mu.Lock()
		c.compareKinds = append(c.compareKinds, githubrate.CallerOf(r.Context()))
		c.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(r)
}

//nolint:paralleltest // githubrest.SetTransport changes the process's GitHub transport.
func TestAttestationReadsGitHubUnderItsOwnKind(t *testing.T) {
	calls := &attestationKinds{}
	githubrest.SetTransport(calls)
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) { o.Tokens = calls })
	req.Verdict, req.FailedTasks = "pass", nil
	req.Commit, req.GrantID = "a-head-that-needs-compare", tester.grant(t)
	_ = h.complete(req)
	calls.mu.Lock()
	defer calls.mu.Unlock()
	minted := false
	for _, kind := range calls.mintKinds {
		switch kind {
		case "attestation":
			minted = true
		case HandoffPullRequestCaller:
		default:
			t.Fatalf("the attesting completion minted under the caller kinds %q, want the compare's under attestation", calls.mintKinds)
		}
	}
	if !minted {
		t.Fatalf("the attesting completion minted under the caller kinds %q, want one under attestation for its compare", calls.mintKinds)
	}
	if len(calls.compareKinds) == 0 {
		t.Fatal("the completion made no compare request")
	}
	for _, kind := range calls.compareKinds {
		if kind != "attestation" {
			t.Fatalf("the completion compared under the caller kinds %q, want each under attestation", calls.compareKinds)
		}
	}
}

func TestAttestationReadNamesTheRunsEntryWhileTheClaimServesTheEntryBefore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records := record.NewStore()
	ctx := context.Background()
	machine := machineOf(t, tester)
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the turn of entry 1's task: %v", err)
	}
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50, Branch: branch,
			HeadSHA: attesterJoinedHead, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, r := range open {
			if r.Ref.Task().String() == "c" {
				if _, _, err := records.EndRun(ctx, tx, r.Ref, ""); err != nil {
					return err
				}
			}
		}
		started := time.Now()
		run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
			Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 2, Task: "Attest the work of A and B again."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
					Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
		t.Fatalf("start a turn of the agent's own: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: phase.Testing,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: "c"}); err != nil {
		t.Fatalf("queue entry 2's task: %v", err)
	}
	if serving, entry := tester.claimNow(t).ServingAt(1, phase.Testing, claim.RoleTester); serving != 1 || entry != 1 {
		t.Fatalf("the claim serves run %d entry %d, want run 1 entry 1: the case is not INFRA-9239's", serving, entry)
	}
	req.Verdict, req.FailedTasks, req.GrantID = "pass", nil, tester.grant(t)
	completion(t, h.complete(req))
	if last := lastCompletion(t, facts); last.Entry != 1 || last.AttestationRead == nil || last.AttestationRead.Entry != 2 {
		t.Fatalf("the completion carries entry %d and the read %+v, want the claim's entry 1 and a read of the run's entry 2", last.Entry, last.AttestationRead)
	}
}

func TestAttestationCompletionSharesReworkAtTheJoinedHead(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			h, facts, attester, req := attestationHandoffFixture(t, role, nil)
			records := record.NewStore()
			setJoined := func(joinedA string) {
				t.Helper()
				if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return records.SetJoinedHeads(ctx, tx, attester.issue, 1, "c", req.Commit, map[string]string{"a": joinedA, "b": "source-b"})
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, attester.issue, 1, "a")
				if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
					return err
				}
				return records.PutReturnCounts(ctx, tx, attester.issue, 1, "a", record.ReturnCounts{Pass: 1})
			}); err != nil {
				t.Fatal(err)
			}
			if role == claim.RoleTester {
				pass := req
				pass.Verdict, pass.GrantID = "pass", attester.grant(t)
				refused(t, h.complete(pass), http.StatusConflict, "ATTESTATION_INPUT_RUNNING")
			}
			req.FailedTasks = []string{"a"}
			setJoined("another-a-head")
			req.GrantID = attester.grant(t)
			refused(t, h.complete(req), http.StatusConflict, "ATTESTATION_INPUT_RUNNING")
			if len(facts.recorded()) != 0 {
				t.Fatal("the refused reports applied a fact")
			}
			setJoined("source-a")
			req.GrantID = attester.grant(t)
			completion(t, h.complete(req))
			proof := lastCompletion(t, facts).AttestationRead
			if proof == nil || proof.Inputs["a"] != "source-a" || proof.Inputs["b"] != "source-b" {
				t.Fatalf("report proof = %+v, want both inputs read at the joined head", proof)
			}
		})
	}
}

func TestAttestationCompletionRechecksTheSharedRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		holdA, stale bool
	}{
		{name: "both_inputs_still_rework_the_joined_heads", holdA: true},
		{name: "only_the_unnamed_input_reworks"},
		{name: "an_input_passed_at_another_head_after_the_read", holdA: true, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, attester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) {
				if tc.stale {
					o.Completions = passInputAfterAttestationRead{CompletionRunner: o.Completions, pool: o.Pool}
				}
			})
			records := record.NewStore()
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				for _, id := range []string{"a", "b"} {
					if id == "a" && !tc.holdA {
						continue
					}
					task := storedTaskID(t, tx, records, attester.issue, 1, id)
					if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
						return err
					}
					if err := records.PutReturnCounts(ctx, tx, attester.issue, 1, id, record.ReturnCounts{Pass: 1}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			req.Summary, req.FailedTasks, req.GrantID = "A failed", []string{"a"}, attester.grant(t)
			answer := h.complete(req)
			if tc.stale {
				refused(t, answer, http.StatusConflict, "ATTESTATION_STALE_READ")
			} else {
				completion(t, answer)
				proof := lastCompletion(t, facts).AttestationRead
				if proof == nil || len(proof.Inputs) != 2 || proof.Inputs["a"] != "source-a" || proof.Inputs["b"] != "source-b" {
					t.Fatalf("report proof = %+v, want both heads the route read", proof)
				}
			}
			var evidence []record.Attestation
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				evidence, err = records.Attestations(ctx, tx, attester.issue, 1)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.stale {
				if keys := completionKeys(t, h, attester.issue); len(keys) != 0 || len(evidence) != 0 {
					t.Fatalf("the stale report left completion keys %v or evidence %+v", keys, evidence)
				}
				return
			}
			if len(evidence) != 1 || evidence[0].Task != "a" || evidence[0].SourceHead != "source-a" || evidence[0].Verdict != "fail" {
				t.Fatalf("evidence = %+v, want the failure of A and no pass of B", evidence)
			}
		})
	}
}

type passInputAfterAttestationRead struct {
	workflowcore.CompletionRunner
	pool *store.Pool
}

func (p passInputAfterAttestationRead) Apply(ctx context.Context, subject, key string, event composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error) {
	if err := store.Transact(ctx, p.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.SetPassedHead(ctx, tx, subject, 1, "b", "repaired-b"); err != nil {
			return err
		}
		task, err := recordtest.TaskOf(ctx, tx, records, subject, 1, "b")
		if err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed)
	}); err != nil {
		return corerun.Result[composed.WorkflowEffect]{}, err
	}
	return p.CompletionRunner.Apply(ctx, subject, key, event)
}

func TestAnUncountedRunsCompletionIsTakenWhileItsClaimServesTheEntryBefore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records, ctx := record.NewStore(), context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50, Branch: branch,
			HeadSHA: attesterJoinedHead, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, r := range open {
			if r.Ref.Task().String() == "c" {
				if _, _, err := records.EndRun(ctx, tx, r.Ref, ""); err != nil {
					return err
				}
			}
		}
		started := time.Now()
		_, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
			Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 0, Task: "Attest the work of A and B."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
					Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	req.Verdict, req.FailedTasks, req.GrantID = "pass", nil, tester.grant(t)
	completion(t, h.complete(req))
	if last := lastCompletion(t, facts); last.AttestationRead == nil || last.AttestationRead.Entry != 0 {
		t.Fatalf("the completion's read is %+v, want a read of the uncounted run's entry 0", last.AttestationRead)
	}
}

func TestTheAttestationWaitingRefusalNamesTheVerifying(t *testing.T) {
	t.Parallel()
	merge, step := record.TaskPlace{Kind: record.PlaceMerge}, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	stored := &record.StoredPlan{Tasks: []record.PlanTask{
		{Task: "x", State: record.TaskDone, Place: step}, {Task: "t", Needs: []string{"x"}},
		{Task: "m", Needs: []string{"t"}, Merges: true, State: record.TaskDone, Place: merge}}}
	for _, state := range []record.TaskState{record.TaskPassed, record.TaskRunning} {
		held := record.PlanTask{Task: "t", State: state, StepWait: record.StepWaitVerifying}
		if got := attestationWaitingMessage(stored, held); !strings.Contains(got, "verifying of task m") ||
			strings.Contains(got, "inputs or its gate") {
			t.Errorf("the refusal of t, %s and held while m verifies = %q, want it to name m's verifying", state, got)
		}
	}
	waiting := record.PlanTask{Task: "t", State: record.TaskRunning, StepWait: record.StepWaitAttestation}
	if got := attestationWaitingMessage(stored, waiting); !strings.Contains(got, "inputs or its gate") {
		t.Errorf("the refusal of t waiting for attestation = %q, want its inputs or its gate", got)
	}

	held := record.PlanTask{Task: "t", State: record.TaskPassed, StepWait: record.StepWaitVerifying}
	for _, tc := range []struct {
		name string
		m    record.PlanTask
		want string
	}{
		{"m named at its step, x the sink", record.PlanTask{Task: "m", State: record.TaskDone, Place: step, VerifyingOver: true}, "verifying of task m,"},
		{"unnamed rows, m done at its merge, x the sink", record.PlanTask{Task: "m", State: record.TaskDone, Place: merge}, "verifying of task m,"},
		{"unnamed rows, m done at its step, x the sink", record.PlanTask{Task: "m", State: record.TaskDone, Place: step}, "verifying of its issue,"},
	} {
		moved := &record.StoredPlan{Tasks: []record.PlanTask{tc.m, held, {Task: "x", Needs: []string{"m"}, State: record.TaskWaiting}}}
		if got := attestationWaitingMessage(moved, held); !strings.Contains(got, tc.want) {
			t.Errorf("%s: the refusal of t = %q, want %q", tc.name, got, tc.want)
		}
	}
	sink := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "m", Needs: []string{"t"}, State: record.TaskDone, Place: step}, held}}
	if got := attestationWaitingMessage(sink, held); !strings.Contains(got, "verifying of task m,") {
		t.Errorf("unnamed rows, m the done sink at its step: the refusal of t = %q, want it to name m's verifying", got)
	}
}
