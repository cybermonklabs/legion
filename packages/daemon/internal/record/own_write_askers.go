package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// OwnWriteAsker is one status write the daemon makes in Dispatch fenced on a reading, a row of
// own_write_askers, with who asked for it: the issue, the sequence of the reading the write is
// fenced on (ReadingSeq), the status it writes, who asked (RequesterPerson, claim.RoleController
// or claim.RoleArchitect, and "" for the daemon's own write, which no caller asked for), Person,
// the person who asked through the operator's grant, empty for every other asker, Operation, the
// write's identity: the Idempotency-Key a write a caller asked for is sent under (api's
// sendOwnWrite), or the identity of the daemon's own writer (the outbox's row, an acceptance's
// request), and LandedSeq, the sequence of the write's last event on the issue as Dispatch answered
// the write, 0 until then. Only a write sent through api's sendOwnWrite keeps it, once Dispatch
// answers that the write landed (landOwnWrite, LandOwnWriteAsker): the routes' writes and an
// acceptance's write back. The outbox's writes and an acceptance's request never keep it, and no
// reader reads it on their rows, which name no asker. Dispatch
// records every such write as the daemon's, so its writer records the row before the write goes,
// and a real event of the issue past the reading takes it (intake's ApplyFact): the write's own
// event, or the route's own fact at its sequence.
type OwnWriteAsker struct {
	Issue      string
	ReadingSeq int64
	Status     string
	Requester  claim.Role
	Person     string
	Operation  string
	LandedSeq  int64
}

// SameWrite says whether other is the write asker is: the same status at the same reading of the
// same issue, asked by the same asker. A write a caller asked for is the same write whatever its
// operation, since a route asking again for it sends it under the key the row holds and Dispatch's
// keyed layer settles the two as one; the daemon's own write, which no caller asked for, is only its
// own writer's (Operation), since two such writers send requests of their own.
func (asker OwnWriteAsker) SameWrite(other OwnWriteAsker) bool {
	return asker.Issue == other.Issue && asker.ReadingSeq == other.ReadingSeq && asker.Status == other.Status &&
		asker.Requester == other.Requester && asker.Person == other.Person &&
		(asker.Requester != "" || asker.Operation == other.Operation)
}

// Fence is the message the daemon posts on asker's issue to end any chance that asker's write lands
// later, once one of the daemon's own status writes of the issue is due at that same reading while
// asker's write has not settled: Dispatch refuses a write fenced on a sequence after which any event
// came, so a write that has not landed by the message never lands. A write that landed before the
// message stands, and its event takes asker's row.
func (asker OwnWriteAsker) Fence() string {
	who := "itself"
	switch {
	case asker.Person != "":
		who = asker.Person
	case asker.Requester != "":
		who = "the " + string(asker.Requester)
	}
	return fmt.Sprintf("The daemon's write of %s to %s at sequence %d for %s had not settled when another write of its status was due: "+
		"this message ends any chance that it lands later, and one that landed before it stands.", asker.Issue, asker.Status, asker.ReadingSeq, who)
}

// ownWriteAskerColumns are the columns a row is read by, and ownWriteAskerInserted those a write's
// writer records, before any landed sequence is known.
const (
	ownWriteAskerColumns  = `issue, reading_seq, status, requester, person, operation, landed_seq`
	ownWriteAskerInserted = `issue, reading_seq, status, requester, person, operation`
)

