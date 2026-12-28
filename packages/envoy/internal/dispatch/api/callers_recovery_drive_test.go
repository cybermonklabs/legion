package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestASettleWhoseCIRecordReadLostItsConnectionIsSettledAgainAtItsRetryMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	listener := newListenerCIRig(t)
	hold := testnats.StartReplyHold(t, listener.uri)
	testcleanup.Add(t, hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	testcleanup.Add(t, client.Close)
	conn := client.Connection()
	served, _ := newSettlerServerWith(t, rig.database, settlerServerOptions{ciRecords: listener.open(conn)})
	leases, err := rig.callers.For("check states retry")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	schedule := checkStatesTestSchedule
	schedule.retry = 100 * time.Millisecond
	schedule.rounds = 1
	settler := newCheckStatesSettler(served.deps, leases, schedule, checkStatesHooks{})
	listener.webhook(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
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
	outcome := testwait.Receive(t, "the settle whose MaxAge read the drop lost to end while every reconnect is refused", settled)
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
