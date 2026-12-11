package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var outboxSeriesStates = []string{"due", "leased", "backoff", "held", "awaiting_pod"}

// registerWorkflowSeries adds database snapshots to the daemon's shared sampler.
func registerWorkflowSeries(s *seriesSampler, st *store.Store, records record.Store, project, projectToken string, steps []record.DesignStep, reg *metrics.Registry, clock func() time.Time) {
	s.add("outbox", 15*time.Second, func(ctx context.Context) error {
		return sampleOutbox(ctx, st.Pool(), project, reg, clock().UTC())
	})
	s.add("stranded", 60*time.Second, func(ctx context.Context) error {
		return sampleStranded(ctx, st, records, project, projectToken, steps, reg, clock().UTC())
	})
}

type outboxSeriesRow struct {
	kind, state string
	count int
	oldest, stateAt *time.Time
}

func sampleOutbox(ctx context.Context, pool *store.Pool, project string, reg *metrics.Registry, now time.Time) error {
	var result []outboxSeriesRow
	err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select kind, state, count(*), min(next_at) filter (where eligible), min(state_at)
			from (select kind, next_at, state_at,
				(next_at <= $2 and (lease_until is null or lease_until <= $2) and (`+record.OutboxPauseFreeSQL()+`)) as eligible, case
				when lease_until > $2 then 'leased'
				when not (`+record.OutboxPauseFreeSQL()+`) then 'held'
				when awaits_pod_since is not null then 'awaiting_pod'
				when next_at > $2 then 'backoff'
				else 'due' end as state
				from outbox where split_part(issue, '-', 1) = $1) classified
			group by kind, state`, project, now)
		if err != nil { return err }
		defer rows.Close()
		for rows.Next() {
			var row outboxSeriesRow
			if err := rows.Scan(&row.kind, &row.state, &row.count, &row.oldest, &row.stateAt); err != nil { return err }
			result = append(result, row)
		}
		return rows.Err()
	})
	if err != nil { return fmt.Errorf("read outbox series: %w", err) }
	for _, kind := range record.OutboxKinds() {
		for _, state := range outboxSeriesStates { reg.OutboxRows(string(kind), state, 0) }
		reg.OutboxOldest(string(kind), 0)
	}
	oldest := make(map[string]time.Time)
	var stateAt time.Time
	for _, row := range result {
		reg.OutboxRows(row.kind, row.state, row.count)
		if row.oldest != nil && (oldest[row.kind].IsZero() || row.oldest.Before(oldest[row.kind])) { oldest[row.kind] = *row.oldest }
		if row.stateAt != nil && (stateAt.IsZero() || row.stateAt.Before(stateAt)) { stateAt = *row.stateAt }
	}
	for kind, at := range oldest { reg.OutboxOldest(kind, max(now.Sub(at), 0)) }
	if stateAt.IsZero() { reg.StateLag(0) } else { reg.StateLag(max(now.Sub(stateAt), 0)) }
	return nil
}

func sampleStranded(ctx context.Context, st *store.Store, records record.Store, project, projectToken string, steps []record.DesignStep, reg *metrics.Registry, now time.Time) error {
	type key struct { why, phase string }
	counts := make(map[key]int)
	err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		claims, err := st.EveryClaimOfProjectTx(ctx, tx, projectToken)
		if err != nil { return err }
		wakes, err := strandedReleaseWakes(ctx, st, tx, projectToken, claims, now)
		if err != nil { return err }
		stranded, err := workflow.Stranded(ctx, tx, records, project, steps, claims, wakes, now)
		if err != nil { return err }
		seen := make(map[string]map[key]bool)
		for _, c := range stranded {
			issue, err := records.Issue(ctx, tx, c.Issue)
			if err != nil { return err }
			if issue == nil { continue }
			why := "phase_worker"
			switch {
			case c.Released(): why = "released_wake"
			case c.SuspendedBy.Holds(): why = "held"
			case c.Role == claim.RoleArchitect: why = "admission"
			}
			k := key{why, string(issue.Phase)}
			if seen[c.Issue] == nil { seen[c.Issue] = make(map[key]bool) }
			if !seen[c.Issue][k] { counts[k]++; seen[c.Issue][k] = true }
		}
		return nil
	})
	if err != nil { return fmt.Errorf("read stranded series: %w", err) }
	for _, p := range phase.All {
		for _, why := range []string{"phase_worker", "admission", "released_wake", "held"} { reg.IssueStranded(why, string(p), counts[key{why, string(p)}]) }
	}
	return nil
}
