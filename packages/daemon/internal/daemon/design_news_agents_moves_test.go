package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The cases of an agent's own record of the approved design that moves, comes back, is named
// again or is started again. The engine cannot walk a plan of two tasks in this release
// (record.StoredPlan.Task refuses one), so a case of two tasks writes each step's place and each
// agent's entry itself, the entry as the engine's writes it (record.Store.BaselineAgentTold), and
// reads what a start carries as the start's executor reads it (outbox.newsForStart). The plans
// name their agents apart from their roles (p, q, …), as a plan's rows keep the names it gives, but
// a record is kept under the name of the claim that runs the step (record.PlaceAgents,
// record.RunningStep.RunsAsAgent), which in this release is the step's role's own: each case writes
// and reads its records by that name, claim.Agent of the step's role.

// agentStep is one step of a task of a plan these cases seed: the role that works it and its agent.
type agentStep struct {
	role  claim.Role
	agent claim.Agent
}

// agentPlan gives the rig's root a plan of tasks, each the steps tasks gives it in order, written as
// plan rows since register_plan refuses a plan of two tasks in this release, every task waiting.
// The rows hold the plan's names of the agents. The rig stands the root in reviewing on the
// default plan, so the root goes back to admitted first, its task default waiting at no act, and
// the plan's version removes that task as a later version removes a waiting one
// (record.Store.DeleteTasks); the root stands at step once runStep starts a step of one of its
// tasks. Each agent the steps name has an idle claim of the root, its first step's role's own
// (stepToken), in session "ses-<agent>", given entry 1. It answers each agent's claim token, by
// the plan's name.
func (r *newsReconcileRig) agentPlan(tasks map[string][]agentStep) map[claim.Agent]claim.Token {
	r.t.Helper()
	r.member(reconcileRoot, "", phase.Admitted)
	tokens := map[claim.Agent]claim.Token{}
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.DeleteTasks(r.ctx, tx, reconcileRoot, 1, []string{planwords.DefaultTask}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: reconcileRoot, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		var planned []record.PlanTask
		var rows []record.PlanStep
		for _, task := range slices.Sorted(maps.Keys(tasks)) {
			planned = append(planned, record.PlanTask{Issue: reconcileRoot, Generation: 1, Task: task, PlanVersion: 1,
				BlockText: "Work task " + task + ".", State: record.TaskWaiting})
			for i, step := range tasks[task] {
				rows = append(rows, record.PlanStep{Issue: reconcileRoot, Generation: 1, Task: task, Position: i + 1, Role: string(step.role),
					Type: "testing", Agent: step.agent})
				if _, named := tokens[step.agent]; named {
					continue
				}
				token := r.stepToken(step.role)
				tokens[step.agent] = token
				if _, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
					serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
					values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/agent.jsonl', 'idle', 1, 0, 0, 0, 0, 1, '')`,
					string(token), reconcileRoot, string(step.role), "ses-"+string(step.agent)); err != nil {
					return err
				}
			}
		}
		return r.records.PutPlan(r.ctx, tx, v, planned, rows)
	})
	return tokens
}

// stepToken is the token the daemon gives the claim of a step of role on the rig's root.
func (r *newsReconcileRig) stepToken(role claim.Role) claim.Token {
	r.t.Helper()
	return mustClaimToken(r.t, reconcileRoot, role)
}

// runStep moves task to its step at position, running, worked in role by the claim token, as the
// step's start writes it: the task's place on the plan rows, the run of that step under that claim
// raising entry (record.RunStart.Entry; the run of the task's earlier step ended, as its move ends
// it), role's phases row naming that claim at that step, and the root where its tasks then put it
// (standsAsRows).
func (r *newsReconcileRig) runStep(task string, position int, role claim.Role, token claim.Token, entry int64) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		taskID := storedTaskID(r.t, tx, r.records, reconcileRoot, 1, task)
		if err := r.records.MoveTask(r.ctx, tx, taskID, record.TaskPlace{Kind: record.PlaceStep, Position: position},
			record.TaskRunning); err != nil {
			return err
		}
		if err := r.endRunsOf(tx, task); err != nil {
			return err
		}
		at := time.Now().UTC()
		place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
		if _, err := r.records.StartRun(r.ctx, tx, taskID, place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: entry, Task: "Work the step."},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: position, Kind: record.PlaceStep, Agent: string(token), Generation: 1, StartedAt: &at}
			}}); err != nil {
			return err
		}
		if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: role, Claim: token, StepTask: task,
			StepPlace: position}); err != nil {
			return err
		}
		return r.standsAsRows(tx)
	})
}

