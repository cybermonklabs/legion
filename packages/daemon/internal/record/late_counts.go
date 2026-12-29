package record

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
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

func (s *Postgres) DropLateCount(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `delete from step_late_counts where id = $1`, id); err != nil {
		return fmt.Errorf("drop the late count of %s: %w", id, err)
	}
	return nil
}
