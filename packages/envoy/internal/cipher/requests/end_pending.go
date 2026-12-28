package requests

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// PendingEnder is the enroll.PendingEnder an enroll.Service ends an enrollment's pending requests
// through (enroll.New). cmd/cipherd wires it. It holds nothing, and it runs in the transaction of
// the enrollment's end, so the requests end with the enrollment or not at all.
type PendingEnder struct{}

var _ enroll.PendingEnder = PendingEnder{}

// enrollmentEndedDetail opens the detail of each request an enrollment's end cancels, before the
// reason the enrollment ended: the request's decision_detail, its record's cancelled event's
// detail, and the reason of its request.cancelled audit row.
const enrollmentEndedDetail = "the requesting enrollment ended: "

// EndPendingRequests cancels, in tx, every request still pending under enrollmentID
// (store.EndPendingRequests): actor decided it, and its detail is enrollmentEndedDetail and reason,
// which its audit row also gives under "reason". It answers how many it cancelled, and commits
// nothing.
func (PendingEnder) EndPendingRequests(ctx context.Context, tx pgx.Tx, enrollmentID, actor, reason string) (int, error) {
	detail := enrollmentEndedDetail + reason
	ended, err := store.EndPendingRequests(ctx, tx, store.RequestsOfEnrollment, enrollmentID, store.RequestEnd{
		State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: detail, AuditDetail: map[string]any{"reason": detail},
	})
	return len(ended), err
}
