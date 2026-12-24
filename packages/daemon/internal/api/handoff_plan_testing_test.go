package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedCheckerStepOf writes the plan before the issue is seeded at step: task a of
// `implementer checker`, whose plan defines checker of the type kind.
func seedCheckerStepOf(t *testing.T, h *harness, key string, kind plan.Type) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: kind},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 2, []record.PlanRole{{Issue: key, Generation: 1, Role: "checker", PlanVersion: 2, Type: kind, Prompt: "# Checker"}})
	})
	if err != nil {
		t.Fatalf("seed the checker's step of %s: %v", key, err)
	}
}

// planTestRecord is the body of the test record the daemon writes for a plan role's completion.
type planTestRecord struct {
	Head    string `json:"head"`
	Verdict string `json:"verdict"`
}

// A step of the type testing of a role the issue's plan defines is decided as the tester's step
// is, so the daemon writes the test record of the checker's completion, which carries no report:
// one record of phase test, under the session the checker's claim registered (its step_session),
// whose body is the completion's head and verdict alone, without its summary.
// The fact names that record and carries no report, and it carries the check states serial that
// Dispatch's answer to the write names, none where the answer names none. The answer says the
// verdict was not taken where the record carries a serial. A step of the type review writes no
// record and carries no serial.
func TestAPlanTestingStepWritesItsTestRecord(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		kind   plan.Type
		serial *int64
	}{
		{"a testing step whose record carries serial 3", plan.TypeTesting, new(int64(3))},
		{"a testing step whose record carries no serial", plan.TypeTesting, nil},
		{"control: a review step", plan.TypeReview, new(int64(3))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()})
			h.handoffs.testSerial = tc.serial
			seedCheckerStepOf(t, h, key, tc.kind)
			seedIssueAt(t, h, key, phase.Step)
			seedPullRequest(t, h, key, headSHA)
			seedEntry(t, h, key, "checker", 1)
			checker := newLiveClaim(t, h, key, "checker")
			takeTask(t, h, checker.token, "outbox:77", "check "+key, 1, 1)

			answer := completion(t, h.complete(HandoffCompleteRequest{GrantID: checker.grant(t), Summary: "Every check ran.", Verdict: "pass",
				Commit: headSHA}))

			fact := lastCompletion(t, facts)
			if fact.Role != "checker" || fact.Report != "" {
				t.Fatalf("the completion = %+v, want the checker's with no report", fact)
			}
			if tc.kind != plan.TypeTesting {
				if len(h.handoffs.written) != 0 || fact.HandoffRecord != "" || fact.StatesSerial != nil || answer.Notice != nil {
					t.Fatalf("the review step wrote %+v, its fact %+v, its answer %+v; want no record, no serial and no notice",
						h.handoffs.written, fact, answer)
				}
				return
			}
			if len(h.handoffs.written) != 1 {
				t.Fatalf("the daemon wrote the handoff records %+v, want one test record", h.handoffs.written)
			}
			written := h.handoffs.written[0]
			var body planTestRecord
			decoder := json.NewDecoder(strings.NewReader(written.body))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil || written.phase != "test" || written.session != checker.session ||
				body != (planTestRecord{Head: headSHA, Verdict: "pass"}) {
				t.Fatalf("the record written = %+v (body %+v, %v), want phase test for the checker's session %s with its head and verdict alone",
					written, body, err, checker.session)
			}
			if fact.HandoffRecord != written.record.ID || fact.HandoffVersion != written.record.Version || fact.Session != checker.session ||
				(fact.StatesSerial == nil) != (tc.serial == nil) || tc.serial != nil && *fact.StatesSerial != *tc.serial {
				t.Fatalf("the completion = %+v, want it to name record %s version %d for session %s with the record's serial %v",
					fact, written.record.ID, written.record.Version, checker.session, tc.serial)
			}
			if (answer.Notice != nil && answer.Notice.Code == verdictNotTakenCode) != (tc.serial != nil) {
				t.Fatalf("the answer = %+v, want the notice that the verdict was not taken only where the record carries a serial", answer)
			}
		})
	}
}

// checkerAtItsStep seeds key at the checker's step of task a of `implementer checker`, whose plan
// defines checker of the type testing (seedCheckerStepOf), with the pull request open at the head
// and the checker's live claim working entry 1 there, and answers that claim.
func checkerAtItsStep(t *testing.T, h *harness, key string) liveClaim {
	t.Helper()
	seedCheckerStepOf(t, h, key, plan.TypeTesting)
	seedIssueAt(t, h, key, phase.Step)
	seedPullRequest(t, h, key, headSHA)
	seedEntry(t, h, key, "checker", 1)
	checker := newLiveClaim(t, h, key, "checker")
	takeTask(t, h, checker.token, "outbox:77", "check "+key, 1, 1)
	return checker
}

