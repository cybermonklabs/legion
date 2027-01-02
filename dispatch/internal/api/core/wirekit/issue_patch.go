package wirekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
)

type IssueAdmissionRecovery struct {
	Reply    string  `json:"admission_reply"`
	Issue    string  `json:"admission_issue"`
	Project  string  `json:"admission_project"`
	Revision int     `json:"admission_revision"`
	EventIDs []int64 `json:"event_ids"`
}

type IssueWriteFence struct {
	sequence int64
	Own      map[int64]bool `json:"-" dispatch:"private"`
}

// refuseForeignEvents is the fence of one step, which holds the named issue's owner lock: 409
func (fence *IssueWriteFence) RefuseForeignEvents(ctx context.Context, q Queryer, named string) error {
	rows, err := q.Query(ctx, `select id from events where issue_key = $1 and seq > $2 order by id`, named, fence.sequence)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !fence.Own[id] {
			return ErrIssueChanged()
		}
	}
	return nil
}

func ErrIssueChanged() error {
	return Errorf(apicode.IssueChanged, "issue changed since the hand-over read")
}
