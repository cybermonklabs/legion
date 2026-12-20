package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// The states of a GitHub write's attempt in github_write_keys (migration 0066, which says what
// each means). Sending, unresolved and undelivered are open: github_write_keys_open holds one open
// row per key, so an identical write joins it. Done, refused and lapsed are closed.
const (
	GitHubWriteSending     = "sending"
	GitHubWriteDone        = "done"
	GitHubWriteRefused     = "refused"
	GitHubWriteUnresolved  = "unresolved"
	GitHubWriteUndelivered = "undelivered"
	GitHubWriteLapsed      = "lapsed"
)

// githubWriteAnswerBound is the most of an answer's body a row keeps: a larger answer is kept as its
// status alone, as the column's check holds it.
const githubWriteAnswerBound = 1 << 20

// githubWriteKeep is how long a row is kept after its first send, and githubWritePrune how many of
// the rows past it one admission deletes, so a burst of old rows is swept a hundred at a time by the
// admissions that follow rather than in one statement no write should wait on.
const (
	githubWriteKeep  = 24 * time.Hour
	githubWritePrune = 100
)

// githubWriteAdmitTries bounds how often one admission tries its insert again: once the open row
// it conflicted with has closed between the insert and the read of that row, which a settle in the
// moment between the two statements does.
const githubWriteAdmitTries = 3

// GitHubWrite is one attempt of a GitHub write the proxy is about to send: the attempt's id (16
// lowercase hex digits, the marker a comment's body carries), the key every identical write shares
// (the SHA-256 the proxy makes of what names the write), what it is - its enrollment, session,
// account, method, target and class - and its holder, the random id of the one call that sends it.
type GitHubWrite struct {
	Attempt      string
	Key          []byte
	EnrollmentID string
	Session      string
	Account      string
	Method       string
	Target       string
	Class        string
	Holder       string
}

// GitHubWriteRow is the row of one attempt as the table holds it: the write, where it stands, when
// it was first and last sent and when its holder took it, and the answer the proxy kept of it (a
// status of 0, a nil body and an empty URL where none was kept).
type GitHubWriteRow struct {
	GitHubWrite
	State        string
	FirstSent    time.Time
	LastSent     time.Time
	HeldAt       time.Time
	AnswerStatus int
	AnswerBody   []byte
	ObjectURL    string
}

// GitHubWriteOutcome is where a holder leaves its attempt: the state, and the answer GitHub gave it
// that a joined write is answered with (a status of 0 where it gave none, a body past
// githubWriteAnswerBound kept as none).
type GitHubWriteOutcome struct {
	State     string
	Status    int
	Body      []byte
	ObjectURL string
}

// GitHubWriteTimes is the moment a call acts at, on its own clock, and the two spans the proxy
// keys under: Window, how long from its last send an open row joins an identical write, and Hold,
// how long a sending row's holder may hold it before the row is taken as held by a call that is
// gone.
type GitHubWriteTimes struct {
	Now    time.Time
	Window time.Duration
	Hold   time.Duration
}

// githubWriteColumns are the columns scanGitHubWrite reads, in its order.
const githubWriteColumns = `attempt, key, enrollment_id::text, session, account, method, target, class, holder,
	state, first_sent, last_sent, held_at, answer_status, answer_body, object_url`

// scanGitHubWrite reads one row of githubWriteColumns.
func scanGitHubWrite(row pgx.Row) (GitHubWriteRow, error) {
	var r GitHubWriteRow
	var status *int64
	var objectURL *string
	err := row.Scan(&r.Attempt, &r.Key, &r.EnrollmentID, &r.Session, &r.Account, &r.Method, &r.Target, &r.Class, &r.Holder,
		&r.State, &r.FirstSent, &r.LastSent, &r.HeldAt, &status, &r.AnswerBody, &objectURL)
	if err != nil {
		return GitHubWriteRow{}, err
	}
	if status != nil {
		r.AnswerStatus = int(*status)
	}
	if objectURL != nil {
		r.ObjectURL = *objectURL
	}
	return r, nil
}

