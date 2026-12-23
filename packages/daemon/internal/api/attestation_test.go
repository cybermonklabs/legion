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
	// The workflow core decides the completion (Options.Completions), its failed inputs among it;
	// facts records every fact the route applies.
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
	// The live claim must serve C's stored run, not the default run the issue seed opened, which
	// ends first: the issue's work is its plan's. A and B passed in runs of their own implementers,
	// as every passed task did, which the workflow reads for the attestation of each.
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
		// The issue seed's default task goes with its run, so C is the plan's one task that no
		// task needs, as intake requires (record.HoldPlanSinks). The store removes only a waiting
		// or stopped task, so it is stopped first.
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

// An attester's failure naming its failed inputs wrongly is the workflow core's to refuse,
// FAILED_TASKS_REQUIRED or FAILED_TASK_INVALID, with its key unspent; the corrected report takes
// its own key and applies.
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

// An attester's failure that names only inputs whose work is already on main, each one's own pull
// request merged, stands (R7): the completion is taken and spends its key, the issue records a
// defect of kind defect for each input, at the attester's role and the head its completion names,
// whose text names the input and holds the report (its record and summary), the owning architect is
// told of each (defect-reported), and c reaches its merge gate with neither input returned. The
// control, the same failure with no pull request merged, records no defect and returns both inputs.
func TestAttestationFailureOfInputsOnMainStandsAndRecordsTheirDefects(t *testing.T) {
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
					_, err := records.WaitForJoin(ctx, tx, key, 1, "c", time.Now())
					return err
				}
				if tc.inputMoved {
					// Keep C's recorded join intact. B passed again after C read source-b.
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
	if err := pool.QueryRow(t.Context(), `select verdict, handoff_record from phases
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
	if err := h.store.Pool().QueryRow(t.Context(), `select handoff_record, verdict from phases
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
	// A join can refresh an attester's inputs without returning work. The step receipt, not
	// the join counter, says whether the failure returned C to a step.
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

// mergeTaskPullRequests records the own pull request of each task of tasks of key, generation 1,
// merged at the task's passed head, source-<task>.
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
	tokens := &attestationTokenCalls{}
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) { o.Tokens = tokens })
	req.Verdict, req.FailedTasks = "pass", nil
	invalid := req
	invalid.Commit, invalid.PlanRating, invalid.PlanReason, invalid.GrantID = "a-head-that-needs-compare", new(0), new("invalid"), tester.grant(t)
	refused(t, h.complete(invalid), http.StatusBadRequest, "PLAN_RATING_INPUT")
	if tokens.mints.Load() != 0 || len(facts.recorded()) != 0 {
		t.Fatal("invalid plan-rating form minted a GitHub token or recorded a fact")
	}
	req.GrantID = tester.grant(t)
	completion(t, h.complete(req))
	before := tokens.mints.Load()
	// The same recorded completion must not be rejudged against an unavailable comparison. The
	// first accepted identity, not today's input state, answers its replay. The completion passed
	// task c, so no wait of its step can stand; its joined head moves.
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(ctx, tx, tester.issue, 1, "c", "another-joined-head", nil)
	}); err != nil {
		t.Fatal(err)
	}
	req.GrantID = tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if tokens.mints.Load() != before || len(facts.recorded()) != 1 {
		t.Fatal("a replay minted a token or reapplied the completion")
	}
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

// An attesting completion that names a head the inputs' recorded join does not hold compares each
// input with that head on GitHub, minting the token and comparing under the attestation kind, so
// none of its calls counts under other; the handoff's own pull request read keeps its kind.
func TestAttestationReadsGitHubUnderItsOwnKind(t *testing.T) {
	// Not parallel: githubrest.SetTransport changes the process's GitHub transport.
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

// INFRA-9239: the tester's step entered again at the head the pull request stands at, on entry 2,
// while the tester's claim, in a turn of its own, still serves entry 1 and holds entry 2's task
// unconfirmed. The workflow core takes a completion of the entry before at the recorded head, so
// the route's ancestry read names the entry of the run the completion is of, not the claim's, and
// the completion is taken. The control that a read of an entry the run has left is still refused
// is the core's (step_attest_test.go).
func TestAttestationReadNamesTheRunsEntryWhileTheClaimServesTheEntryBefore(t *testing.T) {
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
					if id == "a" {
						if err := records.HoldTask(ctx, tx, task, ""); err != nil {
							return err
						}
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

// The restore path (Review11126, Review11126Deep on #11126): a rollback's roll forward marks the
// step's run uncounted, and the boot opens a run of entry 0 in its place
// (record.Store.OpenUncountedStep, workflow's OpenUncountedRuns), while the claim still serves the
// entry the ended run raised, 1. The route's ancestry read names the open run's entry, 0
// (readEntry), and rule 14c compares entries only where both are above 0, so the completion is
// taken rather than refused at every try.
func TestAnUncountedRunsCompletionIsTakenWhileItsClaimServesTheEntryBefore(t *testing.T) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records, ctx := record.NewStore(), context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50, Branch: branch,
			HeadSHA: "joined-head", State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		// The fixture's run of c's step raised entry 1, the entry the claim serves; it ends, and
		// the boot opens the step's run again with no entry raised.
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

// A completion of a task whose step waits is refused as ATTESTATION_WAITING, and the refusal names
// the wait: a task held while the merging task verifies, passed or running, names that verifying and
// that task, not its inputs or its gate (the fault it catches); a wait for attestation keeps the
// gate's words.
func TestTheAttestationWaitingRefusalNamesTheVerifying(t *testing.T) {
	t.Parallel()
	stored := &record.StoredPlan{Tasks: []record.PlanTask{
		{Task: "x"}, {Task: "t", Needs: []string{"x"}}, {Task: "m", Needs: []string{"t"}, Merges: true}}}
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
}
