package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A role that stands at two steps of a task completes each, and the key names the place of the step
// where the task names the role at two places. In `implementer tester:a reviewer tester:a`, the
// tester's completions of steps 2 and 4 name one handoff record and the verdict pass in pass 0,
// with no return between, yet take distinct keys, `:p2` and `:p4`, so each is a fact of its own and
// the second is not answered HANDOFF_ALREADY_RECORDED. The harness records facts and runs no
// workflow (newHandoffHarness), so this checks the keys; the workflow judges the second on its own
// (HANDOFF_NOT_NEW). A role at one place keys its completion with no place.
func TestTwoCompletionsOfOneRoleInOnePassAreTwoFacts(t *testing.T) {
	h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-208"
	seedStepsOf(t, h, key, "implementer", "tester:a", "reviewer", "tester:a")
	seedIssueAt(t, h, key, phase.Testing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.writeHandoff("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}
	completion(t, h.complete(request))

	runTaskAt(t, h, key, 4)
	request.GrantID = tester.grant(t)
	if answer := h.complete(request); answer.Code != http.StatusOK {
		t.Fatalf("the tester's completion of step 4 = %d %s, want it applied as a fact of its own", answer.Code, answer.Body)
	}
	prefix := "handoff:" + key + ":1:1:1:tester:testing:a:0:" + written + ":pass"
	if got, want := completionKeys(t, h, key), []string{prefix + ":p2", prefix + ":p4"}; !slices.Equal(got, want) {
		t.Fatalf("the completion keys of %s = %q, want %q", key, got, want)
	}
}

// runTaskAt runs task a of key's plan at step place.
func runTaskAt(t *testing.T, h *harness, key string, place int) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("run task a of %s at step %d: %v", key, place, err)
	}
}

// seedStepsOf gives key, at generation 1, the owner's plan of task a whose steps are words, each
// `role` or `role:key`, with the type plan.BuiltinRoles gives its role, each named as a plan's
// write names its agents (record.NameAgents), the task waiting at no act: the issue is seeded over
// it next (recordtest.SeedAt), which puts the task where the issue stands.
func seedStepsOf(t *testing.T, h *harness, key string, words ...string) {
	t.Helper()
	builtin := plan.BuiltinRoles()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting}
		steps := make([]record.PlanStep, 0, len(words))
		for i, word := range words {
			name, agentKey, _ := strings.Cut(word, ":")
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: i + 1, Role: name, AgentKey: agentKey, Type: builtin[name].Type})
		}
		return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the steps %v of %s: %v", words, key, err)
	}
}

// seedEndedRun writes a run of task a's step at place of key, at generation 1, under token, whose
// start raised entry, and ends it, as a start and the move off that step leave it
// (record.Store.StartRun, EndRun): a phase worker's entry is its run's.
func seedEndedRun(t *testing.T, h *harness, key string, place int, token claim.Token, entry int64) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		latest, found, err := records.LatestRun(ctx, tx, key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: place})
		if err != nil {
			return err
		}
		if found && latest.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
				return err
			}
		}
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: place},
			record.RunStart{Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: entry, Task: "work step " + string(rune('0'+place))},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Step: place, Kind: record.PlaceStep, Agent: string(token), StartedAt: &at}
				}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("seed the ended run of step %d of %s under %s at entry %d: %v", place, key, token, entry, err)
	}
}

// A late completion of a role's later step is held to the run of that step, the run whose entry it
// serves. In `implementer:a reviewer:r implementer:a reviewer:r`, the review of step 4 requested
// changes before the reviewer completed, so the task stands at step 3, between the reviewer's two
// steps, and the reviewer's claim still serves step 4's entry. Its completion is applied, its key
// naming step 4 (`:p4`). The control is the same completion serving an entry no run of the reviewer
// stands on: refused HANDOFF_NOT_CURRENT_PHASE, with no fact applied.
func TestALateCompletionOfARolesLaterStepIsHeldToThatStep(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		served int64
		taken  bool
	}{
		{"serving step 4's entry", 4, true},
		{"the control: serving an entry no run stands on", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedStepsOf(t, h, key, "implementer:a", "reviewer:r", "implementer:a", "reviewer:r")
			seedIssueAt(t, h, key, phase.Implementing)
			seedPullRequest(t, h, key, headSHA)
			reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
			seedEndedRun(t, h, key, 2, reviewer.token, 2)
			seedEndedRun(t, h, key, 4, reviewer.token, 4)
			runTaskAt(t, h, key, 3)
			takeTask(t, h, reviewer.token, "outbox:77", "review "+key, tc.served, 1)

			answer := h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "changes requested",
				HandoffID: reviewer.writeHandoff("review", 2), HandoffVersion: 2})
			if !tc.taken {
				refused(t, answer, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts after the refusal = %#v, want none applied", got)
				}
				return
			}
			completion(t, answer)
			if got := facts.recorded(); len(got) != 1 {
				t.Fatalf("facts after the completion = %#v, want the one completion applied", got)
			}
			if keys := completionKeys(t, h, key); len(keys) != 1 || !strings.HasSuffix(keys[0], ":p4") {
				t.Fatalf("the completion keys of %s = %q, want one, naming step 4 (:p4)", key, keys)
			}
		})
	}
}

