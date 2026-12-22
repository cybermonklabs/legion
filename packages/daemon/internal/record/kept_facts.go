package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type KeptPullRequestFact struct {
	Project       string
	Repo          string
	Number        int
	Kind          string
	Source        string
	EventID       string
	StreamCreated time.Time
	StreamSeq     uint64
	Fact          []byte
	KeptAt        time.Time
}

// keptFactColumns is the columns of a kept row that KeptPullRequestFact holds, in the order
// scanKeptPullRequestFact reads them.
const keptFactColumns = `project, repo, number, kind, source, event_id, stream_created, stream_seq, fact, kept_at`

// The processed-event mark owns deduplication. This unique key is a guard,
// and the message metadata keeps the same precision as the intake failure record.
func KeepPullRequestFact(ctx context.Context, tx pgx.Tx, f KeptPullRequestFact, message IntakeMessage) error {
	payload := message.Payload
	if payload == nil {
		payload = []byte{}
	}
	if _, err := tx.Exec(ctx, `insert into kept_pull_request_facts (project, repo, number, kind, source, event_id, stream_created, stream_seq, fact, kept_at,
		consumer, subject, stored_at, headers, payload)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) on conflict (project, source, event_id) do nothing`,
		f.Project, f.Repo, f.Number, f.Kind, f.Source, f.EventID, f.StreamCreated, int64(f.StreamSeq), f.Fact, f.KeptAt,
		message.Consumer, []byte(message.Subject), message.StoredAt.Truncate(time.Microsecond), message.Headers, payload); err != nil {
		return fmt.Errorf("keep the %s fact %s/%s of %s#%d: %w", f.Kind, f.Source, f.EventID, f.Repo, f.Number, err)
	}
	return nil
}

// PullRequestRecordingPoint is whether the record holds pull request number under any of names
// (compared without case), and the stream position it was recorded at (SetPullRequestRecordedAt),
// a zero sequence where the row keeps none: a row recorded before kept facts existed, or by a path
// whose position was not known.
func PullRequestRecordingPoint(ctx context.Context, tx pgx.Tx, names []string, number int) (created time.Time, seq uint64, found bool, err error) {
	var at *time.Time
	var position *int64
	err = tx.QueryRow(ctx, `select recorded_stream_created, recorded_stream_seq from pull_requests
		where lower(repo) = any(select lower(n) from unnest($1::text[]) n) and number = $2 limit 1`, names, number).Scan(&at, &position)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, 0, false, nil
	}
	if err != nil {
		return time.Time{}, 0, false, fmt.Errorf("read whether #%d of %v is recorded, and at which stream position: %w", number, names, err)
	}
	if at != nil && position != nil {
		created, seq = *at, uint64(*position)
	}
	return created, seq, true, nil
}

// SetPullRequestRecordedAt writes the stream position pull request number, under any of names, was
// recorded at, on a row that keeps none: it is written once, by the path that records the row.
func SetPullRequestRecordedAt(ctx context.Context, tx pgx.Tx, names []string, number int, created time.Time, seq uint64) error {
	if _, err := tx.Exec(ctx, `update pull_requests set recorded_stream_created = $3, recorded_stream_seq = $4
		where lower(repo) = any(select lower(n) from unnest($1::text[]) n) and number = $2 and recorded_stream_seq is null`,
		names, number, created, int64(seq)); err != nil {
		return fmt.Errorf("write the recording point of #%d of %v: %w", number, names, err)
	}
	return nil
}

// TakeKeptPullRequestFacts deletes and answers the kept facts of pull request number under any of
// names that the project of the issue the record holds it for kept. The delete claims the rows, so
// a deletion of expired facts that runs beside it (DeleteExpiredKeptFacts) waits on their row locks
// and then deletes nothing.
func TakeKeptPullRequestFacts(ctx context.Context, tx pgx.Tx, names []string, number int) ([]KeptPullRequestFact, error) {
	rows, err := tx.Query(ctx, `delete from kept_pull_request_facts k
		where k.number = $2 and lower(k.repo) = any(select lower(n) from unnest($1::text[]) n)
		and k.project in (select i.project from pull_requests p join issues i on i.key = p.issue
			where p.number = $2 and lower(p.repo) = any(select lower(n) from unnest($1::text[]) n))
		returning `+keptFactColumns, names, number)
	if err != nil {
		return nil, fmt.Errorf("take the kept facts of #%d of %v: %w", number, names, err)
	}
	kept, err := pgx.CollectRows(rows, scanKeptPullRequestFact)
	if err != nil {
		return nil, fmt.Errorf("take the kept facts of #%d of %v: %w", number, names, err)
	}
	return kept, nil
}

// KeptFactsExpired says whether project kept any fact at or before before, a fact the next
// deletion pass deletes (DeleteExpiredKeptFacts).
func KeptFactsExpired(ctx context.Context, tx pgx.Tx, project string, before time.Time) (bool, error) {
	var expired bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from kept_pull_request_facts where project = $1 and kept_at <= $2)`, project, before).Scan(&expired); err != nil {
		return false, fmt.Errorf("read whether %s kept a fact at or before %s: %w", project, before.UTC().Format(time.RFC3339Nano), err)
	}
	return expired, nil
}

// DeleteExpiredKeptFacts deletes project's kept facts kept at or before before, the facts of pull
// requests no path recorded within their bound, and answers how many it deleted.
func DeleteExpiredKeptFacts(ctx context.Context, tx pgx.Tx, project string, before time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `delete from kept_pull_request_facts where project = $1 and kept_at <= $2`, project, before)
	if err != nil {
		return 0, fmt.Errorf("delete the kept facts of %s kept at or before %s: %w", project, before.UTC().Format(time.RFC3339Nano), err)
	}
	return tag.RowsAffected(), nil
}

func scanKeptPullRequestFact(row pgx.CollectableRow) (KeptPullRequestFact, error) {
	var f KeptPullRequestFact
	var seq int64
	err := row.Scan(&f.Project, &f.Repo, &f.Number, &f.Kind, &f.Source, &f.EventID, &f.StreamCreated, &seq, &f.Fact, &f.KeptAt)
	f.StreamSeq = uint64(seq)
	return f, err
}
