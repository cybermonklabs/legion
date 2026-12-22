package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A status row its validator keeps writes while it holds the lock of its issue that the validator
// took (validateStatus), and its executor releases that lock as it ends (status): an acceptance
// that asks for the lock after the validator ran and before the executor writes waits until the
// write is made, and takes the lock once the row has ended.
func TestAKeptStatusRowWritesUnderTheLockItsValidatorTook(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-785"
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", DispatchStatus: "in_progress"})
	client := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "in_progress", LastSeq: 4}}
	waiting := make(chan string, 1)
	locks := &issuelock.Locks{Waiting: func(issue string) {
		select {
		case waiting <- issue:
		default:
		}
	}}
	runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: locks}
	accepted := make(chan func(), 1)
	runner.beforeExecute = func(record.OutboxRow) {
		go func() { accepted <- locks.Accept(key) }()
		select {
		case issue := <-waiting:
			if issue != key {
				t.Errorf("the acceptance waited on the lock of %s, want %s", issue, key)
			}
		case release := <-accepted:
			release()
			accepted <- func() {}
			t.Errorf("an acceptance took the lock of %s after the row's validator kept it and before its executor wrote", key)
		case <-time.After(time.Minute):
			t.Errorf("the acceptance neither took nor waited on the lock of %s within a minute", key)
		}
	}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, record.OrdinaryStatusWrite("testing", "in_progress", ""), time.Now()))
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute the row: %v", err)
	}
	if want := []string{"testing"}; !slices.Equal(client.statuses, want) {
		t.Fatalf("Dispatch writes = %q, want %q", client.statuses, want)
	}
	select {
	case release := <-accepted:
		release()
	case <-time.After(time.Minute):
		t.Fatalf("the acceptance did not take the lock of %s within a minute of the row's end: the row left it held", key)
	}
}
