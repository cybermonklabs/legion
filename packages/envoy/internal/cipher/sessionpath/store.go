package sessionpath

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Store holds the paths and their changes in the tables of Schema, which logindb makes. A path on Legacy
// counts for 33 days after its last use. They are counted in hours, since a day of the database's time zone
// can have 25, and in that hour a path that has lapsed would count again. A use is noted once the noted one
// is an hour old: by that time EndOldPath tells a session at work from one that has stopped.
//
// PoolReadsByKey says that no connection of Pool reads a table in full where it has an index, as in a pool
// of logindb's OpenPool. Only then what a login or a token request stores goes out with the writes that wait
// in Writes, since a batch does not turn such reads off for its statements.
type Store struct {
	Pool           *pgxpool.Pool
	Schema         string
	PoolReadsByKey bool
	Writes         *logindb.Writes
}

// ErrUnknownPath is a stored word that this release does not know for a path.
var ErrUnknownPath = errors.New("sessionpath: a path is stored that this release does not know")

const (
	counts           = `(p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '792 hours')`
	countsAtTheStart = `(p.path <> 'legacy' or p.used_at > now() - interval '792 hours')`
	renewedAfter     = `interval '1 hour'`
	holdsTheEnd      = `interval '25 hours'`
)

const overARowThatCountsAsNone = ` on conflict (session) do update set path = excluded.path, link = excluded.link, set_at = excluded.set_at,
	used_at = excluded.used_at, holder = excluded.holder, programs = excluded.programs, actor = excluded.actor where not ` + counts

type storedPath struct {
	path         Path
	link, holder string
	programs     []Path
	actor        bool
	usedLongAgo  bool
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type keyQueryer interface {
	queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (s Store) byKey() keyQueryer {
	if s.PoolReadsByKey {
		return s.Pool
	}
	return readsByKey{s.Pool}
}

// readsByKey turns full reads off for one statement at a time: a plan that was kept while the table was small would read all of it.
type readsByKey struct{ pool *pgxpool.Pool }

func (r readsByKey) send(ctx context.Context, sql string, args []any, answer func(*pgx.QueuedQuery)) error {
	var both pgx.Batch
	both.Queue(`select set_config('enable_seqscan', 'off', true)`)
	answer(both.Queue(sql, args...))
	return r.pool.SendBatch(ctx, &both).Close()
}

func (r readsByKey) Exec(ctx context.Context, sql string, args ...any) (tag pgconn.CommandTag, err error) {
	err = r.send(ctx, sql, args, func(q *pgx.QueuedQuery) {
		q.Exec(func(done pgconn.CommandTag) error {
			tag = done
			return nil
		})
	})
	return tag, err
}

func (r readsByKey) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return scanFunc(func(into ...any) error {
		return r.send(ctx, sql, args, func(q *pgx.QueuedQuery) {
			q.QueryRow(func(row pgx.Row) error { return row.Scan(into...) })
		})
	})
}

type scanFunc func(into ...any) error

func (f scanFunc) Scan(into ...any) error { return f(into...) }

func (s Store) table(name string) string { return pgx.Identifier{s.Schema, name}.Sanitize() }

func (s Store) selectPath(lock string) string {
	return `select ` + s.pathOfARow() + `, p.link, coalesce(p.holder, ''), p.programs, p.actor, p.used_at <= clock_timestamp() - ` + renewedAfter + `
		from ` + s.table("session_paths") + ` p where p.session = $1 and ` + counts + lock
}

func (s Store) storedPath(ctx context.Context, q queryer, session, lock string) (storedPath, bool, error) {
	var p storedPath
	err := q.QueryRow(ctx, s.selectPath(lock), session).
		Scan(&p.path, &p.link, &p.holder, &p.programs, &p.actor, &p.usedLongAgo)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return storedPath{}, false, nil
	case err != nil:
		return storedPath{}, false, fmt.Errorf("sessionpath: read the stored path: %w", err)
	case !p.path.isStored():
		return p, true, ErrUnknownPath
	}
	return p, true, nil
}

func (s Store) changeColumns() string {
	return `c.place, c.link, c.transfer, c.from_path, c.to_path, c.at, c.from_path_ends, clock_timestamp() >= c.from_path_ends or ` +
		ends.Store{Schema: s.Schema}.PathIsCut("c.session", "c.cut_number")
}

