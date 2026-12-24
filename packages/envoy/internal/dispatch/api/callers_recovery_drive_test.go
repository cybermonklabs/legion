package api

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// A settle whose read of a head's CI record lost the read of the bucket's MaxAge with its
// connection (cistore.Reader.bucketMaxAge, under the settler's Reader.Head) takes the failure as
// one a later read may mend (legacyCheckStatesCI): it publishes k3 unknown for read_failed and
// leaves one mark, counting one failure, due the schedule's retry on (computed.retry). The settler
// reads the listener's record only with staged CI while event evidence is not serving, so it runs
// so. The settler's loop, which holds no other mark, settles that mark once it falls due, and that
// settle's read of the
// record, which reads the MaxAge again since the lost read kept none, publishes k3 yes. The hold
// withholds the MaxAge read's reply, cuts the reader's connection and refuses every reconnect until
// the settle has ended, so a settle that waited for its connection never ends and the test gives
// up. The schedule's retry is shortened, as a test shortens the settler's timing
// (checkStatesSchedule), so the loop's timer for the mark falls due at once. Each settle runs one
// round, since with that retry a slow round finds the mark it left due already, and the settle's
// next round, whose read fails again on the cut connection, would replace that mark with one
// counting two failures before the test reads it.
//
// The control is a compute that does not set computed.retry for a read that failed (check_states.go),
// under which the lost settle leaves no mark.
func TestASettleWhoseCIRecordReadLostItsConnectionIsSettledAgainAtItsRetryMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	_, uri := testnats.Start(t)
	direct := bustest.Fixture(testnats.Connect(t, uri))
	testcleanup.Add(t, direct.Close)
	ctx := testnats.Context(t)
	listener, err := cistore.Open(ctx, direct, logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	if err := listener.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the listener's CI cache: %v", err)
	}
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("bind the settler reader's JetStream: %v", err)
	}
	reader, err := cistore.OpenReader(conn, js, cistore.WithSettlerLookup())
	if err != nil {
		t.Fatalf("open the settler's CI reader: %v", err)
	}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{store: rig.database, stagedCI: true, ciRecords: reader})
	leases, err := rig.callers.For("check states retry")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	schedule := checkStatesTestSchedule
	schedule.retry = 100 * time.Millisecond
	schedule.rounds = 1
	settler := newCheckStatesSettler(served.deps, leases, schedule, checkStatesHooks{})
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	if err := listener.Record(ctx, contracts.CIObservation{Owner: owner, Repo: name, Number: "70", SHA: eachHeadH1,
		CheckName: contracts.CheckNameKey(checkStatesJob), CheckRunID: 901, Status: "completed", Conclusion: "success",
		ObservedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatalf("record the run of %s#70: %v", ciJobRepository, err)
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)

	after := lastEventID(t, rig.database)
	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket)
	began := databaseNow(t, rig.database.Pool)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	testwait.Receive(t, "the hold to withhold the reply of the settle's MaxAge read", held.Withheld())
	hold.Cut()
	outcome := testwait.Receive(t, "the settle whose MaxAge read the drop lost to end", settled)
	if conn.IsConnected() {
		t.Fatal("the connection was back before the settle whose MaxAge read the drop lost ended")
	}
	ended := databaseNow(t, rig.database.Pool)
	hold.Restore()
	if !outcome[0] || outcome[1] {
		t.Fatalf("the settle whose MaxAge read the drop lost answered ran, failed, owed = %v, want a settle that ran and did not fail", outcome)
	}
	wantEvents(t, "the settle whose MaxAge read the drop lost", eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	wantRetryDuring(t, marksHeld(t, rig.database, rig.issue), began, ended, schedule.retry)
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})

	retried := lastEventID(t, rig.database)
	runCheckStatesLoop(t, settler.run, make(chan struct{}))
	testwait.Until(t, "the settler's loop to settle the retry mark and publish k3 at H1 yes", func() ([]string, bool) {
		events := eventsOfCheck(checkStateEventsAfter(t, rig.database, retried), "k3", eachHeadH1)
		return eventLines(events), len(events) == 1 && events[0].state() == "yes"
	})
	for _, mark := range marksHeld(t, rig.database, rig.issue) {
		if mark.failures != 0 {
			t.Fatalf("the settle of the retry mark left the mark %+v, which counts a failed read, want none", mark)
		}
	}
}
