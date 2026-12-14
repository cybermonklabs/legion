package workflowcore

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

// Carry gives f to its durable queue in tx, the apply's transaction, at runner time at: an owed
// task to the start queue with the run its start opens (oweTask), the task of an entry a claim is
// behind through the engine's send of an owed entry (oweEntry), and a stop or a notice to the
// notice rows (tell). A refusal is answered in the apply's result (AnswerOf), and an obligation
// effect is kept for the composed step; neither is carried.
func (c Core) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f workflow.Effect) error {
	switch f.Kind {
	case workflow.EffectOweTask:
		return c.oweTask(ctx, tx, subject, at, f.Owe)
	case workflow.EffectOweEntry:
		return c.oweEntry(ctx, tx, subject, f.Owe)
	case workflow.EffectStop, workflow.EffectNotice:
		return c.tell(ctx, tx, subject, at, f.Notice)
	}
	return nil
}

// owed is what a carrier reads of the issue and the task an effect names.
type owed struct {
	issue record.Issue
	line  line
	place record.TaskPlace
}

func (c Core) owedOn(ctx context.Context, tx pgx.Tx, subject, task string, place int64) (owed, error) {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return owed{}, err
	}
	if issue == nil {
		return owed{}, fmt.Errorf("carry an effect of %s: the record holds no such issue", subject)
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return owed{}, err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok {
		return owed{}, fmt.Errorf("carry an effect of task %s of %s: the plan holds no such task", task, subject)
	}
	return owed{issue: *issue, line: l, place: l.taskPlace(place)}, nil
}

// oweTask starts the step o owes as a transition's start does: the run of its place, opened at at
// under o's claim with the entry o raised and the task it tells (record.Store.StartRun, its record
// the engine's id of that run, workflow.StepID), and the start of its worker through the start
// queue (workflow.StartOrOwe), which carries the same task.
func (c Core) oweTask(ctx context.Context, tx pgx.Tx, subject string, at core.Time, o workflow.Owe) error {
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil {
		return err
	}
	if !on.line.planned {
		return fmt.Errorf("start task %s of %s at place %d: a run with no plan rows starts no step", o.Task, subject, o.Place)
	}
	issue, place := on.issue, on.place
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	text := startText(issue, o)
	started := clockOf(at)
	role, typ, agent := stepRecordOf(on.line, place)
	_, err = c.store.StartRun(ctx, tx, on.line.task.ID, place, record.RunStart{Claim: claim.Token(o.Claim), StartedAt: started,
		Entry: record.RunEntry{Entry: o.Entry, Task: text, Given: text, MovedBack: o.MovedBack},
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: engine.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()), Task: o.Task,
				Step: place.Position, Kind: place.Kind, Role: role, Type: string(typ), Agent: string(agent),
				Generation: issue.Generation, StartedAt: &started}
		}})
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, claim.Role(o.Role), claim.Token(o.Claim))
	if err != nil {
		return err
	}
	return engine.StartOrOwe(ctx, tx, c.store, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.Role(o.Role),
		Claim: named, Task: text, PlanTask: o.Task, Phase: phase.Phase(o.Phase), Entry: o.Entry, Generation: issue.Generation}, started)
}

// stepRecordOf is the role, the type and the agent a step record names for place of l's task, as
// the engine's stepOfWalk names them: the plan step's at a step place, its agent's identity but for
// the key owner's; the implementer and the agent of the task's last step of the type
// implementation at the retro; the merger at the merge, which names no type and no agent.
func stepRecordOf(l line, place record.TaskPlace) (string, plan.Type, plan.AgentID) {
	switch place.Kind {
	case record.PlaceRetro:
		if step, ok := record.StepOfPlace(l.steps, place); ok {
			return string(claim.RoleImplementer), "", agentOf(step)
		}
		return string(claim.RoleImplementer), "", ""
	case record.PlaceMerge:
		return string(claim.RoleMerger), "", ""
	}
	step, _ := record.StepAt(l.steps, place)
	return step.Role, step.Type, agentOf(step)
}

