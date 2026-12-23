package daemon

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// twoTaskAgents records the rig's root at step with two running tasks of one plan, written as plan
// rows (agentPlan): task a at its step 1, the checker's, worked by agent p, and task b at its step
// 1, the critic's, worked by agent q. Each step's run is on its agent's own claim, so p's record is
// p's and q's is q's, by the agent its run's claim names. Each run raised entry 1, and each agent's
// claim is idle and was given that entry. It answers each agent's claim token, by the plan's name.
func (r *newsReconcileRig) twoTaskAgents() map[claim.Agent]claim.Token {
	r.t.Helper()
	tokens := r.agentPlan(map[string][]agentStep{"a": {{"checker", "p"}}, "b": {{"critic", "q"}}})
	r.runStep("a", 1, "checker", tokens["p"], 1)
	r.runStep("b", 1, "critic", tokens["q"], 1)
	return tokens
}

// Two agents of two running tasks of one issue each get the approved design's news. Agent p works
// task a and agent q task b, both live and idle, each with its own record of the spec at version 4,
// beside the issue's own record at 4, and version 5 stands approved. The reconcile queues one
// news-only start for p and one for q. p's task tells p version 5 on p's own record; its turn
// confirms it and its result comes, which raises p's record alone. q's start then hands q version 5
// since version 4, and p, which took it, is handed nothing again. With one record for the issue,
// p's credit would raise the record q is weighed on, and q would be handed nothing.
func TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.twoTaskAgents()
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, "p", 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, "q", 4)
	r.record(reconcilePair, "")

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got, want := startsTo(starts), []string{reconcileRoot + "/checker@step", reconcileRoot + "/critic@step"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the news-only starts = %v, want %v: one for each agent owed the news", got, want)
	}
	machines := map[claim.Agent]*supervise.Machine{}
	for agent, role := range map[claim.Agent]claim.Role{"p": "checker", "q": "critic"} {
		machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: tokens[agent], Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: role, State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
			GivenEntry: 1}, "")
		if err != nil {
			t.Fatalf("create the claim of %s: %v", agent, err)
		}
		machines[agent] = machine
	}
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run p's news-only start: %v", err)
	}
	if _, news := pendingNews(t, machines["p"]); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem("p")}) {
		t.Fatalf("p's task carries %+v, want the spec from 4 to 5 on p's record", news.Items)
	}
	ran := *machines["p"].Claim().Pending
	ran.Carried, ran.ConfirmedAt, ran.Ran = ran.News, time.Now().UTC(), true
	if err := outboxTreeStore(t, r.pool).PutDelivery(r.ctx, tokens["p"], ran); err != nil {
		t.Fatalf("confirm p's task and record that its turn ran: %v", err)
	}
	for agent, want := range map[claim.Agent]int{"p": 5, "q": 4} {
		if took, _ := r.recordOf(reconcileRoot, record.AudienceHolder, agent).Took(record.DesignStepSpec); took != want {
			t.Fatalf("after p's turn the record of %s took version %d, want %d: p's credit raises p's record alone", agent, took, want)
		}
	}

	if err := r.runner.execute(r.ctx, starts[1].row); err != nil {
		t.Fatalf("run q's news-only start: %v", err)
	}
	if _, news := pendingNews(t, machines["q"]); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem("q")}) {
		t.Fatalf("q's task carries %+v, want the spec from 4 to 5 on q's record: p took it, q did not", news.Items)
	}
	issue := readIssue(t, r.pool, reconcileRoot)
	again, err := r.runner.newsForStart(r.ctx, *issue, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: "checker",
		Phase: phase.Step, Generation: 1, News: true}, tokens["p"])
	if err != nil {
		t.Fatalf("compute what p's next start carries: %v", err)
	}
	if again.news != nil {
		t.Fatalf("p's next start carries %s, want nothing: p took version 5", again.news)
	}
}

