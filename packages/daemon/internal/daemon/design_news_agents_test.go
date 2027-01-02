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
)

func (r *newsReconcileRig) twoTaskAgents() map[claim.Agent]claim.Token {
	r.t.Helper()
	tokens := r.agentPlan(map[string][]agentStep{"a": {{"checker", "p"}}, "b": {{"critic", "q"}}})
	r.runStep("a", 1, "checker", tokens["p"], 1)
	r.runStep("b", 1, "critic", tokens["q"], 1)
	return tokens
}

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
	for agent, role := range map[claim.Agent]claim.Role{"p": "checker", "q": "critic"} {
		if _, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: tokens[agent], Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: role, State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
			Locator: workingPane(tokens[agent]), GivenEntry: 1}); err != nil {
			t.Fatalf("create the claim of %s: %v", agent, err)
		}
	}
	if _, news := r.says(starts[0].row); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem("p")}) {
		t.Fatalf("p is told %+v, want the spec from 4 to 5 on p's record", news.Items)
	}
	for agent, want := range map[claim.Agent]int{"p": 5, "q": 4} {
		if took, _ := r.recordOf(reconcileRoot, record.AudienceHolder, agent).Took(record.DesignStepSpec); took != want {
			t.Fatalf("once p was told, the record of %s took version %d, want %d: what p is told raises p's record alone", agent, took, want)
		}
	}

	if _, news := r.says(starts[1].row); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem("q")}) {
		t.Fatalf("q is told %+v, want the spec from 4 to 5 on q's record: p took it, q did not", news.Items)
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
		if _, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: tokens[agent], Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: "checker", State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
			Locator: workingPane(tokens[agent]), GivenEntry: given[agent]}); err != nil {
			t.Fatalf("create the claim of %s: %v", agent, err)
		}
		text, news := r.says(byAgent[agent].row)
		if text == "" {
			t.Fatalf("%s's news-only start told its agent nothing, want the spec from 4 to 5 on %s's record: "+
				"the claim was given entry %d, its own step's", agent, agent, given[agent])
		}
		if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem(agent)}) {
			t.Fatalf("%s is told %+v, want the spec from 4 to 5 on %s's record", agent, news.Items, agent)
		}
	}
}

func TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		took, handsOff bool
	}{
		{name: "the tester took version 5", took: true},
		{name: "the tester never took version 5"},
		{name: "the tester took version 5 in the turn that hands off", took: true, handsOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})

			r.told(pathRoot, record.AudienceHolder, 4)
			r.told(pathRoot, record.AudienceArchitect, 4)
			testerToken := mustClaimToken(t, pathRoot, claim.RoleTester)

			r.complete(pathRoot)
			if got := r.run(startOf(pathRoot, claim.RoleTester, false)); len(got) != 1 {
				t.Fatalf("the tester's start rows = %d, want the one the implementer's completion wrote", len(got))
			}
			tester, _ := r.connect(pathRoot, claim.RoleTester)
			r.hears(pathRoot, claim.RoleTester)
			r.startTurn(tester)
			endTurn(r.ctx, t, tester, testerToken)

			r.dispatchEvent(intake.DispatchArtifactVersion, 5)
			r.dispatchEvent(intake.DispatchArtifactApproved, 5)
			r.run(ofKind(record.OutboxKindDesignChanges))
			if tc.took {
				if got := r.run(startOf(pathRoot, claim.RoleTester, true)); len(got) != 1 {
					t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(got))
				}
				r.hears(pathRoot, claim.RoleTester)
				r.startTurn(tester)
				if !tc.handsOff {
					endTurn(r.ctx, t, tester, testerToken)
				}
				r.wantTold("once the tester was told version 5", pathRoot, record.AudienceHolder, 5, false)
			}

			r.complete(pathRoot)
			if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Reviewing {
				t.Fatalf("%s stands in %s after the tester's completion, want reviewing", pathRoot, issue.Phase)
			}
			if tc.handsOff {
				endTurn(r.ctx, t, tester, testerToken)
			}
			if got := r.run(startOf(pathRoot, claim.RoleReviewer, false)); len(got) != 1 {
				t.Fatalf("the reviewer's start rows = %d, want the one the tester's completion wrote", len(got))
			}
			r.connect(pathRoot, claim.RoleReviewer)
			var items []record.DeliveryNewsItem
			for _, heard := range r.hears(pathRoot, claim.RoleReviewer) {
				items = append(items, heard.news.Items...)
			}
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
			if handed := len(items) > 0; handed == tc.took {
				t.Fatalf("the reviewer's start tells %+v, want version 5 told %t: a fresh agent starts from what the tester took", describeItems(items), !tc.took)
			}
			if !tc.took {
				item := agentItem("reviewer")
				item.Issue, item.Artifact = pathRoot, pathDoc
				expected := []record.DeliveryNewsItem{item}
				if !reflect.DeepEqual(items, expected) {
					t.Fatalf("the reviewer's start tells %+v, want exactly %+v", describeItems(items), describeItems(expected))
				}
			}
		})
	}
}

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
				serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry)
				values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/agent.jsonl', 'idle', 1, 0, 0, 0, 0, 1)`,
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
