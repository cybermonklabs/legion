package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mNotice is the model's persisted notice assignment (record.ConflictNoticeState).
// Generation is fixed at 1; sentLaunch is compared directly with the persisted launch credit.
type mNotice struct {
	head        int
	role, phase string
	delivered   bool
	sentLaunch  int
}

func (x mRecord) noticeOf() mNotice {
	if x.head >= 0 && x.notice.head == x.head {
		return x.notice
	}
	return mNotice{head: -1}
}

func (x mRecord) matches(a mAssign) bool {
	n := x.noticeOf()
	return n.head >= 0 && n.head == a.head && n.role == a.role && n.phase == a.phase
}

// stallNoticeApplies is the outbox's fence of a queued notice to token.
func stallNoticeApplies(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery, token claim.Token) (bool, error) {
	issue, _, err := ConflictNoticeAt(ctx, records, tx, key, notice, token)
	return issue != nil, err
}

// stallNoticeEnded settles the persisted assignment as the outbox does under the fact lock.
func stallNoticeEnded(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery, token claim.Token,
	launch uint64, now time.Time,
) error {
	return ConflictNoticeEnded(ctx, records, tx, key, notice, token, true, launch, launch, now)
}
