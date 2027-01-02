package sessionpath

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s Store) in(ctx context.Context, options pgx.TxOptions, fn func(pgx.Tx) (commit bool, err error)) error {
	return logindb.InTx(ctx, s.Pool, options, fn)
}

// Change makes the change that r asks for, or refuses it and changes nothing. A request whose
// Transfer has made a change to To already gets that change again, before any refusal. A refusal
// that ends the move is kept, and the same request gets it again whatever has changed since: a run
// of the tool that hung before it sent its request moves no session after the move was given up.
//
// A request that names in After another id than the stored path's is late and refused with
// RefusedOtherPath. So the operator who gives the path a new id ends each request that is under way and
// names one, also where nobody knows its Transfer any more. FromNone and the requests of a restore name
// none. The new id is no change: it has no place, and the path's last use, its person and its programs
// stay. A session on Native whose row is gone has the id of its newest change.
//
// While a restore of the database is not finished, only the operator's two steps of it are judged,
// FromAny and FromNone. Over a stored word that this release does not know, such a step first stores
// the path of the session's newest change. FromAny is the operator's alone at every time.
//
// A change takes its time only when it holds the session's row and has its lock on the table of
// changes. So each login that read the path before is older than that time, each login after it
// waits, and ChangedSince waits for a change that has its time and is not written yet. Before that it waits
// for an end of the old path that is under way (EndOldPath), also where the session has a row: the row's lock
// alone does not, and the change would then judge by what it read before the end. After that end no change
// leads to Legacy.
//
// The same transaction writes the row that has the connections by the replaced path cut (ends.Store).
func (s Store) Change(ctx context.Context, rules Rules, r ChangeRequest) (Changed, *ChangeRefused, error) {
	if refused := r.refusedAlone(rules); refused != nil {
		return Changed{}, refused, nil
	}
	var v verdict
	err := s.in(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		var err error
		v, err = s.change(ctx, tx, rules, r)
		return v.stores, err
	})
	if err != nil {
		return Changed{}, nil, err
	}
	if v.refused != nil && v.refused.Before {
		state, err := s.Read(ctx, r.Session)
		if err != nil {
			return Changed{}, nil, err
		}
		v.refused.Changed = state.now()
	}
	return v.changed, v.refused, nil
}

type verdict struct {
	changed      Changed
	refused      *ChangeRefused
	stores, ends bool
}

func (s Store) change(ctx context.Context, tx pgx.Tx, rules Rules, r ChangeRequest) (verdict, error) {
	made, err := s.madeBefore(ctx, tx, r)
	if err != nil {
		return verdict{}, err
	}
	mended := false
	if rules.Offer == Restoring {
		if mended, err = s.mendAnUnknownPath(ctx, tx, r, made); err != nil {
			return verdict{}, err
		}
	}
	v, err := s.decide(ctx, tx, rules, r, made)
	v.stores = v.stores || mended
	return v, err
}

func (s Store) decide(ctx context.Context, tx pgx.Tx, rules Rules, r ChangeRequest, made *RecordedChange) (verdict, error) {
	if made != nil {
		path, err := s.pathNow(ctx, tx, r.Session)
		return verdict{changed: answer(path, made)}, err
	}
	if r.restores() && rules.Offer != Restoring {
		return verdict{refused: invalid(`"from": "any" without an "after" is taken only while the stack's setting says that a restore is not finished`)}, nil
	}
	if r.From == FromNone {
		return s.storeWhereNone(ctx, tx, r.Session)
	}
	if r.From != FromAny {
		if code, err := s.refusedBefore(ctx, tx, r); code != "" || err != nil {
			return verdict{refused: &ChangeRefused{Code: code, Before: true}}, err
		}
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return verdict{}, fmt.Errorf("sessionpath: begin the change: %w", err)
	}
	v, err := s.judge(ctx, savepoint, rules, r)
	if err != nil || !v.ends {
		return v, err
	}
	if err := savepoint.Rollback(ctx); err != nil {
		return verdict{}, fmt.Errorf("sessionpath: undo the refused change: %w", err)
	}
	v.stores = true
	return v, s.keepRefusal(ctx, tx, r, v.refused.Code)
}

