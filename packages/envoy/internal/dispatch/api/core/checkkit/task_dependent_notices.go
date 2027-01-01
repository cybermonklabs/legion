package checkkit

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (s *Server) SettleCheckDefectsOfForAPI(ctx context.Context, issue string, checks []displaymodel.CheckBlock) {
	if err := s.settleCheckDefects(ctx, issue, checks); err != nil {
		s.Log().Warn("dispatch: settle the check defect notices of an issue", "issue", issue, "error", err)
	}
}

// settleCheckDefects tells the issue architect once of each defect that OpenCheckDefects judges
// from checks. The comparison behind checks reads the pool and GitHub, so it cannot run in the
// transaction that records a result. This transaction reads under the issue's owner lock which
// defects are still owed a notice, so a repeated or concurrent settlement sends each notice once.
// Reads without the lock come first, so a settlement that owes nothing or has no architect to
// tell, as before most closes, does not wait for the issue. With no architect, it sends nothing
// and the notices stay owed. The notices are written beside the request (store.AsideFromRequest), so
// a close that settles them first can still run again after a conflict of its own.
func (s *Server) settleCheckDefects(ctx context.Context, issue string, checks []displaymodel.CheckBlock) error {
	ctx = store.AsideFromRequest(ctx)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	if owed, err := owedCheckDefectNotices(ctx, pool, issue, checks); err != nil || len(owed) == 0 {
		return err
	}
	if architect, err := core.CurrentTaskArchitect(ctx, pool, issue); err != nil || architect == "" {
		return err
	}
	results := map[string]displaymodel.CheckResult{}
	for _, check := range checks {
		for _, result := range check.Results {
			results[result.ID] = result
		}
	}
	bounded, cancel := context.WithTimeout(ctx, core.CheckDefectSettleBound)
	defer cancel()
	var owed []string
	tx, err := s.BeginInTurn(bounded, func(ctx context.Context, tx pgx.Tx) error {
		owed = nil
		var open bool
		if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issue),
			`select closed_at is null from issues where key = $1`, []any{issue}, &open); err != nil || !open {
			return err
		}
		var read error
		owed, read = owedCheckDefectNotices(ctx, tx, issue, checks)
		return read
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if len(owed) == 0 {
		return nil
	}
	architect, err := core.CurrentTaskArchitect(bounded, tx, issue)
	if err != nil || architect == "" {
		return err
	}
	notices := make([]legionkit.TaskNoticeMessage, 0, len(owed))
	for _, defect := range owed {
		failed, commit := results[defect], ""
		if failed.IssueKey == issue {
			commit = fmt.Sprintf(" at commit `%s`", failed.CommitSHA)
		}
		notices = append(notices, legionkit.TaskNoticeMessage{Session: architect, DedupeID: core.CheckDefectNoticeKeyPrefix + defect, Body: fmt.Sprintf(
			"Dispatch recorded a defect: check `%s` failed after the merge, in result `%s`%s. "+
				"Its fix is the next change of this issue: a task whose fixes_defect is `%s`, which starts once every current task is done.",
			failed.CheckBlockID, defect, commit, defect)})
	}
	events, err := legionkit.AppendTaskNotices(bounded, tx, s.Deps.Events, issue, notices)
	if err != nil {
		return err
	}
	if err := tx.Commit(bounded); err != nil {
		return err
	}
	s.Publish(ctx, events...)
	return nil
}

func owedCheckDefectNotices(ctx context.Context, q core.Queryer, issue string, checks []displaymodel.CheckBlock) ([]string, error) {
	defects, err := OpenCheckDefects(ctx, q, issue, checks, nil, false)
	if err != nil || len(defects) == 0 {
		return nil, err
	}
	results := make([]string, 0, len(defects))
	for _, defect := range defects {
		results = append(results, defect.Key)
	}
	var owed []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(defect order by position), '{}')
		from unnest($1::text[]) with ordinality as owed(defect, position)
		where not exists (select 1 from delivery_intents notice where notice.dedupe_id = $2 || defect)`,
		results, core.CheckDefectNoticeKeyPrefix).Scan(&owed); err != nil {
		return nil, fmt.Errorf("read the check defects of %s owed a notice: %w", issue, err)
	}
	return owed, nil
}
