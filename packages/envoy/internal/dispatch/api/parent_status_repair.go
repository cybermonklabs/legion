package api

// parent_status_repair.go is the start-up repair of R24 (parent_status_rule.go): at each start
// while the rule holds in some project, each closed issue of such a project with an open issue below
// it is reopened to in_progress, through the PATCH's write core (writeIssue) as Dispatch's system
// actor, so through the same reopen as a person's: its write moves each closed issue of such a
// project above it too (reopenAbove). It changes no link and moves no issue that is open, so a held
// issue stays held. Run again over its own result, it finds nothing.

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// parentStatusRepairRoute names the repair's writes where a request would name its route: the
// repair has no route, and the advice of a system actor reads nothing.
const parentStatusRepairRoute = "parent-status-repair"

// RunParentStatusRepairAtBoot runs the repair of R24 once, at a start, with deps' rule
// (Deps.ParentStatusRule, which NewParentStatusRule made), before the server takes any write.
// deps is the API's own dependencies, as the routes run on them, since each reopen restores asks as
// a person's reopen does.
//
// With the rule off it reads and writes nothing. Else every start runs the pass, with no lease:
// two processes that start together may both run it, and that is safe, because each reopen checks
// again under the issue's owner lock that the issue is still closed with an open issue below it
// (parentStatusRepair.call's leavesUnder), and the reopen's owner locks on every issue above it
// (lockPatchOwnersAndChain) put two passes' reopens of one chain one after the other: the second
// finds the issue the first reopened open and writes nothing for it.
//
// The pass reads each closed issue of a project the rule holds in that has an open issue below it,
// and reopens each, the one nearest an open issue first, in a transaction of its own: a reopen also
// moves the closed issues of such projects above it, so the later reopens of those find them open
// and write nothing. A reopen that fails is logged with its issue and skipped, and the pass goes
// on; it logs how many issues it reopened and how many it could not, and answers an error only
// where it could read nothing, so one issue that keeps failing never holds a start back.
func RunParentStatusRepairAtBoot(ctx context.Context, deps Deps) error {
	if !deps.ParentStatusRule.On() {
		return nil
	}
	s := &server{deps: deps}
	return s.repairParentStatuses(ctx)
}

// parentStatusRepair is one closed issue that the repair reopens: its key, the nearest open issue
// below it, which its comment names, and how many links up from that issue it stands.
type parentStatusRepair struct {
	key, open string
	distance  int
}

// readParentStatusRepairs reads each closed issue of a project rule holds in that has an open issue
// below it, at any depth and in any project, the nearest first: it walks up from each open issue
// with a parent, bounded by refs.IssueDepthCap.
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
		select distinct on (i.key) i.key, up.open_key, up.distance
		from up join issues i on i.key = up.key
		join issues o on o.key = up.open_key
		where i.status = 'done' and ($2 or i.project_key = any($3))
		order by i.key, up.distance, o.project_key, o.number
	`, refs.IssueDepthCap, rule.every, rule.projects)
	if err != nil {
		return nil, fmt.Errorf("read the closed issues above open ones: %w", err)
	}
	repairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parentStatusRepair, error) {
		var repair parentStatusRepair
		err := row.Scan(&repair.key, &repair.open, &repair.distance)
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

// repairParentStatuses is the repair's pass. A reopen that fails is logged with its issue and
// skipped: the pass goes on with the rest, and the start serves, so one issue that keeps failing
// never holds a start back. It answers an error only where it could read nothing.
func (s *server) repairParentStatuses(ctx context.Context) error {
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
			s.log().Error("dispatch: the parent status repair could not reopen an issue; the next start tries it again",
				"issue", repair.key, "open", repair.open, "error", err)
			continue
		}
		if written.wrote {
			reopened++
		}
		reopened += len(written.reopenedAbove)
	}
	s.log().Info("dispatch: the parent status repair reopened each closed issue above an open one",
		"reopened", reopened, "failed", failed)
	return nil
}

// call is the reopen of the repair's issue through the PATCH's write core, as Dispatch's system
// actor, with the comment that says why. Under the issue's owner lock it leaves the issue as it
// stands when the issue is open already - an earlier reopen of this pass or of another process's,
// or another writer, reopened it - and when no issue below it is open any more: while this pass
// runs, every other process serves, so the close or the unlink of the last open issue below it can
// commit between the pass's read and this write.
func (repair parentStatusRepair) call(ctx context.Context) issueWriteCall {
	inProgress := "in_progress"
	open := repair.open
	call := issueWriteCall{
		writer: parentStatusRuleWriter(),
		key:    repair.key,
		// The repair closes no issue, so neither a settlement nor an ask sweep runs on it.
		outliving:   ctx,
		adviceRoute: parentStatusRepairRoute,
		comment: &issueComment{author: parentStatusRuleActor, words: func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `in_progress` when it started, because %s below it is open. %s",
				before.Status, open, statusChangeRuleSentence)
		}},
		step: &issueWriteCallStep{leavesUnder: func(ctx context.Context, tx pgx.Tx, before model.Issue) (bool, error) {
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
