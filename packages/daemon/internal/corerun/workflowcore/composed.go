package workflowcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// Event wraps an issue's workflow event for the composed step.
func Event(issue string, event workflow.Event) composed.WorkflowEvent {
	return composed.WorkflowCoreEvent(issue, event)
}

// composedCore adapts the owner's composed workflow step. Its project state is locked and stored
// once per project, not once per issue. step is that composed step (stepWorkflow, or RunnerUnder's
// under its limits); its output's owed identities are bound (bindOwedIdentities) whatever step
// produced it.
type composedCore struct {
	Core
	step func(composed.WorkflowState, composed.WorkflowEvent) (composed.WorkflowState, []composed.WorkflowEffect)
}

// stepWorkflow is Runner's composed step: the owner's workflow core and obligation table under
// the default limits. The daemon's own runner (RunnerUnder) steps the same composed.StepWorkflow
// under the limits it is given, the default ones in production.
func stepWorkflow(s composed.WorkflowState, e composed.WorkflowEvent) (composed.WorkflowState, []composed.WorkflowEffect) {
	return composed.StepWorkflow(composed.DefaultLimits(), s, e)
}

var _ corerun.Core[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] = composedCore{}

// project is the project of subject, an issue the record holds.
func (c composedCore) project(ctx context.Context, tx pgx.Tx, subject string) (string, error) {
	issue, err := c.Core.issue(ctx, tx, subject)
	if err != nil {
		return "", err
	}
	return issue.Project, nil
}

// LockComposition takes the project barrier and then the project row before the runner locks its
// subject. The barrier is the fact's own where the apply runs in a fact or in the runner's own
// transaction (treelock.Ensure); a transaction store.TransactScoped did not open is refused
// (treelock.ErrNotRunner), so no apply of the core skips the pool's fact gate. A project with no
// row gets one whose table mints its effects, and so its points, above every point id the runner
// spent for the project: a point is applied once by its key (point:<project>:<id>), and the
// runner's spent keys outlive the table (the way back of 20261217084904 drops the table alone), so
// a table started at 0 would ask points whose keys are already spent, which then fire nothing.
func (c composedCore) LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return 0, fmt.Errorf("take the project barrier for the composed fact: %w", err)
	}
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return 0, err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from core_obligation_tables where core = $1 and project = $2)`, Name, project).Scan(&held); err != nil {
		return 0, fmt.Errorf("read the project obligation table: %w", err)
	}
	if !held {
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ($1, $3, (`+freshTableState+`))
			on conflict (core, project) do nothing`, Name, pointKeys(project), project); err != nil {
			return 0, fmt.Errorf("create the project obligation table: %w", err)
		}
	}
	var now core.Time
	if err := tx.QueryRow(ctx, `select now from core_obligation_tables where core = $1 and project = $2 for update`, Name, project).Scan(&now); err != nil {
		return 0, fmt.Errorf("lock the project obligation table: %w", err)
	}
	return now, nil
}

// freshTableState selects the state of a project's obligation table before its first apply
// (LockComposition), $1 the core and $2 the prefix of the project's point keys (pointKeys): an empty
// table whose LastEffect is the highest point id the runner spent for the project, 0 for none.
const freshTableState = `select jsonb_build_object('Table', jsonb_build_object('LastEffect', coalesce(max(substr(key, length($2) + 1)::bigint), 0)))
	from core_events where core = $1 and left(key, length($2)) = $2 and substr(key, length($2) + 1) ~ '^[0-9]+$'`

// pointKeys is the prefix of the key of each point of project the runner applies
// (corerun.Runner.DeliverPoint): point:<project>:.
func pointKeys(project string) string {
	return "point:" + project + ":"
}

// At gives the composed step the event at runner time at, and answers the source time the event
// carried, which the runner stores beside the runner time (corerun.Core.At).
func (composedCore) At(event composed.WorkflowEvent, at core.Time) (composed.WorkflowEvent, core.Time) {
	var source core.Time
	switch event.Part {
	case composed.PartWorkflow:
		source, event.Workflow.At = event.Workflow.At, at
	case composed.PartTable:
		source, event.Table.At = event.Table.At, at
	}
	return event, source
}

