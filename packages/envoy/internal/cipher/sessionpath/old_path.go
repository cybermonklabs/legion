package sessionpath

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type held struct {
	path         Path
	movedBack    bool
	oldPathEnded bool
}

func (h held) isOver() bool { return h.path == Ended || h.path == "" && h.oldPathEnded }

func (h held) stands() Path {
	if h.path == "" && h.movedBack {
		return Legacy
	}
	return h.path
}

func (r Rules) pathWithoutTheOldOne(session string, actor bool, programs []Path, h held) (Path, Problem) {
	switch {
	case h.movedBack:
		return "", OldPathEnded
	case !slices.Contains(canRun(actor, programs), Native):
		return Native, ProgramTooOld
	case native.ValidNativeSessionID(session) && (h.oldPathEnded || r.Offers(session) && (actor || r.NewSessions == Native)):
		return Native, ""
	}
	return "", OldPathEnded
}

func (r Rules) judgeWithoutTheOldPath(l Login, h held) judgement {
	path, problem := r.pathWithoutTheOldOne(l.Session, l.Actor, l.programs(), h)
	told := l.Told
	saysNothing := told.Path == "" && told.Problem == ""
	switch {
	case saysNothing && l.Actor,
		told.Path != "" && told.Path != path,
		told.Path == "" && told.Problem != "" && told.Problem != problem:
		return judgement{refused: RefusedGetNewToken, problem: told.staysAfterANewToken()}
	}
	return judgement{problem: problem, first: path}
}

func (j judgement) twoSubscribes() bool {
	return j.refused == "" && (j.problem == ProgramTooOld || j.problem == OldPathEnded)
}

func (t Told) staysAfterANewToken() Problem {
	if t.Path != "" || t.Problem == OldPathEnded {
		return ""
	}
	return t.Problem
}

func (s Store) oldPathHasEnded() string {
	return `(select o.ended from ` + s.table("old_path") + ` o where o.id)`
}

func (s Store) pathOfARow() string {
	return `case when p.path = 'legacy' and ` + s.oldPathHasEnded() + ` then 'ended' else p.path end`
}

func (s Store) hasOldPathEnded(ctx context.Context, q queryer) (ended bool, err error) {
	if err := q.QueryRow(ctx, `select `+s.oldPathHasEnded()).Scan(&ended); err != nil {
		return false, fmt.Errorf("sessionpath: read whether the old path has ended: %w", err)
	}
	return ended, nil
}

// Left is a session that keeps the stack's old path from ending: Path is Legacy, or a word that this release
// does not know. Programs is what its program can run, nil where it has not said so. MovedBack is a session
// whose path was changed before: it comes to Native by another move alone, however long it was away.
type Left struct {
	Session, Holder string
	Path            Path
	Programs        []Path
	UsedAt          time.Time
	MovedBack       bool
}

// NativeCanName reports whether the session can move to Native: one whose id Native cannot name can only end.
func (l Left) NativeCanName() bool { return native.ValidNativeSessionID(l.Session) }

