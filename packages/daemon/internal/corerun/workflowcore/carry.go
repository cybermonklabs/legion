package workflowcore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Carry gives f to its durable queue in tx, the apply's transaction, after Save: each effect
// through the engine's own write of it (Engine), by the one carrier of its kind (carriers). A kind
// no carrier takes is refused with its name, so the apply fails: Effect carries every kind it does
// not keep, answer or drop by name.
func (c Core) Carry(ctx context.Context, tx pgx.Tx, subject string, _ core.Time, f workflow.Effect) error {
	carrier, ok := carriers[f.Kind]
	if !ok {
		return fmt.Errorf("carry effect %d of %s: no carrier takes effect kind %q", f.ID, subject, f.Kind)
	}
	if !carrier.early {
		if _, err := c.runStarts(ctx, tx); err != nil {
			return err
		}
	}
	return carrier.carry(c, ctx, tx, subject, f)
}

// carrier writes one kind of effect to its durable queue. An owed task's start is queued until the
// move that owes it names the end of the run it left (end_step), since the engine's start ends that
// run first, and a message the move tells waits behind that start, as the engine queued its notice
// after its start: those carriers are early, and run before the apply's queued starts. Every other
// carrier runs the queued starts first, so it sees them.
type carrier struct {
	early bool
	carry func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error
}

// carriers is every effect kind Carry hands on, with its carrier. A refusal is answered in the
// apply's result (AnswerOf), an obligation effect is kept for the composed step, and a round is
// dropped (Effect); none of them is here.
var carriers = map[workflow.EffectKind]carrier{
	workflow.EffectAwaitAgent:  {early: true, carry: Core.awaitAgent},
	workflow.EffectOweTask:     {early: true, carry: Core.oweTask},
	workflow.EffectTakeMerge:   {early: true, carry: Core.queueTakeMerge},
	workflow.EffectNotice:      {early: true, carry: Core.queueMessage},
	workflow.EffectPost:        {early: true, carry: Core.queueMessage},
	workflow.EffectRoleMessage: {early: true, carry: Core.queueMessage},
	workflow.EffectTell:        {early: true, carry: Core.queueMessage},
	// The start names the defects, so record them before the start the same event owes.
	workflow.EffectCarryDefects: {early: true, carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		issue, err := c.issue(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.flow.CarryReturn(ctx, tx, issue, f.Step.Task)
	}},
	workflow.EffectEndStep: {early: true, carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		if f.Step.Auxiliary {
			return c.endAuxiliary(ctx, tx, subject, f.Step)
		}
		if f.Step.Result == workflow.ResultStopped {
			return c.endOverRun(ctx, tx, subject, f.Step)
		}
		return c.endStep(ctx, tx, subject, f.Step)
	}},
	workflow.EffectOweEntry: {carry: Core.oweEntry},
	workflow.EffectReportStep: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		return c.reportStep(ctx, tx, subject, f.Step)
	}},
	workflow.EffectRateRetro: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		on, err := c.owedOn(ctx, tx, subject, f.Step.Task, f.Step.Place)
		if err != nil {
			return err
		}
		return c.flow.RateRetro(ctx, tx, on.issue, f.Step.Task, record.PlanRating{Rating: int(f.Step.Rating), Reason: f.Step.Reason})
	}},
	workflow.EffectJudgeClose: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, _ workflow.Effect) error {
		issue, err := c.issue(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.flow.JudgeClose(ctx, tx, issue)
	}},
	workflow.EffectReadMergeState: {carry: func(c Core, ctx context.Context, _ pgx.Tx, _ string, f workflow.Effect) error {
		c.flow.ReadMergeStateOnCommit(ctx, f.Read.Repo, int(f.Read.Number))
		return nil
	}},
	workflow.EffectAwaitChildren: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		on, err := c.owedOn(ctx, tx, subject, f.Owe.Task, f.Owe.Place)
		if err != nil {
			return err
		}
		handoff, from, err := c.reportOf(ctx, tx, on, f.Owe)
		if err != nil {
			return err
		}
		return c.flow.AwaitChildren(ctx, tx, on.issue, f.Owe.Task, phase.Phase(f.Owe.Phase), from, handoff, f.Owe.MovedBack, f.Owe.Reason, f.Notice.Why)
	}},
	workflow.EffectLateReview: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		return c.lateReview(ctx, tx, subject, f.Late)
	}},
	workflow.EffectReadInputs: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		return c.readInputs(ctx, tx, subject, f.Inputs)
	}},
	workflow.EffectReadForward: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		return c.readForward(ctx, tx, subject, f.Forward)
	}},
	workflow.EffectJoin: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		return c.join(ctx, tx, subject, f.Join)
	}},
	workflow.EffectTellCloseHolds: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, _ workflow.Effect) error {
		issue, err := c.issue(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.flow.TellCloseHolds(ctx, tx, issue)
	}},
	// The issue-final move with no take: the engine writes it as the core named it, over Step.Task.
	workflow.EffectEnterVerifying: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		issue, err := c.issue(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.flow.EnterVerifyingAtNoTake(ctx, tx, issue, f.Step.Task)
	}},
}

// awaitAgent carries an await_agent: the busy start the engine handed the core (Events.AwaitAgent)
// keeps that start on the task's row (keepAgentWait), and so does a start held again that the task's
// row already keeps (reheldStart); every other await_agent is the start of a move's
// entry, which the engine's start keeps as it finds the agent busy.
func (c Core) awaitAgent(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	if h, ok := handedOff(ctx, subject, f.Owe); ok {
		return c.keepAgentWait(ctx, tx, subject, f, h.begun)
	}
	kept, reheld, err := c.reheldStart(ctx, tx, subject, f.Owe)
	if err != nil {
		return err
	}
	if reheld {
		return c.keepAgentWait(ctx, tx, subject, f, kept)
	}
	return c.oweTask(ctx, tx, subject, f)
}

// queueMessage carries a notice, a post, a role message or a tell: behind the apply's queued
// starts where any stand, else at once (message).
func (c Core) queueMessage(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	if q, ok := ctx.Value(startsKey{}).(*starts); ok && len(q.queued) > 0 {
		q.queued = append(q.queued, queued{subject: subject, message: f})
		return nil
	}
	return c.message(ctx, tx, subject, f)
}

// message queues the row of f, a notice, a post, a role message or a tell, through the engine's
// queue of each (Engine.Enqueue); a notice carries the role and phase the core names, else its
// place's (notice).
func (c Core) message(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	switch f.Kind {
	case workflow.EffectNotice:
		return c.notice(ctx, tx, subject, f.Notice)
	case workflow.EffectPost:
		return c.flow.Enqueue(ctx, tx, subject, record.MessagePost{Body: f.Message.Body})
	case workflow.EffectRoleMessage:
		return c.flow.Enqueue(ctx, tx, subject, record.RoleMessage{Role: f.Message.To, Body: f.Message.Body})
	case workflow.EffectTell:
		return c.flow.Enqueue(ctx, tx, subject, record.CapPrompt{Role: claim.Role(f.Tell.Role), Claim: claim.Token(f.Tell.Claim), Body: f.Tell.Why})
	}
	return fmt.Errorf("carry effect %d (%s) of %s: no message of that kind", f.ID, f.Kind, subject)
}

func (c Core) issue(ctx context.Context, tx pgx.Tx, subject string) (record.Issue, error) {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return record.Issue{}, err
	}
	if issue == nil {
		return record.Issue{}, fmt.Errorf("carry an effect of %s: the record holds no such issue", subject)
	}
	return *issue, nil
}

// owed is what a carrier reads of the issue and the task an effect names.
type owed struct {
	issue record.Issue
	line  line
	place record.TaskPlace
}

func (c Core) owedOn(ctx context.Context, tx pgx.Tx, subject, task string, place int64) (owed, error) {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return owed{}, err
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return owed{}, err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok {
		return owed{}, fmt.Errorf("carry an effect of task %s of %s: the plan holds no such task", task, subject)
	}
	return owed{issue: issue, line: l, place: l.taskPlace(place)}, nil
}