func (c composedCore) Load(ctx context.Context, tx pgx.Tx, subject string, event composed.WorkflowEvent,
	kept corerun.Kept[composed.WorkflowEffect],
) (composed.WorkflowState, error) {
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	state, err := c.readProject(ctx, tx, project)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	if event.Part == composed.PartWorkflow && event.Issue != subject {
		return composed.WorkflowState{}, fmt.Errorf("event of %s cannot apply to %s", event.Issue, subject)
	}
	workflowKept := corerun.Kept[workflow.Effect]{Now: kept.Now, Minted: kept.Minted}
	for _, effect := range kept.Effects {
		if effect.Part == composed.PartWorkflow {
			workflowKept.Effects = append(workflowKept.Effects, effect.Workflow)
		}
	}
	var workflowEvent workflow.Event
	if event.Part == composed.PartWorkflow {
		workflowEvent = event.Workflow
	} else if e := event.Table; e.Kind == composed.TablePoint && e.Point == composed.PointWork && e.Ref.Kind == workflow.ObligationTechnicalRead {
		workflowEvent = workflow.NewWorkPoint(e.At, e.Ref.Kind, e.Ref.Subject, e.Ref.Episode)
	}
	issueState, err := c.Core.Load(ctx, tx, subject, workflowEvent, workflowKept)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	issueState.Tasks = withRounds(subject, issueState.Tasks, state.Table)
	for _, entry := range state.Table.Entries {
		if entry.ID.Kind == workflow.ObligationTechnicalRead && strings.HasPrefix(entry.ID.Subject, subject+"/") {
			issueState.TechnicalReads = append(issueState.TechnicalReads, workflow.WorkPoint(entry.ID))
		}
	}
	// A legacy role row can appear on several tasks. Only the review place named by the
	// table can carry its episode; a row with no live entry is no longer a technical wait.
	for i, row := range issueState.Rows {
		if episode := row.Decision.Deferred.Episode; episode != 0 {
			ref := workflow.WorkPoint{Kind: workflow.ObligationTechnicalRead, Subject: workflow.TechnicalReadSubject(subject, row.Task, row.Place), Episode: episode}
			if !slices.Contains(issueState.TechnicalReads, ref) {
				issueState.Rows[i].Decision.Deferred = workflow.DeferredStuck{}
			}
		}
	}
	state.Issues = []workflow.State{issueState}
	return state, nil
}

// withRounds loads the open review episodes from the obligation table; task records do not store
// them separately.
func withRounds(issue string, tasks []workflow.Task, table composed.Table) []workflow.Task {
	var out []workflow.Task
	for i, t := range tasks {
		subject := workflow.RoundSubject(issue, t.ID)
		round := t.Round
		for _, e := range table.Entries {
			if e.ID.Kind == workflow.ObligationRound && e.ID.Subject == subject && e.ID.Episode > round {
				round = e.ID.Episode
			}
		}
		if round == t.Round {
			continue
		}
		if out == nil {
			out = slices.Clone(tasks)
		}
		out[i].Round = round
	}
	if out == nil {
		return tasks
	}
	return out
}

func (c composedCore) ComposedStep(ctx context.Context, tx pgx.Tx, subject string, state composed.WorkflowState,
	event composed.WorkflowEvent,
) (composed.WorkflowState, []composed.WorkflowEffect, error) {
	switch event.Part {
	case composed.PartWorkflow, composed.PartTable:
	default:
		return composed.WorkflowState{}, nil, fmt.Errorf("unknown composed event part %q", event.Part)
	}
	if event.Part == composed.PartWorkflow && event.Workflow.Kind == workflow.EventReport {
		// The start the step owes on the report it applies reads it where the core read it
		// (appliedRow): the step may clear the row it completes from it (a return to the place the
		// task stands at), so the record holds no completion of it.
		var site workflow.ReportSite
		sited := false
		for _, issue := range state.Issues {
			if issue.Issue == event.Issue {
				site, sited = workflow.ReportSiteOf(issue, event.Workflow.Report)
			}
		}
		keepReport(ctx, event.Issue, event.Workflow.At, event.Workflow.Report, site, sited)
	}
	next, effects := c.step(state, event)
	if err := c.bindOwedIdentities(ctx, tx, subject, state, next, effects); err != nil {
		return composed.WorkflowState{}, nil, err
	}
	if err := c.keepAcceptedRows(ctx, tx, subject, effects); err != nil {
		return composed.WorkflowState{}, nil, err
	}
	return next, effects, nil
}