// AdmitGitHubWrite admits w at at.Now: it inserts w's row, sending and held by w.Holder, and
// answers true, unless a row of w's key answers it in its place: an open row, or a done row of a
// 2xx answer that had no body (kept as a body of no bytes) whose last send is inside at.Window.
// The proxy learns that a copy of an answer to gh failed only from a write of its body, so an
// answer of no body - a workflow dispatch's 204 - may never have reached gh, and the same write
// run again is given it rather than sent a second time. In the same transaction, first, it deletes
// up to githubWritePrune rows first sent more than githubWriteKeep before at.Now, oldest first,
// and lapses the open row of w's key whose last send is at.Window old - an unresolved or
// undelivered row, or a sending one whose holder has held it at.Hold - so the write after a
// window is a new attempt. The transaction is read committed: an insert that waited on another
// admission's open row reads, in a statement of its own, the row that admission committed, where
// under repeatable read it would fail to serialize.
func (s *Store) AdmitGitHubWrite(ctx context.Context, w GitHubWrite, at GitHubWriteTimes) (admitted bool, open GitHubWriteRow, err error) {
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		admitted, open = false, GitHubWriteRow{}
		if _, err := tx.Exec(ctx, `delete from github_write_keys where attempt in (
			select attempt from github_write_keys where first_sent < $1 order by first_sent limit $2)`,
			at.Now.Add(-githubWriteKeep), githubWritePrune); err != nil {
			return fmt.Errorf("delete the GitHub write keys past a day: %w", err)
		}
		if _, err := tx.Exec(ctx, `update github_write_keys set state = 'lapsed'
			where key = $1 and last_sent < $2
				and (state in ('unresolved', 'undelivered') or (state = 'sending' and held_at < $3))`,
			w.Key, at.Now.Add(-at.Window), at.Now.Add(-at.Hold)); err != nil {
			return fmt.Errorf("lapse the GitHub write key's open row past its window: %w", err)
		}
		bodyless, err := scanGitHubWrite(tx.QueryRow(ctx, `select `+githubWriteColumns+` from github_write_keys
			where key = $1 and state = 'done' and answer_status between 200 and 299
				and octet_length(answer_body) = 0 and last_sent >= $2
			order by last_sent desc limit 1`, w.Key, at.Now.Add(-at.Window)))
		if err == nil {
			open = bodyless
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the GitHub write key's done row of no body: %w", err)
		}
		for range githubWriteAdmitTries {
			inserted, err := tx.Exec(ctx, `insert into github_write_keys
				(attempt, key, enrollment_id, session, account, method, target, class, state, first_sent, last_sent, holder, held_at)
				values ($1, $2, $3, $4, $5, $6, $7, $8, 'sending', $9, $9, $10, $9)
				on conflict (key) where state in ('sending', 'unresolved', 'undelivered') do nothing`,
				w.Attempt, w.Key, w.EnrollmentID, w.Session, w.Account, w.Method, w.Target, w.Class, at.Now, w.Holder)
			if err != nil {
				return fmt.Errorf("admit the GitHub write's attempt: %w", err)
			}
			if inserted.RowsAffected() == 1 {
				admitted = true
				return nil
			}
			row, err := scanGitHubWrite(tx.QueryRow(ctx, `select `+githubWriteColumns+` from github_write_keys
				where key = $1 and state in ('sending', 'unresolved', 'undelivered')`, w.Key))
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read the GitHub write key's open row: %w", err)
			}
			open = row
			return nil
		}
		return fmt.Errorf("admit the GitHub write's attempt: its key's open row closed under each of %d inserts", githubWriteAdmitTries)
	})
	return admitted, open, err
}