// oweTask queues the start of the step f owes. Where the step moved its task into f's place, which
// Save left to this carrier (deferMove), the start enters that place through the engine's own move
// (Engine.EnterStep: the task's move, the status, the issue's write, and the start with all a move
// into a phase starts beside it); where the step released the task held before its retro, which
// Save left to this carrier too (deferRelease), the start is the rest of that release
// (Engine.ReleaseHeldStep); else it starts the step where the task stands (Engine.StartStep).
// Either composes the task from where the work stands, the report f carries and the move's reason,
// raises the entry, opens the run and queues the start naming f. The report is the row the step
// before completed (handoffOf): for the return of a failed input, the attesting step's, whose
// report also makes the reason (Engine.AttestationReport). The settle's own return of a task whose
// own head failed (ownHeadReturn: the read of its head lacks an input, or no run of the generation
// can be read) carries no report, since no step reported it: that start tells no report, leaves
// the phase of the place the task stood at, and its reason names its own head. A start the core
// makes from its wait for the step's agent (Owe.FromAgentWait) is the start that wait kept on the
// task's row, whole (Engine.StartWaitedStep), not one composed again. The engine raises the entry by its own rule,
// and starts nothing where the step waits for its agent or for the join of its task's needs, which
// the core does not decide; the apply fails where the run the start opened is not the one f owes
// (raised), since the core's wait names that run.
func (c Core) oweTask(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	o := f.Owe
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil {
		return err
	}
	if !on.line.planned {
		return fmt.Errorf("start task %s of %s at place %d: a run with no plan rows starts no step", o.Task, subject, o.Place)
	}
	identity, err := owedIdentityFor(ctx, f.ID)
	if err != nil {
		return err
	}
	s, err := c.owedStart(ctx, tx, subject, f, on, identity, claimMove(ctx, o.Task, o.Place), claimRelease(ctx, o.Task, o.Place))
	if err != nil {
		return err
	}
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.queued = append(q.queued, queued{subject: subject, start: &s})
		return nil
	}
	return c.start(ctx, tx, s)
}

// owedStart is the start of the step f, an owe_task, owes on on's task, as oweTask composes it:
// naming identity, the obligation f opened and its opening generation, entering the place where
// enters, the rest of a release where release, the start its agent wait kept where f says so
// (Owe.FromAgentWait), and else carrying the report of the step before and the move's reason.
func (c Core) owedStart(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect, on owed, identity owedIdentity, enters, release bool) (start, error) {
	o := f.Owe
	s := start{subject: subject, owe: f, on: on, identity: identity, enters: enters, release: release, waited: o.FromAgentWait}
	if s.waited || s.release {
		return s, nil
	}
	if h := o.Report; h.Auxiliary != nil {
		s.handoff = record.PhaseRow{Issue: on.issue.Key, Role: claim.Role(h.Role), StepTask: o.Failed.Task,
			StepPlace: int(o.Failed.Place), HandoffCommit: h.Head, HandoffRecord: h.Auxiliary.Record,
			HandoffVersion: int(h.Version), HandoffReport: h.Body, HandoffSession: h.Session, Verdict: h.Verdict, Summary: h.Summary}
		s.from = phase.Phase(h.Auxiliary.Phase)
		s.reason = failedReason(o.Failed, int(o.Failed.Place), c.flow.AttestationReport(on.issue, s.handoff))
		return s, nil
	}
	reported := on
	var err error
	if o.Failed.Input != "" {
		if reported, err = c.owedOn(ctx, tx, subject, o.Failed.Task, o.Failed.Place); err != nil {
			return start{}, err
		}
	}
	// A move out of an owner's acceptance carries the accepted step's report: the core names the
	// place of the step the sign-off accepted on the start it emits (Owe.Accepted).
	if s.handoff, s.from, err = c.reportOf(ctx, tx, reported, o); err != nil {
		return start{}, err
	}
	switch {
	case o.Failed.Unread || len(o.Failed.Lacking) > 0 || o.Failed.Moved != "":
		s.reason = failedReason(o.Failed, reported.place.Position, "")
	case ownHeadReturn(o):
		s.reason = fmt.Sprintf("task %s step %d failed its own head %s: the read of that head lacks an input, or no run of this "+
			"generation stands to read it, so the task returns to its last implementation step", o.Failed.Task, reported.place.Position, o.Failed.Head)
	case o.Failed.Input != "":
		s.reason = failedReason(o.Failed, reported.place.Position, c.flow.AttestationReport(on.issue, s.handoff))
	default:
		s.reason = o.Reason
	}
	return s, nil
}

// ownHeadReturn says whether o is the settle's own return of a task whose own head failed (the
// core's returnLacking): the failed input is the task itself, at a place of its line, and no report
// comes with it (an empty Handoff), since no step reported the failure.
func ownHeadReturn(o workflow.Owe) bool {
	return o.Failed.Input != "" && o.Failed.Input == o.Failed.Task && o.Failed.Task == o.Task && o.Failed.Place > 0 &&
		o.Report == (workflow.Handoff{})
}

// holdEnd says whether o is the start a merge's end of a held completion owes (the core's endHold):
// the task's place entered again, moved back, with the refusal's reason, no failed input and no
// report, since the merge refused the completion the task held.
func holdEnd(o workflow.Owe) bool {
	return o.Failed.Input == "" && o.MovedBack && o.Reason != "" && o.Report == (workflow.Handoff{})
}

// reportOf is the report row a start or a held start of o carries, read on on's line, and the phase
// the move left: for the settle's own-head return (ownHeadReturn) no row, and the phase of the
// place the task stood at (o.Failed.Place); for a merge's end of a hold (holdEnd) no row, and the
// phase of the place it enters again; for a start no step reported (unreported) no row either, and
// no phase, the sign-off of an acceptance that is its task's first step included, which hands on no
// report (the core's acceptedReport), as the engine wrote that start before the core took the
// sign-off (engine_acceptance.go:311-313 at 57ca8770); else the row of o's report (handoffOf), read
// at o.Accepted, the place of the step an owner's sign-off accepted, 0 for a start that is no
// sign-off's.
func (c Core) reportOf(ctx context.Context, tx pgx.Tx, on owed, o workflow.Owe) (record.PhaseRow, phase.Phase, error) {
	if ownHeadReturn(o) {
		if o.Failed.Place > int64(len(on.line.phases)) {
			return record.PhaseRow{}, "", fmt.Errorf("start the return of task %s of %s: its line has no place %d", o.Task, on.issue.Key, o.Failed.Place)
		}
		return record.PhaseRow{Issue: on.issue.Key}, on.line.phases[o.Failed.Place-1], nil
	}
	if holdEnd(o) {
		if o.Place < 1 || o.Place > int64(len(on.line.phases)) {
			return record.PhaseRow{}, "", fmt.Errorf("start task %s of %s again after its hold ended: its line has no place %d", o.Task, on.issue.Key, o.Place)
		}
		return record.PhaseRow{Issue: on.issue.Key}, on.line.phases[o.Place-1], nil
	}
	if unreported(o) {
		return record.PhaseRow{Issue: on.issue.Key}, "", nil
	}
	return c.handoffOf(ctx, tx, on, o.Report, o.Accepted)
}

// unreported says whether o is a start no step's report precedes: no report and no failed input.
// The core owes such a start for a move back (its backward, whose reason the start tells and its
// post names) and for the retry of a step no run has entered (its retry, entered as a move's entry
// is), and no row is the report it follows.
func unreported(o workflow.Owe) bool {
	return o.Report == (workflow.Handoff{}) && o.Failed.Input == ""
}

// failedReason is the reason of the start of a returned task, from why the core returned it (f) and,
// for a failed attestation, the step's position and report. A task whose own head's read lacks inputs
// (Lacking) is told the inputs not contained, as key=head in sorted order, for its implementer to
// merge; a task no read can serve (Unread), that its step has no run in this generation; a task
// whose pass went stale (Moved), that a commit that is no merge of main moved its pull request off
// the head of that pass.
func failedReason(f workflow.FailedInput, position int, report string) string {
	switch {
	case f.Unread:
		return fmt.Sprintf("task %s head %s cannot be read for its inputs: its step has no run in this generation of the "+
			"issue. Make sure the task's branch contains every input it needs, keep your own commits, and hand off again.",
			f.Task, f.Head)
	case f.Moved != "":
		return fmt.Sprintf("task %s passed its steps at head %s, and its pull request moved to head %s by a commit that is not a "+
			"merge of main, so that pass is stale and its steps run again. Check the change from %s to %s and hand off again.",
			f.Task, f.Head, f.Moved, f.Head, f.Moved)
	case len(f.Lacking) > 0:
		lacking := make([]string, 0, len(f.Lacking))
		for _, in := range f.Lacking {
			lacking = append(lacking, in.Key+"="+in.Head)
		}
		slices.Sort(lacking)
		return fmt.Sprintf("task %s head %s does not contain every input it needs: inputs not contained: %s. "+
			"Merge those heads into the task's branch, keep your own commits, and hand off again.",
			f.Task, f.Head, strings.Join(lacking, ", "))
	default:
		return fmt.Sprintf("task %s step %d failed input %s at %s: %s", f.Task, position, f.Input, f.Head, report)
	}
}