func scanChange(row pgx.Row, before ...any) (RecordedChange, error) {
	var c RecordedChange
	if err := row.Scan(append(before, &c.Place, &c.Link, &c.Transfer, &c.From, &c.To, &c.At, &c.FromPathEnds, &c.FromPathEnded)...); err != nil {
		return RecordedChange{}, err
	}
	for _, path := range []*Path{&c.From, &c.To} {
		if !path.Known() {
			*path = StoredUnknown
		}
	}
	return c, nil
}

func (s Store) selectNewestChange() string {
	return `select ` + s.changeColumns() + ` from ` + s.table("session_path_changes") + ` c
		where c.session = $1 order by c.place desc limit 1`
}

func (s Store) newestChange(ctx context.Context, q queryer, session string) (*RecordedChange, error) {
	newest, err := scanChange(q.QueryRow(ctx, s.selectNewestChange(), session))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("sessionpath: read the newest change: %w", err)
	}
	return &newest, nil
}

func withoutARow(newest *RecordedChange) (Path, string, error) {
	switch {
	case newest == nil || newest.To == Legacy:
		return "", "", nil
	case !newest.To.Known():
		return newest.To, "", ErrUnknownPath
	}
	return newest.To, newest.Link, nil
}

type rowAndNewestChange struct {
	row          storedPath
	found        bool
	newest       *RecordedChange
	oldPathEnded bool
	replaced     *Path
}

func (n rowAndNewestChange) held() (now held, link string, err error) {
	now = held{path: n.row.path, movedBack: n.newest != nil && n.newest.To == Legacy, oldPathEnded: n.oldPathEnded}
	link = n.row.link
	if !n.found {
		now.path, link, err = withoutARow(n.newest)
	}
	return now, link, err
}

func (n rowAndNewestChange) place() *int64 {
	if n.newest == nil {
		return new(int64)
	}
	return &n.newest.Place
}

// selectRowAndNewestChange looks up each replaced session by its name: a plan that was kept for a join while the table was small reads every path.
func (s Store) selectRowAndNewestChange() string {
	return `select ` + s.oldPathHasEnded() + `, p.session is not null, coalesce(` + s.pathOfARow() + `, ''), coalesce(p.link, ''), coalesce(p.holder, ''), p.programs,
			coalesce(p.actor, false), coalesce(p.used_at <= clock_timestamp() - ` + renewedAfter + `, false),
			coalesce(c.place, 0), coalesce(c.link, ''), coalesce(c.to_path, ''),
			case when p.session is null then (select stored.path from unnest($3::text[]) with ordinality as replaced (session, place)
				cross join lateral (select p.path from ` + s.table("session_paths") + ` p where p.session = replaced.session and p.holder = $2
					and ` + countsAtTheStart + ` limit 1) stored
				order by replaced.place limit 1) end
		from (select $1::text as session) asked
		left join ` + s.table("session_paths") + ` p on p.session = asked.session and ` + countsAtTheStart + `
		left join lateral (select n.place, n.link, n.to_path from ` + s.table("session_path_changes") + ` n
			where n.session = asked.session order by n.place desc limit 1) c on true`
}

func (s Store) rowAndNewestChange(ctx context.Context, session, holder string, replaces []string) (rowAndNewestChange, error) {
	var now rowAndNewestChange
	var newest RecordedChange
	if err := s.byKey().QueryRow(ctx, s.selectRowAndNewestChange(), session, holder, replaces[:min(len(replaces), ReplacesLimit)]).
		Scan(&now.oldPathEnded, &now.found, &now.row.path, &now.row.link, &now.row.holder, &now.row.programs, &now.row.actor, &now.row.usedLongAgo,
			&newest.Place, &newest.Link, &newest.To, &now.replaced); err != nil {
		return rowAndNewestChange{}, fmt.Errorf("sessionpath: read the stored path, the newest change and the path of a replaced session: %w", err)
	}
	if now.found && !now.row.path.isStored() {
		return rowAndNewestChange{}, ErrUnknownPath
	}
	if newest.Place > 0 {
		now.newest = &newest
	}
	return now, nil
}

func (s Store) pathNow(ctx context.Context, q queryer, session string) (Path, error) {
	stored, found, err := s.storedPath(ctx, q, session, "")
	if err != nil {
		return "", err
	}
	if found {
		return stored.path, nil
	}
	newest, err := s.newestChange(ctx, q, session)
	if err != nil {
		return "", err
	}
	path, _, err := withoutARow(newest)
	return path, err
}