// A same-head old turn belongs to another step, except when the role has only one step.
func TestTheRouteRefusesATurnOfARolesOtherStep(t *testing.T) {
	for _, other := range []bool{true, false} {
		name := "the turn of step 2 completing while step 4 runs"
		if !other {
			name = "the control: a role at one step handed again at the same head"
		}
		t.Run(name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			words := []string{"implementer", "tester:a", "reviewer"}
			if other {
				words = append(words, "tester:a")
			}
			seedStepsOf(t, h, "LEGION-208", words...)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			if other {
				seedEndedRun(t, h, "LEGION-208", 2, tester.token, 1)
			}
			place := 2
			if other {
				place = 4
			}
			seedEndedRun(t, h, "LEGION-208", place, tester.token, 3)
			runTaskAt(t, h, "LEGION-208", place)
			takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)
			answer := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
				Commit: headSHA, HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1})
			if !other {
				completion(t, answer)
				if got := facts.recorded(); len(got) != 1 {
					t.Fatalf("facts = %#v, want one", got)
				}
				return
			}
			message := refused(t, answer, http.StatusConflict, intake.StaleEntryCode)
			for _, want := range []string{"this completion is at commit " + headSHA + " while the pull request the record holds is at head " + headSHA,
				"the entry this completion serves is of another step or retro this claim ran, or of a run of this step that the task left for one of them", "nothing was recorded"} {
				if !strings.Contains(message, want) {
					t.Fatalf("refusal = %q, want %q", message, want)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none", got)
			}
		})
	}
}

// After reviewer-2 requests changes at step 4, the task returns to step 1.
// Its completion still reports step 4's run, not the first reviewer's nearer step 2.
// The first reviewer's claim, which ran step 2, serving step 4's entry reports step 4's run too,
// whose worker is reviewer-2, so the worker fence refuses it: the fence reads the run the
// completion reports, not the completing claim's own run nor the role's nearest step.
func TestALateCompletionIsFencedAgainstItsReportedStepsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent claim.Agent // "" for the first reviewer's claim, which ran step 2
		taken bool
	}{
		{"reviewer-2 reports step 4 after the return to step 1", "reviewer-2", true},
		{"the claim that ran step 2 reporting step 4 is refused", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedStepsOf(t, h, key, "implementer", "reviewer", "implementer", "reviewer")
			seedIssueAt(t, h, key, phase.Implementing)
			seedPullRequest(t, h, key, headSHA)
			first := newLiveClaim(t, h, key, claim.RoleReviewer)
			second, err := claim.AgentToken(testProject, key, "reviewer-2")
			if err != nil {
				t.Fatal(err)
			}
			seedEndedRun(t, h, key, 2, first.token, 2)
			seedEndedRun(t, h, key, 4, second, 4)
			// The change-request event has already ended step 4 and returned the task.
			runTaskAt(t, h, key, 1)
			reviewer := first
			if tc.agent != "" {
				token, err := claim.AgentToken(testProject, key, tc.agent)
				if err != nil {
					t.Fatal(err)
				}
				reviewer = liveClaimOnRole(t, h, key, token, claim.RoleReviewer)
			}
			takeTask(t, h, reviewer.token, "outbox:77", "review "+key, 4, 1)
			written := reviewer.writeHandoff("review", 2)
			answer := h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "changes requested",
				HandoffID: written, HandoffVersion: 2})
			if !tc.taken {
				if message := refused(t, answer, http.StatusConflict, "HANDOFF_NOT_THE_STEPS_WORKER"); !strings.Contains(message, string(second)+" works its step") {
					t.Fatalf("refusal = %q, want it to name %s, step 4's worker", message, second)
				}
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts after the refused claim = %#v, want none", got)
				}
				if keys := completionKeys(t, h, key); len(keys) != 0 {
					t.Fatalf("completion keys after the refused claim = %q, want none", keys)
				}
				return
			}
			completion(t, answer)
			got := facts.recorded()
			if len(got) != 1 {
				t.Fatalf("facts after the late report = %#v, want one completion", got)
			}
			report, ok := got[0].(intake.HandoffComplete)
			if !ok || report.Claim != second || report.Entry != 4 || report.Task != "a" || report.HandoffRecord != written {
				t.Fatalf("late report = %#v, want reviewer-2's step-4 entry and handoff", got[0])
			}
			if keys := completionKeys(t, h, key); len(keys) != 1 || !strings.HasSuffix(keys[0], ":p4") {
				t.Fatalf("completion keys = %q, want one naming step 4 (:p4)", keys)
			}
		})
	}
}