func (s Store) judge(ctx context.Context, tx pgx.Tx, rules Rules, r ChangeRequest) (verdict, error) {
	now, err := s.lockAndTakeTheTime(ctx, tx, r.Session)
	if err != nil {
		return verdict{}, err
	}
	newest, err := s.newestChange(ctx, tx, r.Session)
	if err != nil {
		return verdict{}, err
	}
	row, found, err := s.storedPath(ctx, tx, r.Session, "")
	path, link := row.path, row.link
	if err == nil && !found {
		path, link, err = withoutARow(newest)
	}
	unread := errors.Is(err, ErrUnknownPath)
	if err != nil && !(unread && r.restores()) {
		return verdict{}, err
	}
	stands := answer(path, newest)
	transfer, err := s.usesOf(ctx, tx, r)
	if err != nil {
		return verdict{}, err
	}
	backAfterTheEnd := false
	if Path(r.To) == Legacy {
		if backAfterTheEnd, err = s.hasOldPathEnded(ctx, tx); err != nil {
			return verdict{}, err
		}
	}

	to := Path(r.To)
	next := Change{Place: 1, Link: logindb.NewID(), Transfer: r.Transfer, From: path, To: to, At: now, FromPathEnds: now.Add(fromPathLasts)}
	if newest != nil {
		next.Place = newest.Place + 1
	}
	if !r.restores() {
		if r.From != FromAny && next.Place > native.JSONSequenceMax {
			return verdict{refused: placesUsedUp()}, nil
		}
		code, why := refusedByState(rules, r, path, link, row, newest, transfer, backAfterTheEnd)
		if code != "" {
			return verdict{refused: &ChangeRefused{Code: code, Why: why, Changed: stands}, ends: r.Transfer != "" && endsTheMove(code, transfer.here)}, nil
		}
		if r.From == FromAny {
			return verdict{changed: Changed{Path: r.To, Link: next.Link}, stores: true}, s.setLink(ctx, tx, r.Session, next.Link, found, newest)
		}
		changed, err := s.record(ctx, tx, r, next)
		return verdict{changed: changed, stores: true}, err
	}

	switch {
	case transfer.elsewhere:
		return verdict{refused: &ChangeRefused{Code: RefusedTransferUsed, Changed: stands}}, nil
	case backAfterTheEnd:
		return verdict{refused: &ChangeRefused{Code: RefusedOldPathEnded, Changed: stands}}, nil
	case r.Transfer == "" && to == Legacy && newest != nil && newest.To == Native:
		return verdict{refused: invalid(`"from": "any" stores "legacy" without a "transfer" only where the session's newest change is not to native`)}, nil
	case r.Transfer == "" && path == to && found:
		return verdict{changed: Changed{Path: r.To}}, nil
	case r.Transfer == "":
		if path != to {
			link = next.Link
		}
		return verdict{changed: Changed{Path: r.To}, stores: true}, s.setPath(ctx, tx, r.Session, to, link, now)
	case newest != nil && r.Place <= newest.Place && !unread:
		return verdict{changed: stands}, nil
	}
	next.Place, next.From, next.FromPathEnds = max(r.Place, next.Place), Legacy, now
	if next.Place > native.JSONSequenceMax {
		return verdict{refused: placesUsedUp()}, nil
	}
	if to == Legacy {
		next.From = Native
	}
	changed, err := s.record(ctx, tx, r, next)
	return verdict{changed: changed, stores: true}, err
}

func placesUsedUp() *ChangeRefused {
	return invalid(fmt.Sprintf("the session's newest change has the highest place that a record holds, %d", native.JSONSequenceMax))
}

func answer(path Path, c *RecordedChange) Changed {
	if c == nil {
		return Changed{Path: word(path)}
	}
	return Changed{Path: word(path), Change: &c.Change, FromPathEnded: c.FromPathEnded}
}

func (s Store) madeBefore(ctx context.Context, tx pgx.Tx, r ChangeRequest) (*RecordedChange, error) {
	if r.Transfer == "" {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('session-path-transfer ' || $1, 0))`, r.Transfer); err != nil {
		return nil, fmt.Errorf("sessionpath: wait for the transfer's other request: %w", err)
	}
	made, err := scanChange(tx.QueryRow(ctx, `select `+s.changeColumns()+` from `+s.table("session_path_changes")+` c
		where c.session = $1 and c.transfer = $2 and c.to_path = $3`, r.Session, r.Transfer, r.To))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("sessionpath: look for the request's change: %w", err)
	}
	return &made, nil
}

func (r ChangeRequest) restores() bool { return r.From == FromAny && r.After == "" }

func (r ChangeRequest) refusedAlone(rules Rules) *ChangeRefused {
	restoring := rules.Offer == Restoring
	if r.By == "" || r.From == FromAny && !r.Operator && !restoring {
		return &ChangeRefused{Code: RefusedNotOperator}
	}
	if why := r.fault(); why != "" {
		return invalid(why)
	}
	if restoring && r.From == FromAny && r.After != "" {
		return invalid(`"from": "any" takes no "after" while the stack's setting says that a restore is not finished`)
	}
	if restoring && !(r.Operator && (r.From == FromAny || r.From == FromNone)) {
		return &ChangeRefused{Code: RefusedTryAgain}
	}
	return nil
}

