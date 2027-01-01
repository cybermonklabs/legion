package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unreadableSendRig struct {
	owner  *knownSessionRig
	sender *knownSessionRig
	reads  *bustest.UnreadableReads
	met    *metrics.Registry
}

func newUnreadableSendRig(t *testing.T, bucket string) *unreadableSendRig {
	t.Helper()
	url := testnats.URL(t)
	owner := newKnownSessionRigOn(t, setupPublishTestClientOn(t, url), url)
	reads := bustest.StartUnreadableKeys(t, url, bucket)
	met := metrics.New()
	unreadable := bus.RegisterUnreadableSubjects(met)
	// The fault is on the leader's reads alone, and any server of the stream may answer a direct get.
	client := setupPublishTestClientOn(t, reads.URL(), bus.WithStreamMessageReads())
	harness := newListenerDeliveryHarnessOn(t, client, session.WithSessionUnreadableSubjects(unreadable))
	sender := &knownSessionRig{sessionConsumerRig: newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil), url: url, clock: &listenerClock{now: time.Now()}}
	sender.known = openKnownSessionsOn(t, client.Conn, sender.clock.Now, session.WithKnownSessionUnreadableSubjects(unreadable))
	sender.deps.known = sender.known
	sender.deps.confirmed = newConfirmedRecord(t)
	budgetsUntilTheDeadline(t, owner.deps, sender.deps)
	return &unreadableSendRig{owner: owner, sender: sender, reads: reads, met: met}
}

func (r *unreadableSendRig) requireUnavailable(t *testing.T, bucket, writer, sessionID string) {
	t.Helper()
	r.reads.Fail(bustest.LastRead, testnats.KVSubject(bucket, sessionID), -1)
	recorder := httptest.NewRecorder()
	r.sender.mux.ServeHTTP(recorder, sendRequest(t, sessionID, nil))
	answer := readSendAnswer(t, recorder)
	if answer.status != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(answer.Error, busUnansweredPrefix) || !strings.Contains(answer.Error, bus.ErrUnreadableSubject.Error()) {
		t.Fatalf("a send to %s, whose key in %s the leader lists and cannot read: status %d, Retry-After %q, %s; want 503 with Retry-After: 1 and an error that opens with %q and says why",
			sessionID, bucket, answer.status, recorder.Header().Get("Retry-After"), answer.raw, busUnansweredPrefix)
	}
	if held := r.owner.storedOn(t, contracts.LegacyAgentSubject(sessionID)); held != 0 {
		t.Fatalf("the refused send stored %d messages for %s, want none", held, sessionID)
	}
	r.requireCount(t, bucket, writer)

	const never = "ses_unreadable_never_registered"
	if unknown := r.sender.send(t, never, nil); unknown.status != http.StatusNotFound || !strings.HasPrefix(unknown.Error, contracts.NoLiveSession+" "+never) {
		t.Fatalf("a send to a session no store knows: status %d, %s; want 404", unknown.status, unknown.raw)
	}
	r.requireCount(t, bucket, writer)
	r.reads.Heal()
}