// A news-only start of an agent of a plan of several tasks is weighed, when it runs, against the
// entry of its own stored run, as the reconcile that queued it weighed it (record.ReadOwedHolders),
// not another task's later entry of the role. Agents p and q each work a checker's step, p task a's
// at entry 1 and q task b's at entry 2. Each claim was given its own run's entry and is owed the
// spec from 4 to 5. The reconcile queues a news-only start for each, and each start hands its
// agent a task telling the spec from 4 to 5 on that agent's record, including p at the lower entry.
//
// The fault it catches is a news-only start weighed against another task's entry. The control is
// startEntry taking roleEntryTx for a phase worker as it does for the architect, rather than
// RunOfClaim. roleEntryTx selects record.RoleEntryRun from EntryRuns, so p is weighed against
// b's entry 2, its start finishes without acting and its claim receives no task.
func TestANewsOnlyStartIsWeighedAgainstTheEntryOfItsOwnStep(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.agentPlan(map[string][]agentStep{"a": {{"checker", "p"}}, "b": {{"checker", "q"}}})
	given := map[claim.Agent]int64{"p": 1, "q": 2}
	r.runStep("a", 1, "checker", tokens["p"], given["p"])
	r.runStep("b", 1, "checker", tokens["q"], given["q"])
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update claims set given_entry = $2 where token = $1`, string(tokens["q"]), given["q"])
		return err
	})
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, "p", 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, "q", 4)
	r.record(reconcilePair, "")

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	byAgent := map[claim.Agent]entryStartRow{}
	for _, start := range starts {
		for agent, token := range tokens {
			if start.request.Claim == token {
				byAgent[agent] = start
			}
		}
	}
	if len(starts) != 2 || byAgent["p"].request.PlanTask != "a" || byAgent["q"].request.PlanTask != "b" {
		t.Fatalf("the news-only starts = %+v, want one under p's claim at task a and one under q's at task b: the case's premise", starts)
	}
	for _, agent := range []claim.Agent{"p", "q"} {
		machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: tokens[agent], Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: "checker", State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
			GivenEntry: given[agent]}, "")
		if err != nil {
			t.Fatalf("create the claim of %s: %v", agent, err)
		}
		if err := r.runner.execute(r.ctx, byAgent[agent].row); err != nil {
			t.Fatalf("run %s's news-only start: %v", agent, err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if pending := machine.Claim().Pending; pending == nil {
			t.Fatalf("%s's news-only start handed its claim no task, want one telling the spec from 4 to 5 on %s's record: "+
				"the claim was given entry %d, its own step's", agent, agent, given[agent])
		}
		if _, news := pendingNews(t, machine); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem(agent)}) {
			t.Fatalf("%s's task carries %+v, want the spec from 4 to 5 on %s's record", agent, news.Items, agent)
		}
	}
}

// A fresh agent starts from what the agent before it on its task took. One task: its tester is at
// work when a person approves version 5 of the spec. Where the tester takes it, by the news-only
// start the reconcile queues, the reviewer, a fresh agent whose entry the tester's completion
// raises, starts from the tester's record and is handed nothing of version 5. Where the tester
// never takes it, the reviewer starts from the tester's record at version 4 and its phase start
// hands it version 5, as TestAPhaseStartIntoReviewingCarriesTheNewsTheTesterNeverTook holds. A
// fresh agent written from the versions approved at its entry would be handed nothing in the
// second row.
//
// In the last two rows the tester's turn confirms the news-only task and completes the tester's
// phase, so the reviewer enters while the tester's credit of version 5 stands and is not final, and
// its record takes that credit as the tester's record holds it, bound to the same confirmation. In
// the first of them the turn then ends in a provider error, which takes the confirmation back
// (supervise's takeBackConfirmation): the take-back ends the reviewer's copy with the tester's
// credit, so the reviewer's phase start hands it version 5. A fresh agent that stores the standing
// credit as final would say version 5 though nobody took it, and be handed nothing. In the second
// the turn ends in its result, which makes the credit final on both records, and the reviewer is
// handed nothing of version 5 again. A fresh agent that copies the tester's record without the
// standing credit would be handed it.
func TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// took is whether the tester's turn confirms the news-only task that tells it version 5;
		// handsOff whether that turn completes the tester's phase before it ends, and takenBack
		// whether its last run's last answer then stops on the provider's failure.
		took, handsOff, takenBack bool
	}{
		{name: "the tester took version 5", took: true},
		{name: "the tester never took version 5"},
		{name: "a credit of version 5 taken back after the reviewer entered", took: true, handsOff: true, takenBack: true},
		{name: "a credit of version 5 made final after the reviewer entered", took: true, handsOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
			if tc.takenBack {
				// The provider error's ladder waits on this clock, so the tester's news task is not
				// sent again while the case runs.
				r.sup.deps.Clock = &heldClock{}
			}
			r.told(pathRoot, record.AudienceHolder, 4)
			r.told(pathRoot, record.AudienceArchitect, 4)
			testerToken := mustClaimToken(t, pathRoot, claim.RoleTester)

			r.complete(pathRoot)
			if got := r.run(startOf(pathRoot, claim.RoleTester, false)); len(got) != 1 {
				t.Fatalf("the tester's start rows = %d, want the one the implementer's completion wrote", len(got))
			}
			tester, _ := r.connect(pathRoot, claim.RoleTester)
			r.delivered(tester)
			r.startTurn(tester)
			endTurn(r.ctx, t, tester, testerToken)

			r.dispatchEvent(intake.DispatchArtifactVersion, 5)
			r.dispatchEvent(intake.DispatchArtifactApproved, 5)
			r.run(ofKind(record.OutboxKindDesignChanges))
			var news supervise.Delivery
			if tc.took {
				if got := r.run(startOf(pathRoot, claim.RoleTester, true)); len(got) != 1 {
					t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(got))
				}
				news = r.delivered(tester)
				r.startTurn(tester)
				if !tc.handsOff {
					endTurn(r.ctx, t, tester, testerToken)
				}
				r.wantTold("after the tester's turn took version 5", pathRoot, record.AudienceHolder, 5, false)
			}

			r.complete(pathRoot)
			if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Reviewing {
				t.Fatalf("%s stands in %s after the tester's completion, want reviewing", pathRoot, issue.Phase)
			}
			switch {
			case tc.takenBack:
				// The turn's last answer stops on the provider's failure, and the turn ends on it.
				if err := tester.Handle(r.ctx, supervise.StreamAnswered{Claim: testerToken, Model: workedProvider + "/" + workedModel,
					StopReason: "error", Generation: tester.Claim().Generation}); err != nil {
					t.Fatalf("report the provider error of the tester's turn: %v", err)
				}
				if err := tester.Handle(r.ctx, supervise.StreamTurnEnd{Claim: testerToken}); err != nil {
					t.Fatalf("end the tester's turn: %v", err)
				}
				if owed := tester.Claim().Pending; owed == nil || owed.ID != news.ID || !owed.ConfirmedAt.IsZero() {
					t.Fatalf("the tester holds %+v after the provider error, want its news task %s with the confirmation taken back", owed, news.ID)
				}
			case tc.handsOff:
				endTurn(r.ctx, t, tester, testerToken)
			}
			if got := r.run(startOf(pathRoot, claim.RoleReviewer, false)); len(got) != 1 {
				t.Fatalf("the reviewer's start rows = %d, want the one the tester's completion wrote", len(got))
			}
			reviewer, _ := r.connect(pathRoot, claim.RoleReviewer)
			sent := r.delivered(reviewer)
			items := decodedItems(t, sent.News)
			describeItems := func(items []record.DeliveryNewsItem) []string {
				described := make([]string, len(items))
				for i, item := range items {
					var from any
					if item.From != nil {
						from = *item.From
					}
					described[i] = fmt.Sprintf("{Issue:%s Audience:%s Agent:%s Step:%s Artifact:%s From:%v To:%d Generation:%d TreeGeneration:%d HistoryUnread:%+v}",
						item.Issue, item.Audience, item.Agent, item.Step, item.Artifact, from, item.To, item.Generation, item.TreeGeneration, item.HistoryUnread)
				}
				return described
			}
			want := !tc.took || tc.takenBack
			if handed := len(items) > 0; handed != want {
				t.Fatalf("the reviewer's phase task carries %+v, want version 5 handed %t: a fresh agent starts from what the tester took", describeItems(items), want)
			}
			if want {
				item := agentItem("reviewer")
				item.Issue, item.Artifact = pathRoot, pathDoc
				expected := []record.DeliveryNewsItem{item}
				if !reflect.DeepEqual(items, expected) {
					t.Fatalf("the reviewer's phase task carries %+v, want exactly %+v", describeItems(items), describeItems(expected))
				}
			}
		})
	}
}

// On a multi-task plan where task a runs in implementing (so the issue's own phase is implementing)
// and task b runs on its own branch in reviewing, settleNews queues a news-only start for b's
// reviewer naming b's phase, plan task, and task branch rather than failing nameStartBranch with
// the issue's phase. Task z, needing a and b and never started, is the plan's one task that no
// task needs, as intake requires (record.HoldPlanSinks).
func TestANewsOnlyStartOfATaskInAnotherPhaseNamesItsTasksBranch(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Admitted)

	implToken := agentClaimToken(t, reconcileRoot, claim.Agent(claim.RoleImplementer))
	revToken := agentClaimToken(t, reconcileRoot, claim.Agent(claim.RoleReviewer))
	const taskBBranch = "legion/" + reconcileRoot + ".b"
	r.inTx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.ctx, `delete from plan_branches where issue = $1`, reconcileRoot); err != nil {
			return err
		}
		if err := r.records.DeleteTasks(r.ctx, tx, reconcileRoot, 1, []string{planwords.DefaultTask}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: reconcileRoot, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{
			{Issue: reconcileRoot, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Work task a.", State: record.TaskWaiting},
			{Issue: reconcileRoot, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Work task b.", State: record.TaskWaiting},
			{Issue: reconcileRoot, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Work task z.", State: record.TaskWaiting,
				Needs: []string{"a", "b"}},
		}
		steps := []record.PlanStep{
			{Issue: reconcileRoot, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation",
				Agent: claim.Agent(claim.RoleImplementer)},
			{Issue: reconcileRoot, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleReviewer), Type: "review",
				Agent: claim.Agent(claim.RoleReviewer)},
			{Issue: reconcileRoot, Generation: 1, Task: "z", Position: 1, Role: string(claim.RoleReviewer), Type: "review",
				Agent: "reviewer-z"},
		}
		if err := r.records.PutPlan(r.ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if _, err := r.records.AssignTaskBranch(r.ctx, tx, storedTaskID(t, tx, r.records, reconcileRoot, 1, "a")); err != nil {
			return err
		}
		if branch, err := r.records.AssignTaskBranch(r.ctx, tx, storedTaskID(t, tx, r.records, reconcileRoot, 1, "b")); err != nil {
			return err
		} else if branch != taskBBranch {
			return fmt.Errorf("task b branch = %q, want %q", branch, taskBBranch)
		}
		for _, holder := range []struct {
			role  claim.Role
			token claim.Token
		}{
			{claim.RoleImplementer, implToken},
			{claim.RoleReviewer, revToken},
		} {
			if _, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
				serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
				values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/agent.jsonl', 'idle', 1, 0, 0, 0, 0, 1, '')`,
				string(holder.token), reconcileRoot, string(holder.role), "ses-"+string(holder.role)); err != nil {
				return err
			}
		}
		return nil
	})
	r.runStep("a", 1, claim.RoleImplementer, implToken, 1)
	r.runStep("b", 1, claim.RoleReviewer, revToken, 1)
	if issue := readIssue(t, r.pool, reconcileRoot); issue.Phase != phase.Implementing {
		t.Fatalf("the issue stands in %s, want %s: the test's own premise", issue.Phase, phase.Implementing)
	}
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, claim.Agent(claim.RoleImplementer), 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, claim.Agent(claim.RoleReviewer), 4)
	r.record(reconcilePair, "")

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	want := []record.SuperviseRequest{
		{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, PlanTask: "a", News: true},
		{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer, Generation: 1, Phase: phase.Reviewing, PlanTask: "b", Branch: taskBBranch, News: true},
	}
	got := make([]record.SuperviseRequest, len(starts))
	for i, start := range starts {
		got[i] = start.request
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the news-only starts = %+v,\nwant %+v", got, want)
	}
}
