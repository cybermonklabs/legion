package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// roundNewsHead is the commit the reviewer's own deciding review read in these cases
// (record.PhaseRow.ReviewedHead): a full head, as the daemon records one.
const roundNewsHead = "89abcdef0123456789abcdef0123456789abcdef"

// wantRoundLast fails the test unless task is own (where own is not empty), a blank line, the news
// of the spec from version 4 to 5, and then round: the sentence of the reviewer's round once, and
// last, where the reviewer's prompt reads it.
func wantRoundLast(t *testing.T, what, task, own, round string) {
	t.Helper()
	body, sentence, named := reviewround.Split(task)
	if !named || sentence != round || strings.Count(task, reviewround.CommitLabel) != 1 {
		t.Fatalf("%s = %q, want it to end with the round's sentence %q, once", what, task, round)
	}
	if own != "" && !strings.HasPrefix(body, own+"\n\n") {
		t.Fatalf("%s = %q, want the start's own text, then a blank line, before the news", what, task)
	}
	if !strings.Contains(body, "version 5, since version 4, which your phase last took") || !strings.Contains(body, `"Design" changed`) {
		t.Fatalf("%s = %q, want the spec's news from version 4 to 5 before the round's sentence", what, task)
	}
}

// A reviewer's task ends with the daemon's sentence of its review round, which its prompt reads as
// the task's last: the commit its own newest deciding review read (reviewround.RoundSentence). A
// reviewer's start that carries news of the approved design, from a task the queue named
// (record.SuperviseRequest.RoundNamed), is rendered with the news between the start's own text and
// that sentence, at the start and at the send of the held task again (renderNews), so the reviewer
// still reads its commit.
func TestAReviewersStartThatCarriesNewsKeepsTheRoundsSentenceLast(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	reviewed := r.member(reconcileChild, reconcileRoot, phase.Reviewing)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	token := r.holder(reconcileChild, claim.RoleReviewer, supervise.StateIdle, "", 1)
	const own = "Review the change. Issue: LEGION-601. Phase: reviewing."
	round := reviewround.RoundSentence(roundNewsHead)

	started, err := r.runner.newsForStart(r.ctx, reviewed, record.SuperviseRequest{Op: "start", Tree: reconcileRoot,
		Role: claim.RoleReviewer, Phase: phase.Reviewing, Generation: 1, Entry: 1, Task: own + round, RoundNamed: true}, token)
	if err != nil {
		t.Fatalf("compute the news of the reviewer's start: %v", err)
	}
	if !started.roundNamed || len(started.news) == 0 {
		t.Fatalf("the reviewer's start carries %+v, want news, and its task marked as naming its round", started)
	}
	wantRoundLast(t, "the reviewer's start task", started.task, own, round)

	sender := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(),
		dispatchProject: "LEGION", log: quietLogger()}
	reviewer := supervise.Claim{Token: token, Project: "legion", Tree: reconcileRoot, Issue: reconcileChild, Role: claim.RoleReviewer}
	resent, _, err := sender.designNews(r.ctx, reviewer, supervise.Delivery{ID: "outbox:3", Task: started.task, Phase: phase.Reviewing,
		Generation: 1, Entry: 1, News: started.news, RoundNamed: true})
	if err != nil {
		t.Fatalf("send the reviewer's held task again: %v", err)
	}
	wantRoundLast(t, "the reviewer's task sent again", resent, own, round)
}