func (r *unreadableSendRig) requireCount(t *testing.T, bucket, writer string) {
	t.Helper()
	want := fmt.Sprintf("envoy_unreadable_subject_total{stream=%q,writer=%q} 1\n", "KV_"+bucket, writer)
	if text := string(r.met.Text("envoy_unreadable_subject_total")); !strings.Contains(text, want) {
		t.Fatalf("the counter does not read %q after one unreadable answer:\n%s", want, text)
	}
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
	t.Run("A5_reader", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unreadable_entry"
		rig := newUnreadableSendRig(t, bus.SessionBucket)
		rig.sender.deps.sessions.StopWatch()
		rig.owner.register(t, sessionID, nil)
		if _, err := rig.sender.deps.sessions.Get(sessionID); err == nil {
			t.Fatalf("the sending listener's cache holds %s, so its send reads no store", sessionID)
		}
		rig.requireUnavailable(t, bus.SessionBucket, "session_read", sessionID)
		if answer := rig.sender.send(t, sessionID, nil); answer.status != http.StatusOK || answer.RecipientState != string(session.Unresponsive) {
			t.Fatalf("a send to %s once the leader reads its entry again: status %d, %s; want 200 for a session that has an entry and no connection to a listener", sessionID, answer.status, answer.raw)
		}
	})
	t.Run("A5_reader_dispatch", func(t *testing.T) {
		t.Parallel()
		const sessionID, never = "ses_unreadable_dispatch_entry", "ses_unreadable_dispatch_never"
		rig := newUnreadableSendRig(t, bus.SessionBucket)
		rig.sender.deps.sessions.StopWatch()
		rig.owner.register(t, sessionID, nil)
		if _, err := rig.sender.deps.sessions.Get(sessionID); err == nil {
			t.Fatalf("the sending listener's cache holds %s, so its send reads no store", sessionID)
		}
		read := func(id string) (sendTarget, error) {
			return readDispatchTarget(testwait.Context(t), rig.sender.deps, id, sendRequestBound(sendSessionReadTimeout), nil)
		}
		rig.reads.Fail(bustest.LastRead, testnats.KVSubject(bus.SessionBucket, sessionID), -1)
		if target, err := read(sessionID); errors.Is(err, natsgo.ErrKeyNotFound) || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the target of a send to %s, whose entry the leader lists and cannot read, is read as %+v, %v; want ErrUnreadableSubject, never a missing session", sessionID, target, err)
		}
		rig.requireCount(t, bus.SessionBucket, "session_read")
		if target, err := read(never); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("the target of a send to a session no store knows is read as %+v, %v; want nats.ErrKeyNotFound", target, err)
		}
		rig.requireCount(t, bus.SessionBucket, "session_read")
		rig.reads.Heal()
		if target, err := read(sessionID); err != nil || !target.hasEntry || target.state != session.Live {
			t.Fatalf("the target of a send to %s once the leader reads its entry again is read as %+v, %v; want a live session", sessionID, target, err)
		}
	})
	t.Run("A6_reader", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unreadable_record"
		rig := newUnreadableSendRig(t, bus.KnownSessionBucket)
		rig.sender.known.StopWatch()
		rig.owner.register(t, sessionID, nil)
		rig.owner.stop(t, sessionID)
		if _, recorded := rig.sender.known.Get(sessionID); recorded {
			t.Fatalf("the sending listener's copy holds the record of %s, so its send reads no store", sessionID)
		}
		rig.requireUnavailable(t, bus.KnownSessionBucket, "known_session_read", sessionID)
		answer := rig.sender.send(t, sessionID, nil)
		answer.requireAnswer(t, "a send to a stopped session once the leader reads its record again", sessionStateStopped, session.Gone)
	})
}

// unreadableLeaseKV is the lease's bucket on a server that cannot read the lease's record. Its read then
// finds none, and refuse answers its write.
type unreadableLeaseKV struct {
	natsgo.KeyValue
	unread atomic.Bool
	refuse func() error
}

func (k *unreadableLeaseKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if k.unread.Load() {
		return nil, natsgo.ErrKeyNotFound
	}
	return k.KeyValue.Get(key)
}

func (k *unreadableLeaseKV) Create(key string, value []byte) (uint64, error) {
	if k.refuse != nil {
		if err := k.refuse(); err != nil {
			return 0, err
		}
	}
	return k.KeyValue.Create(key, value)
}

func (k *unreadableLeaseKV) Update(key string, value []byte, last uint64) (uint64, error) {
	if k.refuse != nil {
		if err := k.refuse(); err != nil {
			return 0, err
		}
	}
	return k.KeyValue.Update(key, value, last)
}

// refusedAt is nats-server's answer to a write whose check found the key's last message at sequence. It
// names 0 where it could not read that message.
func refusedAt(sequence int) error {
	return &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: fmt.Sprintf("wrong last sequence: %d", sequence)}
}

func refusedAtZero() error { return refusedAt(0) }

