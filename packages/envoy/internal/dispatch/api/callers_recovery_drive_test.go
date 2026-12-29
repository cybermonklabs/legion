package api

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type failedCIReads struct {
	delivery.CIRecords
	failed chan error
}

func (r failedCIReads) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, held, err := r.CIRecords.Head(ctx, owner, repo, number, sha)
	if err != nil {
		r.failed <- err
	}
	return state, held, err
}

func TestASettleWhoseCIRecordReadLostItsConnectionIsSettledAgainAtItsRetryMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	listener := newListenerCIRig(t)
	hold := testnats.StartReplyHold(t, listener.uri)
	testcleanup.Add(t, hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bustest.Held(t, bus.WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	testcleanup.Add(t, client.Close)
	conn := client.Connection()
	records := failedCIReads{CIRecords: listener.open(conn), failed: make(chan error, 8)}
	served, _ := newSettlerServerWith(t, rig.database, settlerServerOptions{ciRecords: records})
	leases, err := rig.callers.For("check states retry")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	schedule := checkStatesTestSchedule
	schedule.retry = 100 * time.Millisecond
	schedule.rounds = 1
	settler := newCheckStatesSettler(served.deps, leases, schedule, checkStatesHooks{})
	eventsOfK3 := func(events []checkStatesEvent) []checkStatesEvent {
		return slices.DeleteFunc(eventsOfCheck(events, "k3", eachHeadH1), func(event checkStatesEvent) bool {
			return event.Issue != rig.issue || event.Payload.Repo != ciJobRepository
		})
	}
	listener.webhook(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, checkStatesJob, 901, "completed", "failure", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	// The reader behind the hold must still need to fetch MaxAge for the first time.
	settler.ciRecords = listener.reader
	before := eventsOfK3(settleOwedBy(t, rig.database, settler))
	settler.ciRecords = records
	wantEvents(t, "the first completed CI run", before, stateWant{"k3", eachHeadH1, "no", "fail"})
	prior := before[0]
	if !slices.Equal(prior.Payload.Results, []string{"ci-run:901"}) {
		t.Fatalf("the first completed CI run published results %v, want ci-run:901", prior.Payload.Results)
	}
	listener.webhook(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, checkStatesJob, 902, "completed", "success",
		ciTime(t, ciRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	rig.owe(t, rig.issue)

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
	if err := testwait.Receive(t, "the error of the settle's read of the CI record", records.failed); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the settle's read of the CI record whose MaxAge read the drop lost answered %v, want bus.ErrRequestLostWithConnection", err)
	}
	retryMarks := marksHeld(t, rig.database, rig.issue)
	wantRetryDuring(t, retryMarks, began, ended, schedule.retry)
	retryMark := retryMarks[0].id
	wantEvents(t, "the settle whose MaxAge read the drop lost", eventsOfK3(checkStateEventsAfter(t, rig.database, after)))
	wantStoredEvent := func(when string, want checkStatesEvent) {
		t.Helper()
		var state, reason string
		var seq int64
		var refs []string
		err := rig.database.Pool.QueryRow(t.Context(), `
			select s.state, s.reason, s.event_seq, e.payload->'results'
			from check_states s
			join events e on e.issue_key = s.issue_key and e.seq = s.event_seq and e.type = 'check.state_changed'
			where s.issue_key = $1 and s.repo = $2 and s.head_sha = $3 and s.check_block_id = 'k3'`,
			rig.issue, ciJobRepository, eachHeadH1).Scan(&state, &reason, &seq, &refs)
		if err != nil || state != want.state() || reason != want.Payload.Reason || seq != want.Seq || !slices.Equal(refs, want.Payload.Results) {
			t.Fatalf("%s, k3 at H1 is %s/%s at event %d with results %v (%v), want %s/%s at event %d with results %v",
				when, state, reason, seq, refs, err, want.state(), want.Payload.Reason, want.Seq, want.Payload.Results)
		}
	}
	wantStoredEvent("after the lost read", prior)
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})

	retried := lastEventID(t, rig.database)
	runCheckStatesLoop(t, settler.run, make(chan struct{}))
	recovered := testwait.Until(t, "the settler's loop to settle the retry mark and publish k3 at H1 yes", func() ([]checkStatesEvent, bool) {
		events := eventsOfK3(checkStateEventsAfter(t, rig.database, retried))
		return events, len(events) == 1 && events[0].state() == "yes"
	})
	if refs := recovered[0].Payload.Results; !slices.Equal(refs, []string{"ci-run:902"}) {
		t.Fatalf("the recovered CI read published results %v, want ci-run:902", refs)
	}
	for _, mark := range marksHeld(t, rig.database, rig.issue) {
		if mark.id == retryMark {
			t.Fatalf("the successful retry left its original mark %+v, want it consumed", mark)
		}
		if mark.failures != 0 {
			t.Fatalf("the settle of the retry mark left the mark %+v, which counts a failed read, want none", mark)
		}
	}
	wantStoredEvent("after the retry", recovered[0])
}
