package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func attestationHandoffFixture(t *testing.T, role claim.Role) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	return attestationHandoffFixtureForRun(t, role, false, nil)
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
	h, facts, tester, req := attestationHandoffFixture(t, role)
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
				h, facts, attester, req := attestationHandoffFixture(t, role)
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
		wait       bool
		samePlace  bool
		inputMoved bool
	}{
		{name: "unchanged_join"},
		{name: "current_step_waits_for_a_join", wait: true},
		{name: "rejoin_returns_to_the_ended_tests_place", wait: true, samePlace: true},
		{name: "current_input_passed_at_a_new_head", inputMoved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-211"
			h, facts, tester, req := attestationHandoffFixtureForRun(t, claim.RoleTester, true, nil)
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
			if answer := h.complete(req); answer.Code != http.StatusOK {
				t.Fatalf("the ended tester's completion = %d %s, want 200", answer.Code, answer.Body)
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
	t.Parallel()
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester)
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

func TestAttestationCompletionSharesReworkAtTheJoinedHead(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			h, facts, attester, req := attestationHandoffFixture(t, role)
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
		})
	}
}

func TestAnUncountedRunsCompletionIsTakenWhileItsClaimServesTheEntryBefore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester)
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
}