// start is an owed task's start a move queued: the owe_task effect, its task and place as the
// carrier read them, the report of the step that ended and the phase it ran, the move's reason,
// whether the start enters the place the move took the task to (Save's deferred move), whether it
// is the rest of the release of a task held before its retro (Save's deferred release), and whether
// it is the start a wait for the step's agent kept (Owe.FromAgentWait). For a take_merge, taken is
// the movement Save left to the take that its carrier claimed (deferTake), nil where it claimed none.
type start struct {
	subject  string
	owe      workflow.Effect
	on       owed
	handoff  record.PhaseRow
	from     phase.Phase
	reason   string
	identity owedIdentity
	enters   bool
	release  bool
	waited   bool
	taken    *deferred
}

// start runs s: the engine's move into s's place where s enters it (Engine.EnterStep), the rest of
// the release of the task held before its retro where s is that release (Engine.ReleaseHeldStep),
// the start its wait for the step's agent kept where s is that start (Engine.StartWaitedStep), else
// the start of the step where the task stands (Engine.StartStep), each naming the owe effect; then
// the check that the run it opened holds the entry owed (raised), unless the engine refused a
// start because the step's model is not listed. It opens no run and leaves the obligation open.
// An owe_task the core made at once of a start the engine handed it
// (Events.Start) starts that start whole (Engine.StartHandedStep). An await_agent start owes
// nothing: its carrier keeps the start whole on the task's row for the start after the wait
// (KeepWaitedStart), opening no run.
func (c Core) start(ctx context.Context, tx pgx.Tx, s start) error {
	issue, err := c.issue(ctx, tx, s.subject)
	if err != nil {
		return err
	}
	if s.owe.Kind == workflow.EffectTakeMerge {
		return c.takeMerge(ctx, tx, issue, s)
	}
	o, identity := s.owe.Owe, s.identity
	since := awaitSince(s.owe)
	started := true
	switch {
	case o.AuxiliaryRead != nil:
		started, err = c.startAuxiliary(ctx, tx, issue, s.on, o, identity)
	case s.enters:
		started, err = c.flow.EnterStep(ctx, tx, issue, o.Task, s.on.place, s.on.line.phases[o.Place-1], s.handoff, o.MovedBack, s.reason, identity.ref, identity.generation, since)
	case s.release:
		err = c.flow.ReleaseHeldStep(ctx, tx, issue, o.Task, identity.ref, identity.generation, since)
	case s.waited:
		if _, handed := handedOff(ctx, s.subject, o); handed {
			err = c.flow.StartHandedStep(ctx, tx, issue, o.Task, claim.Role(o.Role), identity.ref, identity.generation)
		} else {
			err = c.flow.StartWaitedStep(ctx, tx, issue, o.Task, claim.Role(o.Role), identity.ref, identity.generation, o.Fresh)
		}
	default:
		started, err = c.flow.StartStep(ctx, tx, issue, o.Task, claim.Role(o.Role), s.handoff, s.from, o.MovedBack, s.reason, identity.ref, identity.generation, since,
			o.Fresh)
	}
	if err != nil || !started || s.owe.Kind == workflow.EffectAwaitAgent {
		return err
	}
	return c.raised(ctx, tx, s.on, o)
}

func (c Core) startAuxiliary(ctx context.Context, tx pgx.Tx, issue record.Issue, on owed, o workflow.Owe, identity owedIdentity) (bool, error) {
	read := record.AuxiliaryRead{Head: o.AuxiliaryRead.Head, Inputs: make(map[string]string, len(o.AuxiliaryRead.Inputs))}
	for _, in := range o.AuxiliaryRead.Inputs {
		read.Inputs[in.Key] = in.Head
	}
	return c.flow.StartAuxiliaryStep(ctx, tx, issue, on.place.StepPlace(on.line.runTask()), claim.Role(o.Role),
		claim.Token(o.Claim), o.Entry, read, identity.ref, identity.generation)
}

// awaitSince is the moment f, an await_agent, holds its start from (its AgentWait.Since), which the
// engine's start of it keeps the step's wait from (Engine.keepStart), as keepAgentWait writes it for
// a busy start handed to the core; zero for any other effect, whose start holds no wait.
func awaitSince(f workflow.Effect) time.Time {
	if f.Kind != workflow.EffectAwaitAgent {
		return time.Time{}
	}
	return clockOf(f.AgentWait.Since)
}

// queueTakeMerge queues the take of f, a merge GitHub already made of the pull request the task's run
// selected, merged to main, behind the end of the step the move ended, as an owed start waits for it.
// It claims the movement Save left to the take (deferTake): for a planned task the take always has
// one, a move into the merge place, the release of a task held before its retro into it, or the take
// at the merge place the task already stands at, the task done there or, where the take is the
// issue's last, verifying. A run with no plan rows has no task row, so Save leaves it nothing to
// claim.
func (c Core) queueTakeMerge(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	on, err := c.owedOn(ctx, tx, subject, f.Step.Task, f.Step.Place)
	if err != nil {
		return err
	}
	s := start{subject: subject, owe: f, on: on}
	if on.line.planned {
		if move, ok := claimTake(ctx, f.Step.Task, f.Step.Place); ok {
			s.taken = &move
		}
	}
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.queued = append(q.queued, queued{subject: subject, start: &s})
		return nil
	}
	return c.start(ctx, tx, s)
}

// takeMerge hands s's take to the engine's one take door (Engine.TakeMerge), with the place, the
// selected pull request and the outcome the core chose: how the claimed movement reaches the merge
// (a release, a move from another place, or none at the place the task stands at) and whether the
// task stands verifying, the issue's last take, or done, its task's alone. A planned task whose take
// claimed no movement fails the apply: nothing else writes the take. The one task of a run with no
// plan rows takes at the place the engine reads for it, and is the issue's last.
func (c Core) takeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, s start) error {
	take := record.MergeTake{Task: s.owe.Step.Task, Place: s.on.place, Mode: record.MergeTakeStanding,
		Merge: record.RunPullRequest{Repo: s.owe.Merge.Repo, Number: int(s.owe.Merge.Number)}, Final: true}
	if s.on.line.planned {
		if s.taken == nil {
			return fmt.Errorf("take the merge of %s#%d for task %s of %s: the step moved the task into its merge place in no move Save left",
				s.owe.Merge.Repo, s.owe.Merge.Number, s.owe.Step.Task, issue.Key)
		}
		m := *s.taken
		take.Final = m.state == workflow.TaskVerifying
		switch {
		case m.release:
			take.Mode = record.MergeTakeRelease
		case m.from != m.at:
			take.Mode = record.MergeTakeEntry
		}
	}
	return c.flow.TakeMerge(ctx, tx, issue, take)
}

// keepAgentWait writes f, the await_agent of a busy start the engine handed the core
// (Events.Start), as the record keeps the core's wait for an agent: the task's step waits for
// its agent from the moment the core's wait names (record.Store.SetStepWait), and its row keeps
// begun, the start whole, with the wait's mark, the await_agent's id (record.Store.KeepWaitedStart),
// so the start after the wait is that start (Engine.StartWaitedStep).
func (c Core) keepAgentWait(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect, begun record.WaitedStart) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	since := clockOf(f.AgentWait.Since)
	if err := c.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, f.Owe.Task, record.StepWaitAgent, &since); err != nil {
		return err
	}
	begun.AgentWaitEffect = int64(f.ID)
	return c.store.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, f.Owe.Task, begun)
}

