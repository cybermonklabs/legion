package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two transactions of the server's own that write an issue's asks and documents each end the
// server's bound on them after they begin (issueAskWriteBound, docs.WriteRequestBound where the
// deployment runs): each issue's transaction of the ask repair's pass (repairIssueAsksOf), which
// carries no caller's mark, and the close's sweep, which takes the mark of the close it follows
// off where it starts (store.WithoutCallerWriteDeadline, sweepClosedIssueAsksTx), here an unkeyed
// close's on the context it keeps past its client (sweepClosedIssueAsks, outlivingTheClient). So
// no caller's bound reaches either one's owner lock or Join (docs' boundCallerWrite). Each waits
// here on the issue's owner lock, which a transaction of the test holds as another writer of the
// issue would. Without the bound, nothing but the pass's own bound (none at all for this pass),
// and nothing at all for the sweep, would end that wait, and each would keep its connection and
// its slot of the write limit for as long as the lock was held.
//
// Each ends at the bound and rolls back: the closed issue's open ask is still open after it, and
// the end is logged naming the issue, the repair's also in the error its pass answers. Once the
// lock is let go, the repair's next pass withdraws the ask as the close would have. The bound is
// the server's test-only issueAskWriteLimit, a couple of seconds, so the test waits that and not
// the deployment's 45 s; both transactions run on that server, the pass through the method
// RepairIssueAsks wraps.
func TestAnAskRepairAndAClosesSweepWaitingOnTheIssuesLockEndAtTheWriteBound(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault).
	const bound = 2 * time.Second
	f := newRepairFixture(t)
	bounded := &server{deps: f.deps, issueAskWriteLimit: bound}
	issue := createInteractionIssue(t, f.handler, "TEST", "Repaired while another writer holds it", "Context\n")
	ask := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))

	ctx := store.WithTransactionTracking(context.Background())
	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's owner lock: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	logs := captureLogs(t)
	meter := testwait.StartStallMeter(t)
	repairStarted := time.Now()
	repaired := make(chan error, 1)
	go func() {
		_, _, _, err := bounded.repairIssueAsks(context.Background(), nil, nil)
		repaired <- err
	}()
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, f.database, "the ask repair's transaction", repaired); answered {
		t.Fatalf("the ask repair's pass answered (%v) before its transaction waited on the issue's owner lock", early)
	}

	// The close's sweep runs on the context an unkeyed close hands it: a row's request context
	// (routeContext, which marks it as a live caller's request), detached from its client
	// (outlivingTheClient), whose client has then gone away. The sweep takes that mark off.
	client, leave := context.WithCancel(context.Background())
	var outliving context.Context
	routeContext(func(_ http.ResponseWriter, r *http.Request) { outliving = outlivingTheClient(r) })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issue.Key, nil).WithContext(client))
	leave()
	sweepStarted := time.Now()
	swept := make(chan struct{}, 1)
	go func() {
		bounded.sweepClosedIssueAsks(outliving, issue.Key, nil, model.Actor{Kind: "user", ID: "alice"})
		swept <- struct{}{}
	}()
	testwait.Until(t, "the close's sweep to wait on the issue's owner lock beside the repair's transaction (the owner-lock waiters last read)", func() (int, bool) {
		select {
		case <-swept:
			t.Fatal("the close's sweep returned before it waited on the issue's owner lock")
		default:
		}
		waiting, _ := storetest.OwnerLockWaiters(t, f.database)
		return waiting, waiting >= 2
	})

	err = testwait.EndsByItsDeadline(t, meter, "the ask repair's transaction", repairStarted, bound, repaired)
	if took := time.Since(repairStarted); took < bound {
		t.Fatalf("the ask repair's pass answered %s after it began, before its bound %s: something other than its bound ended it (%v)", took, bound, err)
	}
	if err == nil || !strings.Contains(err.Error(), issue.Key) || !strings.Contains(err.Error(), "the issue's write bound of "+bound.String()+" ended its transaction") {
		t.Fatalf("the repair pass answered %v, want the issue %s ended at its write bound", err, issue.Key)
	}
	testwait.EndsByItsDeadline(t, meter, "the close's sweep", sweepStarted, bound, swept)
	if took := time.Since(sweepStarted); took < bound {
		t.Fatalf("the close's sweep returned %s after it began, before its bound %s: something other than its bound ended it", took, bound)
	}

	logged := logs.String()
	for _, end := range []struct{ line, says string }{
		{`msg="dispatch: repair the asks of an issue"`, "the issue's write bound of " + bound.String() + " ended its transaction"},
		{`msg="dispatch: sweep the ask blocks of a closed issue"`, "a write bound ended the sweep's transaction"},
	} {
		if !strings.Contains(logged, end.line) || !strings.Contains(logged, "issue="+issue.Key) || !strings.Contains(logged, end.says) {
			t.Fatalf("logged:\n%s\nwant %s saying %q, naming %s", logged, end.line, end.says, issue.Key)
		}
	}
	// Both rolled back: the ask the repair would withdraw is open still.
	if got := readBlockAsk(t, f.handler, ask); got.State != "open" {
		t.Fatalf("ask %s = %s after the transactions the bound ended, want open: one of them committed", ask, got.State)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of the issue's owner lock: %v", err)
	}
	if repair := repairNow(t, f); repair.Withdrawn != 1 || repair.Restored != 0 {
		t.Fatalf("the next repair pass = %+v, want the closed issue's one open ask withdrawn", repair)
	}
	requireWithdrawn(t, f.handler, issue.Key, ask, closer)
}