// grantedLease is pod-a's lease on a connection of its machine's own NATS user, with the faults of a
// record that the server cannot read.
type grantedLease struct {
	*lease
	kv     bus.KeyValue
	faults *unreadableLeaseKV
	reads  *bustest.UnreadableReads
	admin  natsgo.JetStreamContext
	clock  *fakeLeaseClock
	met    *metrics.Registry
	asked  atomic.Int32
	silent error
}

func newGrantedLease(t *testing.T) *grantedLease {
	t.Helper()
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, leaseTestMachine)})
	reads := bustest.StartUnreadableKeys(t, granted.URL(), bus.ListenerStateBucket)
	refused := make(chan error, 16)
	conn, err := testnats.ConnectSeed(t, reads.URL(), seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refused <- err }))
	if err != nil {
		t.Fatalf("connect as %s's user: %v", leaseTestMachine, err)
	}
	t.Cleanup(func() {
		conn.Close()
		select {
		case err := <-refused:
			t.Errorf("the server refused %s's user a call: %v", leaseTestMachine, err)
		default:
		}
	})
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket under %s's grant: %v", leaseTestMachine, err)
	}
	owner := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(owner.Close)
	admin, err := owner.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream as the admin: %v", err)
	}
	r := &grantedLease{kv: kv, faults: &unreadableLeaseKV{KeyValue: kv.Legacy()}, reads: reads, admin: admin, clock: newFakeLeaseClock(), met: metrics.New()}
	r.lease = testLease(boundedLegacyLeaseKV(kv, r.faults), "pod-a", productionLeaseConfig(), r.clock.now)
	r.unreadable = bus.RegisterUnreadableSubjects(r.met, leaseUnreadableSeries()...)
	leader := r.leaderRequests
	r.leaderRequests = func(kv bus.KeyValue) bus.Requester { return leaseLeader{leader(kv), r} }
	return r
}

type leaseLeader struct {
	bus.Requester
	of *grantedLease
}

func (l leaseLeader) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	l.of.asked.Add(1)
	if l.of.silent != nil {
		return nil, l.of.silent
	}
	return l.Requester.RequestWithContext(ctx, subject, data)
}

// hideRecord makes the server unable to read the lease's record: every read finds none, and the leader
// still lists it.
func (r *grantedLease) hideRecord() {
	r.faults.unread.Store(true)
	r.reads.Fail(bustest.LastRead, leaseSubject(), -1)
}

func (r *grantedLease) showRecord() {
	r.faults.unread.Store(false)
	r.faults.refuse = nil
	r.reads.Heal()
}

func leaseSubject() string { return testnats.KVSubject(bus.ListenerStateBucket, leaseTestKey) }

func (r *grantedLease) requireUnreadable(t *testing.T, want int) {
	t.Helper()
	requireLeaseUnreadable(t, r.met, want)
}

func requireLeaseUnreadable(t *testing.T, met *metrics.Registry, want int) {
	t.Helper()
	line := fmt.Sprintf("envoy_unreadable_subject_total{stream=\"KV_envoy_listener\",writer=\"listener_lease\"} %d\n", want)
	if text := string(met.Text("envoy_unreadable_subject_total")); !strings.Contains(text, line) {
		t.Fatalf("the unreadable record is counted as\n%s\nwant %s", text, line)
	}
}

func (r *grantedLease) stored(t *testing.T) uint64 {
	t.Helper()
	info, err := r.admin.StreamInfo(leaseStream)
	if err != nil {
		t.Fatalf("read the lease bucket's stream: %v", err)
	}
	return info.State.LastSeq
}

// waitOutTheTerm steps l over a whole TTL in which it must not hold the lease.
func waitOutTheTerm(t *testing.T, l *lease, clock *fakeLeaseClock) {
	t.Helper()
	for waited := time.Duration(0); waited < leaseTTL; waited += leaseStandbyPoll {
		if wait := l.step(); wait != leaseStandbyPoll || l.Holding() {
			t.Fatalf("after %s the step waits %s with status %+v, want the standby poll %s and no hold", waited, wait, l.Status(), leaseStandbyPoll)
		}
		clock.advance(leaseStandbyPoll)
	}
}