// EndOldPath ends Legacy for the whole stack, once and for every copy of the service, or answers the sessions
// that are left on it and ends nothing. A session without a change whose noted use is 25 hours old is not left:
// its row stays, and reads as Ended from then on. A use is noted every hour, and a session at work signs in or
// is served every 15 minutes, so such a session was away for more than 23 hours. Where the path has ended
// before, no session is read.
//
// It reads the paths and ends the old one under a lock that each statement which stores or renews a Legacy
// waits for. Such a statement asks again whether the path has ended, and stores nothing then. Where a session
// is left already before the lock, it takes none, so a copy that starts again and again holds up no sign-in.
//
// Afterwards a session without a path, or one that reads Ended, gets Native where its program can run it.
// One that was moved back to Legacy gets no path any more: the service that reads the mail of Native answers
// it nothing until another move brings it there, and no move begins at Ended.
func (s Store) EndOldPath(ctx context.Context, by string) (left []Left, err error) {
	err = s.in(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		if ended, err := s.hasOldPathEnded(ctx, tx); err != nil || ended {
			return false, err
		}
		if left, err = s.leftOnTheOldPath(ctx, tx); err != nil || len(left) > 0 {
			return false, err
		}
		if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
			return false, fmt.Errorf("sessionpath: bound the wait for the paths: %w", err)
		}
		if _, err := tx.Exec(ctx, `lock table `+s.table("session_paths")+` in share row exclusive mode`); err != nil {
			return false, fmt.Errorf("sessionpath: hold the paths: %w", err)
		}
		if left, err = s.leftOnTheOldPath(ctx, tx); err != nil || len(left) > 0 {
			return false, err
		}
		if _, err := tx.Exec(ctx, `update `+s.table("old_path")+` set ended = true, changed_at = clock_timestamp(), changed_by = $1 where not ended`, by); err != nil {
			return false, fmt.Errorf("sessionpath: store that the old path has ended: %w", err)
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return left, nil
}

func (s Store) leftOnTheOldPath(ctx context.Context, tx pgx.Tx) ([]Left, error) {
	rows, err := tx.Query(ctx, `select * from (
			select p.session, coalesce(p.holder, '') as holder, p.path, p.programs, p.actor, p.used_at,
				exists (select from `+s.table("session_path_changes")+` c where c.session = p.session) as moved
			from `+s.table("session_paths")+` p where p.path not in ('native', 'ended') and `+counts+`
		) p where p.path <> 'legacy' or p.moved or p.used_at > clock_timestamp() - `+holdsTheEnd+` order by p.session`)
	if err != nil {
		return nil, fmt.Errorf("sessionpath: read the sessions on the old path: %w", err)
	}
	left, err := pgx.CollectRows(rows, scanLeft)
	if err != nil {
		return nil, fmt.Errorf("sessionpath: read the sessions on the old path: %w", err)
	}
	return left, nil
}

func scanLeft(row pgx.CollectableRow) (Left, error) {
	var l Left
	var actor bool
	err := row.Scan(&l.Session, &l.Holder, &l.Path, &l.Programs, &actor, &l.UsedAt, &l.MovedBack)
	l.Programs = canRun(actor, l.Programs)
	return l, err
}

// OldPath is whether the stack's old path has ended, and who changed that last and when: "" and the zero time
// where nobody has.
type OldPath struct {
	Ended bool
	At    time.Time
	By    string
}

// ResumeOldPath takes the end of the old path back. Each session that read as Ended because of it is on Legacy
// again.
func (s Store) ResumeOldPath(ctx context.Context, by string) (OldPath, error) {
	var now OldPath
	err := s.in(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `update `+s.table("old_path")+` set ended = false, changed_at = clock_timestamp(), changed_by = $1 where ended`, by); err != nil {
			return false, fmt.Errorf("sessionpath: take the end of the old path back: %w", err)
		}
		if err := tx.QueryRow(ctx, `select o.ended, coalesce(o.changed_at, 'epoch'), coalesce(o.changed_by, '') from `+s.table("old_path")+` o where o.id`).
			Scan(&now.Ended, &now.At, &now.By); err != nil {
			return false, fmt.Errorf("sessionpath: read whether the old path has ended: %w", err)
		}
		return true, nil
	})
	if err != nil {
		return OldPath{}, err
	}
	if now.By == "" {
		now.At = time.Time{}
	}
	return now, nil
}

// EndSession stores Ended for a session on Legacy and answers since when it has ended. The same request again
// answers the first end. It is no change: the session's changes stay as they are. A session on another path
// is RefusedOtherPath, one without a path RefusedNoPath. The caller sends none while its rules say Restoring.
func (s Store) EndSession(ctx context.Context, session string) (since time.Time, refused *ChangeRefused, err error) {
	err = s.in(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		now, err := s.lockAndTakeTheTime(ctx, tx, session)
		if err != nil {
			return false, err
		}
		newest, err := s.newestChange(ctx, tx, session)
		if err != nil {
			return false, err
		}
		var path Path
		err = tx.QueryRow(ctx, `select p.path, p.set_at from `+s.table("session_paths")+` p where p.session = $1 and `+counts, session).Scan(&path, &since)
		if errors.Is(err, pgx.ErrNoRows) {
			path, _, err = withoutARow(newest)
		}
		switch {
		case err != nil:
			return false, fmt.Errorf("sessionpath: read the path that is to end: %w", err)
		case !path.isStored() && path != "":
			return false, ErrUnknownPath
		case path == Ended:
			return false, nil
		case path == "":
			refused = &ChangeRefused{Code: RefusedNoPath, Changed: answer(path, newest)}
			return false, nil
		case path != Legacy:
			refused = &ChangeRefused{Code: RefusedOtherPath, Changed: answer(path, newest)}
			return false, nil
		}
		since = now
		return true, s.setPath(ctx, tx, session, Ended, logindb.NewID(), now)
	})
	if err != nil || refused != nil {
		return time.Time{}, refused, err
	}
	return since, nil, nil
}
