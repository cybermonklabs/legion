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

type carrier struct {
	early bool
	carry func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error
}

var carriers = map[workflow.EffectKind]carrier{
	workflow.EffectAwaitAgent:  {early: true, carry: Core.awaitAgent},
	workflow.EffectOweTask:     {early: true, carry: Core.oweTask},
	workflow.EffectTakeMerge:   {early: true, carry: Core.queueTakeMerge},
	workflow.EffectNotice:      {early: true, carry: Core.queueMessage},
	workflow.EffectPost:        {early: true, carry: Core.queueMessage},
	workflow.EffectRoleMessage: {early: true, carry: Core.queueMessage},
	workflow.EffectTell:        {early: true, carry: Core.queueMessage},
	workflow.EffectCarryDefects: {early: true, carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		issue, err := c.issue(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.flow.CarryReturn(ctx, tx, issue, f.Step.Task)
	}},
	workflow.EffectEndStep: {early: true, carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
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
	workflow.EffectRecordDefect: {carry: func(c Core, ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
		issue, err := c.issue(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.flow.RecordDefect(ctx, tx, issue, claim.Role(f.Defect.Role), f.Defect.Head, f.Defect.Why)
	}},
}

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

func (c Core) queueMessage(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	if q, ok := ctx.Value(startsKey{}).(*starts); ok && len(q.queued) > 0 {
		q.queued = append(q.queued, queued{subject: subject, message: f})
		return nil
	}
	return c.message(ctx, tx, subject, f)
}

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

func (c Core) owedStart(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect, on owed, identity owedIdentity, enters, release bool) (start, error) {
	o := f.Owe
	s := start{subject: subject, owe: f, on: on, identity: identity, enters: enters, release: release, waited: o.FromAgentWait}
	if s.waited || s.release {
		return s, nil
	}
	reported := on
	var err error
	if o.Failed.Input != "" {
		if reported, err = c.owedOn(ctx, tx, subject, o.Failed.Task, o.Failed.Place); err != nil {
			return start{}, err
		}
	}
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

func ownHeadReturn(o workflow.Owe) bool {
	return o.Failed.Input != "" && o.Failed.Input == o.Failed.Task && o.Failed.Task == o.Task && o.Failed.Place > 0 &&
		o.Report == (workflow.Handoff{})
}

func holdEnd(o workflow.Owe) bool {
	return o.Failed.Input == "" && o.MovedBack && o.Reason != "" && o.Report == (workflow.Handoff{})
}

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

func unreported(o workflow.Owe) bool {
	return o.Report == (workflow.Handoff{}) && o.Failed.Input == ""
}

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
}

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

func awaitSince(f workflow.Effect) time.Time {
	if f.Kind != workflow.EffectAwaitAgent {
		return time.Time{}
	}
	return clockOf(f.AgentWait.Since)
}

func (c Core) queueTakeMerge(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	on, err := c.owedOn(ctx, tx, subject, f.Step.Task, f.Step.Place)
	if err != nil {
		return err
	}
	s := start{subject: subject, owe: f, on: on, enters: claimMove(ctx, f.Step.Task, f.Step.Place), release: claimRelease(ctx, f.Step.Task, f.Step.Place)}
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.queued = append(q.queued, queued{subject: subject, start: &s})
		return nil
	}
	return c.start(ctx, tx, s)
}

func (c Core) takeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, s start) error {
	if s.release {
		return c.flow.ReleaseHeldStep(ctx, tx, issue, s.owe.Step.Task, record.ObligationRef{}, 0, time.Time{})
	}
	if !s.enters {
		return fmt.Errorf("take the merge of %s#%d for task %s of %s: the step moved the task into its merge place in no move Save left",
			s.owe.Merge.Repo, s.owe.Merge.Number, s.owe.Step.Task, issue.Key)
	}
	_, err := c.flow.EnterStep(ctx, tx, issue, s.owe.Step.Task, s.on.place, s.on.line.phases[s.owe.Step.Place-1], record.PhaseRow{}, false, "", record.ObligationRef{}, 0,
		time.Time{})
	return err
}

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
	kept.StartFresh = true
	return kept, true, nil
}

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

func acceptanceHandoff(h workflow.Handoff) bool {
	return h.Role == string(claim.RoleArchitect) && h.Word == "" && h.Version == 0 && h.Session == "" && h.Body == "" &&
		h.Head == "" && h.Verdict == "" && h.Summary == ""
}

func carries(row record.PhaseRow, h workflow.Handoff) bool {
	return string(row.Role) == h.Role && row.HandoffVersion == int(h.Version) && row.HandoffSession == h.Session &&
		row.HandoffReport == h.Body && row.HandoffCommit == h.Head && row.Verdict == h.Verdict && row.Summary == h.Summary
}

func acceptedRowOf(ctx context.Context, task string) (record.PhaseRow, bool) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return record.PhaseRow{}, false
	}
	row, ok := q.accepted[task]
	return row, ok
}

