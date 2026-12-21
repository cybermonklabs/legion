package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestANoticeWaitsForAnArchitectWhoseStartRunsBetweenItsReads(t *testing.T) {
	t.Parallel()
	for _, consume := range []bool{false, true} {
		name := "no_claim_with_a_queued_start"
		if consume {
			name = "start_consumed_during_the_read"
		}
		t.Run(name, func(t *testing.T) {
			r := newCoreRig(t, false, false)
			const issue = "LEGION-1"
			topic := architectTopic(t, issue)
			r.listener.unhold(topic)
			r.queueStartLater(issue)
			var recordRead *architectStartDuringRead
			if consume {
				recordRead = &architectStartDuringRead{Store: r.records, start: func() {
					architectClaimOn(t, r.sup, issue, supervise.StateLaunching, "")
				}}
				r.runner.records = recordRead
			}
			id := r.queue(issue, phaseFinished)
			r.run()
			if recordRead != nil && !recordRead.consumed {
				t.Fatal("the fixture never consumed the queued start between the claim and start reads")
			}
			if sent := r.listener.keepsTo(topic); len(sent) != 1 || sent[0] != time.Hour {
				t.Errorf("accepted keep requests %v, want a single request for the role whose start is coming", sent)
			}
			r.notOnItsIssue(issue)
			_, alerts := r.alerts.state()
			if _, queued := r.nextAt(id); !queued || len(alerts) != 0 {
				t.Errorf("notice queued=%t, alerts=%d; want the notice waiting for its actual take, with no fallback", queued, len(alerts))
			}
		})
	}
}

type architectStartDuringRead struct {
	record.Store
	start    func()
	consumed bool
}

func (s *architectStartDuringRead) NoticeRoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue record.Issue, role claim.Role) (record.RoleRun, error) {
	if !s.consumed && role == claim.RoleArchitect {
		tag, err := tx.Exec(ctx, `delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue.Key)
		if err != nil {
			return record.RoleRun{}, err
		}
		s.consumed = tag.RowsAffected() == 1
		s.start()
	}
	return s.Store.NoticeRoleRun(ctx, tx, token, issue, role)
}