// reheldStart is the start o's task keeps on its row for after its wait for its agent, held fresh
// (WaitedStart.StartFresh), where o is a retry's hold of that start again (the core's retry of a
// start held for a busy agent that asks for a fresh session): the task's step waits for its agent at
// o's place, so the carrier keeps that start with the new wait's mark rather than starting the step.
// The retry's start carries no owner's sign-off mark (WaitedStart.AfterSignOff): that mark belongs to
// the one start the sign-off was owed. Every other await_agent is no such hold.
func (c Core) reheldStart(ctx context.Context, tx pgx.Tx, subject string, o workflow.Owe) (record.WaitedStart, bool, error) {
	if !o.Fresh || o.FromAgentWait {
		return record.WaitedStart{}, false, nil
	}
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil || !on.line.planned {
		return record.WaitedStart{}, false, err
	}
	row := on.line.task
	if row.StepWait != record.StepWaitAgent || row.Place != on.place {
		return record.WaitedStart{}, false, nil
	}
	kept := row.WaitedStart
	kept.StartFresh, kept.AfterSignOff = true, false
	return kept, true, nil
}

// handoffOf is the phases row of h's role on on's task whose report h is, newest completion first
// where two carry one report, and the phase of its place: the phase the move that owes the task
// left. A role's row of no step stands for its step's row (record.RoleRowAt), at the role's place on
// the task's line. The owner's acceptance is the one step that hands on no handoff
// (acceptanceHandoff): it raises no entry and writes no completion, so the move out of it, which the
// core's settle of attestations makes once its sign-off passed it, carries an empty report of the
// architect's, and that report is an empty row of the architect's at accepting, with no row read.
// An acceptance that is its task's first step does not reach here at all: its sign-off hands on an
// empty report of no role, which reportOf answers as a start no step reported (unreported).
// Every other report is a row whose work stands as the core reads it: a completion the record
// holds, the completion the core made from the report this apply's step applied where the start it
// owes carries that report and the record holds none (appliedRow), or the reviewer's own approval
// (ownApproval), on which the core's settle of attestations moves the task on before the reviewer
// completes, as the engine's settle did (its transition on the reviewer's row). The report an
// owner's sign-off carries on, of the step it accepted at accepted (Owe.Accepted, 0 for a start that
// is no sign-off's), is that step's row as the record held it before Save wrote the step that made
// the move (keepAcceptedRows), whether or not its work stands, as the engine's own sign-off read it
// before its move (phaseRowOn): the start after the sign-off, the retro among them, shares a role
// with that step on the default line, so the entry's row Save writes may stand where that row stood.
// A report neither the record holds nor this step applied is an error.
func (c Core) handoffOf(ctx context.Context, tx pgx.Tx, on owed, h workflow.Handoff, accepted int64) (record.PhaseRow, phase.Phase, error) {
	if acceptanceHandoff(h) {
		return record.PhaseRow{Issue: on.issue.Key, Role: claim.RoleArchitect}, phase.Accepting, nil
	}
	if row, ok := acceptedRowOf(ctx, on.line.task.Task); accepted != 0 && ok && carries(row, h) {
		return row, on.line.phases[accepted-1], nil
	}
	rows, err := c.store.Phases(ctx, tx, on.issue.Key)
	if err != nil {
		return record.PhaseRow{}, "", err
	}
	var found record.PhaseRow
	var place int64
	for _, row := range rows {
		stands := row.Completed() || !row.CompletedAt.IsZero() || ownApproval(row)
		noStep := row.StepTask == "" && row.StepPlace == 0
		if !carries(row, h) || row.StepTask != on.line.task.Task && !noStep || !stands {
			continue
		}
		at := on.line.rowPlace(row)
		if noStep && row.StepTask != on.line.task.Task {
			at = on.line.placeOfRole(row.Role)
		}
		if at != 0 && (place == 0 || row.CompletedAt.After(found.CompletedAt)) {
			found, place = row, at
		}
	}
	if place == 0 {
		row, at, ok := appliedRow(ctx, on, h)
		if !ok {
			return record.PhaseRow{}, "", fmt.Errorf("start the step after %s's report on task %s of %s: the record holds no completed row of that report",
				h.Role, on.line.task.Task, on.issue.Key)
		}
		return row, on.line.phases[at-1], nil
	}
	return found, on.line.phases[place-1], nil
}

// acceptanceHandoff says whether h is the report of the owner's acceptance: the architect's, with
// nothing of a handoff in it (no word, record version, session, body, head, verdict or summary),
// since the acceptance writes no completion. A worker's report always carries its completion. An
// empty report of no role is not one of these: it is a start no step reported (unreported), which
// reportOf answers before it reaches here, so the sign-off of an acceptance that is its task's
// first step carries no row and no phase, as the engine wrote that start before the core took the
// sign-off (engine_acceptance.go:311-313 at 57ca8770).
func acceptanceHandoff(h workflow.Handoff) bool {
	return h.Role == string(claim.RoleArchitect) && h.Word == "" && h.Version == 0 && h.Session == "" && h.Body == "" &&
		h.Head == "" && h.Verdict == "" && h.Summary == ""
}

// carries says whether row, a phases row, holds h, the report a move carries: its role, record
// version, session, body, head, verdict and summary.
func carries(row record.PhaseRow, h workflow.Handoff) bool {
	return string(row.Role) == h.Role && row.HandoffVersion == int(h.Version) && row.HandoffSession == h.Session &&
		row.HandoffReport == h.Body && row.HandoffCommit == h.Head && row.Verdict == h.Verdict && row.Summary == h.Summary
}

// acceptedRowOf is the row of the step an owner's sign-off of task accepted, as Save found it
// before its writes (keepAcceptedRows), false where it kept none.
func acceptedRowOf(ctx context.Context, task string) (record.PhaseRow, bool) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return record.PhaseRow{}, false
	}
	row, ok := q.accepted[task]
	return row, ok
}

// ownApproval says whether row holds a review's approval no person gave, the reviewer's own: the
// core reads a step's work as standing once its row completed or on that approval (its settle of
// attestations, internal/core/workflow's doc.go), so a move it makes on that approval carries the
// row before the reviewer completes it.
func ownApproval(row record.PhaseRow) bool {
	return row.Decision != nil && row.Decision.State == workflow.DecisionApproved && !row.Decision.Person
}

// raised fails unless the run of o's role at o's place that raised its latest entry there holds the
// entry o owes.
func (c Core) raised(ctx context.Context, tx pgx.Tx, on owed, o workflow.Owe) error {
	runs, err := c.store.EntryRuns(ctx, tx, []string{on.issue.Key})
	if err != nil {
		return err
	}
	if entry := entryAt(runs, on, o); entry != o.Entry {
		return fmt.Errorf("start the %s's step at place %d of task %s of %s: the core owes entry %d, and the engine's start left that place's run at entry %d (0: no run, the step waits for its agent or for its task's join)",
			o.Role, o.Place, o.Task, on.issue.Key, o.Entry, entry)
	}
	return nil
}

// entryAt is the latest entry a run of role at on's place raised there in on's issue's generation,
// 0 for none, read from runs (record.Store.EntryRuns).
func entryAt(runs []record.Run, on owed, owe workflow.Owe) int64 {
	at := on.place.StepPlace(on.line.runTask())
	var entry int64
	for _, run := range runs {
		if run.Ref.Generation() == on.issue.Generation && run.Ref.Place() == at && string(run.Role) == owe.Role &&
			(run.AuxiliaryRead == nil) == (owe.AuxiliaryRead == nil) && run.Entry.Entry > entry {
			entry = run.Entry.Entry
		}
	}
	return entry
}

// refusedStart is a start of a task's step that the engine refused because the deployment no
// longer defined the step's role or model (the engine's refuseLostStart), and that the core still
// owes: the kept owe_task, the obligation it opened with that obligation's opening generation, and
// its task and place.
type refusedStart struct {
	owe      workflow.Effect
	identity owedIdentity
	on       owed
}