// standsAsRows writes the rig's root where its plan rows now put it, as a step's start writes its
// issue through the workflow's one writer (workflow.Engine.WriteIssue): with no state of its own,
// which a move of a task onto a step of its line clears (workflow's moveTask), so a root whose task
// runs at a step of a role the deployment defines stands at step.
func (r *newsReconcileRig) standsAsRows(tx pgx.Tx) error {
	issue, err := r.records.Issue(r.ctx, tx, reconcileRoot)
	if err != nil {
		return err
	}
	if issue == nil {
		return fmt.Errorf("the record holds no %s", reconcileRoot)
	}
	issue.OwnState = record.IssueStateNone
	return workflow.New(r.records, workflow.Config{Project: issue.Project}, quietLogger()).WriteIssue(r.ctx, tx, *issue)
}

// endRunsOf ends each open run of task of the rig's root, as a move of the task off its step does.
func (r *newsReconcileRig) endRunsOf(tx pgx.Tx, task string) error {
	open, err := r.records.OpenRuns(r.ctx, tx, []string{reconcileRoot})
	if err != nil {
		return err
	}
	for _, run := range open {
		if run.Ref.Task().String() != task {
			continue
		}
		if _, _, err := r.records.EndRun(r.ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	return nil
}

// endTask moves task to done at its merge, so none of its steps runs any more, and ends its run.
func (r *newsReconcileRig) endTask(task string) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.MoveTask(r.ctx, tx, storedTaskID(r.t, tx, r.records, reconcileRoot, 1, task), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
			return err
		}
		return r.endRunsOf(tx, task)
	})
}

// enter writes agent's record of issue's holder audience as the entry of its step writes it
// (record.Store.BaselineAgentTold, the fresh agent's rule): agent is the name the step's agent
// takes (record.PlaceAgents' claimAgent), its claim runs session, and before ("" where the task ran
// none) is the name of the agent of the step of its task that ran last before it.
func (r *newsReconcileRig) enter(issue string, agent claim.Agent, session string, before claim.Agent) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.BaselineAgentTold(r.ctx, tx, issue, record.ToldAgent{Name: agent, Session: session,
			BeforeOf: func() (claim.Agent, error) { return before, nil }}, reconcileRoot, time.Now())
	})
}

// takes is agent's taking the spec from version 4 to version 5 on its record of the root's holder
// audience: the final credit of a delivery that told it (record.Store.RaiseTold, design_news_folded).
func (r *newsReconcileRig) takes(agent claim.Agent) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.RaiseTold(r.ctx, tx, reconcileRoot, record.AudienceHolder, agent,
			[]record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: reconcileDoc, From: new(4), To: 5}}, time.Now())
	})
}

// carries is what a start of role on the root, under the claim token, carries of the approved
// design: the items of the news the start's executor reads for it (outbox.newsForStart).
func (r *newsReconcileRig) carries(role claim.Role, token claim.Token) []record.DeliveryNewsItem {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, reconcileRoot)
	start, err := r.runner.newsForStart(r.ctx, *issue, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: role, Phase: phase.Step,
		Generation: 1, News: true}, token)
	if err != nil {
		r.t.Fatalf("compute what the start of %s under %s carries: %v", role, token, err)
	}
	return decodedItems(r.t, start.news)
}

// decodedItems is the items of encoded, a delivery's news, none where it carries none.
func decodedItems(t *testing.T, encoded []byte) []record.DeliveryNewsItem {
	t.Helper()
	if len(encoded) == 0 {
		return nil
	}
	var news record.DeliveryNews
	if err := json.Unmarshal(encoded, &news); err != nil {
		t.Fatalf("decode the news %s: %v", encoded, err)
	}
	return news.Items
}

// agentItem is the item of the spec from version 4 to version 5 on agent's record of the root's
// holder audience.
func agentItem(agent claim.Agent) record.DeliveryNewsItem {
	item := heldItem(reconcileRoot, 4)
	item.Agent = agent
	return item
}

