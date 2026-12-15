package workflowcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const projectSubjectPrefix = "project:"

// Event wraps an issue's workflow event for the composed step.
func Event(issue string, event workflow.Event) composed.WorkflowDeliveryEvent {
	return composed.WorkflowDeliveryWorkflowEvent(composed.WorkflowCoreEvent(issue, event))
}

// ApplyDelivery applies an actual delivery lifecycle observation to its project.
// The caller authenticates the observation and gives it a stable replay key.
func ApplyDelivery(ctx context.Context, runner CompletionRunner, project, key string, event delivery.Event) (corerun.Result[composed.WorkflowDeliveryEffect], error) {
	if project == "" || key == "" || strings.Contains(project, ":") {
		return corerun.Result[composed.WorkflowDeliveryEffect]{}, fmt.Errorf("a delivery event requires a project and a replay key")
	}
	return runner.Apply(ctx, projectSubjectPrefix+project, "delivery:"+key, composed.WorkflowDeliveryDeliveryEvent(event))
}

// composedCore adapts the owner's one composed workflow/delivery step. Its
// project state is locked and stored once per project, not once per issue.
// step is that composed step (stepWorkflowDelivery); its output's owed
// identities are bound (bindOwedIdentities) whatever step produced it.
type composedCore struct {
	Core
	step func(composed.WorkflowDeliveryState, composed.WorkflowDeliveryEvent) (composed.WorkflowDeliveryState, []composed.WorkflowDeliveryEffect)
}

// stepWorkflowDelivery is the composed step of every production runner: the owner's workflow and
// delivery route under the default limits.
func stepWorkflowDelivery(s composed.WorkflowDeliveryState, e composed.WorkflowDeliveryEvent) (composed.WorkflowDeliveryState, []composed.WorkflowDeliveryEffect) {
	return composed.StepWorkflowDelivery(composed.DefaultLimits(), delivery.Defaults(), s, e)
}

var _ corerun.Core[composed.WorkflowDeliveryState, composed.WorkflowDeliveryEvent, composed.WorkflowDeliveryEffect] = composedCore{}
var _ corerun.ComposedStepper[composed.WorkflowDeliveryState, composed.WorkflowDeliveryEvent, composed.WorkflowDeliveryEffect] = composedCore{}
var _ corerun.ProjectLocker = composedCore{}
var _ corerun.TimedSaver[composed.WorkflowDeliveryState] = composedCore{}
var _ corerun.PointSource[composed.WorkflowDeliveryEvent] = composedCore{}

func (c composedCore) project(ctx context.Context, tx pgx.Tx, subject string) (string, error) {
	if project, ok := strings.CutPrefix(subject, projectSubjectPrefix); ok {
		if project == "" || strings.Contains(project, ":") {
			return "", fmt.Errorf("invalid project subject %q", subject)
		}
		return project, nil
	}
	issue, err := c.Core.issue(ctx, tx, subject)
	if err != nil {
		return "", err
	}
	return issue.Project, nil
}