func invalid(why string) *ChangeRefused { return &ChangeRefused{Code: RefusedInvalid, Why: why} }

func (r ChangeRequest) fault() string {
	move, placed, linked := r.Transfer != "", r.Place != 0, r.After != ""
	switch {
	case r.Session == "":
		return "the request names no session"
	case !Path(r.To).Known():
		return `"to" is legacy or native`
	case r.Empty:
		return `"transfer", "place" and "after" are left out where they have no value`
	case move && !native.ValidTransferID(r.Transfer):
		return `"transfer" is 32 lower-case hex characters`
	case linked && !native.ValidLink(r.After):
		return `"after" is 64 lower-case hex characters`
	}
	switch r.From {
	case string(Legacy), string(Native):
		if !move || !linked || placed || r.From == r.To {
			return `"from": "legacy" or "native" takes a "transfer", the other path in "to" and the present link in "after", and no "place"`
		}
	case FromNone:
		if move || placed || linked || r.To != string(Legacy) {
			return `"from": "none" takes "to": "legacy", and no "transfer", no "place" and no "after"`
		}
	case FromAny:
		if Path(r.To) == Native && !native.ValidNativeSessionID(r.Session) {
			return `"to": "native" takes a session whose id is letters, digits, "-", "_", "=" and "/"`
		}
		if linked && (move || placed) {
			return `"from": "any" with an "after" takes no "transfer" and no "place"`
		}
		if move != placed || placed && (r.Place < 1 || r.Place > native.JSONSequenceMax) {
			return fmt.Sprintf(`"from": "any" takes a "transfer" with a "place" from 1 to %d, or neither`, native.JSONSequenceMax)
		}
	default:
		return `"from" is legacy, native, none or any`
	}
	return ""
}

type transferUses struct{ here, back, elsewhere bool }

func endsTheMove(code string, moved bool) bool {
	switch code {
	case RefusedNoPath, RefusedOtherPath, RefusedOldPathEnded:
		return true
	case RefusedProgramTooOld, RefusedNotOffered:
		return !moved
	}
	return false
}

func (s Store) refusedBefore(ctx context.Context, tx pgx.Tx, r ChangeRequest) (string, error) {
	var code string
	err := tx.QueryRow(ctx, `select error from `+s.table("session_path_refusals")+`
		where session = $1 and transfer = $2`, r.Session, r.Transfer).Scan(&code)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("sessionpath: look for the move's refusal: %w", err)
	}
	return code, nil
}

func (s Store) keepRefusal(ctx context.Context, tx pgx.Tx, r ChangeRequest, code string) error {
	if _, err := tx.Exec(ctx, `insert into `+s.table("session_path_refusals")+` (session, transfer, to_path, error, at, asked_by)
		values ($1, $2, $3, $4, clock_timestamp(), $5)`, r.Session, r.Transfer, r.To, code, r.By); err != nil {
		return fmt.Errorf("sessionpath: keep the move's refusal: %w", err)
	}
	return nil
}

func refusedByState(rules Rules, r ChangeRequest, path Path, link string, row storedPath, newest *RecordedChange, transfer transferUses, backAfterTheEnd bool) (code, why string) {
	field, expected := "from", Path(r.From)
	if r.From == FromAny {
		field, expected = "to", Path(r.To)
	}
	switch {
	case path == "":
		return RefusedNoPath, ""
	case path != expected:
		return RefusedOtherPath, fmt.Sprintf(`the session is on another path than %q`, field)
	case link != r.After:
		return RefusedOtherPath, `the session's path has another link than "after": it got that link after the caller read the path`
	case r.From == FromAny:
		return "", ""
	case newest != nil && newest.Transfer != r.Transfer && !newest.FromPathEnded:
		return RefusedChangeOpen, ""
	case transfer.elsewhere:
		return RefusedTransferUsed, ""
	case backAfterTheEnd:
		return RefusedOldPathEnded, ""
	case !slices.Contains(canRun(row.actor, row.programs), Path(r.To)):
		return RefusedProgramTooOld, ""
	case Path(r.To) == Native && !rules.Offers(r.Session) && !transfer.back:
		return RefusedNotOffered, ""
	}
	return "", ""
}