// ClaimGitHubWrite makes holder the holder of attempt's row, sending, held at at.Now, where the row
// is open for a claim: unresolved with its last send inside at.Window, or sending and held at.Hold
// by a holder that is gone. It answers the row as the claim left it, and false where it took
// nothing, which is every claim of a row another call took first.
func (s *Store) ClaimGitHubWrite(ctx context.Context, attempt, holder string, at GitHubWriteTimes) (GitHubWriteRow, bool, error) {
	row, err := scanGitHubWrite(s.Pool.QueryRow(ctx, `update github_write_keys set state = 'sending', holder = $2, held_at = $3
		where attempt = $1 and last_sent >= $4 and (state = 'unresolved' or (state = 'sending' and held_at < $5))
		returning `+githubWriteColumns, attempt, holder, at.Now, at.Now.Add(-at.Window), at.Now.Add(-at.Hold)))
	if errors.Is(err, pgx.ErrNoRows) {
		return GitHubWriteRow{}, false, nil
	}
	if err != nil {
		return GitHubWriteRow{}, false, fmt.Errorf("claim the GitHub write's attempt: %w", err)
	}
	return row, true, nil
}

// ResendGitHubWrite stamps attempt's row as sent again at now by holder, who still holds it: its
// last send and its hold move to now, its first send stays. It answers false where holder holds the
// row no longer.
func (s *Store) ResendGitHubWrite(ctx context.Context, attempt, holder string, now time.Time) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `update github_write_keys set last_sent = $3, held_at = $3
		where attempt = $1 and holder = $2 and state = 'sending'`, attempt, holder, now)
	if err != nil {
		return false, fmt.Errorf("stamp the GitHub write's attempt sent again: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// SettleGitHubWrite leaves attempt's row where outcome says, with its answer, where holder still
// holds it sending, and answers false where holder holds it no longer: another call claimed it as
// held by a call that is gone, and that call settles it.
func (s *Store) SettleGitHubWrite(ctx context.Context, attempt, holder string, outcome GitHubWriteOutcome) (bool, error) {
	var status *int64
	if outcome.Status != 0 {
		status = new(int64(outcome.Status))
	}
	body := outcome.Body
	if len(body) > githubWriteAnswerBound {
		body = nil
	}
	var objectURL *string
	if outcome.ObjectURL != "" {
		objectURL = new(outcome.ObjectURL)
	}
	tag, err := s.Pool.Exec(ctx, `update github_write_keys set state = $3, answer_status = $4, answer_body = $5, object_url = $6
		where attempt = $1 and holder = $2 and state = 'sending'`, attempt, holder, outcome.State, status, body, objectURL)
	if err != nil {
		return false, fmt.Errorf("settle the GitHub write's attempt %s: %w", outcome.State, err)
	}
	return tag.RowsAffected() == 1, nil
}

// CloseGitHubWrite closes attempt's undelivered row in state, done or refused, once its kept answer
// has reached a caller, and answers false where the row is undelivered no longer.
func (s *Store) CloseGitHubWrite(ctx context.Context, attempt, state string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `update github_write_keys set state = $2 where attempt = $1 and state = 'undelivered'`, attempt, state)
	if err != nil {
		return false, fmt.Errorf("close the GitHub write's delivered attempt: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReadGitHubWrite answers attempt's row.
func (s *Store) ReadGitHubWrite(ctx context.Context, attempt string) (GitHubWriteRow, error) {
	row, err := scanGitHubWrite(s.Pool.QueryRow(ctx, `select `+githubWriteColumns+` from github_write_keys where attempt = $1`, attempt))
	if err != nil {
		return GitHubWriteRow{}, fmt.Errorf("read the GitHub write's attempt: %w", err)
	}
	return row, nil
}

// AwaitGitHubWrite reads attempt's row each second on c until it leaves sending, its holder has
// held it hold (a holder that is gone), or bound has passed since the wait began, and answers it as
// it then stands. It answers ctx's error where ctx ends first.
func (s *Store) AwaitGitHubWrite(ctx context.Context, attempt string, c clock.Clock, bound, hold time.Duration) (GitHubWriteRow, error) {
	until := c.Now().Add(bound)
	for {
		row, err := s.ReadGitHubWrite(ctx, attempt)
		if err != nil {
			return GitHubWriteRow{}, err
		}
		now := c.Now()
		if row.State != GitHubWriteSending || row.HeldAt.Before(now.Add(-hold)) || !now.Before(until) {
			return row, nil
		}
		if err := c.Sleep(ctx, min(time.Second, until.Sub(now))); err != nil {
			return row, err
		}
	}
}