// SaveAt persists the project table, the issue state, the live projection of each obligation and
// the cancellation of ended points in the same transaction as the effects.
func (c composedCore) SaveAt(ctx context.Context, tx pgx.Tx, subject string, at core.Time, was, next composed.WorkflowState) error {
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return err
	}
	if len(was.Issues) != 1 || len(next.Issues) != 1 {
		return fmt.Errorf("the composed step changed the set of loaded issues")
	}
	before, after := was.Issues[0], next.Issues[0]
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
	for _, entry := range next.Table.Entries {
		if slices.ContainsFunc(was.Table.Entries, func(old composed.Entry) bool { return old.ID == entry.ID }) {
			continue
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
			values ($1,$2,$3,$4,$5,$6,$7)`, Name, project, after.Issue, after.Generation,
			entry.ID.Kind, entry.ID.Subject, entry.ID.Episode); err != nil {
			return fmt.Errorf("record the open obligation's identity: %w", err)
		}
	}
	for _, old := range was.Table.Entries {
		if slices.ContainsFunc(next.Table.Entries, func(entry composed.Entry) bool { return entry.ID == old.ID }) {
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
		// The ended obligation's points that no lane has claimed go with it. A point a lane is
		// running is left to that run, which finds the obligation ended (PointEvent) and finishes
		// its row with nothing done.
		if _, err := tx.Exec(ctx, `delete from outbox where kind = $1 and project = $2 and lease_until is null
			and payload @> jsonb_build_object('core', $3::text, 'obligation', jsonb_build_object('kind', $4::text, 'subject', $5::text, 'episode', $6::bigint))`,
			string(record.OutboxKindCorePoint), project, Name, old.ID.Kind, old.ID.Subject, old.ID.Episode); err != nil {
			return fmt.Errorf("remove ended obligation points: %w", err)
		}
	}
	stored := next
	stored.Issues = nil
	body, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode the composed project state: %w", err)
	}
	if _, err := tx.Exec(ctx, `update core_obligation_tables set state = $3, now = $4 where core = $1 and project = $2`, Name, project, body, at); err != nil {
		return fmt.Errorf("save the composed project state: %w", err)
	}
	return nil
}

func (composedCore) Minted(state composed.WorkflowState) core.EffectID {
	if len(state.Issues) == 1 {
		return state.Issues[0].LastEffect
	}
	return 0
}

func (c composedCore) Spent(event composed.WorkflowEvent, was, next composed.WorkflowState) bool {
	if event.Part == composed.PartWorkflow && len(was.Issues) == 1 && len(next.Issues) == 1 {
		return c.Core.Spent(event.Workflow, was.Issues[0], next.Issues[0])
	}
	return true
}

func (c composedCore) Names(event composed.WorkflowEvent) core.EffectID {
	if event.Part == composed.PartWorkflow {
		return c.Core.Names(event.Workflow)
	}
	return 0
}

func (c composedCore) Effect(effect composed.WorkflowEffect) corerun.Effect {
	switch effect.Part {
	case composed.PartWorkflow:
		return c.Core.Effect(effect.Workflow)
	case composed.PartTable:
		return corerun.Effect{ID: effect.Table.ID, Kind: string(effect.Table.Kind), Auxiliary: true, Carry: true}
	}
	return corerun.Effect{Kind: string(effect.Part), Auxiliary: true, Carry: true}
}

// Carry gives a workflow effect to the core's own carrier (Core.Carry), a stop's notice among them,
// which the outbox publishes as it publishes every notice of the core's; and a table effect to its
// carrier (carryTable).
func (c composedCore) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, effect composed.WorkflowEffect) error {
	switch effect.Part {
	case composed.PartWorkflow:
		if effect.Issue != subject {
			return fmt.Errorf("workflow effect of %s cannot be carried under %s", effect.Issue, subject)
		}
		return c.Core.Carry(ctx, tx, subject, at, effect.Workflow)
	case composed.PartTable:
		project, err := c.project(ctx, tx, subject)
		if err != nil {
			return err
		}
		return c.carryTable(ctx, tx, project, subject, effect.Table)
	}
	return fmt.Errorf("unknown composed effect part %q", effect.Part)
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
		row, err := c.Core.issue(ctx, tx, subject)
		if err != nil {
			return fmt.Errorf("read point issue %s: %w", subject, err)
		}
		if row.Project != project {
			return fmt.Errorf("point issue %s belongs to %s, not %s", subject, row.Project, project)
		}
		// The point is queued whole on the outbox, due at its runner time, on the issue it is a
		// point of: its lane runs it then (record.CorePoint, corerun.Runner.DeliverPoint).
		queued, err := record.NewOutboxRow(subject, record.CorePoint{Core: Name, Project: project, ID: int64(effect.ID), Due: int64(effect.At),
			Obligation: *ref, Point: string(effect.Point)}, time.UnixMilli(int64(effect.At)).UTC())
		if err != nil {
			return fmt.Errorf("queue point %d of %s: %w", effect.ID, subject, err)
		}
		return c.Core.store.Enqueue(ctx, tx, queued)
	case composed.OwnerNotice:
		return c.Core.flow.Enqueue(ctx, tx, subject, record.Notice{Kind: record.CoreObligationOwnerNotice, Claim: claim.Token(effect.To),
			Reason: fmt.Sprintf("Obligation %s %s episode %d remains open after its work point.", ref.Kind, ref.Subject, ref.Episode), Obligation: ref})
	case composed.IssueAlert:
		// R7's alert point: the obligation still open there goes on its issue as a Dispatch message
		// and to the deployment's alert route as one alert, both queued in this transaction, and
		// no agent, the controller included, is told (record.ObligationAlert).
		text := fmt.Sprintf("Obligation %s %s episode %d remains open at its alert point; no agent carries it, "+
			"and it joins the project's outage item if it is still open at its outage point.", ref.Kind, ref.Subject, ref.Episode)
		_, startError, found, err := c.startErrorOf(ctx, tx, project, ref)
		if err != nil {
			return fmt.Errorf("read the alert point's start error: %w", err)
		}
		if found {
			text += " Its start failed: " + strings.TrimSuffix(startError, ".") + "."
		}
		message, alert := record.ObligationAlert(text, *ref)
		if err := c.Core.flow.Enqueue(ctx, tx, subject, message); err != nil {
			return fmt.Errorf("write the alert point of %s %s episode %d on its issue: %w", ref.Kind, ref.Subject, ref.Episode, err)
		}
		return c.Core.flow.Enqueue(ctx, tx, subject, alert)
	case composed.OutageJoin:
		issue, startError, found, err := c.startErrorOf(ctx, tx, project, ref)
		if err != nil {
			return fmt.Errorf("read the outage's exact start failure: %w", err)
		}
		lastError := "no start error is recorded"
		if found {
			lastError = startError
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

// startErrorOf is the issue the live obligation ref opened on, its live projection's (written in
// the apply that opened it, and standing while a point of it applies), and the start error
// recorded against its owed start at that generation (core_start_errors, which the engine writes
// when it refuses or fails the step's start), found false where none is recorded or ref is no step
// obligation.
func (c composedCore) startErrorOf(ctx context.Context, tx pgx.Tx, project string, ref *record.ObligationRef) (string, string, bool, error) {
	var issue string
	var generation int64
	if err := tx.QueryRow(ctx, `select issue, generation from core_live_obligations
		where core = $1 and project = $2 and kind = $3 and subject = $4 and episode = $5`,
		Name, project, ref.Kind, ref.Subject, ref.Episode).Scan(&issue, &generation); err != nil {
		return "", "", false, fmt.Errorf("read the obligation's issue and generation: %w", err)
	}
	if ref.Kind != workflow.ObligationStep {
		return issue, "", false, nil
	}
	reader, ok := c.Core.store.(startFailureReader)
	if !ok {
		return "", "", false, fmt.Errorf("store reader is unavailable")
	}
	text, found, err := reader.StartFailure(ctx, tx, project, issue, generation, ref.Episode)
	if err != nil {
		return "", "", false, err
	}
	return issue, text, found, nil
}

// readProject is the composed state of project, its obligation table. A project no apply has locked
// yet holds no table (LockComposition creates it), and reads as the table that lock would create
// (freshTableState): a read of the state that applies nothing (corerun.Runner.StateIn, which the
// engine's retry of a stuck round reads its reason through, or a debt query) takes no lock and
// writes nothing, and can run before the project's first composed apply.
func (c composedCore) readProject(ctx context.Context, tx pgx.Tx, project string) (composed.WorkflowState, error) {
	var body []byte
	err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2`, Name, project).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, freshTableState, Name, pointKeys(project)).Scan(&body)
	}
	if err != nil {
		return composed.WorkflowState{}, fmt.Errorf("read the obligation table of %s: %w", project, err)
	}
	state, err := decodeProjectState(body)
	if err != nil {
		return composed.WorkflowState{}, fmt.Errorf("decode the composed project state: %w", err)
	}
	return state, nil
}