func ownApproval(row record.PhaseRow) bool {
	return row.Decision != nil && row.Decision.State == workflow.DecisionApproved && !row.Decision.Person
}

func (c Core) raised(ctx context.Context, tx pgx.Tx, on owed, o workflow.Owe) error {
	runs, err := c.store.EntryRuns(ctx, tx, []string{on.issue.Key})
	if err != nil {
		return err
	}
	if entry := entryAt(runs, on, o.Role); entry != o.Entry {
		return fmt.Errorf("start the %s's step at place %d of task %s of %s: the core owes entry %d, and the engine's start left that place's run at entry %d (0: no run, the step waits for its agent or for its task's join)",
			o.Role, o.Place, o.Task, on.issue.Key, o.Entry, entry)
	}
	return nil
}

func entryAt(runs []record.Run, on owed, role string) int64 {
	at := on.place.StepPlace(on.line.runTask())
	var entry int64
	for _, run := range runs {
		if run.Ref.Generation() == on.issue.Generation && run.Ref.Place() == at && string(run.Role) == role && run.Entry.Entry > entry {
			entry = run.Entry.Entry
		}
	}
	return entry
}

type refusedStart struct {
	owe      workflow.Effect
	identity owedIdentity
	on       owed
}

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
		if l.task.State != record.TaskRunning || l.task.Place != on.place || entryAt(runs, on, f.Owe.Role) >= f.Owe.Entry {
			continue
		}
		refused = append(refused, refusedStart{owe: f, identity: owedIdentity{ref: k.ref, generation: issue.Generation}, on: on})
	}
	return refused, nil
}

type RefusedStart struct {
	Task  string
	Place record.TaskPlace
	Role  claim.Role
	Entry int64
}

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
		started, err := e.core.flow.StartStep(ctx, tx, r.on.issue, o.Task, claim.Role(o.Role), s.handoff, s.from, o.MovedBack, s.reason,
			r.identity.ref, r.identity.generation, awaitSince(r.owe), o.Fresh)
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

func (e Events) TaskVerifies(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	_, _, tasks, err := e.loadedTasks(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return workflow.ATaskVerifies(tasks), nil
}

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
	if len(over) != 1 {
		return nil
	}
	return e.core.store.MarkVerifyingOver(ctx, tx, issue, stood.Generation, over[0])
}

func verifyUnnamedSinks(issue record.Issue, lines []line, tasks []workflow.Task) {
	if issue.OwnState != record.IssueVerifying || len(lines) == 0 || !lines[0].planned || lines[0].overNamed || workflow.ATaskVerifies(tasks) {
		return
	}
	sinks := doneSinks(lines)
	for i := range tasks {
		if slices.Contains(sinks, lines[i].task.Task) {
			tasks[i].State = workflow.TaskVerifying
		}
	}
}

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
	tasks := make([]workflow.Task, 0, len(lines))
	for _, l := range lines {
		task, err := e.core.task(ctx, tx, *stood, l)
		if err != nil {
			return nil, nil, nil, err
		}
		tasks = append(tasks, task)
	}
	verifyUnnamedSinks(*stood, lines, tasks)
	return stood, lines, tasks, nil
}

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
		if run.Ref.Generation() != on.issue.Generation || run.Ref.Place() != at || string(run.Role) != o.Role || run.Entry.Entry != o.Entry {
			continue
		}
		return c.flow.SendOwedEntryOfStep(ctx, tx, on.issue, record.RunningStep{Task: o.Task, Place: on.place, Role: run.Role}, run,
			identity.ref, identity.generation, o.Fresh, o.Reason)
	}
	return fmt.Errorf("send entry %d of %s at place %d of task %s of %s: the record holds no run of it", o.Entry, o.Role, o.Place, o.Task, subject)
}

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

func (c Core) lateReview(ctx context.Context, tx pgx.Tx, subject string, l workflow.LateReview) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	row := carriedRow(issue.Key, l.Report)
	row.Decision = &record.ReviewDecision{State: workflow.DecisionChangesRequested, Head: l.ReviewHead, Body: l.ReviewBody}
	report := c.flow.AttestationReport(issue, row)
	if l.ReworkHead != "" {
		return c.queueSharedReturn(ctx, tx, issue, l, row, report)
	}
	return c.flow.Enqueue(ctx, tx, subject, record.CapPrompt{Role: claim.Role(l.Role), Claim: claim.Token(l.Claim),
		Body: fmt.Sprintf("Task %s's rejected review now has its handoff report.%s", l.Reviewed, report)})
}

func (c Core) queueSharedReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, target workflow.LateReview, row record.PhaseRow, report string) error {
	body := fmt.Sprintf("Task %s failed task %s at head %s and shares the return already under way.%s", target.Reviewed, target.Task, target.ReworkHead, report)
	added, err := c.store.AddSharedReturnReport(ctx, tx, issue.Key, issue.Generation, target.Task, target.ReworkHead, target.ReworkPlace, row.HandoffRecord, row.HandoffVersion, body)
	if err != nil || !added {
		return err
	}
	return c.flow.Enqueue(ctx, tx, issue.Key, record.CapPrompt{Role: claim.Role(target.Role), Claim: claim.Token(target.Claim), Body: body})
}

