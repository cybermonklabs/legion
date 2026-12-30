package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const LateCountKept = 10 * time.Minute

type LateCount struct {
	Project         string       `json:"project"`
	Issue           string       `json:"issue"`
	StartedAt       time.Time    `json:"startedAt"`
	EndedBy         string       `json:"endedBy,omitempty"`
	Record          StepRecord   `json:"record"`
	Spans           []CountSpan  `json:"spans"`
	Awaits          []AwaitedEnd `json:"awaits"`
	SetModelWritten bool         `json:"setModelWritten"`
	Starts          int64        `json:"starts,omitempty"`
	StartGeneration uint64       `json:"startGeneration,omitempty"`
	AwaitRead       *AwaitedEnd  `json:"awaitRead,omitempty"`
	StartReadAt     time.Time    `json:"startReadAt,omitzero"`
	EndReadAt       *time.Time   `json:"endReadAt,omitempty"`
	EndBoundary     time.Time    `json:"endBoundary,omitzero"`
}

type lateCountFields LateCount

type lateCountJSON struct {
	*lateCountFields
	Awaits         []AwaitedEnd `json:"awaits"`
	BoundaryAwaits []AwaitedEnd `json:"boundaryAwaits,omitempty"`
}

// MarshalJSON hides boundary-checked awaits from older readers that would use
// a final without checking whether it covers the boundary.
func (c LateCount) MarshalJSON() ([]byte, error) {
	wire := lateCountJSON{lateCountFields: (*lateCountFields)(&c), Awaits: c.Awaits}
	if !c.EndBoundary.IsZero() {
		wire.Awaits, wire.BoundaryAwaits = nil, c.Awaits
	}
	return json.Marshal(wire)
}

func (c *LateCount) UnmarshalJSON(data []byte) error {
	wire := lateCountJSON{lateCountFields: (*lateCountFields)(c)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	c.Awaits = wire.Awaits
	if !c.EndBoundary.IsZero() {
		c.Awaits = wire.BoundaryAwaits
	}
	return nil
}

type CountSpan struct {
	SetModel string           `json:"setModel,omitempty"`
	Start    *shimwire.Totals `json:"start,omitempty"`
	End      *shimwire.Totals `json:"end,omitempty"`
}

type AwaitedEnd struct {
	Span       int    `json:"span"`
	Generation uint64 `json:"generation"`
}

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

func (s *Postgres) LateCountOfRun(ctx context.Context, tx pgx.Tx, project string, ref StepRef, id string, agent claim.Token) (LateCount, bool, error) {
	var encoded []byte
	err := tx.QueryRow(ctx, `select count from step_late_counts where id = $1 and project = $2 and issue = $3 and agent = $4 for update`,
		id, project, ref.Issue(), string(agent)).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return LateCount{}, false, nil
	}
	if err != nil {
		return LateCount{}, false, fmt.Errorf("read the late count of %s: %w", ref.describe(), err)
	}
	var count LateCount
	if err := json.Unmarshal(encoded, &count); err != nil {
		return LateCount{}, false, fmt.Errorf("decode the late count of %s: %w", ref.describe(), err)
	}
	write := count.Record
	matches := count.Project == project && count.Issue == ref.Issue() && write.ID == id && write.Agent == string(agent) &&
		count.Starts == ref.Starts() && write.Generation == ref.Generation() &&
		write.Task == ref.Task().String() && write.Kind == ref.Kind() && write.Step == ref.Position()
	return count, matches, nil
}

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

func (s *Postgres) PendingLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select pending.count from step_late_counts pending
		where pending.project = $1 and (
			(cardinality(pending.awaits) = 0 and pending.count ? 'starts'
				and not (pending.count ?| array['startGeneration', 'awaitRead']))
			or exists (
				select 1 from claim_launches launch where launch.claim = pending.agent
				and launch.generation = any(pending.awaits) and launch.final is not null
			)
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

func (s *Postgres) DropLateCount(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `delete from step_late_counts where id = $1`, id); err != nil {
		return fmt.Errorf("drop the late count of %s: %w", id, err)
	}
	return nil
}