// refusedStarts is each start of issue's steps the engine refused that the core still owes, in
// the order of their obligations: an open step obligation of the issue's generation with a start
// error recorded against its owed start (core_start_errors), whose kept owe_task names a task that
// still stands running at the place it owes, and where no run of that place holds the entry it
// owes. A start whose launch failed records its error too, but that start opened its run first, so
// the run tells the two apart. An obligation whose task the plan no longer holds, or whose task
// moved, stopped or was held since, is no refused start.
func (c Core) refusedStarts(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]refusedStart, error) {
	rows, err := tx.Query(ctx, `select o.subject, o.episode, k.effect from core_live_obligations o
		join core_start_errors s on s.project = o.project and s.issue = o.issue and s.generation = o.generation and s.owed_effect = o.episode
		join core_effects k on k.core = o.core and k.subject = o.issue and k.id = o.episode
		where o.core = $1 and o.project = $2 and o.issue = $3 and o.generation = $4 and o.kind = $5
		order by o.episode`, Name, issue.Project, issue.Key, int64(issue.Generation), workflow.ObligationStep)
	if err != nil {
		return nil, fmt.Errorf("read the refused starts of %s: %w", issue.Key, err)
	}
	type kept struct {
		ref  record.ObligationRef
		body []byte
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (kept, error) {
		k := kept{ref: record.ObligationRef{Kind: workflow.ObligationStep}}
		return k, row.Scan(&k.ref.Subject, &k.ref.Episode, &k.body)
	})
	if err != nil || len(found) == 0 {
		if err != nil {
			return nil, fmt.Errorf("read the refused starts of %s: %w", issue.Key, err)
		}
		return nil, nil
	}
	stored, err := c.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	runs, err := c.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	lines := linesOf(stored)
	var refused []refusedStart
	for _, k := range found {
		var effect composed.WorkflowEffect
		if err := json.Unmarshal(k.body, &effect); err != nil {
			return nil, fmt.Errorf("decode the kept owed start %d of %s: %w", k.ref.Episode, issue.Key, err)
		}
		f := effect.Workflow
		if effect.Part != composed.PartWorkflow || f.Kind != workflow.EffectOweTask || f.Owe.FromAgentWait {
			continue
		}
		l, ok := lineOf(lines, f.Owe.Task)
		if !ok || !l.planned {
			continue
		}
		on := owed{issue: issue, line: l, place: l.taskPlace(f.Owe.Place)}
		if f.Owe.AuxiliaryRead == nil && (l.task.State != record.TaskRunning || l.task.Place != on.place) ||
			entryAt(runs, on, f.Owe) >= f.Owe.Entry {
			continue
		}
		refused = append(refused, refusedStart{owe: f, identity: owedIdentity{ref: k.ref, generation: issue.Generation}, on: on})
	}
	return refused, nil
}

// RefusedStart is a start the engine refused that the core still owes (refusedStarts), as the owed
// route reads it: the owed task, its place, the step's role and the entry the start owes.
type RefusedStart struct {
	Task  string
	Place record.TaskPlace
	Role  claim.Role
	Entry int64
}

