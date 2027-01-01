package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAHandOverRetryToAnotherRepositoryReadsItFresh(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	w, repos, github := changingRig(t, installs, quickInstallReads)
	keepAnEntry(t, w, repos)
	seedHandOverRetry(t, w)
	client := &outboxDispatch{t: t, issue: dispatch.Issue{Key: handOverRetryChild, Status: "in_progress", ResolvedRepo: answeredRepo}}
	runner := &outbox{pool: w.pool, records: w.records, dispatch: client, handlers: []intake.Handler{&refusedOnce{}}, log: quietLogger(),
		prepareHandover: w.prepareHandover, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := leasedOutboxRow(t, w.pool, w.records, mustOutboxRow(t, handOverRetryChild,
		record.HandOverStatusWrite("todo", "in_progress", handOverRetryRoot, 1), time.Now()))
	strangerReads := func() int64 {
		return int64(installs.reads("implement "+strangerRepo)+installs.reads("review "+strangerRepo)) + github.reads.Load()
	}

	if err := runner.execute(context.Background(), row); err == nil {
		t.Fatal("the first attempt applied, want the database's refusal after its reads")
	}
	if !runner.handoverReadAnswered(row.ID, answeredRepo) {
		t.Fatalf("the first attempt's read of %s is not marked, so the retry below proves nothing", answeredRepo)
	}
	before := strangerReads()
	client.issue.ResolvedRepo = strangerRepo
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := strangerReads() - before; got != 3 {
		t.Fatalf("the retry to %s made %d GitHub reads, want 3: each App's installation and the name read fresh, not the answers kept from an earlier read", strangerRepo, got)
	}
}