func agentOf(step record.PlanStep) plan.AgentID {
	if agent := step.PlanAgent(); !agent.Owner() {
		return agent.ID()
	}
	return ""
}

// oweEntry sends the claim of the run o names the task of that run's entry, as the engine sends a
// claim behind its entry (workflow.Engine.SendOwedEntry), on the scope of o's task.
func (c Core) oweEntry(ctx context.Context, tx pgx.Tx, subject string, o workflow.Owe) error {
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil {
		return err
	}
	runs, err := c.store.EntryRuns(ctx, tx, []string{subject})
	if err != nil {
		return err
	}
	at := on.place.StepPlace(o.Task)
	for _, run := range runs {
		if run.Ref.Generation() != on.issue.Generation || run.Ref.Place() != at || string(run.Role) != o.Role || run.Entry.Entry != o.Entry {
			continue
		}
		scope, err := c.flow.ScopeOfStep(ctx, tx, on.issue, record.RunningStep{Task: o.Task, Place: on.place, Role: run.Role})
		if err != nil {
			return err
		}
		return c.flow.SendOwedEntry(ctx, tx, scope, run.Role, run)
	}
	return fmt.Errorf("send entry %d of %s at place %d of task %s of %s: the record holds no run of it", o.Entry, o.Role, o.Place, o.Task, subject)
}

// tell queues n to the architect that owns the issue, naming the role and the phase of the place
// it is of: the outbox's notice routing reads that architect at delivery (record.OwningArchitect),
// the one n.To names at the step. A late report's stop and a pull request at another head are told
// in the notice kinds the engine tells them in: the stopped task's, and the missing pull request's.
func (c Core) tell(ctx context.Context, tx pgx.Tx, subject string, at core.Time, n workflow.Notice) error {
	on, err := c.owedOn(ctx, tx, subject, n.Task, n.Place)
	if err != nil {
		return err
	}
	var stands phase.Phase
	if n.Place >= 1 && n.Place <= int64(len(on.line.phases)) {
		stands = on.line.phases[n.Place-1]
	}
	row, err := record.NewOutboxRow(subject, record.Notice{Kind: noticeKind(n.Kind), Role: on.line.role(n.Place), Phase: stands, Reason: n.Why}, clockOf(at))
	if err != nil {
		return err
	}
	return c.store.Enqueue(ctx, tx, row)
}

func noticeKind(kind string) record.NoticeKind {
	switch kind {
	case workflow.NoticeLateReport:
		return "task-stopped"
	case workflow.NoticePullRequestAtOther:
		return "pull-request-missing"
	}
	return record.NoticeKind(kind)
}

// startText is the task the start of the step o owes tells its worker: where the work stands, the
// step it is, and the report the step follows, as contract section 3 of the completion names it in
// the engine's words (the engine's startReport): the phase word and the record's version, its
// author's role and session, the report verbatim, the head and the verdict.
func startText(issue record.Issue, o workflow.Owe) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Continue %s. Issue: %s. Phase: %s. Task %s, step %d (%s), entry %d.", issue.Title, issue.Key, o.Phase, o.Task, o.Place, o.Role, o.Entry)
	r := o.Report
	if r.Word != "" {
		fmt.Fprintf(&text, " Handoff: %[1]s version %[2]d (dispatch handoff-read --issue %[3]s --phase %[1]s --version %[2]d), written for the %[4]s's session %[5]s. Its report: %[6]s",
			r.Word, r.Version, issue.Key, r.Role, r.Session, r.Body)
	}
	if r.Head != "" {
		text.WriteString(" Handoff commit: " + r.Head + ".")
	}
	switch {
	case r.Verdict == "":
	case claim.IsDeploymentRole(claim.Role(r.Role)):
		fmt.Fprintf(&text, " The %s step reported: %s.", r.Role, r.Verdict)
		if summary := strings.TrimSpace(r.Summary); summary != "" {
			text.WriteString(" " + summary)
		}
	default:
		text.WriteString(" Tester's verdict: " + r.Verdict + ".")
	}
	return text.String()
}