func (s Store) lockAndTakeTheTime(ctx context.Context, tx pgx.Tx, session string) (time.Time, error) {
	if _, err := tx.Exec(ctx, `lock table `+s.table("session_paths")+` in row exclusive mode`); err != nil {
		return time.Time{}, fmt.Errorf("sessionpath: wait for the end of the old path: %w", err)
	}
	for {
		tag, err := tx.Exec(ctx, `select 1 from `+s.table("session_paths")+` where session = $1 for update`, session)
		if err != nil {
			return time.Time{}, fmt.Errorf("sessionpath: lock the session: %w", err)
		}
		if tag.RowsAffected() == 1 {
			break
		}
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
	if err := tx.QueryRow(ctx, `select coalesce(bool_or(session = $2), false), coalesce(bool_or(session = $2 and to_path = 'legacy'), false), coalesce(bool_or(session <> $2), false)
		from `+s.table("session_path_changes")+` where transfer = $1`, r.Transfer, r.Session).Scan(&uses.here, &uses.back, &uses.elsewhere); err != nil {
		return transferUses{}, fmt.Errorf("sessionpath: look for the transfer's changes: %w", err)
	}
	return uses, nil
}

func (s Store) endPath(ctx context.Context, tx pgx.Tx, session, next string) (cut *int64, err error) {
	var link string
	err = tx.QueryRow(ctx, `select p.link from `+s.table("session_paths")+` p where p.session = $1 and p.link <> '' and p.link <> $2 and `+counts,
		session, next).Scan(&link)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("sessionpath: read the path that ends: %w", err)
	}
	number, err := ends.Store{Schema: s.Schema}.WritePath(ctx, tx, session, link)
	if err != nil {
		return nil, err
	}
	return &number, nil
}

func (s Store) setPath(ctx context.Context, tx pgx.Tx, session string, path Path, link string, at time.Time) error {
	_, err := s.replacePath(ctx, tx, session, path, link, at)
	return err
}

func (s Store) replacePath(ctx context.Context, tx pgx.Tx, session string, path Path, link string, at time.Time) (cut *int64, err error) {
	if cut, err = s.endPath(ctx, tx, session, link); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `update `+s.table("session_paths")+` as p set path = $2, link = $3, set_at = $4, used_at = $4,
			holder = case when `+counts+` then p.holder end, programs = case when `+counts+` then p.programs end, actor = p.actor and `+counts+`
		where p.session = $1`,
		session, path, link, at); err != nil {
		return nil, fmt.Errorf("sessionpath: store the path: %w", err)
	}
	return cut, nil
}

func (s Store) mendAnUnknownPath(ctx context.Context, tx pgx.Tx, r ChangeRequest, made *RecordedChange) (bool, error) {
	if _, err := s.pathNow(ctx, tx, r.Session); !errors.Is(err, ErrUnknownPath) {
		return false, err
	}
	now, err := s.lockAndTakeTheTime(ctx, tx, r.Session)
	if err != nil {
		return false, err
	}
	if _, err := s.pathNow(ctx, tx, r.Session); !errors.Is(err, ErrUnknownPath) {
		return false, err
	}
	newest, err := s.newestChange(ctx, tx, r.Session)
	if err != nil {
		return false, err
	}
	var path Path
	var link string
	switch {
	case newest != nil && newest.To.Known():
		path, link = newest.To, newest.Link
	case made != nil:
		path, link = made.To, made.Link
	case r.From == FromNone:
		path, link = Legacy, logindb.NewID()
	default:
		return false, nil
	}
	if path == Legacy {
		ended, err := s.hasOldPathEnded(ctx, tx)
		if err != nil {
			return false, err
		}
		if ended {
			path = Ended
		}
	}
	return true, s.setPath(ctx, tx, r.Session, path, link, now)
}