func word(path Path) string {
	switch {
	case path == "":
		return StoredNone
	case !path.isStored():
		return StoredUnknown
	}
	return string(path)
}

func knownOf(programs []Path) []Path {
	if programs == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(programs), func(p Path) bool { return !p.Known() })
}

// Stored answers the path of l's session as it is now, whatever l was told, and why the hub gives
// l's program no mail, as Standing says it. The path is StoredUnknown while rules say Restoring.
//
// The path and its place are of one moment, so whether the path has lapsed is judged by now(), which
// stands before the statement's snapshot. clock_timestamp() goes on after it: the path could lapse for a
// statement that does not see the change made since.
func (s Store) Stored(ctx context.Context, rules Rules, l Login) (Standing, error) {
	if rules.Offer == Restoring {
		return Standing{Path: StoredUnknown, Problem: TryAgain}, nil
	}
	now, err := s.rowAndNewestChange(ctx, l.Session, "", nil)
	if err != nil {
		return Standing{}, err
	}
	h, _, err := now.held()
	if err != nil {
		return Standing{}, err
	}
	return rules.standing(l, h, now.place()), nil
}

// Serves answers what Stored answers, to a listener that is about to serve l's session on Legacy, and
// keeps a stored Legacy from lapsing: it renews the time of its last use alone. A session without a path
// gets Legacy where Admit would store Legacy for l, and nothing where the old path has ended for it. Where Admit would store another path or refuse l, or
// the hub refuses it before (Login.Refused), nothing is stored, and the answer is StoredNone with TryAgain.
func (s Store) Serves(ctx context.Context, rules Rules, l Login) (Standing, error) {
	if rules.Offer == Restoring {
		return s.Stored(ctx, rules, l)
	}
	for {
		now, err := s.rowAndNewestChange(ctx, l.Session, "", nil)
		if err != nil {
			return Standing{}, err
		}
		h, _, err := now.held()
		if err != nil {
			return Standing{}, err
		}
		judged, kept := rules.judge(l, h), true
		switch {
		case h.path == "" && h.oldPathEnded && judged.twoSubscribes():
		case h.path == "" && (l.Refused || judged.first != Legacy || judged.refused != ""):
			return Standing{Path: StoredNone, Place: now.place(), Problem: TryAgain}, nil
		case h.path == "":
			h.path = Legacy
			kept, err = s.storeFirst(ctx, l, h.path, logindb.NewID(), l.programs())
		case h.path == Legacy:
			kept, err = s.note(ctx, l.Session, now.row, "", nil, false, true)
		}
		if err != nil {
			return Standing{}, err
		}
		if kept {
			return rules.standing(l, h, now.place()), nil
		}
	}
}

// Tell answers the path that a token names. It stores what the request says of its program and its
// holder where the session has a path, also while rules say Restoring, and stores no path: the first login
// or a listener's word does (Admit, Serves). A request that names no program gets neither field, but an
// actor's always gets them.
func (s Store) Tell(ctx context.Context, rules Rules, r TokenRequest) (Told, error) {
	programs := knownOf(r.Programs)
	now, err := s.noteRequest(ctx, r, programs)
	if err != nil {
		return Told{}, err
	}
	if r.Programs == nil && !r.Actor {
		return Told{}, nil
	}
	if rules.Offer == Restoring {
		return Told{Problem: TryAgain}, nil
	}
	h, _, err := now.held()
	if err != nil {
		return Told{}, err
	}
	path := h.path
	switch {
	case h.isOver():
		told := Told{Place: now.place()}
		if told.Path, told.Problem = rules.pathWithoutTheOldOne(r.Session, r.Actor, programs, h); told.Path == "" {
			told.Place = nil
		}
		return told, nil
	case path == "" && h.movedBack:
		path = Legacy
	case path == "":
		if path, err = newSessionsPath(rules, r, programs, now.replaced); err != nil {
			return Told{}, err
		}
	}
	told := Told{Path: path, Place: now.place(), Problem: rules.problem(r.Session, path, r.Actor, programs)}
	if told.Problem == NotMoved {
		told.Path, told.Place = Native, nil
	}
	return told, nil
}