// A read answers "no record" also for a lease record that the server cannot read. A pod that took the
// lease over it at once would deliver beside the pod that holds it.
func TestAFreshPodWaitsWhileTheLeaderListsALeaseRecordThatItCannotRead(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	putLease(t, a.kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
	a.hideRecord()
	before := a.stored(t)

	waitOutTheTerm(t, a.lease, a.clock)
	if after := a.stored(t); after != before {
		t.Fatalf("the bucket's last sequence went from %d to %d, want no write over a record that the leader lists", before, after)
	}
	if reason := a.Status().FailingReason; reason != "" {
		t.Fatalf("a wait of less than a TTL reads as the lease failure %q, want none", reason)
	}
	a.requireUnreadable(t, 1)

	a.showRecord()
	a.step()
	if status := a.Status(); status.Holding || status.FailingReason != "" || status.ActiveInstance != "pod-b" {
		t.Fatalf("status = %+v once the record is read again, want pod-b's lease and no failure", status)
	}
}

// The lease that the listener's start opens counts such a record on the counter that the process serves.
func TestTheOpenedLeaseCountsAnUnreadableRecordOnTheListenersCounter(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner := testnats.Connect(t, uri)
	t.Cleanup(owner.Close)
	kv, err := openListenerState(t.Context(), owner, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	putLease(t, kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
	bustest.ReadThroughLeaderAlone(t, owner, bus.ListenerStateBucket)
	reads := bustest.StartUnreadableKeys(t, uri, bus.ListenerStateBucket)
	reads.Fail(bustest.LastRead, leaseSubject(), -1)

	met := metrics.New()
	counter := bus.RegisterUnreadableSubjects(met, leaseUnreadableSeries()...)
	l, _ := openDeliveryLease(t.Context(), []string{reads.URL()}, 1, leaseTestMachine, "pod-a", logging.NewWithWriter(leaseTestMachine, io.Discard), newNATSStart(listenerCredentialWait), counter, nil)
	if l == nil {
		t.Fatal("the open ended without a lease")
	}
	t.Cleanup(func() { l.bucket().Conn().Close() })
	l.step()
	if l.Holding() {
		t.Fatalf("status = %+v over a record that the leader lists, want no hold", l.Status())
	}
	requireLeaseUnreadable(t, met, 1)
}

// A copy of the bucket that is behind answers "no record" for one that the leader returns. That record is
// not counted as unreadable, and its holder keeps the lease.
func TestAFreshPodWaitsForAHolderThatOnlyTheLeaderShows(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	putLease(t, a.kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
	a.faults.unread.Store(true)
	before := a.stored(t)

	if wait := a.step(); wait != 0 || a.Holding() {
		t.Fatalf("the step waits %s with status %+v, want 0, which reads the record again at once, and no hold", wait, a.Status())
	}
	waitOutTheTerm(t, a.lease, a.clock)
	if after := a.stored(t); after != before || a.Status().FailingReason != "" {
		t.Fatalf("the bucket's last sequence went from %d to %d with status %+v, want no write and no failure", before, after, a.Status())
	}
	a.requireUnreadable(t, 0)
}

func TestAFreshPodTakesADeletedLeaseRecordAtOnce(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	putLease(t, a.kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
	if err := a.kv.Delete(leaseTestKey); err != nil {
		t.Fatal(err)
	}
	a.step()
	if status := a.Status(); !status.Holding || status.Settle || status.FailingReason != "" {
		t.Fatalf("status = %+v over a delete marker, want the lease held at once with nothing to settle", status)
	}
	a.requireUnreadable(t, 0)
}

// A lease record that stays unreadable has no living holder after a TTL, so the machine gets its deliverer
// back. A delete marker stands for that record: the server takes a write over it.
func TestAFreshPodTakesAnUnreadableLeaseRecordAfterAWholeTTL(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	putLease(t, a.kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
	if err := a.kv.Delete(leaseTestKey); err != nil {
		t.Fatal(err)
	}
	a.hideRecord()
	waitOutTheTerm(t, a.lease, a.clock)
	a.showRecord()
	a.step()
	if status := a.Status(); !status.Holding || !status.Settle || status.FailingReason != "" {
		t.Fatalf("status = %+v after a whole TTL with no record read, want the lease held, to settle, and no failure", status)
	}
}

// After a whole TTL the pod writes, and a server that cannot read the record refuses the write as "wrong
// last sequence: 0". That names no newer record. The pod says what the refusal means and tries again.
func TestATakeRefusedAtZeroIsNotReportedAsLostToANewerRecord(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	putLease(t, a.kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
	a.hideRecord()
	a.faults.refuse = refusedAtZero
	waitOutTheTerm(t, a.lease, a.clock)
	a.requireUnreadable(t, 1)
	for try := 1; try <= 2; try++ {
		if wait := a.step(); wait != leaseStandbyPoll || a.Holding() {
			t.Fatalf("take %d waits %s with status %+v, want the standby poll and no hold", try, wait, a.Status())
		}
		reason := a.Status().FailingReason
		if !strings.Contains(reason, "take lease") || !strings.Contains(reason, bus.ErrUnreadableSubject.Error()) || strings.Contains(reason, errLeaseWinnerUnseen.Error()) {
			t.Fatalf("take %d is reported as %q, want a take over a record that the leader does not return, and no newer record", try, reason)
		}
		a.requireUnreadable(t, 1+try)
		a.clock.advance(leaseTTL)
	}

	a.silent = errors.New("no answer of the leader")
	a.step()
	if reason := a.Status().FailingReason; a.Holding() || !strings.Contains(reason, a.silent.Error()) || strings.Contains(reason, errLeaseWinnerUnseen.Error()) {
		t.Fatalf("a take whose refusal the leader does not explain is reported as %q (holding %t), want %q and no hold", reason, a.Holding(), a.silent)
	}
	a.requireUnreadable(t, 3)
}

// The wire answer of a refusal at 0 passes through nats.go's Create, which wraps it as "key exists".
func TestATakeRefusedAtZeroByTheServerIsNoConflict(t *testing.T) {
	t.Parallel()
	url, _ := testnats.StartRefusingAtZero(t, leaseSubject())
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	waitOutTheTerm(t, a, clock)
	a.step()
	if reason := a.Status().FailingReason; a.Holding() || !strings.Contains(reason, bus.ErrUnreadableSubject.Error()) || strings.Contains(reason, errLeaseWinnerUnseen.Error()) {
		t.Fatalf("a take refused at 0 is reported as %q (holding %t), want the unreadable record and no hold", reason, a.Holding())
	}
}

// A take of an expired record and a renewal write over a record that the pod did read. A refusal that names
// 0 is no newer record there either. One that names another sequence is, and the pod's reads do not show it.
func TestALeaseWriteRefusedOverItsOwnReadNamesANewerRecordOnlyWhereTheServerDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, action string
		sequence     int
		newer        bool
		begin        func(t *testing.T, a *grantedLease)
	}{
		{name: "a take refused at 0", action: "take", begin: expiredRecordOfAnotherPod},
		{name: "a take refused over a newer record", action: "take", sequence: 9, newer: true, begin: expiredRecordOfAnotherPod},
		{name: "a renewal refused at 0", action: "renew", begin: expiredTermOfItsOwn},
		{name: "a renewal refused over a newer record", action: "renew", sequence: 9, newer: true, begin: expiredTermOfItsOwn},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newGrantedLease(t)
			row.begin(t, a)
			a.faults.refuse = func() error { return refusedAt(row.sequence) }
			if a.step(); a.Holding() || a.Status().FailingReason != "" {
				t.Fatalf("status = %+v after the first refusal, want no hold and no failure yet", a.Status())
			}
			a.clock.advance(leaseTTL)
			a.step()
			reason := a.Status().FailingReason
			if a.Holding() || !strings.Contains(reason, row.action+" lease") || strings.Contains(reason, errLeaseWinnerUnseen.Error()) != row.newer {
				t.Fatalf("a write refused at %d for a TTL is reported as %q (holding %t), want a failed %s that names a newer record: %t", row.sequence, reason, a.Holding(), row.action, row.newer)
			}
			a.faults.refuse = nil
			if a.step(); !a.Holding() {
				t.Fatalf("status = %+v once the server takes the write, want the lease held", a.Status())
			}
		})
	}
}

func expiredRecordOfAnotherPod(t *testing.T, a *grantedLease) {
	t.Helper()
	putLease(t, a.kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
	a.step()
	a.clock.advance(leaseTTL)
}

func expiredTermOfItsOwn(t *testing.T, a *grantedLease) {
	t.Helper()
	if a.step(); !a.Holding() {
		t.Fatalf("status = %+v, want pod-a holding", a.Status())
	}
	a.clock.advance(leaseTTL)
}

func TestAFreshPodTakesNoLeaseUntilTheLeaderAnswers(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	a.silent = errors.New("no answer of the leader")
	before := a.stored(t)
	if wait := a.step(); wait != leaseStandbyPoll || a.Holding() || !strings.Contains(a.Status().FailingReason, a.silent.Error()) {
		t.Fatalf("the step waits %s with status %+v, want the standby poll, no hold and %q", wait, a.Status(), a.silent)
	}
	if after := a.stored(t); after != before {
		t.Fatalf("the bucket's last sequence went from %d to %d, want no write while the leader does not answer", before, after)
	}
	a.silent = nil
	a.step()
	if status := a.Status(); !status.Holding || status.Settle {
		t.Fatalf("status = %+v once the leader lists no record, want the lease held at once with nothing to settle", status)
	}
}

func TestAPodThatFindsItsLeaseBucketGoneWaitsOutTheHoldersTerm(t *testing.T) {
	t.Parallel()
	kv, clock := leaseBucket(t), newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	leader, dropped := a.leaderRequests, false
	a.leaderRequests = func(asked bus.KeyValue) bus.Requester {
		if !dropped {
			dropped = true
			dropListenerState(t, kv)
		}
		return leader(asked)
	}
	if a.step(); a.Holding() || a.Status().FailingReason == "" {
		t.Fatalf("status = %+v after a question that found no bucket, want no hold and the failure noted", a.Status())
	}
	remakeListenerState(t, kv)
	waitOutTheTerm(t, a, clock)
	if a.step(); !a.Holding() {
		t.Fatalf("status = %+v once the key stood empty for %s, want pod-a holding", a.Status(), leaseTTL)
	}
}

func TestAStandbyThatTakesALostLeaseRecordAsksNoLeader(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	putLease(t, a.kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
	a.step()
	if err := a.kv.Delete(leaseTestKey); err != nil {
		t.Fatal(err)
	}
	waitOutTheTerm(t, a.lease, a.clock)
	if a.step(); !a.Holding() || a.asked.Load() != 0 {
		t.Fatalf("status = %+v after %d questions to the leader, want the lease held and none asked", a.Status(), a.asked.Load())
	}
}

// A pod whose term has run out releases what it can find. Where the next holder's record is the one that
// it cannot read, a release written over it would hand the lease to a third pod beside that holder.
func TestAReleaseWritesNothingOverALeaseRecordThatThePodCannotRead(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	if a.step(); !a.Holding() {
		t.Fatalf("status = %+v, want pod-a holding", a.Status())
	}
	a.clock.advance(leaseTTL)
	putLease(t, a.kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
	a.hideRecord()
	before := a.stored(t)
	if err := a.Release(testnats.Context(t)); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the release answers %v, want %v", err, bus.ErrUnreadableSubject)
	}
	if after := a.stored(t); after != before {
		t.Fatalf("the bucket's last sequence went from %d to %d, want no release over another pod's record", before, after)
	}
	a.requireUnreadable(t, 1)
}

// The pod's reads can still show no record after the leader has shown the next holder's. The release then
// tries again until its read shows that holder, and leaves the record alone.
func TestAReleaseLeavesAHolderThatOnlyTheLeaderShowsAtFirst(t *testing.T) {
	t.Parallel()
	a := newGrantedLease(t)
	expiredTermOfItsOwn(t, a)
	putLease(t, a.kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
	a.faults.unread.Store(true)
	leader, asks := a.leaderRequests, 0
	a.leaderRequests = func(kv bus.KeyValue) bus.Requester {
		if asks++; asks == 2 {
			a.faults.unread.Store(false)
		}
		return leader(kv)
	}
	before := a.stored(t)
	if err := a.Release(testnats.Context(t)); err != nil {
		t.Fatalf("the release answers %v, want none once its read shows the next holder", err)
	}
	if after := a.stored(t); after != before || asks != 2 {
		t.Fatalf("the bucket's last sequence went from %d to %d after %d writes that asked the leader, want no write and 2", before, after, asks)
	}
}

// A holder that has drained its subscription clears that fact in its released record, so that the next
// holder settles no message for it. A refusal at 0 leaves the record as it was unless the leader says that
// it is gone, and only another pod's newer record makes the clearing needless.
func TestADrainedHolderClearsItsReleasedRecordOverARefusalAtZero(t *testing.T) {
	t.Parallel()
	silent := errors.New("no answer of the leader")
	for _, row := range []struct {
		name    string
		refuse  func(t *testing.T, a *grantedLease) error
		want    error
		counted int
		left    string
	}{
		{name: "the leader does not return the record", want: bus.ErrUnreadableSubject, counted: 1, refuse: func(_ *testing.T, a *grantedLease) error {
			a.reads.Fail(bustest.LastRead, leaseSubject(), -1)
			return refusedAtZero()
		}},
		{name: "the leader returns the released record", want: bus.ErrUnreadableSubject, refuse: func(*testing.T, *grantedLease) error {
			return refusedAtZero()
		}},
		{name: "the leader does not answer", want: silent, refuse: func(_ *testing.T, a *grantedLease) error {
			a.silent = silent
			return refusedAtZero()
		}},
		{name: "the record is gone", left: "none", refuse: func(t *testing.T, a *grantedLease) error {
			if err := a.admin.PurgeStream(leaseStream, &natsgo.StreamPurgeRequest{Subject: leaseSubject()}); err != nil {
				t.Errorf("remove the lease record: %v", err)
			}
			return refusedAtZero()
		}},
		{name: "control: another pod's newer record", left: "pod-b", refuse: func(t *testing.T, a *grantedLease) error {
			putLease(t, a.kv, `{"holder":"pod-b","boot":"fedcba9876543210"}`)
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newGrantedLease(t)
			if a.step(); !a.Holding() {
				t.Fatalf("status = %+v, want pod-a holding", a.Status())
			}
			a.Subscribed(a.Status().Term)
			if err := a.Release(testnats.Context(t)); err != nil {
				t.Fatalf("release: %v", err)
			}
			if record, _ := readLease(t, a.kv); !record.Released || !record.Subscribed {
				t.Fatalf("control: record before the drain = %+v, want released with its subscription", record.leaseFields)
			}
			asked := a.asked.Load()
			a.faults.refuse = func() error { return row.refuse(t, a) }
			if err := a.Drained(testnats.Context(t), true); !errors.Is(err, row.want) {
				t.Fatalf("the drained holder's clearing answers %v, want %v", err, row.want)
			}
			a.requireUnreadable(t, row.counted)
			switch row.left {
			case "none":
				if _, err := a.kv.Get(leaseTestKey); !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Fatalf("read the removed record: %v, want none", err)
				}
			case "pod-b":
				if record, _ := readLease(t, a.kv); record.Holder != "pod-b" || a.asked.Load() != asked {
					t.Fatalf("record = %+v after %d questions to the leader, want pod-b's and none asked", record.leaseFields, a.asked.Load()-asked)
				}
			default:
				if record, _ := readLease(t, a.kv); !record.Subscribed {
					t.Fatalf("record = %+v after a refused clearing, want it unchanged", record.leaseFields)
				}
				a.silent = nil
				a.showRecord()
				if err := a.clearDrained(testnats.Context(t)); err != nil {
					t.Fatalf("clear the record once the server reads it: %v", err)
				}
				if record, _ := readLease(t, a.kv); !record.Released || record.Subscribed {
					t.Fatalf("record = %+v after the second clearing, want released with no subscription", record.leaseFields)
				}
			}
		})
	}
}
