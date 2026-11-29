package daemon

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// twoTaskAgents records the rig's root at step with two running tasks of one plan, written as plan
// rows since register_plan refuses a plan of two tasks in this release: task a at its step 1, the
// checker's, worked by agent p, and task b at its step 1, the critic's, worked by agent q. Each
// role's phases row names its agent's claim at entry 1, and each agent's claim is idle and was given
// that entry. It answers each agent's claim token.
func (r *newsReconcileRig) twoTaskAgents() map[claim.Agent]claim.Token {
	r.t.Helper()
	r.member(reconcileRoot, "", phase.Step)
	tokens := map[claim.Agent]claim.Token{}
	steps := []struct {
		task  string
		role  claim.Role
		agent claim.Agent
	}{{"a", "checker", "p"}, {"b", "critic", "q"}}
	r.inTx(func(tx pgx.Tx) error {
		v := record.PlanVersion{Issue: reconcileRoot, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		var tasks []record.PlanTask
		var rows []record.PlanStep
		for _, step := range steps {
			tasks = append(tasks, record.PlanTask{Issue: reconcileRoot, Generation: 1, Task: step.task, PlanVersion: 1,
				BlockText: "Work task " + step.task + ".", State: record.TaskWaiting})
			rows = append(rows, record.PlanStep{Issue: reconcileRoot, Generation: 1, Task: step.task, Position: 1, Role: string(step.role),
				Type: "testing", Agent: step.agent})
		}
		if err := r.records.PutPlan(r.ctx, tx, v, tasks, rows); err != nil {
			return err
		}
		for _, step := range steps {
			if err := r.records.MoveTask(r.ctx, tx, reconcileRoot, 1, step.task, record.TaskPlace{Kind: record.PlaceStep, Position: 1},
				record.TaskRunning); err != nil {
				return err
			}
			token, err := claim.AgentToken("legion", reconcileRoot, step.agent)
			if err != nil {
				return err
			}
			tokens[step.agent] = token
			if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: step.role, Claim: token, StepTask: step.task,
				StepPlace: 1, Entry: 1, EntryTask: "Work the step.", EntryRaisedAt: time.Now().UTC()}); err != nil {
				return err
			}
			if _, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
				serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
				values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/agent.jsonl', 'idle', 1, 0, 0, 0, 0, 1, '')`,
				string(token), reconcileRoot, string(step.role), "ses-"+string(step.agent)); err != nil {
				return err
			}
		}
		return nil
	})
	return tokens
}

// Two agents of two running tasks of one issue each get the approved design's news (spec v8 R12 of
// dispatch://INFRA-4113, dispatch://INFRA-5760; the check v-news-agents). Agent p works task a and
// agent q task b, both live and idle, each with its own record of the spec at version 4, beside the
// issue's own record at 4, and version 5 stands approved. The reconcile queues one news-only start
// for p and one for q. p's task tells p version 5 on p's own record; its turn confirms it and its
// result comes, which raises p's record alone. q's start then hands q version 5 since version 4, and
// p, which took it, is handed nothing again. With one record for the issue, as the release before
// keeps, p's credit would raise the record q is weighed on, and q would be handed nothing.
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
		machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: tokens[agent], Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: role, State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
			GivenEntry: 1}, "")
		if err != nil {
			t.Fatalf("create the claim of %s: %v", agent, err)
		}
		machines[agent] = machine
	}
	told := func(agent claim.Agent) record.DeliveryNewsItem {
		item := heldItem(reconcileRoot, 4)
		item.Agent = agent
		return item
	}

	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run p's news-only start: %v", err)
	}
	if _, news := pendingNews(t, machines["p"]); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{told("p")}) {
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
	if _, news := pendingNews(t, machines["q"]); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{told("q")}) {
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

// A fresh agent starts from what the agent before it on its task took (spec v8 R12 of
// dispatch://INFRA-4113; the check p3-news-fresh). One task: its tester is at work when a person
// approves version 5 of the spec. Where the tester takes it, by the news-only start the reconcile
// queues, the reviewer, a fresh agent whose entry the tester's completion raises, starts from the
// tester's record and is handed nothing of version 5. Where the tester never takes it, the reviewer
// starts from the tester's record at version 4 and its phase start hands it version 5, as main's
// TestAPhaseStartIntoReviewingCarriesTheNewsTheTesterNeverTook holds of the issue's one record. A
// fresh agent written from the versions approved at its entry would be handed nothing in the second
// row.
func TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		took bool
	}{
		{name: "the tester took version 5", took: true},
		{name: "the tester never took version 5"},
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
			r.delivered(tester)
			r.startTurn(tester)
			endTurn(r.ctx, t, tester, testerToken)

			r.dispatchEvent(intake.DispatchArtifactVersion, 5)
			r.dispatchEvent(intake.DispatchArtifactApproved, 5)
			r.run(ofKind(record.OutboxKindDesignChanges))
			if tc.took {
				if got := r.run(startOf(pathRoot, claim.RoleTester, true)); len(got) != 1 {
					t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(got))
				}
				r.delivered(tester)
				r.startTurn(tester)
				endTurn(r.ctx, t, tester, testerToken)
				r.wantTold("after the tester's turn took version 5", pathRoot, record.AudienceHolder, 5, false)
			}

			r.complete(pathRoot)
			if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Reviewing {
				t.Fatalf("%s stands in %s after the tester's completion, want reviewing", pathRoot, issue.Phase)
			}
			if got := r.run(startOf(pathRoot, claim.RoleReviewer, false)); len(got) != 1 {
				t.Fatalf("the reviewer's start rows = %d, want the one the tester's completion wrote", len(got))
			}
			reviewer, _ := r.connect(pathRoot, claim.RoleReviewer)
			sent := r.delivered(reviewer)
			var news record.DeliveryNews
			if len(sent.News) > 0 {
				if err := json.Unmarshal(sent.News, &news); err != nil {
					t.Fatalf("decode the news the reviewer's task carries: %v", err)
				}
			}
			if handed := len(news.Items) > 0; handed == tc.took {
				t.Fatalf("the reviewer's phase task carries %+v, want version 5 handed %t: a fresh agent starts from what the tester took", news.Items, !tc.took)
			}
		})
	}
}