// LockComposition takes the project row before the runner locks its subject.
func (c composedCore) LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error) {
	if err := intake.SerializeFacts(ctx, tx); err != nil {
		return 0, fmt.Errorf("serialize the composed fact: %w", err)
	}
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state)
		values ($1, $2, '{}'::jsonb) on conflict (core, project) do nothing`, Name, project); err != nil {
		return 0, fmt.Errorf("create the project obligation table: %w", err)
	}
	var now core.Time
	if err := tx.QueryRow(ctx, `select now from core_obligation_tables where core = $1 and project = $2 for update`, Name, project).Scan(&now); err != nil {
		return 0, fmt.Errorf("lock the project obligation table: %w", err)
	}
	return now, nil
}

func (composedCore) IsIssueSubject(subject string) bool {
	return !strings.HasPrefix(subject, projectSubjectPrefix)
}

func (composedCore) At(event composed.WorkflowDeliveryEvent, at core.Time) composed.WorkflowDeliveryEvent {
	switch event.Part {
	case composed.PartWorkflow:
		event.Workflow.Workflow.At = at
	case composed.PartTable:
		event.Workflow.Table.At = at
	case composed.PartDelivery:
		event.Delivery.At = at
	}
	return event
}

func (c composedCore) Load(ctx context.Context, tx pgx.Tx, subject string, event composed.WorkflowDeliveryEvent,
	kept corerun.Kept[composed.WorkflowDeliveryEffect],
) (composed.WorkflowDeliveryState, error) {
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return composed.WorkflowDeliveryState{}, err
	}
	state, err := c.readProject(ctx, tx, project)
	if err != nil {
		return composed.WorkflowDeliveryState{}, err
	}
	if strings.HasPrefix(subject, projectSubjectPrefix) {
		return state, nil
	}
	if event.Part == composed.PartWorkflow && event.Workflow.Issue != subject {
		return composed.WorkflowDeliveryState{}, fmt.Errorf("event of %s cannot apply to %s", event.Workflow.Issue, subject)
	}
	workflowKept := corerun.Kept[workflow.Effect]{Now: kept.Now, Minted: kept.Minted}
	for _, effect := range kept.Effects {
		if effect.Part == composed.PartWorkflow {
			workflowKept.Effects = append(workflowKept.Effects, effect.Workflow.Workflow)
		}
	}
	var workflowEvent workflow.Event
	if event.Part == composed.PartWorkflow {
		workflowEvent = event.Workflow.Workflow
	}
	issueState, err := c.Core.Load(ctx, tx, subject, workflowEvent, workflowKept)
	if err != nil {
		return composed.WorkflowDeliveryState{}, err
	}
	state.Workflow.Issues = []workflow.State{issueState}
	return state, nil
}

func (c composedCore) ComposedStep(ctx context.Context, tx pgx.Tx, subject string, state composed.WorkflowDeliveryState,
	event composed.WorkflowDeliveryEvent,
) (composed.WorkflowDeliveryState, []composed.WorkflowDeliveryEffect, error) {
	switch event.Part {
	case composed.PartWorkflow, composed.PartTable, composed.PartDelivery:
	default:
		return composed.WorkflowDeliveryState{}, nil, fmt.Errorf("unknown composed event part %q", event.Part)
	}
	next, effects := c.step(state, event)
	if err := c.bindOwedIdentities(ctx, tx, subject, state, next, effects); err != nil {
		return composed.WorkflowDeliveryState{}, nil, err
	}
	return next, effects, nil
}

func (c composedCore) Save(ctx context.Context, tx pgx.Tx, subject string, was, next composed.WorkflowDeliveryState) error {
	return fmt.Errorf("save composed state of %s without the apply time", subject)
}

// SaveAt persists the project table, delivery state, bindings, issue state and
// cancellation of ended points in the same transaction as the effects.
func (c composedCore) SaveAt(ctx context.Context, tx pgx.Tx, subject string, at core.Time, was, next composed.WorkflowDeliveryState) error {
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return err
	}
	if len(was.Workflow.Issues) != len(next.Workflow.Issues) || len(next.Workflow.Issues) > 1 {
		return fmt.Errorf("the composed step changed the set of loaded issues")
	}
	if len(was.Workflow.Issues) == 1 {
		before, after := was.Workflow.Issues[0], next.Workflow.Issues[0]
		if before.Issue != subject || after.Issue != subject {
			return fmt.Errorf("the composed step changed the loaded issue")
		}
		if err := c.Core.Save(ctx, tx, subject, before, after); err != nil {
			return err
		}
		for _, owed := range before.Owed {
			if slices.ContainsFunc(after.Owed, func(left workflow.Owed) bool { return left.Effect == owed.Effect }) {
				continue
			}
			if _, err := tx.Exec(ctx, `delete from core_effects where core = $1 and subject = $2 and id = $3`, Name, subject, owed.Effect); err != nil {
				return fmt.Errorf("remove the settled owed-task cache: %w", err)
			}
		}
	}
	for _, entry := range next.Workflow.Table.Entries {
		if slices.ContainsFunc(was.Workflow.Table.Entries, func(old composed.Entry) bool { return old.ID == entry.ID }) {
			continue
		}
		if len(next.Workflow.Issues) != 1 {
			return fmt.Errorf("a new obligation %s/%s episode %d has no opening issue", entry.ID.Kind, entry.ID.Subject, entry.ID.Episode)
		}
		issue := next.Workflow.Issues[0]
		if _, err := tx.Exec(ctx, `insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
			values ($1,$2,$3,$4,$5,$6,$7)`, Name, project, issue.Issue, issue.Generation,
			entry.ID.Kind, entry.ID.Subject, entry.ID.Episode); err != nil {
			return fmt.Errorf("record the open obligation's identity: %w", err)
		}
	}
	for _, old := range was.Workflow.Table.Entries {
		if slices.ContainsFunc(next.Workflow.Table.Entries, func(entry composed.Entry) bool { return entry.ID == old.ID }) {
			continue
		}
		var endedIssue string
		var generation int64
		err := tx.QueryRow(ctx, `delete from core_live_obligations where core = $1 and project = $2 and kind = $3 and subject = $4 and episode = $5
			returning issue, generation`, Name, project, old.ID.Kind, old.ID.Subject, old.ID.Episode).Scan(&endedIssue, &generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("ended obligation %s/%s episode %d has no live projection", old.ID.Kind, old.ID.Subject, old.ID.Episode)
		}
		if err != nil {
			return fmt.Errorf("remove the ended live obligation: %w", err)
		}
		if old.ID.Kind == workflow.ObligationStep || old.ID.Kind == "start" {
			if err := c.Core.store.ClearStartFailure(ctx, tx, project, endedIssue, generation, old.ID.Episode); err != nil {
				return fmt.Errorf("clear the ended obligation's start failure: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `delete from core_obligation_points where core = $1 and project = $2 and kind = $3 and subject = $4 and episode = $5`,
			Name, project, old.ID.Kind, old.ID.Subject, old.ID.Episode); err != nil {
			return fmt.Errorf("remove ended obligation points: %w", err)
		}
	}
	stored := next
	stored.Workflow.Issues = nil
	body, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode the composed project state: %w", err)
	}
	if _, err := tx.Exec(ctx, `update core_obligation_tables set state = $3, now = $4 where core = $1 and project = $2`, Name, project, body, at); err != nil {
		return fmt.Errorf("save the composed project state: %w", err)
	}
	return nil
}

func (composedCore) Minted(state composed.WorkflowDeliveryState) core.EffectID {
	if len(state.Workflow.Issues) == 1 {
		return state.Workflow.Issues[0].LastEffect
	}
	return 0
}

func (c composedCore) Spent(event composed.WorkflowDeliveryEvent, was, next composed.WorkflowDeliveryState) bool {
	if event.Part == composed.PartWorkflow && len(was.Workflow.Issues) == 1 && len(next.Workflow.Issues) == 1 {
		return c.Core.Spent(event.Workflow.Workflow, was.Workflow.Issues[0], next.Workflow.Issues[0])
	}
	return true
}

func (c composedCore) Names(event composed.WorkflowDeliveryEvent) core.EffectID {
	if event.Part == composed.PartWorkflow {
		return c.Core.Names(event.Workflow.Workflow)
	}
	return 0
}

func (composedCore) Deliver(composed.WorkflowDeliveryEffect) composed.WorkflowDeliveryEvent {
	return composed.WorkflowDeliveryEvent{}
}

func (c composedCore) Effect(effect composed.WorkflowDeliveryEffect) corerun.Effect {
	switch effect.Part {
	case composed.PartWorkflow:
		return c.Core.Effect(effect.Workflow.Workflow)
	case composed.PartTable:
		return corerun.Effect{ID: effect.Workflow.Table.ID, Kind: string(effect.Workflow.Table.Kind), Auxiliary: true, Carry: true}
	case composed.PartDelivery:
		return corerun.Effect{ID: effect.Delivery.ID, Kind: string(effect.Delivery.Kind), Auxiliary: true, Carry: effect.Delivery.Kind != delivery.EffectNoticeCarried}
	case composed.PartRoute:
		return corerun.Effect{Kind: effect.Route.Kind, Auxiliary: true}
	}
	return corerun.Effect{Kind: string(effect.Part), Auxiliary: true, Carry: true}
}
func (c composedCore) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, effect composed.WorkflowDeliveryEffect) error {
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return err
	}
	switch effect.Part {
	case composed.PartWorkflow:
		if effect.Workflow.Issue != subject {
			return fmt.Errorf("workflow effect of %s cannot be carried under %s", effect.Workflow.Issue, subject)
		}
		if effect.Workflow.Workflow.Kind == workflow.EffectStop {
			return c.materializeStop(ctx, tx, project, subject, effect.Workflow.Workflow)
		}
		return c.Core.Carry(ctx, tx, subject, at, effect.Workflow.Workflow)
	case composed.PartTable:
		return c.carryTable(ctx, tx, project, subject, effect.Workflow.Table)
	case composed.PartDelivery:
		return c.carryDelivery(ctx, tx, project, effect.Delivery)
	case composed.PartRoute:
		return fmt.Errorf("the composed step refused route %s (event %s)", effect.Route.Kind, effect.Route.Event)
	}
	return fmt.Errorf("unknown composed effect part %q", effect.Part)
}

// materializeStop stores the original notice words under the notice ID chosen
// by the composed step. It must not invoke the legacy notice send: delivery
// owns publication, and only a real recipient turn can carry the notice.
func (c composedCore) materializeStop(ctx context.Context, tx pgx.Tx, project, issue string, stop workflow.Effect) error {
	state, err := c.readProject(ctx, tx, project)
	if err != nil {
		return err
	}
	ref := composed.ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject(issue, stop.Notice.Task), Episode: int64(stop.ID)}
	var noticeID string
	for _, binding := range state.Notices {
		if binding.Ref == ref {
			if noticeID != "" {
				return fmt.Errorf("multiple delivery notices bind stop %+v", ref)
			}
			noticeID = binding.Notice
		}
	}
	if noticeID == "" {
		return fmt.Errorf("the composed stop has no delivery binding for %+v", ref)
	}
	notice, err := c.Core.noticeOf(ctx, tx, issue, stop.Notice)
	if err != nil {
		return err
	}
	body, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the stop notice: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into core_notice_payloads (core, project, notice, issue, payload)
		values ($1,$2,$3,$4,$5)`, Name, project, noticeID, issue, body); err != nil {
		return fmt.Errorf("materialize the stop notice: %w", err)
	}
	return nil
}