// A news-only start names the selected reviewer's own recorded review, not an unproven scalar head.
// The control applies the same review without the daemon's submission record.
func TestAReviewersNewsOnlyTaskNamesTheRoundTheRecordHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reviewed  string
		submitted bool
		want      string
	}{
		{name: "a reviewed commit", reviewed: roundNewsHead, submitted: true, want: roundNewsHead},
		{name: "an unproven commit", reviewed: roundNewsHead},
		{name: "no reviewed commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			token := r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 3)
			at := time.Now().UTC().Add(-time.Minute)
			var run record.Run
			submitted := &record.SubmittedReview{
				Request: strings.Repeat("a", 64), Issue: reconcileRoot, Repo: "acme/widgets", Number: 42,
				Head: roundNewsHead, Event: record.ReviewApprove, Claim: token, Session: "ses", Entry: 2,
				ReviewID: 1, RecordedAt: at.Add(time.Second), SubmittedAt: at.Add(2 * time.Second),
			}
			r.inTx(func(tx pgx.Tx) error {
				var err error
				run, err = recordtest.SeedEntry(r.ctx, tx, r.records, reconcileRoot, claim.RoleReviewer,
					record.RunEntry{Entry: 2, Task: "Review the previous change."}, at)
				if err != nil {
					return err
				}
				if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: claim.RoleReviewer,
					Claim: token, StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position(), ReviewedHead: tc.reviewed}); err != nil {
					return err
				}
				if err := r.records.PutPullRequest(r.ctx, tx, record.PullRequest{Issue: reconcileRoot, Repo: "acme/widgets", Number: 42,
					Branch: claim.IssueBranch(reconcileRoot), HeadSHA: roundNewsHead, State: record.PullRequestOpen}); err != nil {
					return err
				}
				if tc.submitted {
					return r.records.PutSubmittedReview(r.ctx, tx, *submitted)
				}
				return nil
			})
			if tc.reviewed != "" {
				fact := intake.PullRequestReview{Repo: submitted.Repo, Number: submitted.Number, ID: submitted.ReviewID,
					State: "APPROVED", CommitID: submitted.Head, HeadSHA: submitted.Head, Author: reviewReadApp,
					Body: "Approved.", SubmittedAt: submitted.SubmittedAt}
				if tc.submitted {
					fact.Submitted = submitted
				}
				engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
					Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: reviewReadApp}, quietLogger(), workflowtest.Core)
				result, err := intake.ApplyFact(r.ctx, r.pool, "test", "review:entry-2", fact, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply the review: %+v, %v", result.Refusal, err)
				}
			}
			r.inTx(func(tx pgx.Tx) error {
				rows, err := r.records.Phases(r.ctx, tx, reconcileRoot)
				if err != nil {
					return err
				}
				row, _ := record.StepRowOf(rows, claim.RoleReviewer, run.Ref.Task().String(), run.Ref.Position())
				if got := row.Reviews[token]; tc.submitted && got != (record.ReviewRead{Head: roundNewsHead, Entry: 2}) {
					t.Fatalf("the submitted review's recorded history = %+v, want its head and entry 2", got)
				}
				if !tc.submitted && len(row.Reviews) != 0 {
					t.Fatalf("a review without submission provenance recorded history: %+v", row.Reviews)
				}
				if _, _, err := r.records.EndRun(r.ctx, tx, run.Ref, tc.reviewed); err != nil {
					return err
				}
				kept := run.Kept
				started := at.Add(time.Minute)
				_, err = r.records.StartRun(r.ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(),
					record.RunStart{Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 3, Task: "Review the change."},
						Record: func(ref record.StepRef) record.StepRecord {
							kept.ID, kept.StartedAt = workflow.StepID(reconcileRoot, 1, ref.Place(), ref.Starts()), &started
							return kept
						}})
				return err
			})
			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}
			starts := r.newsStarts()
			if got := startsTo(starts); len(got) != 1 || got[0] != reconcileRoot+"/reviewer@reviewing" {
				t.Fatalf("the news-only starts = %v, want the reviewer's", got)
			}

			machine := r.machine(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 3)
			if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
				t.Fatalf("run the news-only start: %v", err)
			}
			task, _ := pendingNews(t, machine)
			if pending := machine.Claim().Pending; !pending.NewsOnly || !pending.RoundNamed {
				t.Fatalf("the reviewer holds %+v, want a task of news alone that says it names its round", pending)
			}
			wantRoundLast(t, "the reviewer's news-only task", task, "", reviewround.RoundSentence(tc.want))
		})
	}
}

// reviewStepRole is the role of the review step these cases run: a role outside Legion's six, of
// the type review (plan.TypeReview).
const reviewStepRole claim.Role = "critic"

