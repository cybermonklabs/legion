package intake

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func ArchitectSessionRefusal(ctx context.Context, records record.Store, tx pgx.Tx, architect claim.Token, requestedSession string) (*Refusal, error) {
	session, _, err := records.ClaimSession(ctx, tx, architect)
	if err != nil || requestedSession == session {
		return nil, err
	}
	return &Refusal{Status: http.StatusForbidden, Code: "GRANT_REVOKED", Message: "grant no longer belongs to an authenticated claim"}, nil
}

// ArchitectRequestAuthority reads the request's session and managing-tree authority under the
// fact lock. An unrecorded issue is left to the caller; only a refusal of tree ownership returns
// both the issue and a refusal, so the workflow can judge a plan given ahead of adoption.
func ArchitectRequestAuthority(ctx context.Context, records record.Store, tx pgx.Tx, call Request) (*record.Issue, record.ArchitectAuthority, *Refusal, error) {
	if refusal, err := ArchitectSessionRefusal(ctx, records, tx, call.By, call.Session); err != nil || refusal != nil {
		return nil, record.ArchitectAuthority{}, refusal, err
	}
	issue, err := records.Issue(ctx, tx, call.Issue)
	if err != nil || issue == nil {
		return nil, record.ArchitectAuthority{}, nil, err
	}
	authority, err := record.ReadArchitectAuthority(ctx, records, tx, call.By, issue)
	if err != nil {
		return nil, record.ArchitectAuthority{}, nil, err
	}
	owned, err := authority.OfTree(ctx, records, tx)
	if err != nil {
		return nil, record.ArchitectAuthority{}, nil, err
	}
	if !owned {
		return issue, authority, IssueOutsideTree(issue.Key, call.By, call.Operation), nil
	}
	return issue, authority, nil, nil
}

// WriteReviewAssignment holds the same authority until the review assignment write commits.
// The same generation can survive a handover, so the record's generation fence cannot decide this.
func WriteReviewAssignment(ctx context.Context, pool store.TxPool, records record.Store, call Request, write func(context.Context, pgx.Tx) error) (*Refusal, error) {
	var refusal *Refusal
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := SerializeFacts(ctx, tx); err != nil {
			return err
		}
		issue, _, denied, err := ArchitectRequestAuthority(ctx, records, tx, call)
		if err != nil || denied != nil {
			refusal = denied
			return err
		}
		if issue == nil {
			return record.ErrReviewAssignmentStale
		}
		return write(ctx, tx)
	})
	return refusal, err
}
