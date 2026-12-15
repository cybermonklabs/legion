package record

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// LateCountKept is the minimum age at which a late count may be dropped. On a later count or keep,
// the daemon checks stored final totals first, then drops and reports counts that still lack them.
// Without a later count or keep, no age-based drop runs.
const LateCountKept = 10 * time.Minute

// LateCount is what the end of a run counted where a launch of its agent had ended with no final
// totals kept yet and no read of it, so the end wrote that it does not know its calls: once those
// final totals are kept, the run is counted and its calls written onto the record that ended
// (workflow's CountLateFinal). Issue is the run's issue, and Record the identity of its record:
// the id, task, step, kind, role, type, agent and generation. StartedAt and EndedBy describe the
// end for the log line of each final read it later uses. Spans is each launch of the run as the
// end saw it, with no end where it awaits final totals, and Awaits each such launch: its place in
// Spans and its generation. SetModelWritten says the end wrote the run's set model.
type LateCount struct {
	Project         string       `json:"project"`
	Issue           string       `json:"issue"`
	StartedAt       time.Time    `json:"startedAt"`
	EndedBy         string       `json:"endedBy,omitempty"`
	Record          StepRecord   `json:"record"`
	Spans           []CountSpan  `json:"spans"`
	Awaits          []AwaitedEnd `json:"awaits"`
	SetModelWritten bool         `json:"setModelWritten"`
}

// CountSpan is one launch of a run as its end saw it: the set model, and its totals at the run's
// start and at its end, each nil where not known.
type CountSpan struct {
	SetModel string           `json:"setModel,omitempty"`
	Start    *shimwire.Totals `json:"start,omitempty"`
	End      *shimwire.Totals `json:"end,omitempty"`
}

// AwaitedEnd is a launch whose final totals a late count awaits: its place among the count's
// spans, and its generation.
type AwaitedEnd struct {
	Span       int    `json:"span"`
	Generation uint64 `json:"generation"`
}

// KeepLateCount keeps count, or replaces the one kept under its record's id.
func (s *Postgres) KeepLateCount(ctx context.Context, tx pgx.Tx, count LateCount) error {
	if count.Project == "" {
		return fmt.Errorf("keep the late count of %s: it names no project", count.Record.ID)
	}
	encoded, err := json.Marshal(count)
	if err != nil {
		return fmt.Errorf("keep the late count of %s: %w", count.Record.ID, err)
	}
	awaits := make([]int64, 0, len(count.Awaits))
	for _, awaited := range count.Awaits {
		if awaited.Generation == 0 || awaited.Generation > math.MaxInt64 {
			return fmt.Errorf("keep the late count of %s: generation %d names no launch", count.Record.ID, awaited.Generation)
		}
		awaits = append(awaits, int64(awaited.Generation))
	}
	if _, err := tx.Exec(ctx, `insert into step_late_counts (id, project, issue, agent, awaits, count) values ($1, $2, $3, $4, $5, $6)
		on conflict (id) do update set awaits = excluded.awaits, count = excluded.count`,
		count.Record.ID, count.Project, count.Issue, count.Record.Agent, awaits, encoded); err != nil {
		return fmt.Errorf("keep the late count of %s: %w", count.Record.ID, err)
	}
	return nil
}

// DropStaleLateCounts removes and returns this project's counts past LateCountKept so the caller
// can recover already-kept totals or report the totals still missing. The removal and recovery run
// in the same transaction. Counts of other projects on the shared database are left alone.
func (s *Postgres) DropStaleLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error) {
	rows, err := tx.Query(ctx, `delete from step_late_counts where project = $1 and kept_at < now() - make_interval(secs => $2) returning count`,
		project, LateCountKept.Seconds())
	if err != nil {
		return nil, fmt.Errorf("drop the late counts older than %s: %w", LateCountKept, err)
	}
	defer rows.Close()
	var dropped []LateCount
	for rows.Next() {
		var encoded []byte
		if err := rows.Scan(&encoded); err != nil {
			return nil, fmt.Errorf("read a late count older than %s: %w", LateCountKept, err)
		}
		var count LateCount
		if err := json.Unmarshal(encoded, &count); err != nil {
			return nil, fmt.Errorf("decode a late count older than %s: %w", LateCountKept, err)
		}
		dropped = append(dropped, count)
	}
	return dropped, rows.Err()
}

// LateCountsAwaiting is each late count that awaits the final totals of the launch key, locked
// for the rest of tx.
func (s *Postgres) LateCountsAwaiting(ctx context.Context, tx pgx.Tx, key LaunchKey) ([]LateCount, error) {
	if key.Generation == 0 || key.Generation > math.MaxInt64 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select count from step_late_counts where agent = $1 and $2 = any(awaits) order by id for update`,
		string(key.Claim), int64(key.Generation))
	if err != nil {
		return nil, fmt.Errorf("read the late counts awaiting %s at %d: %w", key.Claim, key.Generation, err)
	}
	defer rows.Close()
	var counts []LateCount
	for rows.Next() {
		var encoded []byte
		if err := rows.Scan(&encoded); err != nil {
			return nil, fmt.Errorf("read a late count awaiting %s at %d: %w", key.Claim, key.Generation, err)
		}
		var count LateCount
		if err := json.Unmarshal(encoded, &count); err != nil {
			return nil, fmt.Errorf("decode a late count awaiting %s at %d: %w", key.Claim, key.Generation, err)
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// PendingLateCounts is every late count of project with at least one awaited final already kept,
// locked for the rest of tx. A boot or a later count pass can then finish a count whose earlier
// count transaction did not commit, without scanning counts that have no new totals.
func (s *Postgres) PendingLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error) {
	rows, err := tx.Query(ctx, `select pending.count from step_late_counts pending
		where pending.project = $1 and exists (
			select 1 from claim_launches launch where launch.claim = pending.agent
			and launch.generation = any(pending.awaits) and launch.final is not null
		) order by pending.id for update`, project)
	if err != nil {
		return nil, fmt.Errorf("read the pending late counts of %s: %w", project, err)
	}
	defer rows.Close()
	var counts []LateCount
	for rows.Next() {
		var encoded []byte
		if err := rows.Scan(&encoded); err != nil {
			return nil, fmt.Errorf("read a pending late count of %s: %w", project, err)
		}
		var count LateCount
		if err := json.Unmarshal(encoded, &count); err != nil {
			return nil, fmt.Errorf("decode a pending late count of %s: %w", project, err)
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// DropLateCount drops the late count kept under the record id.
func (s *Postgres) DropLateCount(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `delete from step_late_counts where id = $1`, id); err != nil {
		return fmt.Errorf("drop the late count of %s: %w", id, err)
	}
	return nil
}