// wantRecord fails the test unless agent's own record of issue's holder audience took version of
// the spec.
func (r *newsReconcileRig) wantRecord(when, issue string, agent claim.Agent, version int) {
	r.t.Helper()
	told := r.recordOf(issue, record.AudienceHolder, agent)
	if took, known := told.Took(record.DesignStepSpec); told.Agent != agent || !known || took != version {
		r.t.Fatalf("%s: the record %s's agent %s reads is %+v, want its own at version %d", when, issue, agent, told, version)
	}
}

// An agent that moves to another task before it is told its news is told it there. Agent q works
// task b's step on the critic's claim and is owed the spec from 4 to 5 on the critic's record, and
// agent p, at task a on the checker's claim, takes it on the checker's record. q's step in b ends
// and its next step is task a's second: its entry there keeps the critic's record, written for its
// session, so its start hands it version 5 since version 4, and the checker's record stays as p
// took it. With one record for each task, q would start from what task a's agent took and be
// handed nothing.
func TestAnAgentThatMovesToAnotherTaskBeforeItsNewsIsToldItThere(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.agentPlan(map[string][]agentStep{"a": {{"checker", "p"}, {"critic", "q"}}, "b": {{"critic", "q"}}})
	checker, critic := claim.Agent("checker"), claim.Agent("critic")
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.record(reconcilePair, "")
	r.runStep("a", 1, "checker", tokens["p"], 1)
	r.runStep("b", 1, "critic", tokens["q"], 2)
	r.enter(reconcileRoot, checker, "ses-p", "")
	r.enter(reconcileRoot, critic, "ses-q", "")
	if got := r.carries("critic", tokens["q"]); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(critic)}) {
		t.Fatalf("q's start at task b carries %+v, want the spec from 4 to 5 on the critic's record: the case's premise", got)
	}

	r.takes(checker)
	r.endTask("b")
	r.runStep("a", 2, "critic", tokens["q"], 3)
	r.enter(reconcileRoot, critic, "ses-q", checker)
	if got := r.carries("critic", tokens["q"]); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(critic)}) {
		t.Fatalf("q's start at task a carries %+v, want the spec from 4 to 5 on the critic's record: q was never told it", got)
	}
	r.wantRecord("after q moved to task a", reconcileRoot, checker, 5)
	r.wantRecord("after q moved to task a", reconcileRoot, critic, 4)
}