func (s *Postgres) RecordOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker) (OwnWriteAsker, bool, error) {
	switch {
	case asker.Issue == "":
		return OwnWriteAsker{}, false, errors.New("record the asker of a status write: it names the issue written")
	case asker.ReadingSeq < 1:
		return OwnWriteAsker{}, false, fmt.Errorf("record the asker of the status write of %s: sequence %d is no reading to fence on", asker.Issue, asker.ReadingSeq)
	case asker.Operation == "":
		return OwnWriteAsker{}, false, fmt.Errorf("record the asker of the status write of %s at sequence %d: it names no operation", asker.Issue, asker.ReadingSeq)
	}
	// The insert, and where a row holds the reading, a read of that row in a statement of its own.
	// An insert that meets a row another transaction has not committed waits for that transaction,
	// and yields to the row that holds the reading once it ends; a read in the insert's own
	// statement would read the rows as they stood when the insert began, before that commit, which
	// can be no row, or a row deleted since. The read after the insert begins once the insert has
	// ended (read committed), so it reads the row that holds the reading then, or none where that row
	// has been deleted since, and the insert is made again.
	scan := func(row pgx.Row) (OwnWriteAsker, error) {
		var held OwnWriteAsker
		var requester string
		err := row.Scan(&held.Issue, &held.ReadingSeq, &held.Status, &requester, &held.Person, &held.Operation, &held.LandedSeq)
		held.Requester = claim.Role(requester)
		return held, err
	}
	for {
		held, err := scan(tx.QueryRow(ctx, `insert into own_write_askers (`+ownWriteAskerInserted+`) values ($1, $2, $3, $4, $5, $6)
			on conflict (issue, reading_seq) do nothing returning `+ownWriteAskerColumns,
			asker.Issue, asker.ReadingSeq, asker.Status, string(asker.Requester), asker.Person, asker.Operation))
		if err == nil {
			return held, true, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			held, err = scan(tx.QueryRow(ctx, `select `+ownWriteAskerColumns+` from own_write_askers where issue = $1 and reading_seq = $2`,
				asker.Issue, asker.ReadingSeq))
			if err == nil {
				return held, false, nil
			}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return OwnWriteAsker{}, false, fmt.Errorf("record the asker of the status write of %s at sequence %d: %w", asker.Issue, asker.ReadingSeq, err)
		}
	}
}

func (s *Postgres) DropOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker) error {
	if _, err := tx.Exec(ctx, `delete from own_write_askers where issue = $1 and reading_seq = $2 and operation = $3`,
		asker.Issue, asker.ReadingSeq, asker.Operation); err != nil {
		return fmt.Errorf("drop the asker of the status write of %s at sequence %d: %w", asker.Issue, asker.ReadingSeq, err)
	}
	return nil
}

func (s *Postgres) LandOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker, landedSeq int64) error {
	if landedSeq <= asker.ReadingSeq {
		return fmt.Errorf("land the status write of %s at sequence %d: Dispatch answered sequence %d, no event past the reading", asker.Issue, asker.ReadingSeq, landedSeq)
	}
	if _, err := tx.Exec(ctx, `update own_write_askers set landed_seq = $4 where issue = $1 and reading_seq = $2 and operation = $3`,
		asker.Issue, asker.ReadingSeq, asker.Operation, landedSeq); err != nil {
		return fmt.Errorf("land the status write of %s at sequence %d at %d: %w", asker.Issue, asker.ReadingSeq, landedSeq, err)
	}
	return nil
}

func (s *Postgres) OwnWriteAskersBelow(ctx context.Context, tx pgx.Tx, issue string, seq int64) ([]OwnWriteAsker, error) {
	rows, err := tx.Query(ctx, `select `+ownWriteAskerColumns+` from own_write_askers where issue = $1 and reading_seq < $2 order by reading_seq`, issue, seq)
	if err != nil {
		return nil, fmt.Errorf("read the status writes of %s below sequence %d: %w", issue, seq, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OwnWriteAsker, error) {
		var asker OwnWriteAsker
		var requester string
		err := row.Scan(&asker.Issue, &asker.ReadingSeq, &asker.Status, &requester, &asker.Person, &asker.Operation, &asker.LandedSeq)
		asker.Requester = claim.Role(requester)
		return asker, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the status writes of %s below sequence %d: %w", issue, seq, err)
	}
	return held, nil
}

func (s *Postgres) OwnWriteAskerIssues(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct issue from own_write_askers where requester <> '' order by issue`)
	if err != nil {
		return nil, fmt.Errorf("read the issues whose status writes a caller asked for: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues whose status writes a caller asked for: %w", err)
	}
	return issues, nil
}

func (s *Postgres) TakeOwnWriteAsker(ctx context.Context, tx pgx.Tx, issue string, seq int64) (*OwnWriteAsker, error) {
	var asker OwnWriteAsker
	var requester string
	err := tx.QueryRow(ctx, `with taken as (delete from own_write_askers where issue = $1 and reading_seq < $2 returning `+ownWriteAskerColumns+`)
		select `+ownWriteAskerColumns+` from taken order by reading_seq desc limit 1`, issue, seq).
		Scan(&asker.Issue, &asker.ReadingSeq, &asker.Status, &requester, &asker.Person, &asker.Operation, &asker.LandedSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("take the asker of a status write of %s below sequence %d: %w", issue, seq, err)
	}
	asker.Requester = claim.Role(requester)
	return &asker, nil
}
