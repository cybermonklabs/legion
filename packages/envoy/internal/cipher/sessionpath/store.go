package sessionpath

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store holds the paths and their changes in the tables of Schema, which logindb makes.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
}

// ErrUnknownPath is a stored word that this release does not know for a path.
var ErrUnknownPath = errors.New("sessionpath: a path is stored that this release does not know")

const counts = `(p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '33 days')`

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

func (s Store) table(name string) string { return pgx.Identifier{s.Schema, name}.Sanitize() }

func (s Store) selectPath(lock string) string {
	return `select p.path, p.link, coalesce(p.holder, ''), p.programs, p.actor, p.used_at <= clock_timestamp() - interval '1 day'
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
	case !p.path.Known():
		return p, true, ErrUnknownPath
	}
	return p, true, nil
}

const changeColumns = `c.place, c.link, c.transfer, c.from_path, c.to_path, c.at, c.from_path_ends, clock_timestamp() >= c.from_path_ends`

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
	return `select ` + changeColumns + ` from ` + s.table("session_path_changes") + ` c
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
	row    storedPath
	found  bool
	newest *RecordedChange
}

func (n rowAndNewestChange) path() (Path, error) {
	if n.found {
		return n.row.path, nil
	}
	path, _, err := withoutARow(n.newest)
	return path, err
}

func (n rowAndNewestChange) place() *int64 {
	if n.newest == nil {
		return new(int64)
	}
	return &n.newest.Place
}

func (s Store) selectRowAndNewestChange() string {
	return `select p.session is not null, coalesce(p.path, ''), coalesce(p.link, ''), coalesce(p.holder, ''), p.programs,
			coalesce(p.actor, false), coalesce(p.used_at <= clock_timestamp() - interval '1 day', false),
			coalesce(c.place, 0), coalesce(c.link, ''), coalesce(c.to_path, '')
		from (select $1::text as session) asked
		left join ` + s.table("session_paths") + ` p on p.session = asked.session and ` + counts + `
		left join lateral (select n.place, n.link, n.to_path from ` + s.table("session_path_changes") + ` n
			where n.session = asked.session order by n.place desc limit 1) c on true`
}

func (s Store) rowAndNewestChange(ctx context.Context, session string) (rowAndNewestChange, error) {
	var now rowAndNewestChange
	var newest RecordedChange
	if err := s.Pool.QueryRow(ctx, s.selectRowAndNewestChange(), session).
		Scan(&now.found, &now.row.path, &now.row.link, &now.row.holder, &now.row.programs, &now.row.actor, &now.row.usedLongAgo,
			&newest.Place, &newest.Link, &newest.To); err != nil {
		return rowAndNewestChange{}, fmt.Errorf("sessionpath: read the stored path and the newest change: %w", err)
	}
	if now.found && !now.row.path.Known() {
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
	case !path.Known():
		return StoredUnknown
	}
	return string(path)
}

func newLink() string {
	link := make([]byte, 32)
	_, _ = rand.Read(link)
	return hex.EncodeToString(link)
}

func knownOf(programs []Path) []Path {
	if programs == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(programs), func(p Path) bool { return !p.Known() })
}

// Stored answers the path of l's session as it is now, whatever l was told, and why the hub gives
// l's program no mail, as Standing says it. The path is StoredUnknown while rules say Restoring.
func (s Store) Stored(ctx context.Context, rules Rules, l Login) (Standing, error) {
	if rules.Offer == Restoring {
		return Standing{Path: StoredUnknown, Problem: TryAgain}, nil
	}
	now, err := s.rowAndNewestChange(ctx, l.Session)
	if err != nil {
		return Standing{}, err
	}
	path, err := now.path()
	if err != nil {
		return Standing{}, err
	}
	return rules.standing(l, path, now.place()), nil
}

