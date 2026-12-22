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

// composedCore adapts the owner's composed workflow step. Each issue's obligation table is locked
// and stored once per issue (core_issue_tables), beside the project's one outage row
// (core_obligation_tables), which an apply locks only where its step may read or write it
// (composed.NeedsOutage). step is that composed step (stepWorkflow, or RunnerUnder's under its
// limits); its output's owed identities are bound (bindOwedIdentities) whatever step produced it.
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

// IssueTable is the saved state of one issue's obligation table (core_issue_tables.state): the
// issue's part of composed.Table, its entries, its Highest rows and the counter its effects take
// their ids from, without the project's outage row, which core_obligation_tables keeps.
type IssueTable struct {
	Entries    []composed.Entry
	Highest    []composed.Highest
	LastEffect core.EffectID
}

// LockComposition takes the project barrier and then the obligation table of subject, an issue,
// before the runner locks the subject, and answers the runner time of the table's last apply. The
// barrier is the fact's own where the apply runs in a fact or in the runner's own transaction
// (treelock.Ensure); a transaction store.TransactScoped did not open is refused
// (treelock.ErrNotRunner), so no apply of the core skips the pool's fact gate. A project with no
// outage row gets the empty row; an issue with no table gets an empty one whose counter starts at
// the outage row's, which store migration 20261222034841_core_issue_tables started at the project
// table's LastEffect, so the issue's effects take ids above every id the project table minted
// before the split.
//
// The outage row is the last lock an apply takes (ComposedStep), and SELECT ... FOR NO KEY
// UPDATE, so the foreign keys of an issue table's and a live obligation's insert, which hold the
// row FOR KEY SHARE, never wait on it.
func (c composedCore) LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return 0, fmt.Errorf("take the project barrier for the composed fact: %w", err)
	}
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return 0, err
	}
	empty, err := json.Marshal(composed.OutageRow{})
	if err != nil {
		return 0, fmt.Errorf("encode the empty outage row: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ($1, $2, $3)
		on conflict (core, project) do nothing`, Name, project, empty); err != nil {
		return 0, fmt.Errorf("create the outage row of %s: %w", project, err)
	}
	var now core.Time
	lock := func() error {
		return tx.QueryRow(ctx, `select now from core_issue_tables where core = $1 and project = $2 and issue = $3 for update`,
			Name, project, subject).Scan(&now)
	}
	err = lock()
	if errors.Is(err, pgx.ErrNoRows) {
		if err := createIssueTable(ctx, tx, project, subject); err != nil {
			return 0, err
		}
		err = lock()
	}
	if err != nil {
		return 0, fmt.Errorf("lock the obligation table of %s: %w", subject, err)
	}
	return now, nil
}

// createIssueTable creates the empty obligation table of issue, its counter at the outage row's of
// project, unless another transaction created it first.
func createIssueTable(ctx context.Context, tx pgx.Tx, project, issue string) error {
	outage, err := readOutage(ctx, tx, project, false)
	if err != nil {
		return err
	}
	body, err := json.Marshal(IssueTable{LastEffect: outage.LastEffect})
	if err != nil {
		return fmt.Errorf("encode the new obligation table of %s: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, `insert into core_issue_tables (core, project, issue, state) values ($1, $2, $3, $4)
		on conflict (core, project, issue) do nothing`, Name, project, issue, body); err != nil {
		return fmt.Errorf("create the obligation table of %s: %w", issue, err)
	}
	return nil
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

// Load reads subject's obligation table, which LockComposition locked, beside the project's outage
// row, which it reads without a lock: a step that may read or write that row reads it again under
// its lock first (ComposedStep), a step that may not leaves it as it is (composed.NeedsOutage), and
// SaveAt writes the row only where the step changed it.
func (c composedCore) Load(ctx context.Context, tx pgx.Tx, subject string, event composed.WorkflowEvent,
	kept corerun.Kept[composed.WorkflowEffect],
) (composed.WorkflowState, error) {
	project, err := c.project(ctx, tx, subject)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	table, found, err := readIssueTable(ctx, tx, project, subject)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	if !found {
		return composed.WorkflowState{}, fmt.Errorf("%s has no obligation table: the apply did not lock its composition", subject)
	}
	outage, err := readOutage(ctx, tx, project, false)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	state := composed.WorkflowState{Table: composed.Table{Entries: table.Entries, Highest: table.Highest, LastEffect: table.LastEffect,
		Outage: outage}}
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
	}
	issueState, err := c.Core.Load(ctx, tx, subject, workflowEvent, workflowKept)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	state.Issues = []workflow.State{issueState}
	return state, nil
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
	if composed.NeedsOutage(state, event) {
		project, err := c.project(ctx, tx, subject)
		if err != nil {
			return composed.WorkflowState{}, nil, err
		}
		if state.Table.Outage, err = readOutage(ctx, tx, project, true); err != nil {
			return composed.WorkflowState{}, nil, err
		}
	}
	next, effects := c.step(state, event)
	if err := c.bindOwedIdentities(ctx, tx, subject, state, next, effects); err != nil {
		return composed.WorkflowState{}, nil, err
	}
	return next, effects, nil
}

// SaveAt persists the issue's obligation table and its time, the project's outage row where the
// step changed it, the issue state, the live projection of each obligation and the cancellation of
// ended points in the same transaction as the effects. Every entry of the issue's table is an
// obligation of the issue (its subject before the first "/"): the core of an issue opens only its
// own, and no step moves one, so one of another issue would be saved where no apply of its own
// issue reads it, and is refused.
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
	for _, entry := range next.Table.Entries {
		if issue := issueOf(entry.ID.Subject); issue != subject {
			return fmt.Errorf("the obligation %s/%s episode %d of %s cannot be kept in the obligation table of %s",
				entry.ID.Kind, entry.ID.Subject, entry.ID.Episode, issue, subject)
		}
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
	body, err := json.Marshal(IssueTable{Entries: next.Table.Entries, Highest: next.Table.Highest, LastEffect: next.Table.LastEffect})
	if err != nil {
		return fmt.Errorf("encode the obligation table of %s: %w", subject, err)
	}
	saved, err := tx.Exec(ctx, `update core_issue_tables set state = $4, now = $5 where core = $1 and project = $2 and issue = $3`,
		Name, project, subject, body, at)
	if err != nil {
		return fmt.Errorf("save the obligation table of %s: %w", subject, err)
	}
	if saved.RowsAffected() != 1 {
		return fmt.Errorf("save the obligation table of %s: the apply holds no table of it", subject)
	}
	if sameOutage(was.Table.Outage, next.Table.Outage) {
		return nil
	}
	if body, err = json.Marshal(next.Table.Outage); err != nil {
		return fmt.Errorf("encode the outage row of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `update core_obligation_tables set state = $3 where core = $1 and project = $2`, Name, project, body); err != nil {
		return fmt.Errorf("save the outage row of %s: %w", project, err)
	}
	return nil
}

// issueOf is the issue of an obligation's subject: the subject before its first "/".
func issueOf(subject string) string {
	issue, _, _ := strings.Cut(subject, "/")
	return issue
}

// sameOutage says whether a and b are the same outage row, an empty Members list equal to none.
func sameOutage(a, b composed.OutageRow) bool {
	return a.Item == b.Item && a.LastItem == b.LastItem && slices.Equal(a.Members, b.Members) && a.LastEffect == b.LastEffect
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
		startError, found, err := c.startErrorOf(ctx, tx, project, subject, ref)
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
		startError, found, err := c.startErrorOf(ctx, tx, project, subject, ref)
		if err != nil {
			return fmt.Errorf("read the outage's exact start failure: %w", err)
		}
		lastError := "no start error is recorded"
		if found {
			lastError = startError
		}
		if _, err := tx.Exec(ctx, `insert into core_outage_origins (core, project, item, issue)
			values ($1,$2,$3,$4) on conflict (core, project, item) do nothing`, Name, project, effect.Item, subject); err != nil {
			return fmt.Errorf("record the outage's origin: %w", err)
		}
		return c.Core.flow.Enqueue(ctx, tx, subject, record.CoreOutage{Project: project, Action: "join", Item: effect.Item,
			Effect: int64(effect.ID), Obligation: ref, LastError: lastError})
	case composed.OutageEnd:
		// The end goes on the issue whose obligation opened the item (core_outage_origins), so one
		// lane carries the item's join and its end in order. That issue may be another tree's than
		// the issue whose close ended the item: the outage item is the project's.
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

// startErrorOf reads the error for this issue's exact obligation and generation.
// A non-step obligation has no recorded step start error.
func (c composedCore) startErrorOf(ctx context.Context, tx pgx.Tx, project, issue string, ref *record.ObligationRef) (string, bool, error) {
	var generation int64
	if err := tx.QueryRow(ctx, `select generation from core_live_obligations
		where core = $1 and project = $2 and issue = $3 and kind = $4 and subject = $5 and episode = $6`,
		Name, project, issue, ref.Kind, ref.Subject, ref.Episode).Scan(&generation); err != nil {
		return "", false, fmt.Errorf("read the obligation's issue and generation: %w", err)
	}
	if ref.Kind != workflow.ObligationStep {
		return "", false, nil
	}
	reader, ok := c.Core.store.(startFailureReader)
	if !ok {
		return "", false, fmt.Errorf("store reader is unavailable")
	}
	return reader.StartFailure(ctx, tx, project, issue, generation, ref.Episode)
}

// readIssueTable is the obligation table of issue of project (core_issue_tables), as SaveAt writes
// it, and false where the issue has none.
func readIssueTable(ctx context.Context, tx pgx.Tx, project, issue string) (IssueTable, bool, error) {
	var body []byte
	err := tx.QueryRow(ctx, `select state from core_issue_tables where core = $1 and project = $2 and issue = $3`,
		Name, project, issue).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return IssueTable{}, false, nil
	}
	if err != nil {
		return IssueTable{}, false, fmt.Errorf("read the obligation table of %s: %w", issue, err)
	}
	var table IssueTable
	if err := decodeRow(body, &table); err != nil {
		return IssueTable{}, false, fmt.Errorf("decode the obligation table of %s: %w", issue, err)
	}
	return table, true, nil
}

// readOutage is the outage row of project (core_obligation_tables), as SaveAt writes it; lock takes
// the row FOR NO KEY UPDATE, until the apply's transaction ends.
func readOutage(ctx context.Context, tx pgx.Tx, project string, lock bool) (composed.OutageRow, error) {
	query := `select state from core_obligation_tables where core = $1 and project = $2`
	if lock {
		query += ` for no key update`
	}
	var body []byte
	if err := tx.QueryRow(ctx, query, Name, project).Scan(&body); err != nil {
		return composed.OutageRow{}, fmt.Errorf("read the outage row of %s: %w", project, err)
	}
	var row composed.OutageRow
	if err := decodeRow(body, &row); err != nil {
		return composed.OutageRow{}, fmt.Errorf("decode the outage row of %s: %w", project, err)
	}
	return row, nil
}

// decodeRow reads body, a row's saved state, into v. A field v does not hold is refused, not
// dropped, so a row saved in another shape (the project table of the release before the split per
// issue, its Table and Issues, among them) never reads as an empty table or an outage row with no
// item open.
func decodeRow(body []byte, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(v)
}

// PointEvent is the event of point p, read under the lock of its issue's obligation table: the
// table's point event of p's obligation, carrying p's due time as its source time, the time it fell
// due, which the runner stores beside the runner time it applies it at. A point whose obligation
// the issue's table holds no more (closed or mooted since the point was asked) answers false: its
// row finishes with nothing done. A point of an obligation of another issue than the one its row is
// queued on is refused: its issue's table is not the one locked.
func (c composedCore) PointEvent(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error) {
	row, err := c.Core.issue(ctx, tx, p.Issue)
	if err != nil {
		return composed.WorkflowEvent{}, false, err
	}
	if row.Project != p.Project {
		return composed.WorkflowEvent{}, false, fmt.Errorf("point project %s does not own issue %s", p.Project, p.Issue)
	}
	if issue := issueOf(p.Subject); issue != p.Issue {
		return composed.WorkflowEvent{}, false, fmt.Errorf("point %s of %s/%s episode %d is an obligation of %s, queued on %s",
			p.Point, p.Kind, p.Subject, p.Episode, issue, p.Issue)
	}
	table, _, err := readIssueTable(ctx, tx, p.Project, p.Issue)
	if err != nil {
		return composed.WorkflowEvent{}, false, err
	}
	ref := composed.ID{Kind: p.Kind, Subject: p.Subject, Episode: p.Episode}
	if !slices.ContainsFunc(table.Entries, func(entry composed.Entry) bool { return entry.ID == ref }) {
		return composed.WorkflowEvent{}, false, nil
	}
	var owns bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from core_live_obligations
		where core = $1 and project = $2 and issue = $3 and kind = $4 and subject = $5 and episode = $6)`,
		Name, p.Project, p.Issue, ref.Kind, ref.Subject, ref.Episode).Scan(&owns); err != nil {
		return composed.WorkflowEvent{}, false, fmt.Errorf("read the live obligation's owner: %w", err)
	}
	if !owns {
		return composed.WorkflowEvent{}, false, fmt.Errorf("point issue %s does not own the live obligation %s %s episode %d", p.Issue, ref.Kind, ref.Subject, ref.Episode)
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
