package daemon

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var approvalsJudged, approvalsNotJudged, approvalsReadAgain atomic.Int64

type approvalWindow struct {
	prompts int
	read    map[int64]bool
}

func (r *keptRun) owesBothApprovals() error {
	if err := store.TransactKept(r.ctx, r.pool, "owe both approvals", func(ctx context.Context, tx pgx.Tx) error {
		for _, owed := range []record.KeptApproval{criteriaApproval, specApproval} {
			if err := r.records.PutGate(ctx, tx, approvedOlder(keptRoot, owed)); err != nil {
				return err
			}
		}
		root, err := r.records.Issue(ctx, tx, keptRoot)
		if err != nil {
			return err
		}
		return admit.KeepStaleApproval(ctx, tx, r.records, bothSteps, *root)
	}); err != nil {
		return err
	}
	r.window = approvalWindow{prompts: len(r.root.conn.Prompts()), read: map[int64]bool{}}
	for row, fate := range r.publisher.fates {
		if fate.state == keptRead {
			r.window.read[row] = true
		}
	}
	return nil
}

func namesAnApproval(kept *record.KeptDecisions) bool { return kept != nil && kept.Approved > 0 }

func (r *keptRun) heldApprovals() {
	root := r.issueRecord(keptRoot)
	if root == nil || root.Status != "in_progress" || root.Lingers() {
		approvalsNotJudged.Add(1)
		return
	}
	if left := approvalsOwed(r.t, r.pool, keptRoot); len(left) != 0 {
		r.fatalf("the approvals %q are still owed after the run quiesced, want none", left)
	}
	for _, words := range []string{toldCriteria, toldSpec} {
		var read int
		for _, prompt := range r.root.conn.Prompts()[r.window.prompts:] {
			read += strings.Count(prompt.Message, words)
		}
		for row, fate := range r.publisher.fates {
			notice, ok := fate.sent.payload.(record.Notice)
			if ok && notice.CatchUp != nil && strings.Contains(notice.CatchUp.Decided, words) && !r.window.read[row] && fate.state != keptEnded && fate.state != keptStored {
				read++
			}
		}
		if read == 0 {
			r.fatalf("the root's architect read nothing with %q since the root's last admission, and nothing owes it", words)
		}
		if read > 1 {
			approvalsReadAgain.Add(1)
		}
	}
	approvalsJudged.Add(1)
}