// checkerAfterTheCritic seeds key at the critic's step of task a of `implementer critic checker`,
// whose plan defines critic of the type review and checker of the type testing, both of which run
// as the phase step, with the pull request open at the head. The critic's pass moves the task on to
// the checker's step 3, whose start the checker's live claim takes, and it answers that claim.
func checkerAfterTheCritic(t *testing.T, h *harness, key string) liveClaim {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "critic", Type: plan.TypeReview},
			{Issue: key, Generation: 1, Task: "a", Position: 3, Role: "checker", Type: plan.TypeTesting},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 2, []record.PlanRole{
			{Issue: key, Generation: 1, Role: "critic", PlanVersion: 2, Type: plan.TypeReview, Prompt: "# Critic"},
			{Issue: key, Generation: 1, Role: "checker", PlanVersion: 2, Type: plan.TypeTesting, Prompt: "# Checker"},
		})
	})
	if err != nil {
		t.Fatalf("seed the critic's and the checker's steps of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Step)
	seedPullRequest(t, h, key, headSHA)
	seedEntry(t, h, key, "critic", 1)
	critic := newLiveClaim(t, h, key, "critic")
	takeTask(t, h, critic.token, "outbox:76", "criticise "+key, 1, 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: critic.grant(t), Summary: "The design holds.", Verdict: "pass", Commit: headSHA}))
	if place, _ := taskAStanding(t, h, key); place != (record.TaskPlace{Kind: record.PlaceStep, Position: 3}) {
		t.Fatalf("task a of %s stands at %+v after the critic's pass, want the checker's step 3", key, place)
	}
	checker := newLiveClaim(t, h, key, "checker")
	takeStart(t, h, checker.token, key, "checker")
	return checker
}

// taskAStanding is the place of task a of key's plan at generation 1 and its pass, as the store
// holds them now.
func taskAStanding(t *testing.T, h *harness, key string) (record.TaskPlace, int) {
	t.Helper()
	var place record.TaskPlace
	pass, found := 0, false
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, key, 1)
		if err != nil || stored == nil {
			return err
		}
		if task, ok := stored.TaskOf("a"); ok {
			place, pass, found = task.Place, task.Counts.Pass, true
		}
		return nil
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", key, err)
	}
	if !found {
		t.Fatalf("the plan of %s holds no task a", key)
	}
	return place, pass
}

