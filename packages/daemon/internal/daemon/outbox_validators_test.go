package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAStaleRowIsDroppedByItsValidator(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		current    phase.Phase
	}{
		{"generation", 2, phase.Implementing},
		{"phase", 1, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Work", Phase: tc.current, Generation: tc.generation, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			logs, log := watchedLog()
			called := false
			runner := &outbox{pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: time.Now, log: log,
				beforeExecute: func(record.OutboxRow) { called = true }}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Task: "Implement it"}, time.Now())
			enqueueOutbox(t, pool, records, row)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if called {
				t.Fatal("stale row reached its executor")
			}
			if left := outboxRowsOfKind(t, pool, issue.Key, record.OutboxKindSupervise); left != 0 {
				t.Fatalf("stale row remains: %d", left)
			}
			if got := logs.String(); !strings.Contains(got, "outbox row dropped by its validator") || !strings.Contains(got, issue.Key) {
				t.Fatalf("missing validator drop line: %s", got)
			}
		})
	}
	t.Run("deleted notice", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		logs, log := watchedLog()
		called := false
		runner := &outbox{pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: time.Now, log: log, notices: &holderPublisher{},
			beforeExecute: func(record.OutboxRow) { called = true }}
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect}, time.Now()))
		if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil { t.Fatal(err) }
		if err := runner.execute(ctx, row); err != nil { t.Fatal(err) }
		if called { t.Fatal("deleted row reached its executor") }
		if left := outboxRowsOfKind(t, pool, row.Issue, record.OutboxKindNotice); left != 0 { t.Fatalf("deleted notice remains: %d", left) }
		if got := logs.String(); !strings.Contains(got, "outbox row dropped by its validator") || !strings.Contains(got, row.Issue) { t.Fatalf("missing validator drop line: %s", got) }
	})
	t.Run("stop superseded by start", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Work", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}
		putOutboxIssue(t, pool, records, issue)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		token := launchedClaim(t, sup, issue.Tree, issue.Key, claim.RoleTester)
		machine, found := sup.Machine(token)
		if !found { t.Fatal("launched claim has no machine") }
		logs, log := watchedLog()
		called := false
		runner := &outbox{pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: time.Now, log: log,
			beforeExecute: func(record.OutboxRow) { called = true }}
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "suspend", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Reason: "stop"}, time.Now())
		enqueueOutbox(t, pool, records, row)
		var id int64
		if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = 'supervise'", issue.Key).Scan(&id); err != nil { t.Fatal(err) }
		if err := machine.StartedBy(ctx, id+1, nil); err != nil { t.Fatal(err) }
		if err := runner.RunOnce(ctx); err != nil { t.Fatal(err) }
		if called { t.Fatal("superseded stop reached its executor") }
		if left := outboxRowsOfKind(t, pool, issue.Key, record.OutboxKindSupervise); left != 0 { t.Fatalf("superseded stop remains: %d", left) }
		if got := logs.String(); !strings.Contains(got, "outbox row dropped by its validator") || !strings.Contains(got, issue.Key) { t.Fatalf("missing validator drop line: %s", got) }
	})
}
