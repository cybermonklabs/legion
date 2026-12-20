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

// CloseComment is the comment a close row writes on pull request Number of Repo for Issue, as the
// table close_comments (migration 20261220063322) holds it under Key (CloseCommentKey).
type CloseComment struct {
	Key, Issue, Repo string
	Number           int
}

// CloseCommentKey is the key of the comment body on pull request number of repo: the SHA-256, in
// lower-case hex, of the JSON of the repository in lower case, the number, the method, the path and
// the SHA-256 of body, in that order. It names the operation, not the row that sends it, so two
// close rows of one pull request with one comment write it once. A later release reads the rows
// this one wrote by it, so its form never changes.
func CloseCommentKey(repo string, number int, body string) string {
	digest := sha256.Sum256([]byte(body))
	encoded, _ := json.Marshal(struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		Method string `json:"method"`
		Path   string `json:"path"`
		Body   string `json:"body"`
	}{strings.ToLower(repo), number, "POST", fmt.Sprintf("/issues/%d/comments", number), hex.EncodeToString(digest[:])})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// CloseCommentState is what an admit of a close comment answers (AdmitCloseComment).
type CloseCommentState int

const (
	// CloseCommentSend is an admit that set the attempt: send the comment.
	CloseCommentSend CloseCommentState = iota + 1
	// CloseCommentPosted is a comment found written: send nothing.
	CloseCommentPosted
	// CloseCommentUnresolved is an earlier send whose outcome is not known: read before sending.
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

// AdmitCloseComment inserts c's row where none holds c.Key, then sets its attempt to now where it
// has neither an attempt nor a recorded comment, and answers CloseCommentSend with the attempt as
// Postgres stored it. Otherwise it reads the row: CloseCommentPosted, or CloseCommentUnresolved
// with the stored attempt. The update takes the row's lock and checks the attempt again once it has
// it, so of two runs that admit one key at once one sends.
func (s *Postgres) AdmitCloseComment(ctx context.Context, tx pgx.Tx, c CloseComment, now time.Time) (CloseCommentState, time.Time, error) {
	describe := fmt.Sprintf("admit the close comment %s on %s#%d of %s", c.Key, c.Repo, c.Number, c.Issue)
	if _, err := tx.Exec(ctx, `insert into close_comments (key, issue, repo, number) values ($1, $2, $3, $4) on conflict (key) do nothing`,
		c.Key, c.Issue, c.Repo, c.Number); err != nil {
		return 0, time.Time{}, fmt.Errorf("%s: %w", describe, err)
	}
	var attempted time.Time
	err := tx.QueryRow(ctx, `update close_comments set attempted_at = $2 where key = $1 and attempted_at is null and posted_at is null
		returning attempted_at`, c.Key, now).Scan(&attempted)
	if err == nil {
		return CloseCommentSend, attempted, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, fmt.Errorf("%s: %w", describe, err)
	}
	var stored *time.Time
	var posted bool
	if err := tx.QueryRow(ctx, `select attempted_at, posted_at is not null from close_comments where key = $1`, c.Key).Scan(&stored, &posted); err != nil {
		return 0, time.Time{}, fmt.Errorf("%s: %w", describe, err)
	}
	if posted {
		return CloseCommentPosted, time.Time{}, nil
	}
	if stored == nil {
		return 0, time.Time{}, fmt.Errorf("%s: another run cleared its attempt while this one read it", describe)
	}
	return CloseCommentUnresolved, *stored, nil
}

// ReattemptCloseComment moves the attempt of key from attempted to now where no comment is recorded,
// and answers the new attempt as Postgres stored it; false where another run moved it first.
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

// RecordCloseComment records the comment of key written at now, with GitHub's commentID (none for
// 0).
func (s *Postgres) RecordCloseComment(ctx context.Context, tx pgx.Tx, key string, commentID int64, now time.Time) error {
	tag, err := tx.Exec(ctx, `update close_comments set posted_at = $2, comment_id = nullif($3, 0) where key = $1`, key, now, commentID)
	if err != nil {
		return fmt.Errorf("record the close comment %s: %w", key, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the close comment %s: no row holds its key", key)
	}
	return nil
}

// ClearCloseCommentAttempt clears the attempt of key where it is attempted and no comment is
// recorded: GitHub refused the send, so the next run sends again.
func (s *Postgres) ClearCloseCommentAttempt(ctx context.Context, tx pgx.Tx, key string, attempted time.Time) error {
	if _, err := tx.Exec(ctx, `update close_comments set attempted_at = null where key = $1 and attempted_at = $2 and posted_at is null`,
		key, attempted); err != nil {
		return fmt.Errorf("clear the refused attempt of the close comment %s: %w", key, err)
	}
	return nil
}