// RefusedStarts is each start of issue's steps the engine refused that the core still owes, read
// through records in tx by the core's own read (refusedStarts), so the owed route reads the starts
// the core's rule 7a reads.
func RefusedStarts(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) ([]RefusedStart, error) {
	refused, err := Core{store: records}.refusedStarts(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	starts := make([]RefusedStart, 0, len(refused))
	for _, r := range refused {
		starts = append(starts, RefusedStart{Task: r.on.line.task.Task, Place: r.on.place, Role: claim.Role(r.owe.Owe.Role), Entry: r.owe.Owe.Entry})
	}
	return starts, nil
}

// HandBack starts again each start of issue's steps that the engine refused because the
// deployment no longer defined the step's role or model, and that the core still owes
// (refusedStarts): the engine's start of the step where its task stands (Engine.StartStep), composed
// from the kept owe_task as its carrier composes it (owedStart) and naming the refused start's own
// obligation and opening generation, so the core's owe closes at its delivery. The engine judges
// the step's role and model again (its refuseLostStart): a start the deployment still refuses
// starts nothing and tells nothing again. A start that starts has its start error cleared, since
// the refusal no longer holds, and the run it opened must hold the entry the core owes (raised).
// Nothing else of the core is replayed: an issue with no refused start reads one query. A record
// key that is no issue key owes nothing.
func (e Events) HandBack(ctx context.Context, tx pgx.Tx, issue string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	refused, err := e.core.refusedStarts(ctx, tx, *stood)
	if err != nil {
		return err
	}
	for _, r := range refused {
		if r.on.issue, err = e.core.issue(ctx, tx, issue); err != nil {
			return err
		}
		s, err := e.core.owedStart(ctx, tx, issue, r.owe, r.on, r.identity, false, false)
		if err != nil {
			return err
		}
		o := r.owe.Owe
		var started bool
		if o.AuxiliaryRead != nil {
			started, err = e.core.startAuxiliary(ctx, tx, r.on.issue, r.on, o, r.identity)
		} else {
			started, err = e.core.flow.StartStep(ctx, tx, r.on.issue, o.Task, claim.Role(o.Role), s.handoff, s.from, o.MovedBack, s.reason,
				r.identity.ref, r.identity.generation, awaitSince(r.owe), o.Fresh)
		}
		if err != nil {
			return err
		}
		if !started {
			continue
		}
		if err := e.core.raised(ctx, tx, r.on, o); err != nil {
			return err
		}
		if err := e.core.store.ClearStartFailure(ctx, tx, stood.Project, issue, int64(r.identity.generation), r.identity.ref.Episode); err != nil {
			return err
		}
	}
	return nil
}

// Refused says whether the start of task's step at place of issue is one the engine refused and
// the core still owes (refusedStarts): no release started it, and the boot hands it back
// (HandBack) where the deployment lists the model again.
func (e Events) Refused(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace) (bool, error) {
	if !claim.IsIssueKey(issue) {
		return false, nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return false, err
	}
	refused, err := e.core.refusedStarts(ctx, tx, *stood)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(refused, func(r refusedStart) bool { return r.on.line.task.Task == task && r.on.place == place }), nil
}

// TaskVerifies says whether a task of issue verifies (workflow.ATaskVerifies) over its tasks as the
// loader reads them (loadedTasks), the read Load makes of them. An issue the record does not hold,
// and a record key that is no issue key, holds no task.
func (e Events) TaskVerifies(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	_, _, tasks, err := e.loadedTasks(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return workflow.ATaskVerifies(tasks), nil
}

// NameVerifyingTask names, where issue's own state is verifying and the record names no task of its
// generation as the one its verifying stands over (record.PlanTask.VerifyingOver), that task
// (record.Store.MarkVerifyingOver). Rows a release before the name wrote, and rows an older daemon
// writes after its migration, name none; the loader then reads the verifying over the task done at
// its merge place, the task whose own pull request merged as the issue's work, or the plan's sink,
// and a version's write can move the sink. So the engine names the task before it writes a version
// (planGiven). The task is the one the loader reads as verifying (line.verifiesOver); where it reads
// none, as where the sink already moved off the done tasks, the one done task that no other done
// task needs, which every entry into verifying leaves: the merge's task at its merge, and the
// change's merging task where a next change ended with its tasks done where they stood. It writes
// nothing where a task is named, outside verifying, for an issue with no plan rows or none the
// record holds, and where more than one task fits (a plan of several sinks, which plan.Supported
// refuses).
func (e Events) NameVerifyingTask(ctx context.Context, tx pgx.Tx, issue string) error {
	stood, lines, tasks, err := e.loadedTasks(ctx, tx, issue)
	if err != nil || stood == nil || stood.OwnState != record.IssueVerifying || len(lines) == 0 || !lines[0].planned ||
		lines[0].overNamed {
		return err
	}
	var over []string
	for i, task := range tasks {
		if task.State == workflow.TaskVerifying {
			over = append(over, lines[i].task.Task)
		}
	}
	if len(over) == 0 {
		over = doneSinks(lines)
	}
	if len(over) != 1 {
		return nil
	}
	return e.core.store.MarkVerifyingOver(ctx, tx, issue, stood.Generation, over[0])
}

// doneSinks is each task of lines that is done (record.TaskDone) and that no other done task needs.
func doneSinks(lines []line) []string {
	needed := map[string]bool{}
	for _, l := range lines {
		if l.task.State == record.TaskDone {
			for _, need := range l.task.Needs {
				needed[need] = true
			}
		}
	}
	var sinks []string
	for _, l := range lines {
		if l.task.State == record.TaskDone && !needed[l.task.Task] {
			sinks = append(sinks, l.task.Task)
		}
	}
	return sinks
}

// loadedTasks is issue as the record holds it, the lines of the plan of its generation (linesOf),
// and the task of each line as the loader reads it (Core.task). An issue the record does not hold,
// and a record key that is no issue key, has none.
func (e Events) loadedTasks(ctx context.Context, tx pgx.Tx, issue string) (*record.Issue, []line, []workflow.Task, error) {
	if !claim.IsIssueKey(issue) {
		return nil, nil, nil, nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return nil, nil, nil, err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return nil, nil, nil, err
	}
	lines := linesOf(stored)
	pulls, err := planPullRequests(ctx, tx, issue, lines)
	if err != nil {
		return nil, nil, nil, err
	}
	tasks := make([]workflow.Task, 0, len(lines))
	for _, l := range lines {
		task, err := e.core.task(ctx, tx, *stood, l, pulls)
		if err != nil {
			return nil, nil, nil, err
		}
		tasks = append(tasks, task)
	}
	return stood, lines, tasks, nil
}

// oweEntry sends the claim of the run o names the task of that run's entry, as the engine sends a
// claim behind its entry (Engine.SendOwedEntryOfStep), on the scope of o's task.
func (c Core) oweEntry(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	o := f.Owe
	identity, err := owedIdentityFor(ctx, f.ID)
	if err != nil {
		return err
	}
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil {
		return err
	}
	runs, err := c.store.EntryRuns(ctx, tx, []string{subject})
	if err != nil {
		return err
	}
	at := on.place.StepPlace(on.line.runTask())
	for _, run := range runs {
		if run.Ref.Generation() != on.issue.Generation || run.Ref.Place() != at || string(run.Role) != o.Role || run.Entry.Entry != o.Entry ||
			(run.AuxiliaryRead == nil) != (o.AuxiliaryRead == nil) ||
			run.AuxiliaryRead != nil && (run.Mark != record.RunOpen || string(run.Claim) != o.Claim) {
			continue
		}
		return c.flow.SendOwedEntryOfStep(ctx, tx, on.issue, record.RunningStep{Task: o.Task, Place: on.place, Role: run.Role}, run,
			identity.ref, identity.generation, o.Fresh, o.Reason)
	}
	return fmt.Errorf("send entry %d of %s at place %d of task %s of %s: the record holds no run of it", o.Entry, o.Role, o.Place, o.Task, subject)
}

// endStep names how the run s ended (Engine.NameStepEnd) and then runs the starts the move queued,
// so the start ends the run its task left with that end before the start's own run opens: the end
// reaches Dispatch before the start, as the engine orders them. A move that starts nothing leaves
// the end to the fact's settle.
func (c Core) endStep(ctx context.Context, tx pgx.Tx, subject string, s workflow.StepRecord) error {
	on, err := c.owedOn(ctx, tx, subject, s.Task, s.Place)
	if err != nil {
		return err
	}
	var returnedTo *int
	if s.ReturnedTo != 0 {
		position := on.line.taskPlace(s.ReturnedTo).Position
		returnedTo = &position
	}
	// Save can clear a decision when the review returns to its own step.
	var pull *record.StepPullRequest
	if q, ok := ctx.Value(startsKey{}).(*starts); ok && s.Commit != "" &&
		s.Place >= 1 && s.Place <= int64(len(on.line.phases)) && on.line.phases[s.Place-1] == phase.Reviewing {
		task, place := on.line.rowKey(s.Place)
		row, _ := record.StepRowOf(q.phaseRows, claim.Role(s.Role), task, place)
		pull = row.Decision.PullRequestAt(s.Commit)
	}
	if err := c.flow.NameStepEnd(ctx, on.issue, on.place.StepPlace(on.line.runTask()), s.Result, returnedTo, s.Record, s.Commit, pull); err != nil {
		return err
	}
	_, err = c.runStarts(ctx, tx)
	return err
}

// endOverRun ends the run s names, an open run of the issue's own that the core's settle found over
// (its endOverRuns: Result stopped, the run's Generation): the issue's open run whose generation,
// task, place, role, claim and entry are s's as the core reads open runs (openRunOf), through the
// engine's end of a run (Engine.EndRun), which keeps the end the fact named for that run, a move's
// of the table or a stop's, and writes stopped where it named none. The starts queued before it run
// first, as before every other carrier; a run one of them ended as it began (the engine's start ends
// its issue's over runs first) is open no more, and there is nothing left to end.
func (c Core) endOverRun(ctx context.Context, tx pgx.Tx, subject string, s workflow.StepRecord) error {
	if _, err := c.runStarts(ctx, tx); err != nil {
		return err
	}
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	rows, err := c.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	reads := newOpenRunReads()
	for _, row := range rows {
		run, err := c.openRunOf(ctx, tx, issue, row, reads)
		if err != nil {
			return err
		}
		if run.Generation == s.Generation && run.Task == s.Task && run.Place == s.Place && run.Role == s.Role && run.Claim == s.Claim &&
			run.Entry == s.Entry {
			return c.flow.EndRun(ctx, tx, issue, row)
		}
	}
	return nil
}

func (c Core) endAuxiliary(ctx context.Context, tx pgx.Tx, subject string, s workflow.StepRecord) error {
	run, found, err := c.store.RunOfEntry(ctx, tx, subject, uint64(s.Generation), claim.Token(s.Claim), claim.Role(s.Role), s.Entry)
	if err != nil || !found || run.AuxiliaryRead == nil || run.Ref.Task().String() != s.Task ||
		s.Place > 0 && run.Ref.Position() != int(s.Place) {
		return err
	}
	return c.flow.EndAuxiliaryStep(ctx, tx, run, s.Result, s.Record, s.Commit)
}

// reportStep adds s's handoff record to the record of the run of s's claim, role and entry, which
// a move already ended (Engine.ReportEndedStep).
func (c Core) reportStep(ctx context.Context, tx pgx.Tx, subject string, s workflow.StepRecord) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	run, found, err := c.store.RunOfEntry(ctx, tx, issue.Key, issue.Generation, claim.Token(s.Claim), claim.Role(s.Role), s.Entry)
	if err != nil || !found {
		return err
	}
	return c.flow.ReportEndedStep(ctx, tx, issue, s.Task, run.Ref, s.Record)
}

// notice queues n to the architect that owns the issue (the outbox's notice routing reads that
// architect at delivery, record.OwningArchitect, the one n.To names at the step), with the role and
// the phase n names, else those of the place it is of, and its summary, verdict and topic.
func (c Core) notice(ctx context.Context, tx pgx.Tx, subject string, n workflow.Notice) error {
	on, err := c.owedOn(ctx, tx, subject, n.Task, n.Place)
	if err != nil {
		return err
	}
	told := record.Notice{Kind: record.NoticeKind(n.Kind), Role: claim.Role(n.Role), Phase: phase.Phase(n.Phase), Summary: n.Summary,
		Verdict: n.Verdict, Reason: n.Why, Topic: n.Topic}
	if told.Role == "" {
		told.Role = on.line.role(n.Place)
	}
	if told.Phase == "" && n.Place >= 1 && n.Place <= int64(len(on.line.phases)) {
		told.Phase = on.line.phases[n.Place-1]
	}
	return c.flow.Enqueue(ctx, tx, subject, told)
}

// lateReview sends l's worker the report of the review whose request for changes returned its
// input before the reviewer completed, as the engine tells a reviewer's row (Engine.AttestationReport):
// the row of the report l carries (carriedRow) and the review's head and body. It reads no row back:
// the step that emitted l may have joined the reviewed task again since (the core's rejoinAttester),
// which leaves the reviewer's row its completion alone (rejoinedRow), and Save wrote that row.
func (c Core) lateReview(ctx context.Context, tx pgx.Tx, subject string, l workflow.LateReview) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	row := carriedRow(issue.Key, l.Report)
	row.Decision = &record.ReviewDecision{State: workflow.DecisionChangesRequested, Head: l.ReviewHead, Body: l.ReviewBody}
	return c.flow.Enqueue(ctx, tx, subject, record.CapPrompt{Role: claim.Role(l.Role), Claim: claim.Token(l.Claim),
		Body: fmt.Sprintf("Task %s's rejected review now has its handoff report.%s", l.Reviewed, c.flow.AttestationReport(issue, row))})
}

func (c Core) branchEffectAt(ctx context.Context, tx pgx.Tx, subject, task string) (generation uint64, allocation int64, err error) {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return 0, 0, err
	}
	tasks, err := c.store.PlanTasksAt(ctx, tx, subject, issue.Generation)
	if err != nil {
		return 0, 0, err
	}
	if len(tasks) == 0 && task == "" {
		return issue.Generation, 0, nil
	}
	row, ok := (&record.StoredPlan{Tasks: tasks}).TaskOf(task)
	if !ok {
		return 0, 0, fmt.Errorf("carry an effect of task %s of %s: the plan holds no such task", task, subject)
	}
	return issue.Generation, row.BranchAllocation, nil
}

