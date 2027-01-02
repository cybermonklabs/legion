package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type KeptPullRequestFact struct {
	ID            int64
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

const keptFactColumns = `id, project, repo, number, kind, source, event_id, stream_created, stream_seq, fact, kept_at`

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

func scanKeptPullRequestFact(row pgx.CollectableRow) (KeptPullRequestFact, error) {
	var f KeptPullRequestFact
	var seq int64
	err := row.Scan(&f.ID, &f.Project, &f.Repo, &f.Number, &f.Kind, &f.Source, &f.EventID, &f.StreamCreated, &seq, &f.Fact, &f.KeptAt)
	f.StreamSeq = uint64(seq)
	return f, err
}
