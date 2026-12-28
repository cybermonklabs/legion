package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnOpenReporterPassesDeliveredWorkAtTheHeadItRead(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		task string
		role claim.Role
		step int
	}{
		{name: "own tester", task: "a", role: claim.RoleTester, step: 2},
		{name: "joining reviewer", task: "c", role: claim.RoleReviewer, step: 1},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name                    string
				agent                   claim.Agent
				readHead, deliveredHead string
				closes                  bool
			}{
				{name: "independent exact head", agent: "checker", readHead: headOne, deliveredHead: headOne, closes: true},
				{name: "stale non-carried head", agent: "checker", readHead: headEarlier, deliveredHead: headOne},
				{name: "author at exact head", agent: "impl-a", readHead: headOne, deliveredHead: headOne},
				{name: "author at unchanged delivered head", agent: "impl-a", readHead: headEarlier, deliveredHead: headEarlier},
			} {
				t.Run(tc.name, func(t *testing.T) {
					const mergeA = "merge-delivered-a"
					a := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)}
					var tasks []planTask
					if route.task == "a" {
						a.steps, a.agents, a.state, a.place = append(a.steps, "tester"), append(a.agents, tc.agent), record.TaskRunning, stepPlace(2)
						tasks = []planTask{a}
					} else {
						tasks = []planTask{a, {id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{tc.agent}, needs: []string{"a"},
							state: record.TaskRunning, place: stepPlace(1)}}
					}
					f := newAttestationFixture(t, tasks...)
					f.engine.cfg.ProductionCheckRole = ""
					key, gen := f.issue.Key, f.issue.Generation
					apply := applyFactsRaw(t, f.pool, f.engine)
					records := record.NewStore()
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						ctx := t.Context()
						if err := records.SetPassedHead(ctx, tx, key, gen, "a", headEarlier); err != nil {
							return err
						}
						if err := records.SetJoinedHeads(ctx, tx, key, gen, "a", headEarlier, nil); err != nil {
							return err
						}
						if route.task == "a" {
							return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
								HandoffCommit: headEarlier, HandoffRecord: "implementation-a", HandoffVersion: 1, CompletedAt: stepClock})
						}
						return records.SetJoinedHeads(ctx, tx, key, gen, "c", tc.readHead, map[string]string{"a": headEarlier})
					})
					deliverStart(t, f.pool, key, route.task, route.role)
					var reporter record.Run
					for _, run := range openRunsNow(t, f.pool, key) {
						if run.Ref.Task().String() == route.task && run.Role == route.role {
							reporter = run
						}
					}
					storedPlan := recoveryPlan(t, f)
					step := storedPlan.Steps[route.task][route.step-1]
					expectedClaim, err := record.StepRunClaim(f.issue.Project, key, route.role, step, true)
					if err != nil {
						t.Fatal(err)
					}
					authors, known := storedPlan.ImplementationAuthors("a")
					if !known || slices.Contains(authors, string(step.AgentName())) != (tc.agent == "impl-a") {
						t.Fatalf("the plan records A's authors as %v and the reporter as %s, want this test's author or independent assignment", authors, step.AgentName())
					}
					if reporter.Entry.Entry == 0 || reporter.Claim != expectedClaim || reporter.Ref.Place().Place != route.step {
						t.Fatalf("before merge the %s's open run names claim %s, entry %d, and place %+v, want %s's entry at %s step %d",
							route.role, reporter.Claim, reporter.Entry.Entry, reporter.Ref.Place(), expectedClaim, route.task, route.step)
					}
					pullA := f.pulls["a"]
					pullA.HeadSHA, pullA.Base = headEarlier, f.issue.DefaultBranch
					seedPR(t, f.pool, pullA)
					mustTake(t, "A's externally observed merge", apply("merge-a", intake.PullRequestMerged{Repo: pullA.Repo, Number: pullA.Number,
						HeadSHA: tc.deliveredHead, MergeSHA: mergeA, Base: f.issue.DefaultBranch, MergedAt: stepClock}))
					if got := storedPullRequest(t, f.pool, pullA.Repo, pullA.Number); got == nil || got.State != record.PullRequestMerged ||
						got.HeadSHA != tc.deliveredHead || got.MergeSHA != mergeA || !got.MergedAsOwn {
						t.Fatalf("A's observed delivery is %+v, want its own pull request merged at %s", got, tc.deliveredHead)
					}
					finalMerge := mergeA
					if route.task == "c" {
						pullC := f.pulls["c"]
						pullC.HeadSHA, pullC.Base = tc.readHead, f.issue.DefaultBranch
						seedPR(t, f.pool, pullC)
						mustTake(t, "the review decision", apply("approval", intake.PullRequestReview{Repo: pullC.Repo, Number: pullC.Number,
							State: "approved", CommitID: tc.readHead, HeadSHA: tc.readHead, Author: "maintainer", AuthorCanWrite: true, Body: "Looks good."}))
						finalMerge = "merge-delivered-c"
						mustTake(t, "C's externally observed merge", apply("merge-c", intake.PullRequestMerged{Repo: pullC.Repo, Number: pullC.Number,
							HeadSHA: tc.readHead, MergeSHA: finalMerge, Base: f.issue.DefaultBranch, MergedAt: stepClock.Add(time.Second)}))
						if tc.deliveredHead == headEarlier {
							assertTask(t, tasksOf(t, f.pool, f.engine, key), "a", record.TaskPassed, stepPlace(1))
						}
					}
					if !slices.ContainsFunc(openRunsNow(t, f.pool, key), func(run record.Run) bool {
						return run.Ref == reporter.Ref && run.Entry.Entry == reporter.Entry.Entry && run.Claim == reporter.Claim
					}) {
						t.Fatalf("the observed merge did not retain %s's open entry %+v", route.task, reporter)
					}
					wantDefects(t, f.pool, key)
					passes := func() []record.Attestation {
						t.Helper()
						var evidence []record.Attestation
						seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
							evidence, err = records.Attestations(t.Context(), tx, key, gen)
							return err
						})
						return slices.DeleteFunc(evidence, func(a record.Attestation) bool { return a.Task != "a" || a.Verdict != "pass" })
					}
					if before := passes(); len(before) != 0 {
						t.Fatalf("the merge manufactured a pass of A before its reporter returned: %+v", before)
					}
					verdict := ""
					if route.role == claim.RoleTester {
						verdict = "pass"
					}
					report := completedBy(t, key, route.role, tc.agent, route.task, verdict)
					report.Commit, report.Entry, report.HandoffRecord = tc.readHead, reporter.Entry.Entry, "late-independent-report"
					report.Claim = reporter.Claim
					report.AttestationRead = &intake.AttestationRead{Task: route.task, Position: route.step, Entry: report.Entry,
						Attempt: tasksOf(t, f.pool, f.engine, key)[route.task].JoinAttempt, Head: tc.readHead, Inputs: map[string]string{"a": headEarlier}}
					mustTake(t, "the open reporter's handoff", completeRaw(t, f.pool, f.engine, report.HandoffRecord, report))
					stored := passes()
					if len(stored) != 1 || stored[0].ReadHead != tc.readHead || stored[0].Attester != route.task || stored[0].Position != route.step ||
						stored[0].Entry != report.Entry || stored[0].Report != report.HandoffRecord {
						t.Errorf("the reporter's pass of A = %+v, want one pass from its own entry at the read head %s", stored, tc.readHead)
					} else if tc.agent != "impl-a" && stored[0].SourceHead != tc.readHead {
						t.Errorf("the reporter's pass of A records source %s, want exactly the head %s it read", stored[0].SourceHead, tc.readHead)
					}
					completeRaw(t, f.pool, f.engine, report.HandoffRecord, report)
					completeRaw(t, f.pool, f.engine, report.HandoffRecord+"-redelivered", report)
					if replay := passes(); !slices.Equal(stored, replay) {
						t.Errorf("replaying the report changed A's pass from %+v to %+v", stored, replay)
					}
					for _, run := range openRunsNow(t, f.pool, key) {
						if run.Ref.Kind() == record.PlaceRetro {
							mustTake(t, "the retro beside the merge", apply("retro", intake.RetroReport{Issue: key, Generation: gen, Claim: run.Claim,
								PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan names the check."}}))
						}
					}
					answer := answerOf(key, nil, passing("c-after", finalMerge))
					mustTake(t, "passing checked-close material at the observed merge", apply("checked-close", intake.CloseChecksRead{Issue: key,
						Generation: gen, ReadAt: stepClock.Add(time.Minute), Answer: &answer}))
					issue := issueOf(t, f.pool, f.engine, key)
					if issue.Merge.SHA != finalMerge || issue.Generation != gen {
						t.Fatalf("after report and checked-close read the issue records merge %+v in generation %d, want %s in generation %d", issue.Merge, issue.Generation, finalMerge, gen)
					}
					if tc.closes {
						if issue.Phase != phase.Done || issue.ClosedOnChecksAt == nil || tasksOf(t, f.pool, f.engine, key)["a"].State != record.TaskDone {
							t.Errorf("the delivered-head pass left the issue at %s and task A at %s, want both done", issue.Phase, tasksOf(t, f.pool, f.engine, key)["a"].State)
						}
					} else {
						wait, err := storedWaitOf(issue)
						if err != nil {
							t.Fatal(err)
						}
						if issue.Phase != phase.Verifying || issue.ClosedOnChecksAt != nil || wait.Unread != nil ||
							!slices.Equal(wait.IndependentPassesOwed, []string{"a"}) || wait.IndependentPassHeads["a"] != tc.deliveredHead {
							t.Errorf("the control left the issue at %s with wait %+v, want the checked close held by A's independent pass at %s", issue.Phase, wait, tc.deliveredHead)
						}
					}
					wantDefects(t, f.pool, key)
				})
			}
		})
	}
}