// decodeProjectState reads body, a project's saved composed state: its obligation table and no
// issue state, as SaveAt writes it. A field that state does not hold is refused, not dropped, so a
// state saved in another shape (the delivery route's Workflow, Delivery, Notices and Publishes)
// never reads as an empty table.
func decodeProjectState(body []byte) (composed.WorkflowState, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var state composed.WorkflowState
	if err := decoder.Decode(&state); err != nil {
		return composed.WorkflowState{}, err
	}
	if len(state.Issues) != 0 {
		return composed.WorkflowState{}, fmt.Errorf("project state contains issue state")
	}
	return state, nil
}

// PointEvent is the event of point p, read under its project's and its issue's locks: the table's
// point event of p's obligation, carrying p's due time as its source time, the time it fell due,
// which the runner stores beside the runner time it applies it at. A point whose obligation the
// project's table holds no more (closed or mooted since the point was asked) answers false: its row
// finishes with nothing done.
func (c composedCore) PointEvent(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error) {
	row, err := c.Core.issue(ctx, tx, p.Issue)
	if err != nil {
		return composed.WorkflowEvent{}, false, err
	}
	if row.Project != p.Project {
		return composed.WorkflowEvent{}, false, fmt.Errorf("point project %s does not own issue %s", p.Project, p.Issue)
	}
	state, err := c.readProject(ctx, tx, p.Project)
	if err != nil {
		return composed.WorkflowEvent{}, false, err
	}
	ref := composed.ID{Kind: p.Kind, Subject: p.Subject, Episode: p.Episode}
	if !slices.ContainsFunc(state.Table.Entries, func(entry composed.Entry) bool { return entry.ID == ref }) {
		return composed.WorkflowEvent{}, false, nil
	}
	return composed.WorkflowTableEvent(composed.PointEvent(p.Due, ref, composed.Point(p.Point))), true, nil
}

// PointOf is the point the outbox row of issue carries (record.CorePoint), as the runner delivers
// it (corerun.Runner.DeliverPoint). A point of another core is refused: this runner applies no
// event of it.
func PointOf(issue string, p record.CorePoint) (corerun.Point, error) {
	if p.Core != Name {
		return corerun.Point{}, fmt.Errorf("point %d of %s is the %s core's, not the %s core's", p.ID, issue, p.Core, Name)
	}
	return corerun.Point{Project: p.Project, Issue: issue, ID: core.EffectID(p.ID), Due: core.Time(p.Due),
		Kind: p.Obligation.Kind, Subject: p.Obligation.Subject, Episode: p.Obligation.Episode, Point: p.Point}, nil
}