// An agent that comes back to its task is told an approved change it never took. In the first row
// two tasks run, each step on its role's own claim: q leaves task b's first step owing version 5
// on the critic's record, p takes 5 on the checker's at b's review and requests changes, and q's
// step of b comes back; its entry keeps the critic's record, written for its session, so it is
// handed 4 to 5. In the second, an issue of one task, through the engine: its implementer leaves
// owing version 5, the reviewer, a fresh agent starting from the tester's record at 4, takes 5 by
// its phase task and requests changes, and the implementer's step comes back: its entry keeps its
// record, so it is handed 4 to 5. With one record for the issue, the reviewer's credit would raise
// the row the implementer reads, and the implementer would be handed nothing. With one record for
// each task, neither q nor the implementer would be handed it.
func TestAnAgentThatComesBackToItsTaskIsToldWhatItNeverTook(t *testing.T) {
	t.Parallel()
	t.Run("two tasks", func(t *testing.T) {
		t.Parallel()
		r := newNewsReconcileRig(t)
		tokens := r.agentPlan(map[string][]agentStep{"a": {{"auditor", "s"}}, "b": {{"critic", "q"}, {"checker", "p"}}})
		auditor, critic, checker := claim.Agent("auditor"), claim.Agent("critic"), claim.Agent("checker")
		r.told(reconcileRoot, record.AudienceHolder, 4)
		r.record(reconcilePair, "")
		r.runStep("a", 1, "auditor", tokens["s"], 1)
		r.runStep("b", 1, "critic", tokens["q"], 2)
		r.enter(reconcileRoot, auditor, "ses-s", "")
		r.enter(reconcileRoot, critic, "ses-q", "")

		r.runStep("b", 2, "checker", tokens["p"], 3)
		r.enter(reconcileRoot, checker, "ses-p", critic)
		if got := r.carries("checker", tokens["p"]); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(checker)}) {
			t.Fatalf("p's start at b's review carries %+v, want the spec from 4 to 5 on the checker's record: the case's premise", got)
		}
		r.takes(checker)
		r.runStep("b", 1, "critic", tokens["q"], 4)
		r.enter(reconcileRoot, critic, "ses-q", checker)
		if got := r.carries("critic", tokens["q"]); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(critic)}) {
			t.Fatalf("q's start back at b carries %+v, want the spec from 4 to 5 on the critic's record: q never took it", got)
		}
		r.wantRecord("after q came back to b", reconcileRoot, checker, 5)
	})
	t.Run("one task", func(t *testing.T) {
		t.Parallel()
		r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Reviewing})
		r.told(pathRoot, record.AudienceHolder, 4)
		r.told(pathRoot, record.AudienceArchitect, 4)
		implementer, reviewer := claim.Agent(claim.RoleImplementer), claim.Agent(claim.RoleReviewer)

		r.requestChanges(pathRoot)
		r.dispatchEvent(intake.DispatchArtifactVersion, 5)
		r.dispatchEvent(intake.DispatchArtifactApproved, 5)
		r.run(ofKind(record.OutboxKindDesignChanges))
		r.complete(pathRoot)
		r.complete(pathRoot)
		if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Reviewing {
			t.Fatalf("%s stands in %s after its implementer and its tester completed, want reviewing", pathRoot, issue.Phase)
		}
		if got := r.run(startOf(pathRoot, claim.RoleReviewer, false)); len(got) != 1 {
			t.Fatalf("the reviewer's start rows = %d, want the one the tester's completion wrote", len(got))
		}
		machine, _ := r.connect(pathRoot, claim.RoleReviewer)
		r.delivered(machine)
		r.startTurn(machine)
		endTurn(r.ctx, t, machine, mustClaimToken(t, pathRoot, claim.RoleReviewer))
		r.wantTold("after the reviewer's turn took version 5", pathRoot, record.AudienceHolder, 5, false)

		r.requestChanges(pathRoot)
		issue := readIssue(t, r.pool, pathRoot)
		start, err := r.runner.newsForStart(r.ctx, *issue, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: issue.Generation}, mustClaimToken(t, pathRoot, claim.RoleImplementer))
		if err != nil {
			t.Fatalf("compute what the implementer's start carries: %v", err)
		}
		items := decodedItems(t, start.news)
		if len(items) != 1 || items[0].Agent != implementer || items[0].From == nil || *items[0].From != 4 || items[0].To != 5 {
			t.Fatalf("the implementer's start back at implementing carries %+v, want the spec from 4 to 5 on the implementer's record: it never took it", items)
		}
		var rows []record.DesignTold
		r.inTx(func(tx pgx.Tx) error {
			var err error
			rows, err = r.records.TreeTold(r.ctx, tx, pathRoot)
			return err
		})
		if told := record.ToldRow(rows, pathRoot, record.AudienceHolder, reviewer); told.Agent != reviewer || told.Versions[record.DesignStepSpec] != 5 {
			t.Fatalf("the reviewer's record after the implementer came back is %+v, want its own at version 5", told)
		}
	})
}

// requestChanges is key's reviewer requesting changes to the head it reviews and completing its
// phase, as the handoff route applies it once the review is recorded on its phases row: the round
// ends rejected, and key goes back to its step of the type implementation. Each request names a
// handoff record and an event of its own, by the entry the reviewer's run stands on
// (roleEntryRun), so a reviewer that requests changes twice in one generation completes twice
// (complete names one of each for the phase and generation).
func (r *newsPathRig) requestChanges(key string) {
	r.t.Helper()
	row := rolePhaseRow(r.t, r.pool, key, claim.RoleReviewer)
	row.Decision = &record.ReviewDecision{State: "changes_requested", Head: pathHead(key), Body: "Change the widget."}
	r.inTx(func(tx pgx.Tx) error { return r.records.PutPhase(r.ctx, tx, row) })
	entry := roleEntryRun(r.t, r.pool, key, claim.RoleReviewer).Entry.Entry
	issue := readIssue(r.t, r.pool, key)
	word, _, _ := phase.Handoff(phase.Reviewing)
	fact := intake.HandoffComplete{Generation: issue.Generation, Issue: key, Role: claim.RoleReviewer,
		Claim: mustClaimToken(r.t, key, claim.RoleReviewer), Summary: "changes requested", Commit: pathHead(key),
		HandoffRecord: fmt.Sprintf("%s-%d-entry-%d", word, issue.Generation, entry), HandoffVersion: 1}
	applyFact(r.t, r.pool, "api", fmt.Sprintf("request-changes-%s-%d-%d", key, issue.Generation, entry), fact, r.engine, r.admission)
	if after := readIssue(r.t, r.pool, key); after.Phase != phase.Implementing {
		r.t.Fatalf("%s stands in %s after its reviewer requested changes, want implementing", key, after.Phase)
	}
}