// carryDelivery retains session-core events unspent for the future sessions
// consumer. Alarms are scheduled separately. Publication requires the real
// notice executor; until it is available the transaction fails, rather than
// reporting a publish or a recipient turn that did not happen.
func (c composedCore) carryDelivery(ctx context.Context, tx pgx.Tx, project string, effect delivery.Effect) error {
	switch effect.Kind {
	case delivery.EffectNeed, delivery.EffectNoNeed, delivery.EffectWork:
		body, err := json.Marshal(effect)
		if err != nil {
			return fmt.Errorf("encode delivery effect %d: %w", effect.ID, err)
		}
		if _, err := tx.Exec(ctx, `insert into core_delivery_pending (core, project, effect, kind, payload)
			values ($1,$2,$3,$4,$5)`, Name, project, effect.ID, effect.Kind, body); err != nil {
			return fmt.Errorf("retain delivery effect %d: %w", effect.ID, err)
		}
		return nil
	case delivery.EffectAlarm:
		if effect.At == 0 {
			_, err := tx.Exec(ctx, `delete from core_delivery_alarms where core = $1 and project = $2`, Name, project)
			return err
		}
		_, err := tx.Exec(ctx, `insert into core_delivery_alarms (core, project, effect, due) values ($1,$2,$3,$4)
			on conflict (core, project) do update set effect = excluded.effect, due = excluded.due`, Name, project, effect.ID, effect.At)
		return err
	default:
		return fmt.Errorf("carry delivery effect %s: carrier is unavailable", effect.Kind)
	}
}