// carriedRow is the phases row of issue that h, a report the core carried, came from, as far as the
// engine reads a report (startReport, attestationReport): its role, record, version, session, body,
// head, verdict and summary.
func carriedRow(issue string, h workflow.Handoff) record.PhaseRow {
	return record.PhaseRow{Issue: issue, Role: claim.Role(h.Role), HandoffCommit: h.Head, Verdict: h.Verdict, Summary: h.Summary,
		HandoffRecord: h.Record, HandoffVersion: int(h.Version), HandoffReport: h.Body, HandoffSession: h.Session}
}

// readInputs queues the ancestry read of r's task's head its attestation waits for, unless an
// earlier fact queued the same read (record.Store.TaskAttestationReadQueued).
func (c Core) readInputs(ctx context.Context, tx pgx.Tx, subject string, r workflow.ReadInputs) error {
	generation, allocation, err := c.branchEffectAt(ctx, tx, subject, r.Task)
	if err != nil {
		return err
	}
	read := record.TaskBranch{Generation: generation, Task: r.Task, Attempt: int(r.Attempt),
		Allocation: allocation, ReadAttestations: true,
		AttestationPosition: int(r.Position), AttestationEntry: r.Entry}
	queued, err := c.store.TaskAttestationReadQueued(ctx, tx, subject, read)
	if err != nil || queued {
		return err
	}
	return c.flow.Enqueue(ctx, tx, subject, read)
}

// readForward queues the read a pass of r's task waits for: of the task's own pull request, whether
// only merges of main lead from r.From to r.To (the engine's ReadForward, which queues it once for
// the pair).
func (c Core) readForward(ctx context.Context, tx pgx.Tx, subject string, r workflow.ReadForward) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return err
	}
	row, ok := stored.TaskOf(r.Task)
	if stored == nil || !ok {
		return fmt.Errorf("read whether only merges of main lead to the head of task %s of %s: the plan holds no such task", r.Task, subject)
	}
	return c.flow.ReadForward(ctx, tx, issue, row.ID, r.From, r.To)
}

// join queues the join of j's task's needs at the attempt the core raised (record.TaskBranch), and
// keeps on the task's row the start the join holds (record.Store.KeepWaitedStart), as the engine's
// waitForJoin does. A carried join (Join.Carried: the core settle's joinCarried, of a wait a
// re-admission carried, and its rejoin of a task whose step never started) queues the join alone:
// the start the task's row keeps stands as it is, its re-admission, pull selection and task among it.
func (c Core) join(ctx context.Context, tx pgx.Tx, subject string, j workflow.Join) error {
	generation, allocation, err := c.branchEffectAt(ctx, tx, subject, j.Task)
	if err != nil {
		return err
	}
	if err := c.flow.Enqueue(ctx, tx, subject, record.TaskBranch{Generation: generation, Task: j.Task,
		Attempt: int(j.Attempt), Allocation: allocation}); err != nil {
		return err
	}
	if j.Carried {
		return nil
	}
	return c.store.KeepWaitedStart(ctx, tx, subject, generation, j.Task, record.WaitedStart{StepWaitFrom: phase.Phase(j.From),
		StartMovedBack: true, StartReason: j.Reason})
}

// startsKey is the context key of an apply's queued starts.
type startsKey struct{}

// starts is an apply's queue: each owed task's start the move that owes it has not yet named the
// end of the run it left for, and each message told after it; each move of a task into a running
// step Save left to the owe_task carrier that enters it, by task; each move of a task past its
// last step, whose ready tasks start at the apply's settle (runReady); the report the apply's step
// applied, with where the core read it (keepReport); the phases rows the apply's load read
// (phaseRows), which the end of a step and the accepted rows read; and, by task, the row of the
// step an owner's sign-off accepted, from those rows, before Save wrote anything (accepted), which
// the start after that sign-off is told. owns says the apply opened the engine's fact it settles.
// Its entries are data the adapter runs by its own methods, not functions, so each write they reach
// is a call a reader of the code can follow.
type starts struct {
	owns            bool
	queued          []queued
	moves           map[string]deferred
	ready           []passed
	report          *applied
	accepted        map[string]record.PhaseRow
	phaseRows       []record.PhaseRow
	identities      map[core.EffectID]owedIdentity
	requireIdentity bool
}

// applied is the report an apply's step applied to the issue subject, at the step's time, and where
// the core read it on the state before the step (workflow.ReportSiteOf), sited false where no task
// of that state is the report's.
type applied struct {
	subject string
	at      core.Time
	report  workflow.Report
	site    workflow.ReportSite
	sited   bool
}

// keepReport keeps r, the report the apply's step applies to subject at at, and site, where the
// core reads it (appliedRow); without a queue nothing reads it.
func keepReport(ctx context.Context, subject string, at core.Time, r workflow.Report, site workflow.ReportSite, sited bool) {
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.report = &applied{subject: subject, at: at, report: r, site: site, sited: sited}
	}
}

// appliedRow is the row the core completed from the report this apply's step applied, and the
// core's place of that row, where h is that report and the core read it at a place of on's task:
// the record row of the report's site (workflow.ReportSiteOf) with the report written onto it as the
// core completes a row (core/workflow's report: the claim, the commit, the verdict, the summary, the
// record, its version, the body, the session and the step's time). The core completes that row and,
// returning the task to the place it stands at (a failure with no earlier implementation step),
// enters the place again in the same step, which puts a fresh row over it, so the record never holds
// that completion while the start the core owes there carries h. An owe is the core's decision to
// carry h: a report the core refused, or holds without carrying it, is carried by no owe, and a
// report another step applied is not this one, so neither reads as a row here. Nothing writes the row.
func appliedRow(ctx context.Context, on owed, h workflow.Handoff) (record.PhaseRow, int64, bool) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok || q.report == nil || !q.report.sited || q.report.subject != on.issue.Key {
		return record.PhaseRow{}, 0, false
	}
	r, at := q.report.report, q.report.site.Row.Place
	if r.Role != h.Role || r.Session != h.Session || r.Version != h.Version || r.Body != h.Body || r.Commit != h.Head ||
		r.Verdict != h.Verdict || r.Summary != h.Summary || q.report.site.Row.Task != on.line.task.Task ||
		at < 1 || at > int64(len(on.line.phases)) {
		return record.PhaseRow{}, 0, false
	}
	task, place := on.line.rowKey(at)
	return record.PhaseRow{Issue: on.issue.Key, Role: claim.Role(r.Role), StepTask: task, StepPlace: place, Claim: claim.Token(r.Claim),
		HandoffCommit: r.Commit, Verdict: r.Verdict, Summary: r.Summary, HandoffRecord: r.Record, HandoffVersion: int(r.Version),
		HandoffReport: r.Body, HandoffSession: r.Session, CompletedAt: clockOf(q.report.at)}, at, true
}

// passed is a move Save wrote of task of subject past its last step, a step of role.
type passed struct {
	subject string
	task    string
	role    claim.Role
}

// owedIdentity is copied from the actual composed table effect, not rebuilt
// from a later task or claim. Generation is that of the opening issue.
type owedIdentity struct {
	ref        record.ObligationRef
	generation uint64
}

func owedIdentityFor(ctx context.Context, effect core.EffectID) (owedIdentity, error) {
	queue, ok := ctx.Value(startsKey{}).(*starts)
	if !ok || !queue.requireIdentity {
		return owedIdentity{}, fmt.Errorf("owed effect %d was not produced by the composed step", effect)
	}
	identity, ok := queue.identities[effect]
	if !ok {
		return owedIdentity{}, fmt.Errorf("no original obligation identity for owed effect %d", effect)
	}
	return identity, nil
}

// queued is one entry of the queue: an owed task's start, or else message, a message to tell.
type queued struct {
	subject string
	start   *start
	message workflow.Effect
}

// deferred is a move Save left to its carrier: the task of subject, on its line, from the core's
// place from into the place at, in state, which runStarts writes where no carrier entered the place;
// where take, the movement of the core's take of the task's merge (Save's deferTake), done
// or verifying at the merge place the task moved into, was released into or already stood at,
// which only the take's carrier claims (claimTake) and runStarts never writes; or, where release,
// the rest of the release of the task held before its retro at the place at, which Save wrote
// running again there and which runStarts makes where no start carrier made it.
type deferred struct {
	subject string
	line    line
	from    int64
	at      int64
	state   workflow.TaskState
	take    bool
	release bool
}