// A name given to a new session starts as a fresh agent. The checker's claim, which runs agent n's
// steps, took version 5 on the checker's record in its session at task a. Task a is done, and task
// b's next step is n's, on the checker's claim again but now in a new session, while the checker's
// record was written for the old one: its entry writes that record afresh from what the critic's,
// the record of m's step before it, took, version 4, so its start hands it 4 to 5, and the critic's
// record stays as m took it. With a record keyed by the name alone, the new session would keep the
// old one's version 5 and be handed nothing.
func TestANameGivenToANewSessionStartsAsAFreshAgent(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.agentPlan(map[string][]agentStep{"a": {{"checker", "n"}}, "b": {{"critic", "m"}, {"checker", "n"}}})
	checker, critic := claim.Agent("checker"), claim.Agent("critic")
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.record(reconcilePair, "")
	r.runStep("a", 1, "checker", tokens["n"], 1)
	r.runStep("b", 1, "critic", tokens["m"], 2)
	r.enter(reconcileRoot, checker, "ses-n", "")
	r.enter(reconcileRoot, critic, "ses-m", "")
	r.takes(checker)

	r.endTask("a")
	r.runStep("b", 2, "checker", tokens["n"], 3)
	r.enter(reconcileRoot, checker, "ses-n-again", critic)
	if got := r.carries("checker", tokens["n"]); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(checker)}) {
		t.Fatalf("the new session's start of n's step carries %+v, want the spec from 4 to 5 on the checker's record: it starts from the critic's", got)
	}
	if told := r.recordOf(reconcileRoot, record.AudienceHolder, checker); told.Session != "ses-n-again" {
		t.Fatalf("the checker's record is %+v, want it written for the new session", told)
	}
	r.wantRecord("after n's new session started", reconcileRoot, critic, 4)
}

// A stopped task's agent that a later version starts again is told what its record lacks. Agents
// p, at task a on the checker's claim, and q, at task b on the critic's, each started at version 4
// of the spec, each on its claim's record. The owner stops task a before p is told version 5, and
// q takes it. A later version starts task a again at p's step: its entry keeps the checker's
// record, so its start hands it 4 to 5, and the critic's record stays as q took it. With one
// record for the issue, q's credit would raise the record p reads, and p would be handed nothing.
func TestAnAgentStartedAgainIsToldWhatItsRecordLacks(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.twoTaskAgents()
	checker, critic := claim.Agent("checker"), claim.Agent("critic")
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.record(reconcilePair, "")
	r.enter(reconcileRoot, checker, "ses-p", "")
	r.enter(reconcileRoot, critic, "ses-q", "")

	r.inTx(func(tx pgx.Tx) error {
		return r.records.StopTask(r.ctx, tx, storedTaskID(t, tx, r.records, reconcileRoot, 1, "a"), "the owner stopped it")
	})
	r.takes(critic)
	r.runStep("a", 1, "checker", tokens["p"], 3)
	r.enter(reconcileRoot, checker, "ses-p", "")
	if got := r.carries("checker", tokens["p"]); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(checker)}) {
		t.Fatalf("p's start once task a runs again carries %+v, want the spec from 4 to 5 on the checker's record: q took it on the critic's, p did not", got)
	}
	r.wantRecord("after task a ran again", reconcileRoot, checker, 4)
	r.wantRecord("after task a ran again", reconcileRoot, critic, 5)
}

