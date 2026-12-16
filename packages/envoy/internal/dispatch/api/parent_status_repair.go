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

// parentStatusRepairLeaseReads is how many times a start reads the repair's lease after a try of
// it answered neither "ran" nor an error, and parentStatusRepairReadWait is how long it waits
// between reads, on deps' poll clock. A start that reads no holder at any of them refuses to
// serve: the repair of a listed project must run, here or in the process that holds the lease.
const (
	parentStatusRepairLeaseReads = 3
	parentStatusRepairReadWait   = time.Second
)

// RunParentStatusRepairAtBoot runs the repair of R24 once, at a start, with deps' rule
// (Deps.ParentStatusRule, which NewParentStatusRule made), before the server takes any write.
// deps is the API's own dependencies, as the routes run on them, since each reopen restores asks as
// a person's reopen does. leases is the lease pool's connection that the boot reserved for it.
//
// With the rule off it reads and writes nothing. Else it takes the lease once and runs the
// repair. A process that finds the lease held leaves the repair to the process that holds it. A
// try that failed - no connection of the lease pool, a lease statement that failed - is neither,
// and duty.Exclusive answers false for both, so the start reads the lease
// (duty.LeaseHeld), up to parentStatusRepairLeaseReads times with parentStatusRepairReadWait
// between reads, since the holder's row can be a moment behind its take. A start that reads no
// holder answers an error, which ends the boot: a process must not serve a listed project with
// its breaches unrepaired and nobody repairing them. The take itself is tried once, because a
// second try of it here would take the copy lock after this pass appended events
// (TestCopyLockComesBeforeEveryPendingRowAndEvent); the start that ends restarts and tries again.
//
// Under the lease it reads each closed issue of a project the rule holds in that has an open issue
// below it, and reopens each, the one nearest an open issue first, in a transaction of its own: a
// reopen also moves the closed issues of such projects above it, so the later reopens of those
// find them open and write nothing. A reopen that fails is logged with its issue and skipped, and
// the pass goes on; it logs how many issues it reopened and how many it could not, and answers no
// error, so one issue that keeps failing never holds a start back.
func RunParentStatusRepairAtBoot(ctx context.Context, deps Deps, leases duty.Leases) error {
	if !deps.ParentStatusRule.On() {
		return nil
	}
	s := &server{deps: deps}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	var failed error
	ran := duty.Exclusive(ctx, s.log(), leases, parentStatusRepairLease, time.Time{}, 0, func(ctx context.Context) {
		failed = s.repairParentStatuses(ctx)
	})
	switch {
	case failed != nil && ctx.Err() != nil:
		return ctx.Err()
	case failed != nil:
		return failed
	case ran:
		return nil
	}
	polls := s.pollClock()
	for read := 1; ; read++ {
		held, err := duty.LeaseHeld(ctx, pool, parentStatusRepairLease)
		if err != nil {
			return err
		}
		if held {
			// Another process runs the repair under the lease; it is not this one's to run.
			return nil
		}
		if read == parentStatusRepairLeaseReads {
			return fmt.Errorf("the parent status repair's lease %s was not taken and no process holds it at any of %d reads: this process will not serve a listed project unrepaired",
				parentStatusRepairLease, parentStatusRepairLeaseReads)
		}
		s.log().Warn("dispatch: the parent status repair did not take its lease and reads no holder; reading again",
			"lease", parentStatusRepairLease, "read", read, "reads", parentStatusRepairLeaseReads)
		if err := polls.Sleep(ctx, parentStatusRepairReadWait); err != nil {
			return err
		}
	}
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

// repairParentStatuses is the repair's pass under its lease. A reopen that fails is logged with
// its issue and skipped: the pass goes on with the rest, and the start serves, so one issue that
// keeps failing never holds a start back. It answers an error only where it could read nothing.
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
// stands when the issue is open already - an earlier reopen of the pass, or another writer,
// reopened it - and when no issue below it is open any more: while this pass runs, every other
// process serves, so the close or the unlink of the last open issue below it can commit between
// the pass's read and this write.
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
