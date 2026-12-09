package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

var (
	// ErrAuditUnavailable is an audited use or refusal whose append or COMMIT
	// definitely failed.
	ErrAuditUnavailable = errors.New("store: the audit write failed")
	// ErrAuditOutcomeUnknown is an audited use or refusal whose COMMIT got no
	// conclusive answer. A later observation of its row does not turn that lost
	// reply into an acknowledgement.
	ErrAuditOutcomeUnknown = errors.New("store: the audit commit outcome is unknown")
)

// AuditError is an operational audit failure, never the refused decision's error.
// Cause is retained for diagnostics, not unwrapped: handlers must not mistake a
// failed audit's cause for a completed refusal or an authentication result.
// Confirmed says a bounded read saw the exact committed refusal after a lost reply.
// Unknown stays true in that case, preserving the original response outcome.
type AuditError struct {
	Unknown   bool
	Confirmed bool
	Cause     error
}

func (e *AuditError) Error() string {
	if e.Unknown {
		return fmt.Sprintf("%s (confirmed=%t): %v", ErrAuditOutcomeUnknown, e.Confirmed, e.Cause)
	}
	return fmt.Sprintf("%s: %v", ErrAuditUnavailable, e.Cause)
}

func (e *AuditError) Is(target error) bool {
	if e.Unknown {
		return target == ErrAuditOutcomeUnknown
	}
	return target == ErrAuditUnavailable
}

// CommitRefusal commits the deciding transaction after its refusal append.
// positions identify only refusal rows, not any preceding grant endings, and
// are associated with their events by insertion ID. A true result means those
// rows are known durable. A lost COMMIT
// reply always returns ErrAuditOutcomeUnknown, even when the one bounded read
// confirms durability. Absence or a failed read proves nothing about rollback.
// It neither retries nor changes ctx's original deadline or cancellation.
func (s *Store) CommitRefusal(ctx context.Context, tx pgx.Tx, positions []AuditPosition, kind audit.Kind, answerID string) (bool, error) {
	if err := tx.Commit(ctx); err != nil {
		if !commitOutcomeUnknown(err) {
			return false, &AuditError{Cause: err}
		}
		confirmed, _ := s.AuditRefusalVisible(ctx, positions, kind, answerID)
		return confirmed, &AuditError{Unknown: true, Confirmed: confirmed, Cause: err}
	}
	return true, nil
}

// CommitAudit keeps a successful audited use's definite and ambiguous failures
// separate without replay or a false completed-use line. Only refusal commits
// have captured refusal positions to reconcile (CommitRefusal).
func CommitAudit(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return &AuditError{Unknown: commitOutcomeUnknown(err), Cause: err}
	}
	return nil
}

// auditRefusalVisibleSQL probes the one position captured by the INSERT, and
// auditRefusalBatchVisibleSQL only the paired positions of a captured batch.
// Equality on both indexed columns uses audit_at_id; answer identity is checked
// on those rows, never used to find surrounding history. A batch is one
// transaction's rows, so a visible matching row shows that transaction durable.
const (
	auditRefusalVisibleSQL = `select exists (select from audit
		where at = $1 and id = $2 and kind = $3 and detail->>'answer_id' = $4)`
	auditRefusalBatchVisibleSQL = `select exists (
		select from unnest($1::timestamptz[], $2::bigint[]) as p(at, id)
		join audit a on a.at = p.at and a.id = p.id
		where a.kind = $3 and a.detail->>'answer_id' = $4)`
)

// AuditRefusalVisible makes one request-pool read under the caller's remaining
// context. A missing answer ID cannot identify an HTTP answer and never confirms
// one. Empty positions likewise provide no evidence of a committed refusal.
func (s *Store) AuditRefusalVisible(ctx context.Context, positions []AuditPosition, kind audit.Kind, answerID string) (bool, error) {
	return auditRefusalVisible(ctx, s.Pool, positions, kind, answerID)
}

func auditRefusalVisible(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, positions []AuditPosition, kind audit.Kind, answerID string) (bool, error) {
	if len(positions) == 0 || answerID == "" {
		return false, nil
	}
	var visible bool
	if len(positions) == 1 {
		err := q.QueryRow(ctx, auditRefusalVisibleSQL, positions[0].At, positions[0].ID, string(kind), answerID).Scan(&visible)
		return visible, err
	}
	ats, ids := make([]time.Time, len(positions)), make([]int64, len(positions))
	for i, position := range positions {
		ats[i], ids[i] = position.At, position.ID
	}
	err := q.QueryRow(ctx, auditRefusalBatchVisibleSQL, ats, ids, string(kind), answerID).Scan(&visible)
	return visible, err
}