// reviewStep gives the critic, a role the plan defines, a named claim q with an open review-type
// run of task a at entry 1. Its reviewed head is q's own review in that step's row's review
// history (record.PhaseRow.Reviews); the task, entry and type belong to the stored run.
func (r *newsReconcileRig) reviewStep(reviewed string) claim.Token {
	r.t.Helper()
	issue := r.member(reconcileRoot, "", phase.Admitted)
	token := agentClaimToken(r.t, reconcileRoot, "q")
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.DeleteTasks(r.ctx, tx, reconcileRoot, 1, []string{planwords.DefaultTask}); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: reconcileRoot, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: reconcileRoot, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Work task a.", State: record.TaskWaiting}
		step := record.PlanStep{Issue: reconcileRoot, Generation: 1, Task: "a", Position: 1, Role: string(reviewStepRole),
			Type: planwords.TypeReview, Agent: "q"}
		if err := r.records.PutPlan(r.ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		if err := r.records.PutPlanRoles(r.ctx, tx, reconcileRoot, 1, 1, []record.PlanRole{{Issue: reconcileRoot, Generation: 1, PlanVersion: 1,
			Role: string(reviewStepRole), Type: planwords.TypeReview, Prompt: "# Critic"}}); err != nil {
			return err
		}
		taskID := storedTaskID(r.t, tx, r.records, reconcileRoot, 1, "a")
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if _, err := r.records.AssignTaskBranch(r.ctx, tx, taskID); err != nil {
			return err
		}
		if err := r.records.MoveTask(r.ctx, tx, taskID, place, record.TaskRunning); err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
			values ($1, 'legion', $2, $2, $3, 1, 'ses-q', '/sessions/agent.jsonl', 'idle', 1, 0, 0, 0, 0, 1, '')`,
			string(token), reconcileRoot, string(reviewStepRole)); err != nil {
			return err
		}
		at := time.Now().UTC()
		if _, err := r.records.StartRun(r.ctx, tx, taskID, place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "Work the step."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(reconcileRoot, 1, ref.Place(), ref.Starts()),
					Task: "a", Step: 1, Kind: record.PlaceStep, Role: string(reviewStepRole), Type: string(planwords.TypeReview),
					Agent: string(token), Generation: 1, StartedAt: &at}
			}}); err != nil {
			return err
		}
		row := record.PhaseRow{Issue: reconcileRoot, Role: reviewStepRole, Claim: token, StepTask: "a", StepPlace: 1, ReviewedHead: reviewed}
		if reviewed != "" {
			row.Reviews = map[claim.Token]record.ReviewRead{token: {Head: reviewed, Entry: 1}}
		}
		if err := r.records.PutPhase(r.ctx, tx, row); err != nil {
			return err
		}
		issue.OwnState = record.IssueStateNone
		return workflow.New(r.records, workflow.Config{Project: issue.Project}, quietLogger(), workflowtest.Core).WriteIssue(r.ctx, tx, issue)
	})
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, "q", 4)
	r.record(reconcilePair, "")
	return token
}

// wantCommitSentenceLast fails the test unless task is own (where own is not empty) and a blank
// line, then the news of the spec from version 4 to 5, and then sentence, the review step's one
// sentence of its commit, once and last, where the step's prompt reads it.
func wantCommitSentenceLast(t *testing.T, what, task, own, sentence string) {
	t.Helper()
	if !strings.HasSuffix(task, sentence) || strings.Count(task, reviewround.CommitLabel) != 1 {
		t.Fatalf("%s = %q, want it to end with the step's one sentence %q, once, after the news", what, task, sentence)
	}
	body := strings.TrimSuffix(task, sentence)
	if own != "" && !strings.HasPrefix(body, own+"\n\n") {
		t.Fatalf("%s = %q, want the start's own text, then a blank line, before the news", what, task)
	}
	if !strings.Contains(body, "version 5, since version 4, which your phase last took") || !strings.Contains(body, `"Design" changed`) {
		t.Fatalf("%s = %q, want the spec's news from version 4 to 5 before the step's sentence", what, task)
	}
}

// A task of a review step of a role outside Legion's six ends with the daemon's one sentence of
// the commit that step's newest run read (reviewround.CommitSentence), which the step reads as its
// task's last. A phase start of such a step that carries news of the approved design, from a task
// the queue named (record.SuperviseRequest.RoundNamed), is rendered with the news between the
// start's own text and that sentence, at the start and at the send of the held task again
// (renderNews), so the sentence stays last.
//
// Its control is Split reading no sentence: the render then keeps the task whole, the news comes
// after the sentence, and the start's task fails wantCommitSentenceLast.
func TestAReviewStepsStartThatCarriesNewsKeepsItsCommitSentenceLast(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	token := r.reviewStep(roundNewsHead)
	issue := readIssue(t, r.pool, reconcileRoot)
	const own = "Work step 1 (critic) of task a. Issue: LEGION-600. Phase: step."
	sentence := reviewround.CommitSentence(roundNewsHead)

	started, err := r.runner.newsForStart(r.ctx, *issue, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: reviewStepRole,
		Phase: phase.Step, Generation: 1, Entry: 1, Task: own + sentence, RoundNamed: true}, token)
	if err != nil {
		t.Fatalf("compute the news of the review step's start: %v", err)
	}
	if !started.roundNamed || len(started.news) == 0 {
		t.Fatalf("the review step's start carries %+v, want news, and its task marked as named", started)
	}
	wantCommitSentenceLast(t, "the review step's start task", started.task, own, sentence)

	sender := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(),
		dispatchProject: "LEGION", log: quietLogger()}
	critic := supervise.Claim{Token: token, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot, Role: reviewStepRole}
	resent, _, err := sender.designNews(r.ctx, critic, supervise.Delivery{ID: "outbox:3", Task: started.task, Phase: phase.Step,
		Generation: 1, Entry: 1, News: started.news, RoundNamed: true})
	if err != nil {
		t.Fatalf("send the review step's held task again: %v", err)
	}
	wantCommitSentenceLast(t, "the review step's task sent again", resent, own, sentence)
}

// A start of a review step of a role outside Legion's six queued for news alone carries no task,
// so no queue named its sentence. The start executor names it from the record (workflow.RoundTask),
// and the task is the news and then the commit the step's row holds, with nothing before the news,
// so no line of it is that sentence standing alone; where the row holds no commit, the task is the
// news alone. The delivery says the task is named either way, so its send adds nothing.
//
// Its control is Split reading no sentence: the render then keeps the named task, the sentence
// alone, whole, and the task is that sentence on a line of its own, a blank line and the news, so
// the row with a reviewed commit fails.
func TestAReviewStepsNewsOnlyTaskEndsWithTheCommitItsRowHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reviewed string
	}{
		{name: "a reviewed commit", reviewed: roundNewsHead},
		{name: "no reviewed commit", reviewed: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			token := r.reviewStep(tc.reviewed)
			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}
			starts := r.newsStarts()
			if got := startsTo(starts); len(got) != 1 || got[0] != reconcileRoot+"/critic@step" {
				t.Fatalf("the news-only starts = %v, want the critic's", got)
			}

			machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: reconcileRoot,
				Issue: reconcileRoot, Role: reviewStepRole, State: supervise.StateIdle, Generation: 1,
				Session: "ses-q", SessionFile: "/sessions/agent.jsonl", GivenEntry: 1}, "")
			if err != nil {
				t.Fatalf("create the critic's named claim: %v", err)
			}
			if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
				t.Fatalf("run the news-only start: %v", err)
			}
			task, _ := pendingNews(t, machine)
			if pending := machine.Claim().Pending; !pending.NewsOnly || !pending.RoundNamed {
				t.Fatalf("the critic holds %+v, want a task of news alone that says it is named", pending)
			}
			for _, line := range strings.Split(task, "\n") {
				if strings.HasPrefix(line, " "+reviewround.CommitLabel) {
					t.Fatalf("the critic's news-only task = %q has the line %q, want the step's sentence after the news, on no line of its own", task, line)
				}
			}
			const news = "The approved design of " + reconcileRoot + " changed for " + reconcileRoot + ", which you hold in step:"
			if !strings.HasPrefix(task, news) {
				t.Fatalf("the critic's news-only task = %q, want it to begin with the news, %q", task, news)
			}
			if tc.reviewed == "" {
				if strings.Contains(task, reviewround.CommitLabel) {
					t.Fatalf("the critic's news-only task = %q, want the news alone: its row holds no commit", task)
				}
				return
			}
			wantCommitSentenceLast(t, "the critic's news-only task", task, "", reviewround.CommitSentence(tc.reviewed))
		})
	}
}
