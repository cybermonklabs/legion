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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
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
	bounded := &server{deps: f.deps, serverWriteState: serverWriteState{issueAskWriteLimit: bound}}
	issue := createInteractionIssue(t, f.handler, "TEST", "Repaired while another writer holds it", "Context\n")
	ask := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))

	ctx := poolguard.WithTransactionTracking(context.Background())
	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's owner lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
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
	bounded.routeContext(true, func(_ http.ResponseWriter, r *http.Request) { outliving = outlivingTheClient(r) })(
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

// The server's own work waits on its own context alone wherever it starts, a caller's write whose
// bound has passed included, since it takes the caller's mark off where it starts
// (store.WithoutCallerWriteDeadline). Two rows: the close's ask sweep, which follows a keyed close
// whose run keeps the caller's mark under a deadline of its own (keyedWrites) and takes the mark
// off at its own start (sweepClosedIssueAsksTx), with a bound of its own of a minute
// (issueAskWriteLimit), past anything the test waits for; and a pass of the delivery sweep, whose
// sends take the mark off where the pass starts them (resumeOwedDeliveries), here the send of an
// issue message's owed attempt, whose claim takes the issue's owner lock
// (recordPendingMessageDelivery). Each runs on a keyed run's context built as the keyed layer
// builds it, from a request whose write-request bound passed a second before. Work held to that
// bound would fail at once, before it waited on anything, and AwaitOwnerLockWaiter would get its
// answer first; each waits on the issue's owner lock, which another writer's transaction holds,
// and completes once that transaction lets the lock go: the closed issue swept, and the owed
// attempt sent through the test's listener stub.
func TestACloseSweepUnderAKeyedRequestWaitsForAnOwnerLockPastTheCallersBound(t *testing.T) {
	t.Parallel()
	// pastTheBound is a row's work: the database it runs on, the issue whose owner lock it
	// waits on, the work itself, and the check of what it did once it completed.
	type pastTheBound struct {
		database  *store.Store
		issue     string
		run       func(context.Context) error
		completed func(t *testing.T)
	}
	rows := []struct {
		name string
		seed func(t *testing.T) pastTheBound
	}{
		{"the keyed close's sweep", func(t *testing.T) pastTheBound {
			f := newRepairFixture(t)
			served := &server{deps: f.deps, serverWriteState: serverWriteState{issueAskWriteLimit: time.Minute}}
			issue := createInteractionIssue(t, f.handler, "TEST", "Swept past its caller's bound", "Context\n")
			awaitSettled(t, f.database, issue.PrimaryArtifactID)
			closer := repairActor("session-closer")
			closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
			return pastTheBound{
				database: f.database, issue: issue.Key,
				run: func(ctx context.Context) error {
					return served.sweepClosedIssueAsksTx(ctx, issue.Key, nil, model.Actor{Kind: "user", ID: "alice"})
				},
				completed: func(*testing.T) {},
			}
		}},
		{"a delivery sweep pass", func(t *testing.T) pastTheBound {
			listener, _ := newBroadcastListener(t, agentSessions)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createTestIssue(t, handler, "SWEEP", "Owed past its caller's bound")
			message := sweepRig{t: t, database: database}.strandMessages(issue, 1, "5 minutes")[0]
			// Nothing else of the server's waits on the issue's owner lock once it is held, so the
			// waiter the row sees is the pass's send.
			awaitNoSettlementOwed(t, database)
			awaitBackgroundWrites(t, served)
			return pastTheBound{
				database: database, issue: issue, run: served.resumeOwedDeliveries,
				completed: func(t *testing.T) {
					if state := readMessageDelivery(t, database, message, 1).State; state != "sent" {
						t.Errorf("the owed attempt is %s after the pass, want it sent", state)
					}
				},
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			work := row.seed(t)
			ctx := poolguard.WithTransactionTracking(context.Background())
			holder, err := work.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the issue's owner lock: %v", err)
			}
			defer holder.Rollback(context.Background())
			if err := store.LockOwner(ctx, holder, store.IssueOwner(work.issue)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			request, endRequest := context.WithCancel(context.Background())
			defer endRequest()
			caller := docs.CallerRequestSinceForTest(poolguard.WithTransactionTracking(request), docs.WriteRequestBound+time.Second)
			if !docs.WriteRequestBoundPassed(caller) {
				t.Fatal("the caller's request has not spent its write-request bound, so the work below tests nothing")
			}
			run, stop := context.WithTimeout(context.WithoutCancel(caller), time.Hour)
			defer stop()
			done := make(chan error, 1)
			go func() {
				done <- work.run(run)
			}()
			if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, work.database, row.name, done); answered {
				t.Fatalf("%s answered %v before it waited on the issue's owner lock: the caller's bound, which had passed, ended it", row.name, early)
			}
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("let go of the issue's owner lock: %v", err)
			}
			if err := testwait.Receive(t, row.name+" once the issue's owner lock is free", done); err != nil {
				t.Fatalf("%s, once the issue's owner lock was free, answered %v, want it completed", row.name, err)
			}
			work.completed(t)
		})
	}
}