func (s Store) setLink(ctx context.Context, tx pgx.Tx, session, link string, found bool, newest *RecordedChange) error {
	if !found {
		return s.setPath(ctx, tx, session, newest.To, link, newest.At)
	}
	if _, err := s.endPath(ctx, tx, session, link); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update `+s.table("session_paths")+` set link = $2 where session = $1`, session, link); err != nil {
		return fmt.Errorf("sessionpath: store the path's new link: %w", err)
	}
	return nil
}

func (s Store) record(ctx context.Context, tx pgx.Tx, r ChangeRequest, c Change) (Changed, error) {
	cut, err := s.replacePath(ctx, tx, r.Session, c.To, c.Link, c.At)
	if err != nil {
		return Changed{}, err
	}
	made := RecordedChange{Change: c}
	if err := tx.QueryRow(ctx, `insert into `+s.table("session_path_changes")+` as c
			(session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by, cut_number)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) returning clock_timestamp() >= c.from_path_ends`,
		r.Session, c.Place, c.Transfer, c.From, c.To, c.Link, c.At, c.FromPathEnds, r.By, cut).Scan(&made.FromPathEnded); err != nil {
		return Changed{}, fmt.Errorf("sessionpath: record the change: %w", err)
	}
	return answer(c.To, &made), nil
}

func (s Store) storeWhereNone(ctx context.Context, tx pgx.Tx, session string) (verdict, error) {
	tag, err := tx.Exec(ctx, `insert into `+s.table("session_paths")+` as p (session, path, link, set_at, used_at)
		select $1, 'legacy', $2, clock_timestamp(), clock_timestamp()
		where not `+s.oldPathHasEnded()+` and coalesce((select c.to_path from `+s.table("session_path_changes")+` c where c.session = $1 order by c.place desc limit 1), 'legacy') = 'legacy'`+
		overARowThatCountsAsNone, session, logindb.NewID())
	if err != nil {
		return verdict{}, fmt.Errorf("sessionpath: store the path of a session without one: %w", err)
	}
	path, err := s.pathNow(ctx, tx, session)
	if err != nil {
		return verdict{}, err
	}
	ended, err := s.hasOldPathEnded(ctx, tx)
	if err != nil || !ended {
		return verdict{changed: Changed{Path: word(path)}, stores: tag.RowsAffected() == 1}, err
	}
	newest, err := s.newestChange(ctx, tx, session)
	return verdict{refused: &ChangeRefused{Code: RefusedOldPathEnded, Changed: answer(path, newest)}}, err
}

// Read answers a session's stored path with its id, what its program can run, and each of its changes.
//
// It holds the session's row before it judges the row's age, as a login does. So a path that it leaves
// out has ended, and no login that is under way keeps it with its id. The path and its changes are of one
// moment: Postgres refuses the read as a serialization failure where the row was changed while it waited,
// and the read begins again. Whether the logins by an old path have expired is judged by the running clock.
func (s Store) Read(ctx context.Context, session string) (State, error) {
	for {
		state, err := s.readHeld(ctx, session)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "40001" {
			return state, err
		}
	}
}

func (s Store) readHeld(ctx context.Context, session string) (State, error) {
	var state State
	err := s.in(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `select 1 from `+s.table("session_paths")+` where session = $1 for share`, session); err != nil {
			return false, fmt.Errorf("sessionpath: hold the session for the read: %w", err)
		}
		row, found, err := s.storedPath(ctx, tx, session, "")
		if err != nil && !errors.Is(err, ErrUnknownPath) {
			return false, err
		}
		rows, err := tx.Query(ctx, `select `+s.changeColumns()+` from `+s.table("session_path_changes")+` c where c.session = $1 order by c.place`, session)
		if err != nil {
			return false, fmt.Errorf("sessionpath: read the changes: %w", err)
		}
		changes, err := pgx.AppendRows([]RecordedChange(nil), rows, func(row pgx.CollectableRow) (RecordedChange, error) { return scanChange(row) })
		if err != nil {
			return false, fmt.Errorf("sessionpath: read the changes: %w", err)
		}
		path, link := row.path, row.link
		if !found && len(changes) > 0 {
			path, link, _ = withoutARow(&changes[len(changes)-1])
		}
		state = State{Path: word(path), Link: link, Programs: canRun(row.actor, row.programs), Changes: changes}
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
			select changed.session, coalesce(`+s.pathOfARow()+`, ''), `+s.changeColumns()+`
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
		path, _, _ = withoutARow(&newest)
	}
	return SessionChange{Session: session, Changed: answer(path, &newest)}, nil
}