func (s Store) noteRequest(ctx context.Context, r TokenRequest, programs []Path) (rowAndNewestChange, error) {
	for {
		now, err := s.rowAndNewestChange(ctx, r.Session, r.Holder, r.Replaces)
		if err != nil || !now.found {
			return now, err
		}
		if noted, err := s.note(ctx, r.Session, now.row, r.Holder, programs, r.Actor, false); err != nil || noted {
			return now, err
		}
	}
}

func (s Store) updateNote() string {
	return `with p as (select path, used_at from ` + s.table("session_paths") + ` where session = $1 and link = $2 for update)
		update ` + s.table("session_paths") + ` kept set
			holder = case when holder is null or holder like 'service:%' and $3 like 'person:%' then nullif($3, '') else holder end,
			programs = coalesce($4, programs),
			actor = actor or $5,
			used_at = case when $6 and kept.used_at <= clock_timestamp() - ` + renewedAfter + ` then clock_timestamp() else kept.used_at end
		from p where session = $1 and link = $2 and ` + counts + ` and not ($6 and p.path = 'legacy' and ` + s.oldPathHasEnded() + `)`
}

func (s Store) note(ctx context.Context, session string, stored storedPath, holder string, programs []Path, actor, used bool) (bool, error) {
	news := takesThePlaceOf(holder, stored.holder) ||
		programs != nil && (stored.programs == nil || !slices.Equal(stored.programs, programs)) ||
		actor && !stored.actor ||
		used && stored.usedLongAgo
	if !news {
		return true, nil
	}
	noted, err := s.write(ctx, s.byKey(), session, s.updateNote(), session, stored.link, holder, programs, actor, used)
	if err != nil {
		return false, fmt.Errorf("sessionpath: store what a program can run: %w", err)
	}
	return noted, nil
}

func (s Store) write(ctx context.Context, alone keyQueryer, session, statement string, args ...any) (bool, error) {
	if !s.PoolReadsByKey {
		tag, err := alone.Exec(ctx, statement, args...)
		return tag.RowsAffected() == 1, err
	}
	written := false
	write := logindb.Write{Table: "session_paths", Session: session, SQL: statement, Args: args, Read: func(results pgx.BatchResults) error {
		tag, err := results.Exec()
		written = tag.RowsAffected() == 1
		return err
	}}
	if err := write.Send(ctx, s.Pool, s.Writes); err != nil {
		return false, err
	}
	return written, nil
}

func newSessionsPath(rules Rules, r TokenRequest, programs []Path, replaced *Path) (Path, error) {
	switch {
	case r.AwayFromHub && !r.Actor, !native.ValidNativeSessionID(r.Session), !slices.Contains(canRun(r.Actor, programs), Native):
		return Legacy, nil
	case replaced != nil && !replaced.isStored():
		return "", ErrUnknownPath
	case replaced != nil && *replaced == Native || rules.Offers(r.Session) && (r.Actor || rules.NewSessions == Native):
		return Native, nil
	}
	return Legacy, nil
}

const sharedLock = ` and set_config('synchronous_commit', 'off', true) is not null for share`

func (s Store) askForThePath(ctx context.Context, session string) (rowAndNewestChange, error) {
	ctx, end, err := logindb.Ask(ctx)
	if err != nil {
		return rowAndNewestChange{}, fmt.Errorf("sessionpath: read the stored path: %w", err)
	}
	defer end()
	var now rowAndNewestChange
	now.row, now.found, err = s.storedPath(ctx, s.Pool, session, sharedLock)
	if err != nil || now.found && now.row.path != Ended {
		return now, err
	}
	var newest RecordedChange
	if err := s.Pool.QueryRow(ctx, s.selectOldPathAndNewestChange(), session).Scan(&now.oldPathEnded, &newest.Place, &newest.Link, &newest.To); err != nil {
		return rowAndNewestChange{}, fmt.Errorf("sessionpath: read whether the old path has ended, and the newest change: %w", err)
	}
	if newest.Place > 0 {
		now.newest = &newest
	}
	return now, nil
}

func (s Store) selectOldPathAndNewestChange() string {
	return `select ` + s.oldPathHasEnded() + `, coalesce(c.place, 0), coalesce(c.link, ''), coalesce(c.to_path, '')
		from (select) asked left join lateral (select c.place, c.link, c.to_path from ` + s.table("session_path_changes") + ` c
			where c.session = $1 order by c.place desc limit 1) c on true`
}

