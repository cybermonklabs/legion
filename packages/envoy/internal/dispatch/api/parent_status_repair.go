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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// parentStatusRepairLease names the lease that one process runs the repair under, so that two
// processes that start together do not both walk the same issues.
const parentStatusRepairLease = "parent-status-repair"

// RunParentStatusRepairAtBoot runs the repair of R24 once, at a start, with deps' rule
// (Deps.ParentStatusRule, which NewParentStatusRule made), before the server takes any write.
// deps is the API's own dependencies, as the routes run on them, since each reopen restores asks as
// a person's reopen does. leases is the lease pool's connection that the boot reserved for it.
//
// With the rule off it reads and writes nothing. Else it tries the lease once: a process that finds
// it held leaves the repair to the process that holds it, which duty.Exclusive logs. Under the lease
// it reads each closed issue of a project the rule holds in that has an open issue below it, and
// reopens each, the one nearest an open issue first, in a transaction of its own: a reopen also
// moves the closed issues of such projects above it, so the later reopens of those find them open
// and write nothing. It logs how many issues it reopened. A reopen that fails answers its error;
// what committed before it stays, and the next start finds the rest.
func RunParentStatusRepairAtBoot(ctx context.Context, deps Deps, leases duty.Leases) error {
	if !deps.ParentStatusRule.On() {
		return nil
	}
	s := &server{deps: deps}
	var failed error
	duty.Exclusive(ctx, s.log(), leases, parentStatusRepairLease, time.Time{}, 0, func(ctx context.Context) {
		failed = s.repairParentStatuses(ctx)
	})
	if failed != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return failed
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

// repairParentStatuses is the repair's pass under its lease.
func (s *server) repairParentStatuses(ctx context.Context) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	repairs, err := readParentStatusRepairs(ctx, pool, s.deps.ParentStatusRule)
	if err != nil {
		return err
	}
	reopened := 0
	for _, repair := range repairs {
		written, err := s.writeIssue(ctx, repair.call(ctx))
		if err != nil {
			return fmt.Errorf("the parent status repair's reopen of %s: %w", repair.key, err)
		}
		if written.wrote {
			reopened++
		}
		reopened += len(written.reopenedAbove)
	}
	s.log().Info("dispatch: the parent status repair reopened each closed issue above an open one", "reopened", reopened)
	return nil
}

// call is the reopen of the repair's issue through the PATCH's write core, as Dispatch's system
// actor, with the comment that says why. It leaves an issue that is no longer closed as it stands:
// an earlier reopen of the pass, or another writer, reopened it.
func (repair parentStatusRepair) call(ctx context.Context) issueWriteCall {
	inProgress := "in_progress"
	open := repair.open
	call := issueWriteCall{
		writer: parentStatusRuleWriter(),
		key:    repair.key,
		// The repair closes no issue, so neither a settlement nor an ask sweep runs on it.
		outliving: ctx,
		// The repair has no route. The advice of a system actor reads nothing, so the lease names
		// the write instead.
		adviceRoute: parentStatusRepairLease,
		comment: &issueComment{author: parentStatusRuleActor, words: func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `in_progress` when it started, because %s below it is open. %s",
				before.Status, open, statusChangeRuleSentence)
		}},
		step: &issueWriteCallStep{leaves: func(before model.Issue) bool { return before.ClosedAt == nil }},
	}
	call.fields.Status = &inProgress
	return call
}
