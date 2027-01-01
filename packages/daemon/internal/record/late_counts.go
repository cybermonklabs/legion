package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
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
	Starts          int64        `json:"starts,omitempty"`
	StartGeneration uint64       `json:"startGeneration,omitempty"`
	StartRead       *LaunchRead  `json:"startRead,omitempty"`
	AwaitRead       *AwaitedEnd  `json:"awaitRead,omitempty"`
	EndRead         *LaunchRead  `json:"endRead,omitempty"`
	StartReadAt     time.Time    `json:"startReadAt,omitzero"`
	EndReadAt       *time.Time   `json:"endReadAt,omitempty"`
	EndBoundary     time.Time    `json:"endBoundary,omitzero"`
}

// NeedsLegacyStepEnd reports whether the predecessor kept a count without its end boundary.
func (c LateCount) NeedsLegacyStepEnd() bool {
	return c.EndBoundary.IsZero() && c.Starts == 0 && c.AwaitRead == nil &&
		c.StartGeneration == 0 && len(c.Awaits) != 0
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
	Span         int    `json:"span"`
	Generation   uint64 `json:"generation"`
	LiveReadOnly bool   `json:"liveReadOnly,omitempty"`
}

func (s *Postgres) KeepLateCount(ctx context.Context, tx pgx.Tx, count LateCount) error {
	if count.Project == "" {
		return fmt.Errorf("keep the late count of %s: it names no project", count.Record.ID)
	}
	encoded, err := json.Marshal(count)
	if err != nil {
		return fmt.Errorf("keep the late count of %s: %w", count.Record.ID, err)
	}
	protected := !count.EndBoundary.IsZero()
	awaits := make([]int64, 0, len(count.Awaits))
	for _, awaited := range count.Awaits {
		if awaited.Generation == 0 || awaited.Generation > math.MaxInt64 {
			return fmt.Errorf("keep the late count of %s: generation %d names no launch", count.Record.ID, awaited.Generation)
		}
		if !protected {
			awaits = append(awaits, int64(awaited.Generation))
		}
	}
	if _, err := tx.Exec(ctx, `insert into step_late_counts (id, project, issue, agent, awaits, count, kept_at)
		values ($1, $2, $3, $4, $5,
			case when $7 then $6::jsonb || jsonb_build_object('keptAt', now()) else $6::jsonb end,
			case when $7 then 'infinity'::timestamptz else now() end)
		on conflict (id) do update set awaits = excluded.awaits,
			count = case when $7 then jsonb_set(excluded.count, '{keptAt}',
				coalesce(step_late_counts.count->'keptAt', to_jsonb(step_late_counts.kept_at))) else excluded.count end,
			kept_at = case when $7 then excluded.kept_at
				else coalesce((step_late_counts.count->>'keptAt')::timestamptz, step_late_counts.kept_at) end`,
		count.Record.ID, count.Project, count.Issue, count.Record.Agent, awaits, encoded, protected); err != nil {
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

// LegacyLateCountEnd reads the original step end still in the outbox for an old pending count.
func LegacyLateCountEnd(ctx context.Context, tx pgx.Tx, count LateCount) (time.Time, bool, error) {
	write := count.Record
	rows, err := tx.Query(ctx, `select distinct payload->>'ended_at' from outbox
		where issue = $1 and kind = 'step_record' and payload->>'ended_at' is not null
		and payload @> jsonb_build_object('id', $2::text, 'agent', $3::text, 'generation', $4::bigint,
			'task', $5::text, 'kind', $6::text, 'step', $7::integer) and project = $8
		limit 2`, count.Issue, write.ID, write.Agent, int64(write.Generation), write.Task, write.Kind, write.Step, count.Project)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the retained end of late count %s: %w", write.ID, err)
	}
	ends, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the retained end of late count %s: %w", write.ID, err)
	}
	if len(ends) != 1 || count.StartedAt.IsZero() {
		return time.Time{}, len(ends) != 0, nil
	}
	end, err := time.Parse(time.RFC3339Nano, ends[0])
	if err != nil || end.Before(count.StartedAt) {
		return time.Time{}, true, nil
	}
	return end, true, nil
}

const legacyAwaitingEnd = `cardinality(awaits) > 0
	and not (count ?| array['endBoundary', 'starts', 'awaitRead', 'startGeneration'])`

const lateCountKeptAt = `coalesce((count->>'keptAt')::timestamptz, kept_at)`

// LegacyLateCounts lists the predecessor's pending rows for recovery beside the event path.
func (s *Postgres) LegacyLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select count from step_late_counts
		where project = $1 and (`+legacyAwaitingEnd+`) order by id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[LateCount])
}

