package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type FlowEntry struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Issue       string    `json:"issue"`
	RunID       *int64    `json:"runId"`
	Repo        string    `json:"repo"`
	InFlight    int       `json:"inFlight"`
	Delivered   int       `json:"delivered"`
	TargetHours *string   `json:"targetHours"`
	Limit       *string   `json:"limit"`
	HoldsOn     bool      `json:"holdsOn"`
	Known       bool      `json:"known"`
	Reasons     []string  `json:"reasons"`
	Force       bool      `json:"force"`
	Resume      bool      `json:"resume"`
}

type FlowDecision int

const (
	FlowStart FlowDecision = iota + 1
	FlowResumeStart
	FlowHold
)

func (d FlowDecision) entry(decision FlowEntry) (FlowEntry, error) {
	switch d {
	case FlowStart:
		decision.Kind, decision.Force, decision.Resume = "start", false, false
	case FlowResumeStart:
		decision.Kind, decision.Force, decision.Resume = "start", false, true
	case FlowHold:
		decision.Kind, decision.Force, decision.Resume = "hold", false, false
	default:
		return FlowEntry{}, fmt.Errorf("record the flow decision of %s: no flow decision %d", decision.Issue, d)
	}
	return decision, nil
}

func WriteFlowEntry(ctx context.Context, tx pgx.Tx, project string, kind FlowDecision, decision FlowEntry) (FlowEntry, error) {
	decision, err := kind.entry(decision)
	if err != nil {
		return FlowEntry{}, err
	}
	if decision.Reasons == nil {
		decision.Reasons = []string{}
	}
	err = tx.QueryRow(ctx, `insert into admission_flow_entries
		(project,at,kind,issue,run_id,repo,in_flight,delivered,target_hours,flow_limit,holds_on,known,reasons,force,resume)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) returning id`,
		project, decision.At, decision.Kind, decision.Issue, decision.RunID, decision.Repo, decision.InFlight,
		decision.Delivered, decision.TargetHours, decision.Limit, decision.HoldsOn, decision.Known, decision.Reasons, decision.Force,
		decision.Resume).Scan(&decision.ID)
	if err != nil {
		return FlowEntry{}, fmt.Errorf("record %s of %s at the flow decision: %w", decision.Kind, decision.Issue, err)
	}
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.flowEntries = append(writes.flowEntries, decision)
	}
	return decision, nil
}

func FlowEntriesUnqueued(ctx context.Context) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && len(writes.flowEntries) != 0
}

func TakeFlowEntries(ctx context.Context) []FlowEntry {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	taken := writes.flowEntries
	writes.flowEntries = nil
	return taken
}

func MarkFlowHeld(ctx context.Context, tx pgx.Tx, project, issue, repo string, now time.Time) (bool, error) {
	var since time.Time
	err := tx.QueryRow(ctx, `insert into flow_held as held(project,issue,repo,since)
		values ($1,$2,$3,coalesce((select min(since) from flow_held where project=$1 and repo=$3),$4))
		on conflict (project,issue) do update set repo=excluded.repo,since=excluded.since
		where held.repo<>excluded.repo returning since`, project, issue, repo, now).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mark the flow hold of %s: %w", issue, err)
	}
	return true, nil
}

func ClearFlowHoldsOutside(ctx context.Context, tx pgx.Tx, project string, held []string) error {
	if held == nil {
		held = []string{}
	}
	if _, err := tx.Exec(ctx, `delete from flow_held where project=$1 and not (issue=any($2))`, project, held); err != nil {
		return fmt.Errorf("retire the stale flow holds of %s: %w", project, err)
	}
	return nil
}

func FlowHeldSinceTx(ctx context.Context, tx pgx.Tx, project string) (map[string]time.Time, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select repo,min(since) from flow_held where project=$1 group by repo`, project)
	if err != nil {
		return nil, fmt.Errorf("read the first flow holds of %s: %w", project, err)
	}
	defer rows.Close()
	since := map[string]time.Time{}
	for rows.Next() {
		var repo string
		var at time.Time
		if err := rows.Scan(&repo, &at); err != nil {
			return nil, err
		}
		since[repo] = at
	}
	return since, rows.Err()
}

func FlowEntriesTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]FlowEntry, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id,at,kind,issue,run_id,repo,in_flight,delivered,target_hours,flow_limit,holds_on,known,reasons,force,resume
		from admission_flow_entries where project=$1 and at>$2 and at<=$3 order by id`, project, at.Add(-FlowDeliveryWindow), at)
	if err != nil {
		return nil, fmt.Errorf("read the flow decisions of %s: %w", project, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FlowEntry, error) {
		var e FlowEntry
		err := row.Scan(&e.ID, &e.At, &e.Kind, &e.Issue, &e.RunID, &e.Repo, &e.InFlight, &e.Delivered, &e.TargetHours,
			&e.Limit, &e.HoldsOn, &e.Known, &e.Reasons, &e.Force, &e.Resume)
		return e, err
	})
}
