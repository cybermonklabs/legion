package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const parentStatusRepairRoute = "parent-status-repair"

func RunParentStatusRepairAtBoot(ctx context.Context, deps Deps) error {
	_, err := runParentStatusRepairAtBoot(ctx, deps)
	return err
}

func runParentStatusRepairAtBoot(ctx context.Context, deps Deps) (*server, error) {
	if !deps.ParentStatusRule.On() {
		return nil, nil
	}
	s := &server{deps: deps.systemWork()}
	return s, s.repairParentStatuses(ctx)
}

type parentStatusRepair struct {
	key, open, openProject string
	distance               int
}

func readParentStatusRepairs(ctx context.Context, q queryer, rule ParentStatusRule) ([]parentStatusRepair, error) {
	rows, err := q.Query(ctx, `
		with recursive up as (
			select o.key as open_key, o.parent_key as key, 1 as distance
			from issues o where o.status <> 'done' and o.parent_key is not null
			union all
			select up.open_key, i.parent_key, up.distance + 1
			from up join issues i on i.key = up.key
			where i.parent_key is not null and up.distance < $1
		)
		select distinct on (i.key) i.key, up.open_key, o.project_key, up.distance
		from up join issues i on i.key = up.key
		join issues o on o.key = up.open_key
		where i.status = 'done' and i.project_key = any($2)
		order by i.key, up.distance, o.project_key, o.number
	`, refs.IssueDepthCap, rule.projects)
	if err != nil {
		return nil, fmt.Errorf("read the closed issues above open ones: %w", err)
	}
	repairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parentStatusRepair, error) {
		var repair parentStatusRepair
		err := row.Scan(&repair.key, &repair.open, &repair.openProject, &repair.distance)
		return repair, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the closed issues above open ones: %w", err)
	}
	slices.SortFunc(repairs, func(a, b parentStatusRepair) int {
		return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(a.key, b.key))
	})
	return repairs, nil
}

func (s *server) repairParentStatuses(ctx context.Context) error {
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	ctx = withHeldViewer(ctx, *model.ServerViewer)
=======
	ctx = asServer(ctx)
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	repairs, err := readParentStatusRepairs(ctx, pool, s.deps.ParentStatusRule)
	if err != nil {
		return err
	}
	reopened, failed := 0, 0
	for _, repair := range repairs {
		written, err := s.writeIssue(ctx, repair.call(ctx))
		if err != nil {
			failed++
			s.log().Error("dispatch: the parent status repair could not reopen an issue; the next run tries it again",
				"issue", repair.key, "open", repair.open, "error", err)
			continue
		}
		if written.wrote {
			reopened++
		}
		reopened += len(written.reopenedAbove)
	}
	s.log().Info("dispatch: parent status repair finished", "reopened", reopened, "failed", failed)
	if failed > 0 {
		return fmt.Errorf("parent status repair could not reopen %d issues", failed)
	}
	return nil
}

func (repair parentStatusRepair) call(ctx context.Context) issueWriteCall {
	inProgress := "in_progress"
	open := repair.open
	call := issueWriteCall{
		writer:      parentStatusRuleWriter(),
		key:         repair.key,
		outliving:   ctx,
		adviceRoute: parentStatusRepairRoute,
		comment: &issueComment{author: parentStatusRuleActor, words: func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `in_progress` when it started, because %s below it is open. %s",
				before.Status, issueBelowForComment(before.Project, repair.openProject, open), statusChangeRuleSentence)
		}},
		step: &issueWriteCallStep{leaves: func(ctx context.Context, tx pgx.Tx, before model.Issue) (bool, error) {
			if before.ClosedAt == nil {
				return true, nil
			}
			below, err := readRuleSubtrees(ctx, tx, []string{before.Key})
			if err != nil {
				return false, err
			}
			return len(openBelow(before.Key, childrenOf(below))) == 0, nil
		}},
	}
	call.fields.Status = &inProgress
	return call
}