// The close's ask sweep is the server's own work on a keyed close too: the keyed run it follows
// keeps the caller's mark under a deadline of its own (keyedWrites), and the sweep takes the mark
// off where it starts (store.WithoutCallerWriteDeadline, sweepClosedIssueAsksTx), so it waits on
// its own bound alone, from its begin. It runs here on a keyed run's context built as the keyed
// layer builds it, from a request whose write-request bound passed a second before. A sweep held
// to that bound would fail at once, before it waited on anything, and AwaitOwnerLockWaiter would
// get its answer first; this one waits on the issue's owner lock, which another writer's
// transaction holds, and sweeps the closed issue once that transaction lets the lock go. Its own
// bound is a minute (issueAskWriteLimit), past anything the test waits for.
func TestACloseSweepUnderAKeyedRequestWaitsForAnOwnerLockPastTheCallersBound(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	served := &server{deps: f.deps, issueAskWriteLimit: time.Minute}
	issue := createInteractionIssue(t, f.handler, "TEST", "Swept past its caller's bound", "Context\n")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))

	ctx := store.WithTransactionTracking(context.Background())
	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's owner lock: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	caller := docs.CallerRequestSinceForTest(store.WithTransactionTracking(request), docs.WriteRequestBound+time.Second)
	if !docs.WriteRequestBoundPassed(caller) {
		t.Fatal("the caller's request has not spent its write-request bound, so the sweep below tests nothing")
	}
	run, stop := context.WithTimeout(context.WithoutCancel(caller), time.Hour)
	defer stop()
	swept := make(chan error, 1)
	go func() {
		swept <- served.sweepClosedIssueAsksTx(run, issue.Key, nil, model.Actor{Kind: "user", ID: "alice"})
	}()
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, f.database, "the keyed close's sweep", swept); answered {
		t.Fatalf("the keyed close's sweep answered %v before it waited on the issue's owner lock: the caller's bound, which had passed, ended it", early)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of the issue's owner lock: %v", err)
	}
	if err := testwait.Receive(t, "the keyed close's sweep once the issue's owner lock is free", swept); err != nil {
		t.Fatalf("the keyed close's sweep, once the issue's owner lock was free, answered %v, want the closed issue swept", err)
	}
}