// Serves answers what Stored answers, to a listener that is about to serve l's session on Legacy, and
// keeps a stored Legacy from lapsing: it renews the day of its last use alone. A session without a path
// gets Legacy where Admit would store Legacy for l. Where Admit would store another path or refuse l,
// nothing is stored, and the answer is StoredNone with TryAgain.
func (s Store) Serves(ctx context.Context, rules Rules, l Login) (Standing, error) {
	if rules.Offer == Restoring {
		return s.Stored(ctx, rules, l)
	}
	for {
		now, err := s.rowAndNewestChange(ctx, l.Session)
		if err != nil {
			return Standing{}, err
		}
		path, err := now.path()
		if err != nil {
			return Standing{}, err
		}
		kept := true
		switch {
		case path == "" && (l.firstPath() != Legacy || rules.judge(l, "").refused != ""):
			return Standing{Path: StoredNone, Place: now.place(), Problem: TryAgain}, nil
		case path == "":
			path = Legacy
			kept, err = s.storeFirst(ctx, l, path, newLink(), l.programs())
		case path == Legacy:
			kept, err = s.note(ctx, l.Session, now.row, "", nil, false, true)
		}
		if err != nil {
			return Standing{}, err
		}
		if kept {
			return rules.standing(l, path, now.place()), nil
		}
	}
}

// Tell answers the path that a token names. It stores what the request says of its program and its
// holder where the session has a path, also while rules say Restoring, and stores no path: the
// first login does. A request that names no program gets neither field, but an actor's always gets
// them.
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
	path, err := now.path()
	if err != nil {
		return Told{}, err
	}
	if path == "" {
		if path, err = s.newSessionsPath(ctx, rules, r, programs); err != nil {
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
		now, err := s.rowAndNewestChange(ctx, r.Session)
		if err != nil || !now.found {
			return now, err
		}
		if noted, err := s.note(ctx, r.Session, now.row, r.Holder, programs, r.Actor, false); err != nil || noted {
			return now, err
		}
	}
}

func (s Store) updateNote() string {
	return `update ` + s.table("session_paths") + ` set
			holder = case when holder is null or holder like 'service:%' and $3 like 'person:%' then nullif($3, '') else holder end,
			programs = coalesce($4, programs),
			actor = actor or $5,
			used_at = case when $6 and used_at <= clock_timestamp() - interval '1 day' then clock_timestamp() else used_at end
		where session = $1 and link = $2`
}

