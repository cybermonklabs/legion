package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const (
	closeWaitEditReplaced = "outbox close-wait.md changed since its token was read; the daemon's version replaced it"
	closeWaitReadAgain    = "outbox close-wait.md was deleted and restored since its token was read; the daemon read it again and wrote its version"
	closeWaitRefused      = "outbox close-wait.md write refused by Dispatch; the row finishes and the record keeps the wait"
	closeWaitNoneStored   = "outbox close-wait.md row found no stored wait to write; the row finishes"
	closeWaitUnwritable   = "outbox close-wait.md cannot be written by its slug; the row finishes and the record keeps the wait"
)

const closeWaitStaleAttempts = 5

func (r *outbox) closeWaitPublish(ctx context.Context, row record.OutboxRow, payload record.CloseWaitPublish) error {
	if r.dispatch == nil {
		return errors.New("close-wait.md executor has no Dispatch client")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the stored wait of %s: %w", row.Issue, err)
	}
	if issue == nil || len(issue.CloseWait) == 0 {
		r.log.Warn(closeWaitNoneStored, "row", row.ID, "issue", row.Issue, "generation", payload.Generation)
		return nil
	}
	content, err := record.CloseWaitDocument(*issue)
	if err != nil {
		return err
	}
	var shown record.StoredWait
	if err := json.Unmarshal(issue.CloseWait, &shown); err != nil {
		return fmt.Errorf("read the stored wait of %s: %w", row.Issue, err)
	}
	var over dispatch.DocumentToken
	read, err := r.dispatch.ArtifactToken(ctx, row.Issue, record.CloseWaitDocumentSlug)
	switch {
	case errors.Is(err, dispatch.ErrDocumentNotFound):
	case err != nil:
		return r.closeWaitFailed(row, fmt.Errorf("read the token of %s of %s: %w", record.CloseWaitDocumentName, row.Issue, err))
	default:
		over = read
	}
	finalWait := shown.Closed != nil && issue.Status == record.DoneStatus
	publication, err := r.uploadCloseWait(ctx, row, content, over, finalWait)
	var stale *dispatch.StaleDocument
	if errors.As(err, &stale) && stale.Current != "" {
		r.log.Warn(closeWaitEditReplaced, "row", row.ID, "issue", row.Issue, "read", over.Token, "standing", stale.Current)
		over.Token = stale.Current
		publication, err = r.uploadCloseWait(ctx, row, content, over, finalWait)
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Code == dispatch.DocumentDeletedSinceRead {
		again, readErr := r.dispatch.ArtifactToken(ctx, row.Issue, record.CloseWaitDocumentSlug)
		if readErr != nil {
			err = fmt.Errorf("read the token of %s of %s again after a delete since its read: %w", record.CloseWaitDocumentName, row.Issue, readErr)
		} else {
			r.log.Warn(closeWaitReadAgain, "row", row.ID, "issue", row.Issue, "read", over.Token, "standing", again.Token)
			over = again
			publication, err = r.uploadCloseWait(ctx, row, content, over, finalWait)
		}
	}
	if err != nil {
		if cannotWriteCloseWait(row, err) {
			r.log.Error(closeWaitUnwritable, "row", row.ID, "issue", row.Issue, "attempts", row.Attempts, "error", storetext.FarSideError(err.Error()))
			return nil
		}
		return r.closeWaitFailed(row, err)
	}
	clear := len(shown.Withdrawn) != 0 || shown.Ended != nil
	if publication == nil && !clear {
		return nil
	}
	if err := store.TransactScoped(ctx, r.pool, "record what close-wait.md showed", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if publication != nil {
			if err := r.records.KeepCloseWaitPublication(ctx, tx, row, issue.Generation, *publication); err != nil {
				return err
			}
		}
		if clear {
			return r.records.ClearWaitShown(ctx, tx, row.Issue, shown)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("record the published close wait of %s: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) uploadCloseWait(ctx context.Context, row record.OutboxRow, content string, over dispatch.DocumentToken, finalWait bool) (*dispatch.DocumentPublication, error) {
	var slug string
	var publication *dispatch.DocumentPublication
	var err error
	if client, ok := r.dispatch.(interface {
		UploadIssueDocumentOver(context.Context, string, string, string, dispatch.DocumentToken) (string, *dispatch.DocumentPublication, error)
	}); ok && finalWait {
		slug, publication, err = client.UploadIssueDocumentOver(ctx, row.Issue, record.CloseWaitDocumentName, content, over)
	} else {
		slug, err = r.dispatch.UploadArtifactOver(ctx, row.Issue, record.CloseWaitDocumentName, content, over)
	}
	if err != nil {
		return nil, fmt.Errorf("write %s of %s: %w", record.CloseWaitDocumentName, row.Issue, err)
	}
	if slug != record.CloseWaitDocumentSlug {
		return nil, &closeWaitUnfiled{issue: row.Issue, slug: slug}
	}
	return publication, nil
}

type closeWaitUnfiled struct {
	issue, slug string
}

func (e *closeWaitUnfiled) Error() string {
	return fmt.Sprintf("write %s of %s: Dispatch filed it under %s, not %s", record.CloseWaitDocumentName, e.issue, e.slug, record.CloseWaitDocumentSlug)
}

func cannotWriteCloseWait(row record.OutboxRow, err error) bool {
	var unfiled *closeWaitUnfiled
	if errors.As(err, &unfiled) {
		return true
	}
	var stale *dispatch.StaleDocument
	return errors.As(err, &stale) && stale.Current == "" && row.Attempts >= closeWaitStaleAttempts
}

func (r *outbox) closeWaitFailed(row record.OutboxRow, err error) error {
	var stale *dispatch.StaleDocument
	if errors.As(err, &stale) {
		return err
	}
	refusal, permanent := dispatch.PermanentRefusal(err)
	if !permanent {
		return err
	}
	r.log.Error(closeWaitRefused, "row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code,
		"error", storetext.FarSideError(err.Error()))
	return nil
}