// A retried agent carries its news. Agents p, at task a on the checker's claim, and q, at task b on
// the critic's, each started at version 4 of the spec on its claim's record and are each owed
// version 5: the reconcile queues a news-only start for each, and each is handed its task. q's
// turn takes its task, which raises the critic's record alone. p's claim fails before its turn
// takes its task and is retried in the session its record names: the retry's entry keeps the
// checker's record, and the send of p's task again tells it version 5 since version 4 on that
// record. With one record for the issue, q's credit would raise the record p's task is weighed on,
// and its send again would tell p nothing.
func TestARetriedAgentCarriesItsNews(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.twoTaskAgents()
	checker, critic := claim.Agent("checker"), claim.Agent("critic")
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.enter(reconcileRoot, checker, "ses-p", "")
	r.enter(reconcileRoot, critic, "ses-q", "")
	r.record(reconcilePair, "")

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got, want := startsTo(starts), []string{reconcileRoot + "/checker@step", reconcileRoot + "/critic@step"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the news-only starts = %v, want %v: one for each agent owed the news", got, want)
	}
	machines := map[claim.Agent]*supervise.Machine{}
	for i, agent := range []claim.Agent{"p", "q"} {
		role := map[claim.Agent]claim.Role{"p": "checker", "q": "critic"}[agent]
		machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: tokens[agent], Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: role, State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
			GivenEntry: 1}, "")
		if err != nil {
			t.Fatalf("create the claim of %s: %v", agent, err)
		}
		machines[agent] = machine
		if err := r.runner.execute(r.ctx, starts[i].row); err != nil {
			t.Fatalf("run %s's news-only start: %v", agent, err)
		}
		if _, news := pendingNews(t, machine); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem(claim.Agent(role))}) {
			t.Fatalf("%s's task carries %+v, want the spec from 4 to 5 on the record of its claim, the %s's", agent, news.Items, role)
		}
	}
	ran := *machines["q"].Claim().Pending
	ran.Carried, ran.ConfirmedAt, ran.Ran = ran.News, time.Now().UTC(), true
	if err := outboxTreeStore(t, r.pool).PutDelivery(r.ctx, tokens["q"], ran); err != nil {
		t.Fatalf("confirm q's task and record that its turn ran: %v", err)
	}

	r.enter(reconcileRoot, checker, "ses-p", "")
	w := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(), dispatchProject: "LEGION",
		log: quietLogger()}
	held := machines["p"].Claim()
	_, sent, err := w.designNews(r.ctx, held, *held.Pending)
	if err != nil {
		t.Fatalf("render p's task at its send again: %v", err)
	}
	if got := decodedItems(t, sent); !reflect.DeepEqual(got, []record.DeliveryNewsItem{agentItem(checker)}) {
		t.Fatalf("p's task sent again carries %+v, want the spec from 4 to 5 on the checker's record: q took it on the critic's, p did not", got)
	}
	r.wantRecord("after p's retry", reconcileRoot, checker, 4)
	r.wantRecord("after p's retry", reconcileRoot, critic, 5)
}

// The news of an accepting member is credited to the record of its accepting step alone. A child
// of the root stands in accepting, which the root's architect holds in the holder form, and two
// records of the child stand at version 4 of the spec: its reviewer's own, whose step ran before,
// and the record of its accepting step, the owner's acceptance, whose agent has no name on the
// issue (record.RunningStep.Agent ""), so the step reads and writes the issue's own record
// (record.DesignTold.Agent ""), which its entry keeps. The root architect's news-only start
// carries the child's news on that record, and its turn takes it, which raises that record to 5
// and leaves the reviewer's at 4. With one record for the issue, the architect's credit would
// raise the record the reviewer reads too.
func TestAnAcceptingMembersNewsIsCreditedToItsAcceptingAgentAlone(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Accepting)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 4)
	// The owner's acceptance names no agent on the issue (record.PlaceAgent), so its step's record
	// is the issue's own.
	reviewer, accepting := claim.Agent(claim.RoleReviewer), claim.Agent("")
	r.enter(reconcileChild, reviewer, "ses-reviewer", "")
	r.enter(reconcileChild, accepting, "", reviewer)
	r.record(reconcilePair, "")
	token := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@"}) {
		t.Fatalf("the news-only starts = %v, want the root architect's one", got)
	}
	machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the root architect's news-only start: %v", err)
	}
	want := heldItem(reconcileChild, 4)
	want.Agent = accepting
	if _, news := pendingNews(t, machine); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{want}) {
		t.Fatalf("the root architect's task carries %+v, want the child's spec from 4 to 5 on its accepting step's agent's record", news.Items)
	}
	ran := *machine.Claim().Pending
	ran.Carried, ran.ConfirmedAt, ran.Ran = ran.News, time.Now().UTC(), true
	if err := outboxTreeStore(t, r.pool).PutDelivery(r.ctx, token, ran); err != nil {
		t.Fatalf("confirm the root architect's task and record that its turn ran: %v", err)
	}
	r.wantRecord("after the root architect's turn", reconcileChild, accepting, 5)
	r.wantRecord("after the root architect's turn", reconcileChild, reviewer, 4)
}
