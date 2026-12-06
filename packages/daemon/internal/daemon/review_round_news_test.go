package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// roundNewsHead is the commit the reviewer's own deciding review read in these cases
// (record.PhaseRow.ReviewedHead): a head as a Legion footer names one.
const roundNewsHead = "89abcdef0123456789abcdef0123456789abcdef"

// wantRoundLast fails the test unless task is own (where own is not empty), a blank line, the news
// of the spec from version 4 to 5, and then round: the two sentences of the reviewer's round once,
// and last, where the reviewer's prompt reads them.
func wantRoundLast(t *testing.T, what, task, own, round string) {
	t.Helper()
	body, sentences, named := reviewround.Split(task)
	if !named || sentences != round || strings.Count(task, reviewround.CommitLabel) != 1 || strings.Count(task, reviewround.EntryLabel) != 1 {
		t.Fatalf("%s = %q, want it to end with the round's two sentences %q, once", what, task, round)
	}
	if own != "" && !strings.HasPrefix(body, own+"\n\n") {
		t.Fatalf("%s = %q, want the start's own text, then a blank line, before the news", what, task)
	}
	if !strings.Contains(body, "version 5, since version 4, which your phase last took") || !strings.Contains(body, `"Design" changed`) {
		t.Fatalf("%s = %q, want the spec's news from version 4 to 5 before the round's two sentences", what, task)
	}
}

// A reviewer's task ends with the daemon's two sentences of its review round, which its prompt
// reads as the task's last two: the commit its own newest deciding review read and the entry of
// its round (reviewround.Sentences). A reviewer's start that carries news of the approved design,
// from a task the queue named (record.SuperviseRequest.RoundNamed), is rendered with the news
// between the start's own text and those two sentences, at the start and at the send of the held
// task again (renderNews), so the reviewer still reads its commit and its entry.
func TestAReviewersStartThatCarriesNewsKeepsTheRoundsTwoSentencesLast(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	reviewed := r.member(reconcileChild, reconcileRoot, phase.Reviewing)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	token := r.holder(reconcileChild, claim.RoleReviewer, supervise.StateIdle, "", 1)
	const own = "Review the change. Issue: LEGION-601. Phase: reviewing."
	round := reviewround.Sentences(roundNewsHead, 1)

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

// A start of the reviewer queued for news alone carries no task, so no queue named its round, and
// the claim's send would give it the two sentences naming no commit and no entry, though the record
// holds both. The start executor names them from the record instead (workflow.ReviewerTask): the
// commit the reviewer's row holds, or `none` where it holds none, and the entry the row stands at,
// after the news, and the delivery says the task names its round, so its send adds no second pair
// (supervise's Delivery.message).
func TestAReviewersNewsOnlyTaskNamesTheRoundTheRecordHolds(t *testing.T) {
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
			r.told(reconcileRoot, record.AudienceHolder, 4)
			token := r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 3)
			r.inTx(func(tx pgx.Tx) error {
				return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: claim.RoleReviewer, Claim: token, Entry: 3,
					EntryTask: "Review the change.", EntryRaisedAt: time.Now().UTC(), ReviewedHead: tc.reviewed})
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
			wantRoundLast(t, "the reviewer's news-only task", task, "", reviewround.Sentences(tc.reviewed, 3))
		})
	}
}

// A reviewer's news-only start of a task whose row stands below the role's latest row reaches the
// reviewer's claim and names that task's round. LEGION-600 stands in reviewing with a plan of two
// tasks, each one review step of the reviewer: a's agent is named for the role and b's has no name
// (record.NameAgents), so both run on the reviewer's one claim. a's step, on the issue's own branch,
// was entered at entry 1 and its row holds the commit aHead; b's, on legion/LEGION-600.b, was
// entered at entry 2 and holds bHead; and the claim was given entry 2. The reconcile queues one
// news-only start, naming a, whose step is the first whose agent's record is owed version 5
// (record.ReadOwedHolders). Run, it reaches the claim, which was given the role's highest entry, and
// hands it a task of news alone that ends with a's round: aHead, then entry 1.
//
// The faults it catches are the start weighing the claim against the entry of the row of the task
// it names, a's, which reads a claim given b's later entry as behind and finishes the start with
// nothing sent; and the round's two sentences read off the reviewer's latest row whatever task the
// start names, b's, which names bHead and entry 2.
func TestAReviewersNewsOnlyStartOfATaskBelowItsRolesLatestRowReachesItsClaimWithThatTasksRound(t *testing.T) {
	t.Parallel()
	aHead, bHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	r := newNewsReconcileRig(t)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, claim.Agent(claim.RoleReviewer), 4)
	r.record(reconcilePair, "")
	token := r.stepToken(claim.RoleReviewer)
	r.inTx(func(tx pgx.Tx) error {
		v := record.PlanVersion{Issue: reconcileRoot, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{
			{Issue: reconcileRoot, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Work task a.", State: record.TaskWaiting},
			{Issue: reconcileRoot, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Work task b.", State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: reconcileRoot, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleReviewer), Type: "review",
				Agent: claim.Agent(claim.RoleReviewer)},
			{Issue: reconcileRoot, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleReviewer), Type: "review"},
		}
		if err := r.records.PutPlan(r.ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, task := range []string{"a", "b"} {
			if _, err := r.records.AssignTaskBranch(r.ctx, tx, reconcileRoot, 1, task); err != nil {
				return err
			}
		}
		_, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
			values ($1, 'legion', $2, $2, $3, 1, 'ses-reviewer', '/sessions/agent.jsonl', 'idle', 1, 0, 0, 0, 0, 2, '')`,
			string(token), reconcileRoot, string(claim.RoleReviewer))
		return err
	})
	for _, step := range []struct {
		task  string
		entry int64
		head  string
	}{{"a", 1, aHead}, {"b", 2, bHead}} {
		r.inTx(func(tx pgx.Tx) error {
			if err := r.records.MoveTask(r.ctx, tx, reconcileRoot, 1, step.task, record.TaskPlace{Kind: record.PlaceStep, Position: 1},
				record.TaskRunning); err != nil {
				return err
			}
			return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: claim.RoleReviewer, Claim: token, StepTask: step.task,
				StepPlace: 1, Entry: step.entry, EntryTask: "Review task " + step.task + ".", EntryRaisedAt: time.Now().UTC(), ReviewedHead: step.head})
		})
	}

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if len(starts) != 1 || starts[0].request.Role != claim.RoleReviewer || starts[0].request.Phase != phase.Reviewing || starts[0].request.PlanTask != "a" {
		t.Fatalf("the news-only starts = %+v, want one of the reviewer in reviewing naming task a: the case's premise", starts)
	}
	machine := r.machine(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 2)
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the news-only start: %v", err)
	}
	task, _ := pendingNews(t, machine)
	if pending := machine.Claim().Pending; !pending.NewsOnly || !pending.RoundNamed {
		t.Fatalf("the reviewer holds %+v, want a task of news alone that says it names its round", pending)
	}
	wantRoundLast(t, "the reviewer's news-only task of task a", task, "", reviewround.Sentences(aHead, 1))
}
