package sessionpath

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

var transferID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s Store) in(ctx context.Context, options pgx.TxOptions, fn func(pgx.Tx) (commit bool, err error)) error {
	tx, err := s.Pool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("sessionpath: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local search_path = pg_catalog, pg_temp`); err != nil {
		return fmt.Errorf("sessionpath: set the search path: %w", err)
	}
	commit, err := fn(tx)
	if err != nil || !commit {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("sessionpath: commit: %w", err)
	}
	return nil
}

// Change makes the change that r asks for, or refuses it and changes nothing. A request whose
// Transfer has made a change to To already gets that change again, before any refusal.
//
// A change takes its time only when it holds the session's row and has its lock on the table of
// changes. So each login that read the path before is older than that time, each login after it
// waits, and ChangedSince waits for a change that has its time and is not written yet.
func (s Store) Change(ctx context.Context, rules Rules, r ChangeRequest) (Changed, *ChangeRefused, error) {
	var changed Changed
	var refused *ChangeRefused
	err := s.in(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		var stored bool
		var err error
		changed, refused, stored, err = s.change(ctx, tx, rules, r)
		return stored, err
	})
	if err != nil {
		return Changed{}, nil, err
	}
	return changed, refused, nil
}

func (s Store) change(ctx context.Context, tx pgx.Tx, rules Rules, r ChangeRequest) (changed Changed, refused *ChangeRefused, stored bool, err error) {
	made, err := s.madeBefore(ctx, tx, r)
	if err != nil {
		return Changed{}, nil, false, err
	}
	if made != nil {
		path, err := s.pathNow(ctx, tx, r.Session)
		return answer(path, made), nil, false, err
	}
	if code := refusedAlone(rules, r); code != "" {
		return Changed{}, &ChangeRefused{Code: code}, false, nil
	}
	if r.From == FromNone {
		changed, stored, err = s.storeWhereNone(ctx, tx, r.Session)
		return changed, nil, stored, err
	}
	now, err := s.lockAndTakeTheTime(ctx, tx, r.Session)
	if err != nil {
		return Changed{}, nil, false, err
	}
	row, found, err := s.storedPath(ctx, tx, r.Session, "")
	if err != nil && !(r.From == FromAny && errors.Is(err, errUnknownPath)) {
		return Changed{}, nil, false, err
	}
	newest, err := s.newestChange(ctx, tx, r.Session)
	if err != nil {
		return Changed{}, nil, false, err
	}
	path, link := row.path, row.link
	if !found {
		path, link = withoutARow(newest)
	}
	stands := answer(path, newest)
	transfer, err := s.usesOf(ctx, tx, r)
	if err != nil {
		return Changed{}, nil, false, err
	}

	to := Path(r.To)
	next := Change{Place: 1, Link: newLink(), Transfer: r.Transfer, From: path, To: to, At: now, FromPathEnds: now.Add(fromPathLasts)}
	if newest != nil {
		next.Place = newest.Place + 1
	}
	if r.From != FromAny {
		if code := refusedByState(rules, r, path, row, newest, transfer); code != "" {
			return Changed{}, &ChangeRefused{Code: code, Changed: stands}, false, nil
		}
		changed, err = s.record(ctx, tx, r, next)
		return changed, nil, true, err
	}

	switch {
	case transfer.elsewhere:
		return Changed{}, &ChangeRefused{Code: RefusedTransferUsed, Changed: stands}, false, nil
	case r.Transfer == "" && to == Legacy && newest != nil && newest.To == Native:
		// Without a change of its own such a legacy path would read as native again once it lapsed.
		return Changed{}, &ChangeRefused{Code: RefusedInvalid}, false, nil
	case r.Transfer == "" && path == to && found:
		return Changed{Path: r.To}, nil, false, nil
	case r.Transfer == "":
		if path != to {
			link = next.Link
		}
		return Changed{Path: r.To}, nil, true, s.setPath(ctx, tx, r.Session, to, link, now)
	case newest != nil && r.Place <= newest.Place:
		return stands, nil, false, nil
	}
	next.Place, next.From, next.FromPathEnds = r.Place, Legacy, now
	if to == Legacy {
		next.From = Native
	}
	changed, err = s.record(ctx, tx, r, next)
	return changed, nil, true, err
}

func answer(path Path, c *RecordedChange) Changed {
	if c == nil {
		return Changed{Path: word(path)}
	}
	return Changed{Path: word(path), Change: &c.Change, FromPathEnded: c.FromPathEnded}
}