// LegacyStepEndResolution reports what the locked legacy row still needs.
type LegacyStepEndResolution struct {
	Resolved *LateCount
	Pending  bool
	Dropped  bool
	Expiry   time.Time
}

// ResolveLegacyStepEnd installs a proven end, or drops an expired count after
// Dispatch confirms its end is absent and the outbox still has no end.
func (s *Postgres) ResolveLegacyStepEnd(ctx context.Context, tx pgx.Tx, old LateCount, end time.Time) (LegacyStepEndResolution, error) {
	var current LateCount
	var secondsLeftAtRead float64
	err := tx.QueryRow(ctx, `select count, extract(epoch from (`+lateCountKeptAt+` - now()))::float8 + $5
		from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4 for update`,
		old.Project, old.Issue, old.Record.ID, old.Record.Agent, LateCountKept.Seconds()).Scan(&current, &secondsLeftAtRead)
	if errors.Is(err, pgx.ErrNoRows) {
		return LegacyStepEndResolution{}, nil
	}
	if err != nil {
		return LegacyStepEndResolution{}, err
	}
	write, was := current.Record, old.Record
	if current.Project != old.Project || current.Issue != old.Issue ||
		!current.NeedsLegacyStepEnd() || !current.StartedAt.Equal(old.StartedAt) ||
		write.ID != was.ID || write.Task != was.Task || write.Step != was.Step || write.Kind != was.Kind ||
		write.Agent != was.Agent || write.Generation != was.Generation || write.Role != was.Role || write.Type != was.Type ||
		!slices.Equal(current.Awaits, old.Awaits) {
		return LegacyStepEndResolution{}, nil
	}
	if end.IsZero() {
		var retained bool
		end, retained, err = LegacyLateCountEnd(ctx, tx, current)
		switch {
		case err != nil:
			return LegacyStepEndResolution{}, err
		case !retained && secondsLeftAtRead <= 0:
			return LegacyStepEndResolution{Dropped: true}, s.DropLateCount(ctx, tx, current.Record.ID)
		case !retained:
			var secondsLeft float64
			err := tx.QueryRow(ctx, `select extract(epoch from (`+lateCountKeptAt+` - clock_timestamp()))::float8 + $5
				from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4`,
				old.Project, old.Issue, old.Record.ID, old.Record.Agent, LateCountKept.Seconds()).Scan(&secondsLeft)
			if err != nil {
				return LegacyStepEndResolution{}, err
			}
			return LegacyStepEndResolution{Pending: true, Expiry: time.Now().Add(time.Duration(secondsLeft * float64(time.Second)))}, nil
		case end.IsZero():
			return LegacyStepEndResolution{Pending: true}, nil
		}
	}
	current.EndBoundary = end
	return LegacyStepEndResolution{Resolved: &current}, s.KeepLateCount(ctx, tx, current)
}

// KeepAwaitedEndRead preserves a covering authenticated read for the exact end that awaits it.
func KeepAwaitedEndRead(ctx context.Context, tx pgx.Tx, project, issue string, boundary time.Time, key LaunchKey, read LaunchRead) error {
	encodedBoundary, err := boundary.MarshalText()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update step_late_counts set count = jsonb_set(count, '{endRead}', $6::jsonb)
		where project = $1 and issue = $2 and agent = $3 and count->>'endBoundary' = $4
		and (count #>> '{awaitRead,generation}')::bigint = $5 and not (count ? 'endRead')`,
		project, issue, string(key.Claim), string(encodedBoundary), int64(key.Generation), encoded)
	return err
}

func (s *Postgres) DropStaleLateCounts(ctx context.Context, tx pgx.Tx, project string, keepLegacy bool) ([]LateCount, error) {
	rows, err := tx.Query(ctx, `delete from step_late_counts where project = $1
		and `+lateCountKeptAt+` < now() - make_interval(secs => $2)
		and (not $3::boolean or not (`+legacyAwaitingEnd+`)) returning count`,
		project, LateCountKept.Seconds(), keepLegacy)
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
			pending.count ?| array['startRead', 'endRead']
			or (cardinality(pending.awaits) = 0 and pending.count ? 'starts'
				and not (pending.count ?| array['startGeneration', 'awaitRead', 'boundaryAwaits']))
			or exists (
				select 1 from claim_launches launch where launch.claim = pending.agent
				and launch.final is not null and (
					launch.generation = any(pending.awaits)
					or launch.generation = (pending.count #>> '{awaitRead,generation}')::bigint
					or pending.count->'boundaryAwaits' @> jsonb_build_array(jsonb_build_object('generation', launch.generation))
				)
			)
		) order by pending.id collate "C" for update`, project)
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