func (s Store) note(ctx context.Context, session string, stored storedPath, holder string, programs []Path, actor, used bool) (bool, error) {
	news := takesThePlaceOf(holder, stored.holder) ||
		programs != nil && (stored.programs == nil || !slices.Equal(stored.programs, programs)) ||
		actor && !stored.actor ||
		used && stored.usedLongAgo
	if !news {
		return true, nil
	}
	tag, err := s.Pool.Exec(ctx, s.updateNote(), session, stored.link, holder, programs, actor, used)
	if err != nil {
		return false, fmt.Errorf("sessionpath: store what a program can run: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s Store) newSessionsPath(ctx context.Context, rules Rules, r TokenRequest, programs []Path) (Path, error) {
	if !slices.Contains(canRun(r.Actor, programs), Native) {
		return Legacy, nil
	}
	replaced, err := s.replacedPath(ctx, r.Holder, r.Replaces)
	if err != nil {
		return "", err
	}
	if replaced == Native || rules.Offers(r.Session) && (r.Actor || rules.NewSessions == Native) {
		return Native, nil
	}
	return Legacy, nil
}

func (s Store) replacedPath(ctx context.Context, holder string, names []string) (Path, error) {
	if holder == "" || len(names) == 0 {
		return "", nil
	}
	names = names[:min(len(names), ReplacesLimit)]
	rows, err := s.Pool.Query(ctx, `select p.session, p.path from `+s.table("session_paths")+` p
		where p.session = any($1) and p.holder = $2 and `+counts, names, holder)
	if err != nil {
		return "", fmt.Errorf("sessionpath: read the replaced sessions: %w", err)
	}
	paths := map[string]Path{}
	var name string
	var path Path
	if _, err := pgx.ForEachRow(rows, []any{&name, &path}, func() error {
		paths[name] = path
		return nil
	}); err != nil {
		return "", fmt.Errorf("sessionpath: read the replaced sessions: %w", err)
	}
	for _, name := range names {
		if path, counting := paths[name]; counting {
			if !path.Known() {
				return "", ErrUnknownPath
			}
			return path, nil
		}
	}
	return "", nil
}

const sharedLock = ` and set_config('synchronous_commit', 'off', true) is not null for share`

// PrepareAdmit prepares each statement of Admit on conn, so that a login waits for one answer a
// statement on it: pgx finds a statement again that was prepared with its text as its name.
func (s Store) PrepareAdmit(ctx context.Context, conn *pgx.Conn) error {
	for _, statement := range []string{s.selectPath(sharedLock), s.selectNewestChange(), s.insertPath(), s.updateNote()} {
		if _, err := conn.Prepare(ctx, statement, statement); err != nil {
			return fmt.Errorf("sessionpath: prepare the statements of a login: %w", err)
		}
	}
	return nil
}

// Admit judges a login by the stored path of its session, and stores the path that its token was
// told where there is none.
//
// It reads the path in one statement of its own, with a shared lock: the read waits for each change
// that has its time and is not committed, and no login keeps a lock that the next change waits for.
// Postgres logs that lock, which need not outlive a crash, so the statement does not wait for the disk.
func (s Store) Admit(ctx context.Context, rules Rules, l Login) (Admission, *Refused, error) {
	if rules.Offer == Restoring {
		return Admission{}, &Refused{Code: RefusedTryAgain}, nil
	}
	programs := l.programs()
	for {
		stored, found, err := s.storedPath(ctx, s.Pool, l.Session, sharedLock)
		if err != nil {
			return Admission{}, nil, err
		}
		path, link := stored.path, stored.link
		if !found {
			newest, err := s.newestChange(ctx, s.Pool, l.Session)
			if err != nil {
				return Admission{}, nil, err
			}
			if path, link, err = withoutARow(newest); err != nil {
				return Admission{}, nil, err
			}
		}
		judged := rules.judge(l, path)
		if judged.refused != "" {
			return Admission{}, &Refused{Code: judged.refused}, nil
		}
		var kept bool
		if found {
			kept, err = s.note(ctx, l.Session, stored, l.Holder, programs, l.Actor, true)
		} else {
			if path == "" {
				path, link = l.firstPath(), newLink()
			}
			kept, err = s.storeFirst(ctx, l, path, link, programs)
		}
		if err != nil {
			return Admission{}, nil, err
		}
		if kept {
			return Admission{Path: path, Link: link, TwoSubscribes: judged.problem == ProgramTooOld}, nil, nil
		}
	}
}

func (s Store) insertPath() string {
	return `insert into ` + s.table("session_paths") + ` as p (session, path, link, set_at, used_at, holder, programs, actor)
		values ($1, $2, $3, clock_timestamp(), clock_timestamp(), nullif($4, ''), $5, $6)` + overARowThatCountsAsNone
}

func (s Store) storeFirst(ctx context.Context, l Login, path Path, link string, programs []Path) (bool, error) {
	tag, err := s.Pool.Exec(ctx, s.insertPath(), l.Session, path, link, l.Holder, programs, l.Actor)
	if err != nil {
		return false, fmt.Errorf("sessionpath: store a session's first path: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

const sweepBatch = 1000

// Sweep deletes the rows that count as none, the longest unused first and at most 10,000. It asks for
// their age once more at the delete: a connection can renew its path while the delete waits for the row.
func (s Store) Sweep(ctx context.Context) error {
	for range 10 {
		tag, err := s.Pool.Exec(ctx, `delete from `+s.table("session_paths")+` p where p.session in (select p.session from `+s.table("session_paths")+` p
			where not `+counts+` order by p.used_at limit $1) and not `+counts, sweepBatch)
		if err != nil {
			return fmt.Errorf("sessionpath: delete the paths that count as none: %w", err)
		}
		if tag.RowsAffected() < sweepBatch {
			return nil
		}
	}
	return nil
}