func (s Store) madeBefore(ctx context.Context, tx pgx.Tx, r ChangeRequest) (*RecordedChange, error) {
	if !transferID.MatchString(r.Transfer) {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('session-path-transfer ' || $1, 0))`, r.Transfer); err != nil {
		return nil, fmt.Errorf("sessionpath: wait for the transfer's other request: %w", err)
	}
	made, err := scanChange(tx.QueryRow(ctx, `select `+changeColumns+` from `+s.table("session_path_changes")+` c
		where c.session = $1 and c.transfer = $2 and c.to_path = $3`, r.Session, r.Transfer, r.To))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("sessionpath: look for the request's change: %w", err)
	}
	return &made, nil
}

func refusedAlone(rules Rules, r ChangeRequest) string {
	to := Path(r.To)
	valid := r.Session != "" && to.Known()
	switch r.From {
	case FromNone:
		valid = valid && to == Legacy && r.Transfer == "" && r.Place == 0
	case FromAny:
		recorded := transferID.MatchString(r.Transfer) && r.Place > 0
		valid = valid && rules.Offer == Restoring && (recorded || r.Transfer == "" && r.Place == 0)
	default:
		from := Path(r.From)
		valid = valid && from.Known() && from != to && transferID.MatchString(r.Transfer) && r.Place == 0
	}
	switch {
	case !valid:
		return RefusedInvalid
	case r.By == "" || r.From == FromAny && !r.Operator:
		return RefusedNotOperator
	}
	return ""
}

type transferUses struct{ elsewhere, back bool }

func refusedByState(rules Rules, r ChangeRequest, path Path, row storedPath, newest *RecordedChange, transfer transferUses) string {
	switch {
	case path == "":
		return RefusedNoPath
	case path != Path(r.From):
		return RefusedOtherPath
	case newest != nil && newest.Transfer != r.Transfer && !newest.FromPathEnded:
		return RefusedChangeOpen
	case transfer.elsewhere:
		return RefusedTransferUsed
	case !row.actor && !slices.Contains(row.programs, Path(r.To)):
		return RefusedProgramTooOld
	case Path(r.To) == Native && !rules.Offers(r.Session) && !transfer.back:
		return RefusedNotOffered
	}
	return ""
}

func (s Store) lockAndTakeTheTime(ctx context.Context, tx pgx.Tx, session string) (time.Time, error) {
	for {
		tag, err := tx.Exec(ctx, `select 1 from `+s.table("session_paths")+` where session = $1 for update`, session)
		if err != nil {
			return time.Time{}, fmt.Errorf("sessionpath: lock the session: %w", err)
		}
		if tag.RowsAffected() == 1 {
			break
		}
		// A session without a row gets one to lock that does not count as a path. The change either
		// stores its path there or rolls it back.
		if _, err := tx.Exec(ctx, `insert into `+s.table("session_paths")+` (session, path, link, set_at, used_at)
			values ($1, 'legacy', '', '-infinity', '-infinity') on conflict (session) do nothing`, session); err != nil {
			return time.Time{}, fmt.Errorf("sessionpath: lock the session: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `lock table `+s.table("session_path_changes")+` in row exclusive mode`); err != nil {
		return time.Time{}, fmt.Errorf("sessionpath: lock the changes: %w", err)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("sessionpath: take the change's time: %w", err)
	}
	return now, nil
}

func (s Store) usesOf(ctx context.Context, tx pgx.Tx, r ChangeRequest) (transferUses, error) {
	var uses transferUses
	if err := tx.QueryRow(ctx, `select coalesce(bool_or(session <> $2), false), coalesce(bool_or(session = $2 and to_path = 'legacy'), false)
		from `+s.table("session_path_changes")+` where transfer = $1`, r.Transfer, r.Session).Scan(&uses.elsewhere, &uses.back); err != nil {
		return transferUses{}, fmt.Errorf("sessionpath: look for the transfer's changes: %w", err)
	}
	return uses, nil
}

func (s Store) setPath(ctx context.Context, tx pgx.Tx, session string, path Path, link string, at time.Time) error {
	if _, err := tx.Exec(ctx, `update `+s.table("session_paths")+` set path = $2, link = $3, set_at = $4, used_at = $4 where session = $1`,
		session, path, link, at); err != nil {
		return fmt.Errorf("sessionpath: store the path: %w", err)
	}
	return nil
}

func (s Store) record(ctx context.Context, tx pgx.Tx, r ChangeRequest, c Change) (Changed, error) {
	if err := s.setPath(ctx, tx, r.Session, c.To, c.Link, c.At); err != nil {
		return Changed{}, err
	}
	made := RecordedChange{Change: c}
	if err := tx.QueryRow(ctx, `insert into `+s.table("session_path_changes")+` as c
			(session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9) returning clock_timestamp() >= c.from_path_ends`,
		r.Session, c.Place, c.Transfer, c.From, c.To, c.Link, c.At, c.FromPathEnds, r.By).Scan(&made.FromPathEnded); err != nil {
		return Changed{}, fmt.Errorf("sessionpath: record the change: %w", err)
	}
	return answer(c.To, &made), nil
}

func (s Store) storeWhereNone(ctx context.Context, tx pgx.Tx, session string) (Changed, bool, error) {
	tag, err := tx.Exec(ctx, `insert into `+s.table("session_paths")+` as p (session, path, link, set_at, used_at)
		select $1, 'legacy', $2, clock_timestamp(), clock_timestamp()
		where coalesce((select c.to_path from `+s.table("session_path_changes")+` c where c.session = $1 order by c.place desc limit 1), 'legacy') = 'legacy'
		on conflict (session) do update set path = excluded.path, link = excluded.link, set_at = excluded.set_at, used_at = excluded.used_at
		where not `+counts, session, newLink())
	if err != nil {
		return Changed{}, false, fmt.Errorf("sessionpath: store the path of a session without one: %w", err)
	}
	path, err := s.pathNow(ctx, tx, session)
	return Changed{Path: word(path)}, tag.RowsAffected() == 1, err
}

// Read answers a session's stored path, what its program can run, and each of its changes.
func (s Store) Read(ctx context.Context, session string) (State, error) {
	var state State
	err := s.in(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (bool, error) {
		row, found, err := s.storedPath(ctx, tx, session, "")
		if err != nil {
			return false, err
		}
		rows, err := tx.Query(ctx, `select `+changeColumns+` from `+s.table("session_path_changes")+` c where c.session = $1 order by c.place`, session)
		if err != nil {
			return false, fmt.Errorf("sessionpath: read the changes: %w", err)
		}
		changes, err := pgx.AppendRows([]RecordedChange(nil), rows, func(row pgx.CollectableRow) (RecordedChange, error) { return scanChange(row) })
		if err != nil {
			return false, fmt.Errorf("sessionpath: read the changes: %w", err)
		}
		path := row.path
		if !found && len(changes) > 0 {
			path, _ = withoutARow(&changes[len(changes)-1])
		}
		state = State{Path: word(path), Programs: row.programs, Changes: changes}
		return true, nil
	})
	if err != nil {
		return State{}, err
	}
	return state, nil
}

// ChangedSince answers at most limit sessions after the session named after, in the order of their
// names, that have a change at or after since, each with its newest change and its path now. next is
// the last of them where more follow, and "" at the end. It waits up to 2 seconds for each change
// that has its time and is not committed: a wait that runs out is an error, since a page without
// that change would lose it.
func (s Store) ChangedSince(ctx context.Context, since time.Time, after string, limit int) (page []SessionChange, next string, err error) {
	if limit < 1 {
		return nil, "", fmt.Errorf("sessionpath: a page of %d sessions", limit)
	}
	changes := s.table("session_path_changes")
	err = s.in(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
			return false, fmt.Errorf("sessionpath: bound the wait for open changes: %w", err)
		}
		if _, err := tx.Exec(ctx, `lock table `+changes+` in share mode`); err != nil {
			return false, fmt.Errorf("sessionpath: wait for open changes: %w", err)
		}
		rows, err := tx.Query(ctx, `with changed as (
				select distinct c.session from `+changes+` c where c.at >= $1 and c.session > $2 order by c.session limit $3
			)
			select changed.session, coalesce(p.path, ''), `+changeColumns+`
			from changed
			cross join lateral (select * from `+changes+` c where c.session = changed.session order by c.place desc limit 1) c
			left join `+s.table("session_paths")+` p on p.session = changed.session and `+counts+`
			order by changed.session`, since, after, limit+1)
		if err != nil {
			return false, fmt.Errorf("sessionpath: read the changed sessions: %w", err)
		}
		page, err = pgx.CollectRows(rows, scanSessionChange)
		if err != nil {
			return false, fmt.Errorf("sessionpath: read the changed sessions: %w", err)
		}
		return true, nil
	})
	if err != nil {
		return nil, "", err
	}
	if len(page) > limit {
		page = page[:limit]
		next = page[limit-1].Session
	}
	return page, next, nil
}

func scanSessionChange(row pgx.CollectableRow) (SessionChange, error) {
	var session string
	var path Path
	newest, err := scanChange(row, &session, &path)
	if err != nil {
		return SessionChange{}, err
	}
	if path == "" {
		path, _ = withoutARow(&newest)
	} else if !path.Known() {
		return SessionChange{}, errUnknownPath
	}
	return SessionChange{Session: session, Changed: answer(path, &newest)}, nil
}