func withStarts(ctx context.Context, owns bool) context.Context {
	return context.WithValue(ctx, startsKey{}, &starts{owns: owns})
}

// deferMove leaves the move of l's task of subject from the core's place from into at, in state, to
// the carrier that enters it; false, leaving it to the caller, where ctx holds no queue.
func deferMove(ctx context.Context, subject string, l line, from, at int64, state workflow.TaskState) bool {
	return deferTask(ctx, deferred{subject: subject, line: l, from: from, at: at, state: state})
}

// deferRelease leaves the rest of the release of l's task of subject, held before its retro at the
// core's place at, to the start carrier of that place (Engine.ReleaseHeldStep); false, leaving it
// to the caller, where ctx holds no queue. state is where the release puts the task: a release into
// verifying that is no take (deferTake) runStarts leaves unwritten, and the settle fails it.
func deferRelease(ctx context.Context, subject string, l line, at int64, state workflow.TaskState) bool {
	return deferTask(ctx, deferred{subject: subject, line: l, from: at, at: at, state: state, release: true})
}

// deferTake leaves the movement the core's take of a merge made of l's task of subject, from the
// core's place from to at (the same place for a take where the task stands), in state, done or
// verifying, to the take's carrier (queueTakeMerge), release where it is the release of the task
// held before its retro; false, leaving it to the caller, where ctx holds no queue.
func deferTake(ctx context.Context, subject string, l line, from, at int64, state workflow.TaskState, release bool) bool {
	return deferTask(ctx, deferred{subject: subject, line: l, from: from, at: at, state: state, release: release, take: true})
}

func deferTask(ctx context.Context, d deferred) bool {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return false
	}
	if q.moves == nil {
		q.moves = map[string]deferred{}
	}
	q.moves[d.line.task.Task] = d
	return true
}

// claimMove takes the move of task into place Save left, answering whether it did.
func claimMove(ctx context.Context, task string, place int64) bool {
	return claimDeferred(ctx, task, place, false)
}

// claimRelease takes the rest of the release of task at place Save left, answering whether it did.
func claimRelease(ctx context.Context, task string, place int64) bool {
	return claimDeferred(ctx, task, place, true)
}

func claimDeferred(ctx context.Context, task string, place int64, release bool) bool {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return false
	}
	move, ok := q.moves[task]
	if !ok || move.take || move.at != place || move.release != release {
		return false
	}
	delete(q.moves, task)
	return true
}

// claimTake takes the movement the core's take of a merge made of task at place, which Save left to
// the take (deferTake), answering it and whether it did.
func claimTake(ctx context.Context, task string, place int64) (deferred, bool) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return deferred{}, false
	}
	move, ok := q.moves[task]
	if !ok || !move.take || move.at != place {
		return deferred{}, false
	}
	delete(q.moves, task)
	return move, true
}

// deferredMove says whether Save left the move or the release of task to a carrier this apply.
func deferredMove(ctx context.Context, task string) bool {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return false
	}
	_, ok = q.moves[task]
	return ok
}

// queueReady keeps Save's move of task of subject past its last step, a step of role, for the
// apply's settle, which starts each task it made ready (runReady); an error where ctx holds no
// queue, since no settle would start them.
func queueReady(ctx context.Context, subject, task string, role claim.Role) error {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return fmt.Errorf("move task %s of %s past its last step: the apply opened no queue to start the tasks it made ready", task, subject)
	}
	q.ready = append(q.ready, passed{subject: subject, task: task, role: role})
	return nil
}

// runReady starts, for each move past a task's last step Save kept (queueReady), in order, each
// task of its issue's plan that waits and whose needs are done, on the issue as the apply wrote it
// (Engine.StartReady), as the engine's own move past a task's last step starts them after it
// (transition). It runs after every carrier, so the end of the run the task left is already named
// (end_step) when a start ends that run, and empties the queue.
func (c Core) runReady(ctx context.Context, tx pgx.Tx) error {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return nil
	}
	for len(q.ready) > 0 {
		next := q.ready[0]
		q.ready = q.ready[1:]
		issue, err := c.issue(ctx, tx, next.subject)
		if err != nil {
			return err
		}
		if err := c.flow.StartReady(ctx, tx, issue, next.task, next.role); err != nil {
			return err
		}
	}
	return nil
}

// writeMove writes m, a move no carrier entered. A move into a running step is still the engine's
// own move (Engine.EnterStep, owing no effect), as the move into the owner's step, which owes no
// worker task, is: the waits it ends, the step's start, the news and the merge forward. Its report
// is the report of the step the move left (lastReport). A release no start carrier made, as of a retro
// its owner does, is the rest of that release owing no effect (Engine.ReleaseHeldStep). Any other
// move is written as Save writes one: the task's place and state, and the issue where its tasks put
// it.
func (c Core) writeMove(ctx context.Context, tx pgx.Tx, m deferred) error {
	issue, err := c.issue(ctx, tx, m.subject)
	if err != nil {
		return err
	}
	if m.release {
		return c.flow.ReleaseHeldStep(ctx, tx, issue, m.line.task.Task, record.ObligationRef{}, 0, time.Time{})
	}
	if m.state == workflow.TaskRunning {
		report, err := c.lastReport(ctx, tx, issue.Key, m.line, m.from)
		if err != nil {
			return err
		}
		_, err = c.flow.EnterStep(ctx, tx, issue, m.line.task.Task, m.line.taskPlace(m.at), m.line.phases[m.at-1], report, m.at < m.from, "", record.ObligationRef{}, 0,
			time.Time{})
		return err
	}
	if err := c.store.MoveTask(ctx, tx, m.line.task.ID, m.line.taskPlace(m.at), recordState(m.state)); err != nil {
		return err
	}
	return c.flow.PutTaskStanding(ctx, tx, issue, m.line.task.Task)
}

// lastReport is the report of the step at the core's place from, the one a move from there left,
// on l's task: that step's row where it is the reviewer's own approval (ownApproval), the row whose
// work stands before the reviewer completes, as handoffOf reads a report; else the completed phases
// row of l's task whose completion is the latest, the zero row for none. An approval holds no
// moment of its completion to order it by, so only the step the move left reads one: an approval an
// earlier step's row still holds is no report of a later step's move.
func (c Core) lastReport(ctx context.Context, tx pgx.Tx, issue string, l line, from int64) (record.PhaseRow, error) {
	rows, err := c.store.Phases(ctx, tx, issue)
	if err != nil {
		return record.PhaseRow{}, err
	}
	var last record.PhaseRow
	for _, row := range rows {
		if row.StepTask != l.task.Task {
			continue
		}
		completed := row.Completed() || !row.CompletedAt.IsZero()
		if !completed && ownApproval(row) && from >= 1 && l.rowPlace(row) == from {
			return row, nil
		}
		if completed && row.CompletedAt.After(last.CompletedAt) {
			last = row
		}
	}
	return last, nil
}

// runStarts writes each move Save left that no carrier claimed, in task order, then runs the
// apply's queue in order and empties both. A movement the core's take of a merge made it leaves in
// the queue, neither written nor dropped: the task done or verifying at its merge, entered from
// another place, released into it or standing there already (deferTake), as is any move into
// verifying, which only that take makes (workflow's takeMerge), in the same step that emits its
// take_merge. The take's carrier claims it (queueTakeMerge), however many carriers ahead of the take
// in the step run the queued starts: a carrier that is not early (Carry), or the end of a step
// (endStep, endOverRun). Written here before that claim, the movement would leave the take nothing
// to write, and the take fails (Core.takeMerge); a movement no take claims fails the apply
// (Core.SettleFact).
func (c Core) runStarts(ctx context.Context, tx pgx.Tx) (*starts, error) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return &starts{}, nil
	}
	for _, task := range slices.Sorted(maps.Keys(q.moves)) {
		move := q.moves[task]
		if move.take || move.state == workflow.TaskVerifying {
			continue
		}
		delete(q.moves, task)
		if err := c.writeMove(ctx, tx, move); err != nil {
			return q, err
		}
	}
	for len(q.queued) > 0 {
		next := q.queued[0]
		q.queued = q.queued[1:]
		var err error
		if next.start != nil {
			err = c.start(ctx, tx, *next.start)
		} else {
			err = c.message(ctx, tx, next.subject, next.message)
		}
		if err != nil {
			return q, err
		}
	}
	return q, nil
}