// startFailureReader is implemented by the store that records lease-fenced
// failures for a specific generation and owed effect.
type startFailureReader interface {
	StartFailure(context.Context, pgx.Tx, string, string, int64, int64) (string, bool, error)
}

func (c composedCore) carryTable(ctx context.Context, tx pgx.Tx, project, subject string, effect composed.TableEffect) error {
	ref := &record.ObligationRef{Kind: effect.Ref.Kind, Subject: effect.Ref.Subject, Episode: effect.Ref.Episode}
	switch effect.Kind {
	case composed.AskPoint:
		if strings.HasPrefix(subject, projectSubjectPrefix) {
			return fmt.Errorf("schedule %s point for %s without its issue", effect.Point, ref.Subject)
		}
		row, err := c.Core.issue(ctx, tx, subject)
		if err != nil {
			return fmt.Errorf("read point issue %s: %w", subject, err)
		}
		if row.Project != project {
			return fmt.Errorf("point issue %s belongs to %s, not %s", subject, row.Project, project)
		}
		_, err = tx.Exec(ctx, `insert into core_obligation_points (core, project, issue, generation, id, due, kind, subject, episode, point)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, Name, project, subject, row.Generation, effect.ID, effect.At,
			effect.Ref.Kind, effect.Ref.Subject, effect.Ref.Episode, string(effect.Point))
		return err
	case composed.OwnerNotice:
		if strings.HasPrefix(subject, projectSubjectPrefix) {
			return fmt.Errorf("carry owner notice for %s without its issue", ref.Subject)
		}
		return c.Core.flow.Enqueue(ctx, tx, subject, record.Notice{Kind: record.CoreObligationOwnerNotice, Claim: claim.Token(effect.To),
			Reason: fmt.Sprintf("Obligation %s %s episode %d remains open after its work point.", ref.Kind, ref.Subject, ref.Episode), Obligation: ref})
	case composed.ControllerNotice:
		if strings.HasPrefix(subject, projectSubjectPrefix) {
			return fmt.Errorf("carry controller notice for %s without its issue", ref.Subject)
		}
		return c.Core.flow.Enqueue(ctx, tx, subject, record.ControllerNotice{Kind: record.CoreObligationControllerNotice,
			Reason: fmt.Sprintf("Obligation %s %s episode %d remains open at its controller point.", ref.Kind, ref.Subject, ref.Episode), Obligation: ref})
	case composed.OutageJoin:
		var issue string
		var generation int64
		err := tx.QueryRow(ctx, `select issue, generation from core_obligation_points
			where core = $1 and project = $2 and kind = $3 and subject = $4 and episode = $5 and point = $6`,
			Name, project, ref.Kind, ref.Subject, ref.Episode, string(composed.PointOutage)).Scan(&issue, &generation)
		if err != nil {
			return fmt.Errorf("read the outage point's original issue and generation: %w", err)
		}
		lastError := "no start error is recorded"
		if ref.Kind == workflow.ObligationStep {
			reader, ok := c.Core.store.(startFailureReader)
			if !ok {
				return fmt.Errorf("read the outage's exact start failure: store reader is unavailable")
			}
			text, found, err := reader.StartFailure(ctx, tx, project, issue, generation, ref.Episode)
			if err != nil {
				return fmt.Errorf("read the outage's exact start failure: %w", err)
			}
			if found {
				lastError = text
			}
		}
		if _, err := tx.Exec(ctx, `insert into core_outage_origins (core, project, item, issue)
			values ($1,$2,$3,$4) on conflict (core, project, item) do nothing`, Name, project, effect.Item, issue); err != nil {
			return fmt.Errorf("record the outage's origin: %w", err)
		}
		return c.Core.flow.Enqueue(ctx, tx, issue, record.CoreOutage{Project: project, Action: "join", Item: effect.Item,
			Effect: int64(effect.ID), Obligation: ref, LastError: lastError})
	case composed.OutageEnd:
		var issue string
		if err := tx.QueryRow(ctx, `select issue from core_outage_origins where core = $1 and project = $2 and item = $3`,
			Name, project, effect.Item).Scan(&issue); err != nil {
			return fmt.Errorf("read the outage's origin: %w", err)
		}
		return c.Core.flow.Enqueue(ctx, tx, issue, record.CoreOutage{Project: project, Action: "end", Item: effect.Item, Effect: int64(effect.ID)})
	case composed.RefuseOpen, composed.RefuseEnd, composed.RefuseMoot:
		return fmt.Errorf("the composed table refused %s of %s/%s episode %d", effect.Kind, ref.Kind, ref.Subject, ref.Episode)
	}
	return fmt.Errorf("unknown table effect %q while applying %s", effect.Kind, subject)
}

func (c composedCore) readProject(ctx context.Context, tx pgx.Tx, project string) (composed.WorkflowDeliveryState, error) {
	var body []byte
	if err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2`, Name, project).Scan(&body); err != nil {
		return composed.WorkflowDeliveryState{}, err
	}
	var state composed.WorkflowDeliveryState
	if err := json.Unmarshal(body, &state); err != nil {
		return composed.WorkflowDeliveryState{}, fmt.Errorf("decode the composed project state: %w", err)
	}
	if len(state.Workflow.Issues) != 0 {
		return composed.WorkflowDeliveryState{}, fmt.Errorf("project state contains issue state")
	}
	return state, nil
}

// PointEvent rechecks a due point under its project and issue locks.
func (c composedCore) PointEvent(ctx context.Context, tx pgx.Tx, project, issue string, id core.EffectID, now core.Time) (composed.WorkflowDeliveryEvent, bool, error) {
	row, err := c.Core.issue(ctx, tx, issue)
	if err != nil {
		return composed.WorkflowDeliveryEvent{}, false, err
	}
	if row.Project != project {
		return composed.WorkflowDeliveryEvent{}, false, fmt.Errorf("point project %s does not own issue %s", project, issue)
	}
	var kind, subject, point string
	var episode int64
	err = tx.QueryRow(ctx, `select kind, subject, episode, point from core_obligation_points
		where core = $1 and project = $2 and issue = $3 and id = $4 and due <= $5`, Name, project, issue, id, now).
		Scan(&kind, &subject, &episode, &point)
	if errors.Is(err, pgx.ErrNoRows) {
		return composed.WorkflowDeliveryEvent{}, false, nil
	}
	if err != nil {
		return composed.WorkflowDeliveryEvent{}, false, err
	}
	ref := composed.ID{Kind: kind, Subject: subject, Episode: episode}
	return composed.WorkflowDeliveryWorkflowEvent(composed.WorkflowTableEvent(composed.PointEvent(0, ref, composed.Point(point)))), true, nil
}