// A testing step's completion sent again under its key is answered alike for the tester and for a
// role the issue's plan defines at a step of the type testing (answerKeyApplied). The completion
// passes on a test record that carries a check states serial, so its task waits at the step, and
// the daemon writes one test record: the tester's of its report, the checker's of its head and
// verdict (planTestingBody). The completion is then sent again under the same key: the daemon
// writes its record again under that key with exactly the first write's body, which Dispatch
// answers with the record it holds, and the resend is answered 409 HANDOFF_ALREADY_RECORDED. It
// writes no second record, applies no fact, stores no key and moves nothing.
//   - Sent again unchanged.
//   - Sent again with only a reworded summary: the key leaves the summary out, and so does each
//     record body, so the resend is that completion for both roles.
func TestAPlanTestingStepsCompletionSentAgainIsReplayedAsTheTestersIs(t *testing.T) {
	const key = "LEGION-208"
	for _, role := range []claim.Role{claim.RoleTester, "checker"} {
		for _, tc := range []struct {
			name    string
			summary string
		}{
			{name: "sent again unchanged", summary: "Every check ran."},
			{name: "resend with only a reworded summary", summary: "Every check ran, and the flaky one twice."},
		} {
			t.Run(string(role)+": "+tc.name, func(t *testing.T) {
				h, facts, _ := statesHarness(t)
				h.handoffs.testSerial = new(int64(3))
				var writes []dispatch.HandoffWrite
				h.handoffs.beforeHandoff = func(write dispatch.HandoffWrite) { writes = append(writes, write) }
				var worker liveClaim
				var req HandoffCompleteRequest
				waits := phase.Step
				if role == claim.RoleTester {
					seedIssueAt(t, h, key, phase.Testing)
					seedPullRequest(t, h, key, headSHA)
					worker = newLiveClaim(t, h, key, claim.RoleTester)
					req.Report, waits = worker.report("test", 1), phase.Testing
				} else {
					worker = checkerAtItsStep(t, h, key)
				}
				req.GrantID, req.Summary, req.Verdict, req.Commit = worker.grant(t), "Every check ran.", "pass", headSHA
				completion(t, h.complete(req))
				assertIssuePhase(t, h, waits)
				if len(writes) != 1 || len(h.handoffs.written) != 1 || writes[0].Phase != "test" {
					t.Fatalf("the completion wrote %+v and Dispatch holds %+v, want one test record", writes, h.handoffs.written)
				}
				first, records, keys, applied := writes[0], slices.Clone(h.handoffs.written), completionKeys(t, h, key), len(facts.recorded())

				again := req
				again.Summary, again.GrantID = tc.summary, worker.grant(t)
				refused(t, h.complete(again), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
				if len(writes) != 2 || writes[1] != first {
					t.Fatalf("the completion sent again wrote %+v, want its record written again exactly as first written, %+v", writes[1:], first)
				}
				if !reflect.DeepEqual(h.handoffs.written, records) {
					t.Fatalf("Dispatch holds %+v after the completion sent again, want the first record alone, %+v", h.handoffs.written, records)
				}
				if got := completionKeys(t, h, key); !slices.Equal(got, keys) {
					t.Fatalf("the completion keys after the completion sent again = %q, want %q", got, keys)
				}
				if got := len(facts.recorded()); got != applied {
					t.Fatalf("the completion sent again applied %d facts, want none", got-applied)
				}
				assertIssuePhase(t, h, waits)
			})
		}
	}
}

// A completion of a step of the type testing of a role the issue's plan defines, sent again after
// the move it was taken for sent its task back, is answered as the tester's is: the move raised
// the task's pass, which is in the completion's key, so the route finds the completion under its
// key at the pass it was taken at, and answers 409 HANDOFF_ALREADY_RECORDED naming that pass. The
// resend writes no test record, applies no fact, stores no key and changes neither the checker's
// row nor where the task stands.
//   - The checker's fail on a test record that carries no serial sends its task back to the
//     implementer's step.
//   - The checker's pass on a test record that carries a serial waits, and a state that fails at
//     the tested head sends the task back to the implementer's step.
//   - The checker at step 3 of `implementer critic checker` fails naming step 2, the critic's: the
//     task stands in the phase step, the phase its completion is of, at another step.
func TestAPlanTestingStepsCompletionSentAgainAfterItsTaskWentBackIsAlreadyRecorded(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name     string
		serial   bool
		critic   bool
		verdict  string
		returnTo *int
		back     phase.Phase
		at       int
	}{
		{name: "the verdict sent the task back to the implementer", verdict: "fail", back: phase.Implementing, at: 1},
		{name: "the check states sent the task back to the implementer", serial: true, verdict: "pass", back: phase.Implementing, at: 1},
		{name: "the verdict sent the task back to an earlier step of a role the plan defines", critic: true, verdict: "fail", returnTo: new(2),
			back: phase.Step, at: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, handlers := statesHarness(t)
			if tc.serial {
				h.handoffs.testSerial = new(int64(1))
			}
			var writes []dispatch.HandoffWrite
			h.handoffs.beforeHandoff = func(write dispatch.HandoffWrite) { writes = append(writes, write) }
			var checker liveClaim
			if tc.critic {
				checker = checkerAfterTheCritic(t, h, key)
			} else {
				checker = checkerAtItsStep(t, h, key)
			}
			_, taken := taskAStanding(t, h, key)
			req := HandoffCompleteRequest{GrantID: checker.grant(t), Summary: "Every check ran.", Verdict: tc.verdict, Commit: headSHA,
				ReturnTo: tc.returnTo}
			completion(t, h.complete(req))
			if tc.serial {
				assertIssuePhase(t, h, phase.Step)
				applyStates(t, h, handlers, key, "acme/widgets", headSHA, 1, intake.DispatchCheckState{Check: "k1", State: "no", Reason: "fail"})
			}
			assertIssuePhase(t, h, tc.back)
			place, pass := taskAStanding(t, h, key)
			if want := (record.TaskPlace{Kind: record.PlaceStep, Position: tc.at}); place != want || pass != taken+1 {
				t.Fatalf("task a stands at %+v at pass %d after the move, want %+v at pass %d", place, pass, want, taken+1)
			}
			if len(writes) != 1 {
				t.Fatalf("the completion wrote %+v, want one test record", writes)
			}
			records, keys, applied := slices.Clone(h.handoffs.written), completionKeys(t, h, key), len(facts.recorded())
			row := phaseRowOf(t, h, key, "checker")
			if row == nil || row.HandoffRecord == "" {
				t.Fatalf("the checker's row = %+v, want it to name the test record of its completion", row)
			}

			req.GrantID = checker.grant(t)
			message := refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			if !strings.Contains(message, fmt.Sprintf("(pass %d through it)", taken)) {
				t.Fatalf("the resend was answered %q, want it to name the pass %d the completion was taken at", message, taken)
			}
			if len(writes) != 1 || !reflect.DeepEqual(h.handoffs.written, records) {
				t.Fatalf("the resend wrote %+v and Dispatch holds %+v, want no write and the first record alone", writes[1:], h.handoffs.written)
			}
			if got := completionKeys(t, h, key); !slices.Equal(got, keys) {
				t.Fatalf("the completion keys after the resend = %q, want %q", got, keys)
			}
			if got := len(facts.recorded()); got != applied {
				t.Fatalf("the resend applied %d facts, want none", got-applied)
			}
			if after := phaseRowOf(t, h, key, "checker"); after == nil || !reflect.DeepEqual(*after, *row) {
				t.Fatalf("the checker's row after the resend = %+v, want it as it stood, %+v", after, *row)
			}
			assertIssuePhase(t, h, tc.back)
			if after, again := taskAStanding(t, h, key); after != place || again != pass {
				t.Fatalf("task a stands at %+v at pass %d after the resend, want %+v at pass %d", after, again, place, pass)
			}
		})
	}
}
