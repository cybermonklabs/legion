package corerun

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const outageProjection = "outage-carriers"

// projectOutage joins the workflow table's item and notice carrier failures before the outbox
// calls Dispatch. Dispatch will not accept a join to a second item until the first has ended.
type projectOutage struct {
	Item     int64          `json:"item"`
	Workflow int64          `json:"workflow"`
	Carriers map[int64]bool `json:"carriers,omitempty"`
}

type queueOutage func(context.Context, pgx.Tx, string, record.OutboxPayload) error

// CarryWorkflowOutage keeps the workflow's wire IDs when no carrier outage is open. When a
// carrier opened the shared item first, its ID is also the workflow join's destination.
func CarryWorkflowOutage(ctx context.Context, tx pgx.Tx, issue string, write record.CoreOutage, queue queueOutage) error {
	state, err := lockProjectOutage(ctx, tx, write.Project)
	if err != nil {
		return err
	}
	switch write.Action {
	case "join":
		state.Workflow = write.Item
		if state.Item == 0 {
			state.Item = write.Item
		}
		write.Item = state.Item
	case "end":
		if state.Workflow != write.Item {
			// An end queued by the old runner may predate this projection.
			return queue(ctx, tx, issue, write)
		}
		state.Workflow = 0
		if len(state.Carriers) != 0 {
			return saveProjectOutage(ctx, tx, write.Project, state)
		}
		write.Item, state.Item = state.Item, 0
	}
	if err := saveProjectOutage(ctx, tx, write.Project, state); err != nil {
		return err
	}
	return queue(ctx, tx, issue, write)
}

// CarryNoticeOutage records one failed or recovered carrier operation. The caller commits the
// change with the notice transition. A repeated failure adds nothing, and a recovery ends the
// outage only when neither the workflow nor any notice carrier still needs it.
func CarryNoticeOutage(ctx context.Context, tx pgx.Tx, project, issue string, row int64, carrier, reason string, failed bool, queue queueOutage) error {
	// The row is the stable source ID. Reserve the upper namespace for the carrier's join and end
	// operation keys so neither can alias a workflow effect or another carrier of this row.
	const carrierNamespace = int64(1 << 62)
	if row <= 0 || row >= carrierNamespace/4 {
		return fmt.Errorf("outage carrier has an invalid notice row %d", row)
	}
	key := carrierNamespace + 4*row
	switch carrier {
	case "issue":
	case "alert":
		key += 2
	default:
		return fmt.Errorf("unknown notice outage carrier %q", carrier)
	}
	state, err := lockProjectOutage(ctx, tx, project)
	if err != nil {
		return err
	}
	if state.Carriers[key] == failed {
		return nil
	}
	write := record.CoreOutage{Project: project}
	if failed {
		if state.Item == 0 {
			state.Item = key
		}
		if state.Carriers == nil {
			state.Carriers = make(map[int64]bool)
		}
		state.Carriers[key] = true
		write.Item, write.Effect, write.Action = state.Item, key, "join"
		write.Obligation = &record.ObligationRef{Kind: "notice-" + carrier, Subject: issue, Episode: row}
		write.LastError = reason
	} else {
		delete(state.Carriers, key)
		if state.Workflow == 0 && len(state.Carriers) == 0 {
			write.Item, write.Effect, write.Action = state.Item, key+1, "end"
			state.Item = 0
		}
	}
	if err := saveProjectOutage(ctx, tx, project, state); err != nil {
		return err
	}
	if write.Action == "" {
		return nil
	}
	return queue(ctx, tx, issue, write)
}

func lockProjectOutage(ctx context.Context, tx pgx.Tx, project string) (projectOutage, error) {
	// The first new daemon can join an already-open workflow item without changing its identity.
	if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state)
		select $1, $2, jsonb_build_object('item', item, 'workflow', item)
		from (select coalesce((select (state->'Table'->>'Outage')::bigint
			from core_obligation_tables where core = 'workflow' and project = $2), 0) as item) s
		on conflict (core, project) do nothing`, outageProjection, project); err != nil {
		return projectOutage{}, fmt.Errorf("initialize project outage output: %w", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2 for update`,
		outageProjection, project).Scan(&raw); err != nil {
		return projectOutage{}, fmt.Errorf("lock project outage output: %w", err)
	}
	var state projectOutage
	if err := json.Unmarshal(raw, &state); err != nil {
		return projectOutage{}, fmt.Errorf("decode project outage output: %w", err)
	}
	return state, nil
}

func saveProjectOutage(ctx context.Context, tx pgx.Tx, project string, state projectOutage) error {
	body, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update core_obligation_tables set state = $3 where core = $1 and project = $2`,
		outageProjection, project, body)
	return err
}