// PrepareAdmit prepares each statement of Admit on conn, so that a login waits for one answer a
// statement on it: pgx finds a statement again that was prepared with its text as its name.
func (s Store) PrepareAdmit(ctx context.Context, conn *pgx.Conn) error {
	for _, statement := range []string{s.selectPath(sharedLock), s.selectOldPathAndNewestChange(), s.insertPath(), s.updateNote()} {
		if _, err := conn.Prepare(ctx, statement, statement); err != nil {
			return fmt.Errorf("sessionpath: prepare the statements of a login: %w", err)
		}
	}
	return nil
}

// Admit judges a login by the stored path of its session, and stores the path that its token was
// told where there is none. A session whose old path has ended and that gets no new one is admitted with
// nothing stored, so that its program can hear of it.
//
// It reads the path in one statement of its own, with a shared lock: the read waits for each change
// that has its time and is not committed, and no login keeps a lock that the next change waits for.
// Postgres logs that lock, which need not outlive a crash, so the statement does not wait for the disk.
//
// The write that notes the login locks the row before it judges the row's age. A write that judged the
// age and then waited for a change's lock would keep a path that lapsed meanwhile, since Postgres asks
// again only where the row was changed, and the change has answered that the session has no path.
func (s Store) Admit(ctx context.Context, rules Rules, l Login) (Admission, *Refused, error) {
	if rules.Offer == Restoring {
		return Admission{}, &Refused{Code: RefusedTryAgain}, nil
	}
	programs := l.programs()
	for {
		now, err := s.askForThePath(ctx, l.Session)
		if err != nil {
			return Admission{}, nil, err
		}
		h, link, err := now.held()
		if err != nil {
			return Admission{}, nil, err
		}
		path, judged := h.path, rules.judge(l, h)
		switch {
		case judged.refused != "":
			return Admission{}, &Refused{Code: judged.refused}, nil
		case h.isOver() && judged.twoSubscribes():
			return Admission{Path: Native, Link: link, TwoSubscribes: true}, nil, nil
		}
		var kept bool
		if now.found && path != Ended {
			kept, err = s.note(ctx, l.Session, now.row, l.Holder, programs, l.Actor, true)
		} else {
			if !path.Known() {
				path, link = judged.first, logindb.NewID()
			}
			kept, err = s.storeFirst(ctx, l, path, link, programs)
		}
		if err != nil {
			return Admission{}, nil, err
		}
		if kept {
			return Admission{Path: path, Link: link, TwoSubscribes: judged.twoSubscribes()}, nil, nil
		}
	}
}

func (s Store) insertPath() string {
	return `insert into ` + s.table("session_paths") + ` as p (session, path, link, set_at, used_at, holder, programs, actor)
		select $1::text, $2::text, $3::text, clock_timestamp(), clock_timestamp(), nullif($4::text, ''), $5::text[], $6::boolean
		where $2::text <> 'legacy' or not ` + s.oldPathHasEnded() + overARowThatCountsAsNone +
		` or excluded.path = 'native' and ` + s.pathOfARow() + ` = 'ended'`
}

func (s Store) storeFirst(ctx context.Context, l Login, path Path, link string, programs []Path) (bool, error) {
	first, err := s.write(ctx, s.Pool, l.Session, s.insertPath(), l.Session, path, link, l.Holder, programs, l.Actor)
	if err != nil {
		return false, fmt.Errorf("sessionpath: store a session's first path: %w", err)
	}
	return first, nil
}

// Sweep deletes the rows that count as none, the longest unused first and at most 10,000. It leaves a row
// that another transaction has locked to a later sweep: a connection can be renewing its path, and a sweep
// that waits for one row while it has others locked could hold up a batch of logins.
func (s Store) Sweep(ctx context.Context) error {
	err := logindb.DeleteInBatches(ctx, s.Pool, `with over as materialized (select p.session from `+s.table("session_paths")+` p
		where not `+counts+` order by p.used_at limit $1 for update skip locked)
		delete from `+s.table("session_paths")+` kept using over where kept.session = over.session`)
	if err != nil {
		return fmt.Errorf("sessionpath: delete the paths that count as none: %w", err)
	}
	return nil
}
