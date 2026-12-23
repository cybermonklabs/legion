package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HeldCheckState is the newest state of one check at one head of an issue that the daemon took
// from Dispatch's check.state_changed (intake.DispatchCheckState): its state (`yes`, `no` or
// `unknown`), why it is not yes, the roles whose pass counts there, the `ci.case` of a check CI
// proves, and Seq, the sequence of the event in the issue's Dispatch event log, which is what makes
// it the newest.
type HeldCheckState struct {
	Issue, Repo, Head, Check, State, Reason, CICase string
	Roles                                           []string
	Seq                                             int64 // the Dispatch event's sequence
}

// HeadStates is what the daemon holds of an issue's checks at one head: the head's set of checks,
// nil where no event has told it yet and empty where the head has no check, and the newest state of
// each check it holds one of, by check id.
type HeadStates struct {
	Checks []string                  // nil: no set held yet
	States map[string]HeldCheckState // by check id
}

func (s *Postgres) PutCheckState(ctx context.Context, tx pgx.Tx, state HeldCheckState) (bool, error) {
	roles := state.Roles
	if roles == nil {
		roles = []string{}
	}
	tag, err := tx.Exec(ctx, `insert into check_states (issue, repo, head, check_id, state, reason, roles, ci_case, dispatch_seq)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (issue, repo, head, check_id) do update set state = excluded.state, reason = excluded.reason,
			roles = excluded.roles, ci_case = excluded.ci_case, dispatch_seq = excluded.dispatch_seq
		where check_states.dispatch_seq < excluded.dispatch_seq`,
		state.Issue, state.Repo, state.Head, state.Check, state.State, state.Reason, roles, state.CICase, state.Seq)
	if err != nil {
		return false, fmt.Errorf("put the state of check %s of %s at %s of %s at sequence %d: %w", state.Check, state.Issue, state.Head, state.Repo, state.Seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) PutCheckSet(ctx context.Context, tx pgx.Tx, issue, repo, head string, checks []string, seq int64) (bool, error) {
	if checks == nil {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `insert into check_state_sets (issue, repo, head, checks, dispatch_seq) values ($1, $2, $3, $4, $5)
		on conflict (issue, repo, head) do update set checks = excluded.checks, dispatch_seq = excluded.dispatch_seq
		where check_state_sets.dispatch_seq < excluded.dispatch_seq`,
		issue, repo, head, checks, seq)
	if err != nil {
		return false, fmt.Errorf("put the set of checks of %s at %s of %s at sequence %d: %w", issue, head, repo, seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) HeadStates(ctx context.Context, tx pgx.Tx, issue, repo, head string) (HeadStates, error) {
	held := HeadStates{States: map[string]HeldCheckState{}}
	err := tx.QueryRow(ctx, `select checks from check_state_sets where issue = $1 and repo = $2 and head = $3`,
		issue, repo, head).Scan(&held.Checks)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		held.Checks = nil
	case err != nil:
		return HeadStates{}, fmt.Errorf("read the set of checks of %s at %s of %s: %w", issue, head, repo, err)
	case held.Checks == nil:
		held.Checks = []string{}
	}
	rows, err := tx.Query(ctx, `select check_id, state, reason, roles, ci_case, dispatch_seq from check_states
		where issue = $1 and repo = $2 and head = $3`, issue, repo, head)
	if err != nil {
		return HeadStates{}, fmt.Errorf("read the check states of %s at %s of %s: %w", issue, head, repo, err)
	}
	state := HeldCheckState{Issue: issue, Repo: repo, Head: head}
	if _, err := pgx.ForEachRow(rows, []any{&state.Check, &state.State, &state.Reason, &state.Roles, &state.CICase, &state.Seq}, func() error {
		if state.Roles == nil {
			state.Roles = []string{}
		}
		held.States[state.Check] = state
		return nil
	}); err != nil {
		return HeadStates{}, fmt.Errorf("read the check states of %s at %s of %s: %w", issue, head, repo, err)
	}
	return held, nil
}

// PutCheckStateSerial records that the daemon applied the issue's state event of serial, even if
// the payload supplied no readable set or state. The issue's row of check_state_through holds
// through, the highest serial with every serial from 1 to it held, and check_state_serials holds
// each serial held above it, so an issue whose events come in order keeps no serial row. A serial
// at or below through writes nothing. The serial after through raises through past every held
// serial that then joins it and deletes their rows. A higher serial waits as a row until the
// serials below it are held.
//
// The first statement takes the lock of the issue's row of check_state_through, creating the row
// where the issue has none, and only the statements after it read check_state_serials. A put of
// the issue in another transaction waits on that lock until this transaction ends, and each of its
// later statements, at read committed, reads with a snapshot taken after that end, so it reads
// every row and the through this one committed. So where one put fills a gap and another holds the
// serial just after it, the later of the two reads what the earlier wrote, the row after the gap
// or through raised to fill it, and raises through past both.
func (s *Postgres) PutCheckStateSerial(ctx context.Context, tx pgx.Tx, issue string, serial int64) error {
	if serial < 1 {
		return fmt.Errorf("put the check states serial %d of %s: a serial counts from 1", serial, issue)
	}
	// The update sets through to itself to take the row's lock. Where through already reaches
	// serial it takes the lock without updating, and answers no row.
	var through int64
	err := tx.QueryRow(ctx, `insert into check_state_through (issue, through) values ($1, 0)
		on conflict (issue) do update set through = check_state_through.through where check_state_through.through < $2
		returning through`, issue, serial).Scan(&through)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("put the check states serial %d of %s: %w", serial, issue, err)
	}
	if serial > through+1 {
		if _, err := tx.Exec(ctx, `insert into check_state_serials (issue, serial) values ($1, $2) on conflict do nothing`,
			issue, serial); err != nil {
			return fmt.Errorf("put the check states serial %d of %s above %d: %w", serial, issue, through, err)
		}
		return nil
	}
	// The serials held above serial are distinct, so in order the nth of them is serial + n only
	// while none is missing between: those join through, and the first that is not ends the run.
	if _, err := tx.Exec(ctx, `with raised as (
			update check_state_through set through = $2 + coalesce((select max(above.n) from (
				select s.serial, row_number() over (order by s.serial) as n from check_state_serials s
				where s.issue = $1 and s.serial > $2) above where above.serial = $2 + above.n), 0)
			where issue = $1 returning through)
		delete from check_state_serials where issue = $1 and serial <= (select through from raised)`, issue, serial); err != nil {
		return fmt.Errorf("raise the check states serials of %s through %d: %w", issue, serial, err)
	}
	return nil
}

// StatesFenceReached: true where serial is 0, or where the daemon holds every serial of the issue
// from 1 through serial, which is where serial is at or below the issue's through
// (PutCheckStateSerial): the serial after through is never held, since the put of it raises
// through. A serial is held once the daemon applied its event, from the live consumer or from the
// catch-up's read of the issue's event log. An event with a readable identity counts even if its
// set or state cannot be read. An otherwise readable event with an unknown state word does not
// count until a release that reads the word applies it.
func (s *Postgres) StatesFenceReached(ctx context.Context, tx pgx.Tx, issue string, serial int64) (bool, error) {
	if serial <= 0 {
		return true, nil
	}
	var through int64
	if err := tx.QueryRow(ctx, `select coalesce((select through from check_state_through where issue = $1), 0)`,
		issue).Scan(&through); err != nil {
		return false, fmt.Errorf("read the check states serials of %s through %d: %w", issue, serial, err)
	}
	return serial <= through, nil
}
