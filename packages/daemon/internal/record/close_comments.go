package record

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type CloseComment struct {
	Key, Issue, Repo, Digest string
	Number                   int
}

func NewCloseComment(issue, repo string, number int, body string) CloseComment {
	digest := sha256.Sum256([]byte(body))
	c := CloseComment{Issue: issue, Repo: repo, Number: number, Digest: hex.EncodeToString(digest[:])}
	c.Key = closeCommentKey(repo, number, c.Digest)
	return c
}

func CloseCommentKey(repo string, number int, body string) string {
	return NewCloseComment("", repo, number, body).Key
}

func closeCommentKey(repo string, number int, digest string) string {
	encoded, _ := json.Marshal(struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		Method string `json:"method"`
		Path   string `json:"path"`
		Body   string `json:"body"`
	}{strings.ToLower(repo), number, "POST", fmt.Sprintf("/issues/%d/comments", number), digest})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type CloseCommentState int

const (
	CloseCommentSend CloseCommentState = iota + 1
	CloseCommentPosted
	CloseCommentUnresolved
)

func (s CloseCommentState) String() string {
	switch s {
	case CloseCommentSend:
		return "send"
	case CloseCommentPosted:
		return "posted"
	case CloseCommentUnresolved:
		return "unresolved"
	}
	return fmt.Sprintf("CloseCommentState(%d)", int(s))
}

type CloseCommentAdmission struct {
	State     CloseCommentState
	Attempted time.Time
	Marker    string
}

func (s *Postgres) AdmitCloseComment(ctx context.Context, tx pgx.Tx, c CloseComment, now time.Time) (CloseCommentAdmission, error) {
	describe := fmt.Sprintf("admit the close comment %s on %s#%d of %s", c.Key, c.Repo, c.Number, c.Issue)
	if _, err := tx.Exec(ctx, `insert into close_comments (key, issue, repo, number, body_digest, marker) values ($1, $2, $3, $4, $5, $6)
		on conflict (key) do nothing`, c.Key, c.Issue, c.Repo, c.Number, c.Digest, c.Key[:16]); err != nil {
		return CloseCommentAdmission{}, fmt.Errorf("%s: %w", describe, err)
	}
	admitted := CloseCommentAdmission{State: CloseCommentSend}
	err := tx.QueryRow(ctx, `update close_comments set attempted_at = $2 where key = $1 and attempted_at is null and posted_at is null
		returning attempted_at, marker`, c.Key, now).Scan(&admitted.Attempted, &admitted.Marker)
	if err == nil {
		return admitted, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CloseCommentAdmission{}, fmt.Errorf("%s: %w", describe, err)
	}
	var stored *time.Time
	var posted bool
	if err := tx.QueryRow(ctx, `select attempted_at, posted_at is not null, marker from close_comments where key = $1`, c.Key).
		Scan(&stored, &posted, &admitted.Marker); err != nil {
		return CloseCommentAdmission{}, fmt.Errorf("%s: %w", describe, err)
	}
	if posted {
		return CloseCommentAdmission{State: CloseCommentPosted, Marker: admitted.Marker}, nil
	}
	if stored == nil {
		return CloseCommentAdmission{}, fmt.Errorf("%s: another run cleared its attempt while this one read it", describe)
	}
	return CloseCommentAdmission{State: CloseCommentUnresolved, Attempted: *stored, Marker: admitted.Marker}, nil
}

func (s *Postgres) ReattemptCloseComment(ctx context.Context, tx pgx.Tx, key string, attempted, now time.Time) (time.Time, bool, error) {
	var moved time.Time
	err := tx.QueryRow(ctx, `update close_comments set attempted_at = $3 where key = $1 and attempted_at = $2 and posted_at is null
		returning attempted_at`, key, attempted, now).Scan(&moved)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("send the close comment %s again: %w", key, err)
	}
	return moved, true, nil
}

func (s *Postgres) RecordCloseComment(ctx context.Context, tx pgx.Tx, key string, commentID int64, now time.Time) error {
	tag, err := tx.Exec(ctx, `update close_comments set posted_at = $2, comment_id = nullif($3::bigint, 0) where key = $1`, key, now, commentID)
	if err != nil {
		return fmt.Errorf("record the close comment %s: %w", key, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the close comment %s: no row holds its key", key)
	}
	return nil
}

func (s *Postgres) ClearCloseCommentAttempt(ctx context.Context, tx pgx.Tx, key string, attempted time.Time) error {
	if _, err := tx.Exec(ctx, `update close_comments set attempted_at = null where key = $1 and attempted_at = $2 and posted_at is null`,
		key, attempted); err != nil {
		return fmt.Errorf("clear the refused attempt of the close comment %s: %w", key, err)
	}
	return nil
}

func renameCloseComments(ctx context.Context, tx pgx.Tx, issue, from, to string) (int, error) {
	describe := fmt.Sprintf("write %s over %s on the close comments of %s", to, from, issue)
	rows, err := tx.Query(ctx, `select key, number, body_digest from close_comments where issue = $1 and lower(repo) = lower($2)`, issue, from)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", describe, err)
	}
	type comment struct {
		key, digest string
		number      int
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (comment, error) {
		var c comment
		return c, row.Scan(&c.key, &c.number, &c.digest)
	})
	if err != nil {
		return 0, fmt.Errorf("%s: %w", describe, err)
	}
	for _, c := range comments {
		renamed := closeCommentKey(to, c.number, c.digest)
		if _, err := tx.Exec(ctx, `delete from close_comments where key = $1 and exists (select 1 from close_comments where key = $2)`,
			c.key, renamed); err != nil {
			return 0, fmt.Errorf("%s: %w", describe, err)
		}
		if _, err := tx.Exec(ctx, `update close_comments set key = $2, repo = $3 where key = $1`, c.key, renamed, to); err != nil {
			return 0, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return len(comments), nil
}