func carriedRow(issue string, h workflow.Handoff) record.PhaseRow {
	return record.PhaseRow{Issue: issue, Role: claim.Role(h.Role), HandoffCommit: h.Head, Verdict: h.Verdict, Summary: h.Summary,
		HandoffRecord: h.Record, HandoffVersion: int(h.Version), HandoffReport: h.Body, HandoffSession: h.Session}
}

func (c Core) readInputs(ctx context.Context, tx pgx.Tx, subject string, r workflow.ReadInputs) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	read := record.TaskBranch{Generation: issue.Generation, Task: r.Task, Attempt: int(r.Attempt), ReadAttestations: true,
		AttestationPosition: int(r.Position), AttestationEntry: r.Entry}
	queued, err := c.store.TaskAttestationReadQueued(ctx, tx, issue.Key, read)
	if err != nil || queued {
		return err
	}
	return c.flow.Enqueue(ctx, tx, subject, read)
}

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

func (c Core) join(ctx context.Context, tx pgx.Tx, subject string, j workflow.Join) error {
	issue, err := c.issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	if err := c.flow.Enqueue(ctx, tx, subject, record.TaskBranch{Generation: issue.Generation, Task: j.Task, Attempt: int(j.Attempt)}); err != nil {
		return err
	}
	if j.Carried {
		return nil
	}
	return c.store.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, j.Task, record.WaitedStart{StepWaitFrom: phase.Phase(j.From),
		StartMovedBack: true, StartReason: j.Reason})
}

type startsKey struct{}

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

type applied struct {
	subject string
	at      core.Time
	report  workflow.Report
	site    workflow.ReportSite
	sited   bool
}

func keepReport(ctx context.Context, subject string, at core.Time, r workflow.Report, site workflow.ReportSite, sited bool) {
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.report = &applied{subject: subject, at: at, report: r, site: site, sited: sited}
	}
}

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

type passed struct {
	subject string
	task    string
	role    claim.Role
}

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

type queued struct {
	subject string
	start   *start
	message workflow.Effect
}

type deferred struct {
	subject string
	line    line
	from    int64
	at      int64
	state   workflow.TaskState
	release bool
}

func withStarts(ctx context.Context, owns bool) context.Context {
	return context.WithValue(ctx, startsKey{}, &starts{owns: owns})
}

func deferMove(ctx context.Context, subject string, l line, from, at int64, state workflow.TaskState) bool {
	return deferTask(ctx, deferred{subject: subject, line: l, from: from, at: at, state: state})
}

func deferRelease(ctx context.Context, subject string, l line, at int64, state workflow.TaskState) bool {
	return deferTask(ctx, deferred{subject: subject, line: l, from: at, at: at, state: state, release: true})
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

func claimMove(ctx context.Context, task string, place int64) bool {
	return claimDeferred(ctx, task, place, false)
}

func claimRelease(ctx context.Context, task string, place int64) bool {
	return claimDeferred(ctx, task, place, true)
}

func claimDeferred(ctx context.Context, task string, place int64, release bool) bool {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return false
	}
	move, ok := q.moves[task]
	if !ok || move.at != place || move.release != release {
		return false
	}
	delete(q.moves, task)
	return true
}

func deferredMove(ctx context.Context, task string) bool {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return false
	}
	_, ok = q.moves[task]
	return ok
}

func queueReady(ctx context.Context, subject, task string, role claim.Role) error {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return fmt.Errorf("move task %s of %s past its last step: the apply opened no queue to start the tasks it made ready", task, subject)
	}
	q.ready = append(q.ready, passed{subject: subject, task: task, role: role})
	return nil
}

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

func (c Core) writeMove(ctx context.Context, tx pgx.Tx, m deferred) error {
	if !m.release && m.state != workflow.TaskRunning {
		return fmt.Errorf("write deferred move of task %s of %s: state %q cannot enter a running step", m.line.task.Task, m.subject, m.state)
	}
	issue, err := c.issue(ctx, tx, m.subject)
	if err != nil {
		return err
	}
	if m.release {
		return c.flow.ReleaseHeldStep(ctx, tx, issue, m.line.task.Task, record.ObligationRef{}, 0, time.Time{})
	}
	report, err := c.lastReport(ctx, tx, issue.Key, m.line, m.from)
	if err != nil {
		return err
	}
	_, err = c.flow.EnterStep(ctx, tx, issue, m.line.task.Task, m.line.taskPlace(m.at), m.line.phases[m.at-1], report, m.at < m.from, "", record.ObligationRef{}, 0,
		time.Time{})
	return err
}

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

func (c Core) runStarts(ctx context.Context, tx pgx.Tx) (*starts, error) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return &starts{}, nil
	}
	for _, task := range slices.Sorted(maps.Keys(q.moves)) {
		move := q.moves[task]
		if move.state == workflow.TaskVerifying {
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
