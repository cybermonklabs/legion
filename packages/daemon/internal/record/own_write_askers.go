package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// OwnWriteAsker is who asked for a route's own status write (api's setDispatchStatus), a row of
// own_write_askers: the issue, the sequence of the reading the write is fenced on (ReadingSeq),
// the status it writes, who asked (RequesterPerson, claim.RoleController or claim.RoleArchitect)
// and Person, the person who asked through the operator's grant, empty for every other asker.
// Dispatch records the write as the daemon's, so the route records the row before the write, and
// the issue's first fact past the reading takes it (intake's ApplyFact): the write's event or the
// route's own fact at the same sequence, whichever applies first.
type OwnWriteAsker struct {
	Issue      string
	ReadingSeq int64
	Status     string
	Requester  claim.Role
	Person     string
}

const ownWriteAskerColumns = `issue, reading_seq, status, requester, person`

func (s *Postgres) RecordOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker, finished time.Duration) (bool, error) {
	switch {
	case asker.Issue == "":
		return false, errors.New("record the asker of a status write: it names the issue written")
	case asker.ReadingSeq < 1:
		return false, fmt.Errorf("record the asker of the status write of %s: sequence %d is no reading to fence on", asker.Issue, asker.ReadingSeq)
	}
	tag, err := tx.Exec(ctx, `insert into own_write_askers (`+ownWriteAskerColumns+`) values ($1, $2, $3, $4, $5)
		on conflict (issue, reading_seq) do update set status = excluded.status, requester = excluded.requester, person = excluded.person,
			recorded_at = excluded.recorded_at
		where own_write_askers.recorded_at < now() - make_interval(secs => $6)`,
		asker.Issue, asker.ReadingSeq, asker.Status, string(asker.Requester), asker.Person, finished.Seconds())
	if err != nil {
		return false, fmt.Errorf("record the asker of the status write of %s at sequence %d: %w", asker.Issue, asker.ReadingSeq, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) DropOwnWriteAsker(ctx context.Context, tx pgx.Tx, issue string, readingSeq int64) error {
	if _, err := tx.Exec(ctx, `delete from own_write_askers where issue = $1 and reading_seq = $2`, issue, readingSeq); err != nil {
		return fmt.Errorf("drop the asker of the status write of %s at sequence %d: %w", issue, readingSeq, err)
	}
	return nil
}

func (s *Postgres) TakeOwnWriteAsker(ctx context.Context, tx pgx.Tx, issue string, seq int64) (*OwnWriteAsker, error) {
	var asker OwnWriteAsker
	var requester string
	err := tx.QueryRow(ctx, `with taken as (delete from own_write_askers where issue = $1 and reading_seq < $2 returning `+ownWriteAskerColumns+`)
		select `+ownWriteAskerColumns+` from taken order by reading_seq desc limit 1`, issue, seq).
		Scan(&asker.Issue, &asker.ReadingSeq, &asker.Status, &requester, &asker.Person)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("take the asker of a status write of %s below sequence %d: %w", issue, seq, err)
	}
	asker.Requester = claim.Role(requester)
	return &asker, nil
}
