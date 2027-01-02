package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// A listener whose NATS user holds exactly the grant envoy-infra renders for its machine
// (testnats.ListenerGrant) takes its delivery lease, renews it, delivers a notification through
// the delivery ledger, records a registered session's last-seen time in the last-seen bucket the
// hub's deploy made before it started, and releases the lease on SIGTERM, and the server refuses
// it nothing. The lease's acquiring write and the session registration a last-seen record is
// stamped from are each read back by key, a direct get on the key's own subject, which the grant
// allows: a read by revision is a direct get on the stream's bare subject, which it refuses, so
// the lease would never be held and no last-seen record would be written.
func TestAListenerUnderItsMachinesGrantHoldsTheLeaseAndRecordsLastSeen(t *testing.T) {
	t.Parallel()
	const (
		machineID = "box-granted"
		instance  = "pod-granted"
		sessionID = "ses_granted"
		topic     = "notifications.github.acme.granted.pr.1"
	)
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, machineID)})
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	makeLastSeenBucket(t, granted.AdminURL, lastSeenMaxAge)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID,
		"NATS_NKEY_SEED="+seed, "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)

	admin, err := bus.Connect([]string{granted.AdminURL}, bus.WithName("grant-test-admin"))
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	state, err := bus.OpenKeyValue(t.Context(), admin.Conn, admin.JS(), bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	leaseKey := "lease." + bus.ListenerDurable(machineID)
	readLeaseKey := func() (leaseRecord, natsgo.KeyValueEntry) {
		t.Helper()
		entry, err := state.Get(leaseKey)
		if err != nil {
			t.Fatalf("read %s: %v", leaseKey, err)
		}
		record, err := decodeLeaseRecord(entry.Value())
		if err != nil {
			t.Fatalf("decode %s %s: %v", leaseKey, entry.Value(), err)
		}
		return record, entry
	}
	held, taken := readLeaseKey()
	if held.Holder != instance || held.Released {
		t.Fatalf("%s = %+v, want held by %s", leaseKey, held, instance)
	}
	waitFor(t, "the holder to renew the lease", func() bool {
		record, entry := readLeaseKey()
		return record.Holder == instance && entry.Revision() > taken.Revision()
	})

	standIn := startSessionStandIn(t, granted.AdminURL, sessionID, answerDone)
	registerThroughListener(t, listener, listenerwire.SubscribeRequest{
		SessionID: sessionID, Topics: []string{topic}, Title: "granted", Dir: "/test/" + sessionID,
		Capabilities: []string{"btw"}, SelfSubscribed: true, Host: machineID,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "grant-" + id.New()},
	})
	publisher := connectPublisher(t, granted.AdminURL)
	item := newEnvelope("github", topic, "pull request 1 was opened")
	publish(t, publisher, item)
	if frame := standIn.collect(t, 1, 15*time.Second)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the frame relayed to %s carries event %s, want %s", sessionID, frame.item.EventID, item.EventID)
	}
	const role = "granted-keeper"
	if status, answer := callListener(t, listener.port, http.MethodPost, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)); status != http.StatusOK {
		t.Fatalf("claim %s for %s: status %d %s", role, sessionID, status, answer)
	}
	publish(t, publisher, newEnvelope("dispatch", contracts.RoleTopicPrefix+role, "a role message for its holder"))
	ledger := "delivery." + bus.ListenerDurable(machineID) + "."
	waitFor(t, "the role forward to record its delivery in the ledger", func() bool {
		keys, err := state.Legacy().Keys()
		return err == nil && hasKeyWithPrefix(keys, ledger)
	})
	lastSeen, err := bus.OpenKeyValue(t.Context(), admin.Conn, admin.JS(), bus.LastSeenBucket)
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v\n%s", err, listener.Output.String())
	}
	if _, err := lastSeen.Get(bus.LastSeenPrefix + sessionID); err != nil {
		t.Fatalf("read %s's last-seen record: %v\n%s", sessionID, err, listener.Output.String())
	}

	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	if released, _ := readLeaseKey(); !released.Released || released.Holder != instance {
		t.Fatalf("%s after SIGTERM = %+v, want released by %s", leaseKey, released, instance)
	}
	if log := granted.Log(); strings.Contains(log, "Violation") {
		t.Fatalf("the server refused the listener what its grant should allow:\n%s", log)
	}
}

func registerThroughListener(t *testing.T, listener *listenerProcess, body listenerwire.SubscribeRequest) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal %s's registration: %v", body.SessionID, err)
	}
	status, answer := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", string(encoded))
	if status != http.StatusOK {
		t.Fatalf("register %s: status %d %s", body.SessionID, status, answer)
	}
}

func hasKeyWithPrefix(keys []string, prefix string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// One machine's grant writes its own delivery lease as the lease does (Create, a read back by key,
// Update) and its own clean-hand-back mark, and reads that mark back as the pod taking the record
// does; it is refused a write to another machine's lease key, hand-back mark, delivery ledger or
// renewal failure key, so no machine's user writes another machine's keys by a key write (what
// every listener user can still do to the whole bucket is natsgrant.ListenerState's to say). A
// refused Create draws two refusals, since nats.go reads the key after any failed create
// (nats.go@v1.55.0 kv.go:729-737): its write, and the direct get of the same key, which the grant
// refuses too (TestAMachinesGrantRefusesAReadOfAnotherMachinesLeaseMarkAndLedgerAndReadsEveryLastSeen).
// Each row waits for every refusal its write draws, and fails on any other answer.
func TestAMachinesGrantRefusesAnotherMachinesLeaseMarkAndLedger(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, "box-a")})
	errs := make(chan error, 8)
	conn, err := testnats.ConnectSeed(t, granted.URL(), seed,
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatalf("connect as box-a's user: %v", err)
	}
	t.Cleanup(conn.Close)
	kv, err := openListenerState(t.Context(), conn, 1, 2*time.Second)
	if err != nil {
		t.Fatalf("open the listener state bucket under box-a's grant: %v", err)
	}

	own := "lease." + bus.ListenerDurable("box-a")
	taken, err := kv.Create(own, []byte(`{"holder":"pod-a","boot":"0123456789abcdef"}`))
	if err != nil {
		t.Fatalf("take box-a's lease: %v", err)
	}
	if entry, err := kv.Get(own); err != nil || entry.Revision() != taken {
		t.Fatalf("read back box-a's lease = %v, %v; want revision %d", entry, err, taken)
	}
	if _, err := kv.Update(own, []byte(`{"holder":"pod-a","boot":"0123456789abcdef","released":true}`), taken); err != nil {
		t.Fatalf("release box-a's lease: %v", err)
	}
	mark := bus.ListenerHandBackPrefix(bus.ListenerDurable("box-a")) + strconv.FormatUint(taken, 10)
	if _, err := kv.Put(mark, []byte(`{"instance":"pod-a","boot":"0123456789abcdef","revision":1}`)); err != nil {
		t.Fatalf("mark box-a's hand-back: %v", err)
	}
	if entry, err := kv.Get(mark); err != nil || len(entry.Value()) == 0 {
		t.Fatalf("read back box-a's hand-back mark = %v, %v; want the mark the stop wrote", entry, err)
	}
	select {
	case err := <-errs:
		t.Fatalf("the server refused box-a's own lease or mark: %v", err)
	default:
	}

	for _, refused := range []struct {
		key   string
		write func(key string) error
		read  bool
	}{
		{"lease." + bus.ListenerDurable("box-b"), func(key string) error {
			_, err := kv.Create(key, []byte(`{"holder":"pod-a","boot":"0123456789abcdef"}`))
			return err
		}, true},
		{bus.ListenerHandBackPrefix(bus.ListenerDurable("box-b")) + "7", func(key string) error {
			_, err := kv.Put(key, []byte(`{"instance":"pod-a","boot":"0123456789abcdef","revision":7}`))
			return err
		}, false},
		{"delivery." + bus.ListenerDurable("box-b") + ".0123456789abcdef0123456789abcdef.ses_x", func(key string) error {
			_, err := kv.Put(key, []byte(`{"state":"delivered"}`))
			return err
		}, false},
		{bus.ListenerRenewalFailurePrefix(bus.ListenerDurable("box-b")) + store.RenewalFailureDigest("role", "ses_x"), func(key string) error {
			_, err := kv.Put(key, []byte(`{"role":"role","session_id":"ses_x","at":1,"error":"x"}`))
			return err
		}, false},
	} {
		if err := refused.write(refused.key); err == nil {
			t.Fatalf("box-a's user wrote %s", refused.key)
		}
		subjects := []string{"$KV." + bus.ListenerStateBucket + "." + refused.key}
		if refused.read {
			subjects = append(subjects, listenerStateDirectGet(refused.key))
		}
		awaitRefusals(t, errs, "box-a's write of "+refused.key, subjects...)
	}
}

func listenerStateDirectGet(key string) string {
	return "$JS.API.DIRECT.GET.KV_" + bus.ListenerStateBucket + ".$KV." + bus.ListenerStateBucket + "." + key
}

func awaitRefusals(t *testing.T, errs <-chan error, what string, subjects ...string) {
	t.Helper()
	left := slices.Clone(subjects)
	deadline := time.After(5 * time.Second)
	for len(left) > 0 {
		select {
		case err := <-errs:
			at := slices.IndexFunc(left, func(subject string) bool {
				return errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`)
			})
			if at < 0 {
				t.Fatalf("the server's answer to %s: %v, want its refusal of %s", what, err, strings.Join(left, ", "))
			}
			left = slices.Delete(left, at, at+1)
		case <-deadline:
			t.Fatalf("the server did not refuse %s within 5s: %s", what, strings.Join(left, ", "))
		}
	}
}

// A listener under its machine's grant cannot request a read of another machine's delivery lease,
// clean-hand-back mark or delivery ledger: the direct get of each of those keys is refused, so a
// machine's user cannot ask the bucket for another machine's lease or deliveries (its _INBOX.>
// subscription still receives every reply: natsgrant.ListenerState says what that leaves). It
// still reads every session's last-seen record in the last-seen bucket the hub's deploy made,
// whichever machine's listener wrote it: a role claim names its holder session and no machine,
// and any listener answers a lapsed holder's last_seen out of that record (GET /v1/roles/<role>).
// The listener state bucket holds no last-seen record, and the grant reads none there either.
func TestAMachinesGrantRefusesAReadOfAnotherMachinesLeaseMarkAndLedgerAndReadsEveryLastSeen(t *testing.T) {
	t.Parallel()
	seedA, publicA := testnats.User(t)
	seedB, publicB := testnats.User(t)
	granted := testnats.StartGranted(t,
		testnats.GrantedUser{Public: publicA, Grant: testnats.ListenerGrant(t, "box-a")},
		testnats.GrantedUser{Public: publicB, Grant: testnats.ListenerGrant(t, "box-b")})

	connB, err := testnats.ConnectSeed(t, granted.URL(), seedB)
	if err != nil {
		t.Fatalf("connect as box-b's user: %v", err)
	}
	t.Cleanup(connB.Close)
	kvB, err := openListenerState(t.Context(), connB, 1, 2*time.Second)
	if err != nil {
		t.Fatalf("open the listener state bucket under box-b's grant: %v", err)
	}
	durableB := bus.ListenerDurable("box-b")
	theirs := []string{
		bus.ListenerLeaseKey("box-b"),
		bus.ListenerHandBackPrefix(durableB) + "7",
		bus.ListenerLedgerPrefix(durableB) + "0123456789abcdef0123456789abcdef.ses_x",
	}
	values := []string{
		`{"holder":"pod-b","boot":"0123456789abcdef"}`,
		`{"instance":"pod-b","boot":"0123456789abcdef","revision":7}`,
		`{"state":"delivered"}`,
	}
	for index, key := range theirs {
		if _, err := kvB.Put(key, []byte(values[index])); err != nil {
			t.Fatalf("box-b writes its own %s: %v", key, err)
		}
	}
	makeLastSeenBucket(t, granted.AdminURL, lastSeenMaxAge)
	lastSeenB, err := openLastSeen(t.Context(), connB, lastSeenMaxAge, logging.NewWithWriter("box-b", io.Discard))
	if err != nil {
		t.Fatalf("open the last-seen bucket under box-b's grant: %v", err)
	}
	seen := bus.LastSeenKey("ses_on_box_b")
	const seenValue = `{"at":1763500000000}`
	if _, err := lastSeenB.Put(seen, []byte(seenValue)); err != nil {
		t.Fatalf("box-b records %s: %v", seen, err)
	}

	errs := make(chan error, 8)
	connA, err := testnats.ConnectSeed(t, granted.URL(), seedA,
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatalf("connect as box-a's user: %v", err)
	}
	t.Cleanup(connA.Close)
	kvA, err := openListenerState(t.Context(), connA, 1, 2*time.Second)
	if err != nil {
		t.Fatalf("open the listener state bucket under box-a's grant: %v", err)
	}
	for _, key := range append(theirs, seen) {
		if entry, err := kvA.Get(key); err == nil {
			t.Fatalf("box-a's user read %s in %s: %s", key, bus.ListenerStateBucket, entry.Value())
		}
		awaitRefusals(t, errs, "box-a's read of "+key, listenerStateDirectGet(key))
	}
	lastSeenA, err := openLastSeen(t.Context(), connA, lastSeenMaxAge, logging.NewWithWriter("box-a", io.Discard))
	if err != nil {
		t.Fatalf("open the last-seen bucket under box-a's grant: %v", err)
	}
	entry, err := lastSeenA.Get(seen)
	if err != nil || string(entry.Value()) != seenValue {
		t.Fatalf("box-a reads %s, which box-b wrote, as %v (%v), want %s", seen, entry, err, seenValue)
	}
	select {
	case err := <-errs:
		t.Fatalf("the server refused box-a's open of %s or its read of %s: %v", bus.LastSeenBucket, seen, err)
	default:
	}
}

// Every call a listener makes on its state bucket and on the last-seen bucket passes under its
// machine's grant (testnats.ListenerGrant, whose entries for the two buckets are
// natsgrant.ListenerState's thirteen subjects and natsgrant.LastSeen's five), and the server logs no
// permission violation, each made by the listener's own code:
//   - the open of the absent listener state bucket (openListenerState): its lookup, its create,
//     the wait for its leader and the handle's open;
//   - the age raise of the listener state bucket found with a shorter MaxAge (bus.RaiseMaxAge,
//     from its open), and the stream info and update of KV_envoy_listener and KV_envoy_last_seen
//     that the keeper's copy raise sends (keepBuckets reads the stream, and raiseStream reaches
//     the same updateStream), which a single server of one copy never needs;
//   - the open of the last-seen bucket the hub's deploy made, here the admin (openLastSeen): its
//     lookup, the handle's open and the read of its age, at the age the deploy sets and at a
//     shorter one, which the open leaves as its maker set it;
//   - the lease: its create of an absent record and the read back, its renewal and its release,
//     the clean-hand-back mark the stop writes and the pod that took the record reads, that pod's
//     poll and take-over, the released pod's read of its successor, and the standby mark a pod
//     without a lease writes for the holder it stood by for and that holder reads;
//   - the delivery ledger (dedupe.KV): an attempt's create, a second attempt on the same pair,
//     which nats.go's Create answers by reading the key after its failed write before the ledger
//     reads it itself, a take-over's update, the record and the clear;
//   - a session's last-seen record in the last-seen bucket (session.SessionRegistry): written at
//     its registration and read once the session lapsed.
//
// The pods' shared record of failed role renewals passes under the same grant, as
// TestAMachinesPodsShareTheirRenewalFailuresUnderItsGrant shows.
func TestEveryCallTheListenerMakesOnItsStateBucketPassesUnderItsMachinesGrant(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, leaseTestMachine)})
	errs := make(chan error, 16)
	conn, err := testnats.ConnectSeed(t, granted.URL(), seed,
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatalf("connect as %s's user: %v", leaseTestMachine, err)
	}
	t.Cleanup(conn.Close)
	if _, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait); err != nil {
		t.Fatalf("open the absent listener state bucket under %s's grant: %v", leaseTestMachine, err)
	}

	admin := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream as the admin: %v", err)
	}
	stream := "KV_" + bus.ListenerStateBucket
	info, err := adminJS.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	earlier := info.Config
	earlier.MaxAge = 10 * time.Minute
	if _, err := adminJS.UpdateStream(&earlier); err != nil {
		t.Fatalf("shorten %s's age as an earlier build had it: %v", stream, err)
	}
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket of an earlier build's age under %s's grant: %v", leaseTestMachine, err)
	}
	if info, err := adminJS.StreamInfo(stream); err != nil || info.Config.MaxAge != topology.ListenerStateMaxAge {
		t.Fatalf("%s after the open: %v (%v), want its age raised to %s", stream, info, err, topology.ListenerStateMaxAge)
	}

	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	a.step()
	term := a.Status()
	if !term.Holding || term.How != leaseTakenAbsent {
		t.Fatalf("pod-a status = %+v, want the lease taken from an absent record", term)
	}
	_, taken := readLease(t, kv)
	a.step()
	if _, renewed := readLease(t, kv); renewed.Revision() <= taken.Revision() {
		t.Fatalf("the lease record after pod-a's renewal is at revision %d, want past %d", renewed.Revision(), taken.Revision())
	}
	a.Unsettle(term.Term)
	if err := a.Release(t.Context()); err != nil {
		t.Fatalf("release pod-a's lease: %v", err)
	}
	if marked, err := a.MarkHandBack(t.Context()); !marked || err != nil {
		t.Fatalf("pod-a's stop marked its hand-back %v (%v), want marked", marked, err)
	}
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.HandBack() {
		t.Fatalf("pod-b status = %+v, want held from pod-a's released record as a hand-back candidate", next)
	}
	if marked, err := b.HandBackMarked(t.Context(), next.Term); !marked || err != nil {
		t.Fatalf("pod-b reads its term marked %v (%v), want the mark pod-a's stop wrote", marked, err)
	}
	if successor, _, err := a.Successor(); !successor || err != nil {
		t.Fatalf("pod-a reads its successor %v (%v), want pod-b's record", successor, err)
	}
	c := testLease(kv, "pod-c", productionLeaseConfig(), clock.now)
	c.step()
	if marked, err := c.MarkStandby(t.Context()); !marked || err != nil {
		t.Fatalf("pod-c marked its standby for pod-b %v (%v), want marked", marked, err)
	}
	b.SubscribedBeside(next.Term)
	if marked, err := b.StandbyMarked(t.Context(), next.Term); !marked || err != nil {
		t.Fatalf("pod-b reads pod-c's standby mark %v (%v), want the mark pod-c wrote", marked, err)
	}

	durable := bus.ListenerDurable(leaseTestMachine)
	bucket := func() bus.KeyValue { return kv }
	ledger := dedupe.NewKV(bucket, dedupe.KVConfig{Durable: durable, Boot: "0123456789abcdef", TakeoverAfter: time.Hour})
	first, err := ledger.Attempt("granted-1", "ses_granted")
	if err != nil || first.Verdict != dedupe.Proceed {
		t.Fatalf("the first attempt = %+v (%v), want to proceed", first, err)
	}
	if err := ledger.Record(first); err != nil {
		t.Fatalf("record the delivery: %v", err)
	}
	if again, err := ledger.Attempt("granted-1", "ses_granted"); err != nil || again.Verdict != dedupe.Delivered {
		t.Fatalf("a second attempt of the delivered pair = %+v (%v), want delivered", again, err)
	}
	if _, err := ledger.Attempt("granted-2", "ses_granted"); err != nil {
		t.Fatalf("attempt a second pair: %v", err)
	}
	takeover := dedupe.NewKV(bucket, dedupe.KVConfig{Durable: durable, Boot: "fedcba9876543210", TakeoverAfter: time.Nanosecond})
	over, err := takeover.Attempt("granted-2", "ses_granted")
	if err != nil || over.Verdict != dedupe.Proceed {
		t.Fatalf("the take-over of the unsettled attempt = %+v (%v), want to proceed", over, err)
	}
	if err := takeover.Clear(over); err != nil {
		t.Fatalf("clear the attempt: %v", err)
	}
	if _, err := kv.Get(takeover.Key("granted-2", "ses_granted")); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the cleared attempt's record reads %v, want no such key", err)
	}

	const (
		sessionID = "ses_granted"
		ttl       = 3 * time.Second
	)
	makeLastSeenBucket(t, granted.AdminURL, lastSeenMaxAge)
	lastSeen := func(what string) bus.KeyValue {
		t.Helper()
		kv, err := openLastSeen(t.Context(), conn, lastSeenMaxAge, logging.NewWithWriter(leaseTestMachine, io.Discard))
		if err != nil {
			t.Fatalf("open the %s last-seen bucket under %s's grant: %v", what, leaseTestMachine, err)
		}
		return kv
	}
	lastSeen("made")
	lastSeenStream := "KV_" + bus.LastSeenBucket
	info, err = adminJS.StreamInfo(lastSeenStream)
	if err != nil {
		t.Fatalf("read %s: %v", lastSeenStream, err)
	}
	shorter := info.Config
	shorter.MaxAge = 10 * time.Minute
	if _, err := adminJS.UpdateStream(&shorter); err != nil {
		t.Fatalf("shorten %s's age: %v", lastSeenStream, err)
	}
	seenKV := lastSeen("shorter")
	if info, err := adminJS.StreamInfo(lastSeenStream); err != nil || info.Config.MaxAge != shorter.MaxAge {
		t.Fatalf("%s after the open: %v (%v), want the %s its maker set: the listener changes no age", lastSeenStream, info, err, shorter.MaxAge)
	}
	created, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(admin), session.WithSessionReplicas(1), session.WithSessionTTL(ttl))
	if err != nil {
		t.Fatalf("create the session bucket at a %s maximum age as the admin: %v", ttl, err)
	}
	created.StopWatch()
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(1), session.WithSessionTTL(ttl))
	if err != nil {
		t.Fatalf("open the session registry under %s's grant: %v", leaseTestMachine, err)
	}
	t.Cleanup(sessions.StopWatch)
	sessions.SetLastSeenBucket(seenKV)
	if err := sessions.Put(sessionID, session.SessionEntry{Port: 4242, MachineID: leaseTestMachine}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	recorded, err := seenKV.Get(bus.LastSeenKey(sessionID))
	if err != nil {
		t.Fatalf("read %s's last-seen record: %v", sessionID, err)
	}
	var record struct {
		At int64 `json:"at"`
	}
	if err := json.Unmarshal(recorded.Value(), &record); err != nil || record.At == 0 {
		t.Fatalf("%s's last-seen record %s (%v), want a time", sessionID, recorded.Value(), err)
	}
	testwait.WithinPolling(t, ttl+10*time.Second, 50*time.Millisecond, sessionID+"'s registration to lapse", func() bool {
		_, err := sessions.Get(sessionID)
		return errors.Is(err, natsgo.ErrKeyNotFound)
	})
	if lastSeen := sessions.LastSeenEntry(t.Context(), sessionID).UpdatedAt; lastSeen != record.At {
		t.Fatalf("the lapsed %s's last seen = %d, want its record's %d", sessionID, lastSeen, record.At)
	}

	select {
	case err := <-errs:
		t.Fatalf("the server refused a call the listener makes on its state bucket: %v", err)
	default:
	}
	if log := granted.Log(); strings.Contains(log, "Violation") {
		t.Fatalf("the server refused the listener what its grant should allow:\n%s", log)
	}
}

// Two listener pods of one machine share the machine's record of failed role renewals
// (store.WithSharedRenewalFailures) under the machine's grant: one pod's write of the record and the
// other pod's read of it pass, and the server logs no permission violation.
func TestAMachinesPodsShareTheirRenewalFailuresUnderItsGrant(t *testing.T) {
	t.Parallel()
	const (
		machineID = "box-a"
		holder    = "ses_granted_renewal"
		role      = "granted-renewal-role"
	)
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, machineID)})
	admin := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream as the admin: %v", err)
	}
	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket} {
		if _, err := adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("create %s as the admin: %v", bucket, err)
		}
	}
	pod := func() *store.Registry {
		t.Helper()
		client := bustest.HeldClient(t, granted.URL(), bus.WithEnvironment(testnats.SeedOnly(seed)))
		t.Cleanup(func() { bustest.Close(t, client) })
		conn := client.Connection()
		if _, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait); err != nil {
			t.Fatalf("open the listener state bucket under %s's grant: %v", machineID, err)
		}
		registry, err := store.Open(t.Context(), conn, store.WithReplicas(1), store.WithRequestWait(listenerStateRequestWait),
			store.WithSharedRenewalFailures(bus.ListenerDurable(machineID)))
		if err != nil {
			t.Fatalf("open a pod's registry under %s's grant: %v", machineID, err)
		}
		t.Cleanup(registry.StopWatch)
		return registry
	}
	a, b := pod(), pod()
	a.RecordRenewalFailures(holder, errRoleBucketReadFailed, []string{role}, nil)
	testwait.Until(t, "pod B to read the renewal failure pod A recorded", func() (string, bool) {
		failure, failed, err := b.RenewalFailedFor(testwait.Context(t), role, holder, contracts.SessionLiveWindow)
		return fmt.Sprintf("%+v, %v, %v", failure, failed, err), err == nil && failed
	})
	if log := granted.Log(); strings.Contains(log, "Violation") {
		t.Fatalf("the server refused the pods a write or read of the machine's renewal failures:\n%s", log)
	}
}

// A listener whose grant lacks the create of its own durable consumer never receives: it takes
// the machine's lease, its create is refused, and it delivers nothing. It stays up and tries the
// create again, naming the refusal at ERROR on every try (durableGrantRefusedLine), with the
// refused subject and the server's own text, and from the first refused try on /healthz answers
// 503 and /livez 204: unready while the refusal lasts, and never restarted for it, so it recovers
// at its next try once the grant is fixed. The row watches those answers from the first refusal
// to the third, two tries the backoff (1 s, then 2 s) brings again.
//
// A bus that answers nothing for the lease's validity ends the term, on a loaded runner too. The
// pod is then a standby, which is ready, until it holds the lease again and its next try is
// refused; a holder whose last try went unanswered is ready too, since it knows of no refusal. So
// a 200 is right only as a degraded standby, after the log line of the lost lease or with an
// error that names a try the server did not refuse. The row then stalls the bus until the lease
// is lost, and wants it taken back and the refusal's 503 again.
//
// It catches a start that exits 1 at the refusal, a holder that answers 200 "degraded" while it
// retries, which keeps it ready, and a pod that never takes back the lease it lost.
func TestAListenerWhoseGrantRefusesItsDurablesCreateStaysLiveAndUnready(t *testing.T) {
	t.Parallel()
	const (
		machineID = "box-no-create"
		instance  = "pod-a"
		tries     = 3
	)
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, machineID)
	durableCreate := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + bus.ListenerDurable(machineID)
	refused := []string{durableCreate, "$JS.API.CONSUMER.CREATE." + bus.Stream + ".*", "$JS.API.CONSUMER.CREATE." + bus.Stream + ".*.>"}
	held := len(grant.Publish.Allow)
	grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool { return slices.Contains(refused, subject) })
	if len(grant.Publish.Allow) != held-len(refused) {
		t.Fatalf("the listener's grant does not hold each of %q exactly once: %q", refused, grant.Publish.Allow)
	}
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID,
		"NATS_NKEY_SEED="+seed, "ENVOY_INSTANCE_ID="+instance)

	refusals := func() []map[string]any {
		return slices.DeleteFunc(linesIn(listener.Output.String(), durableGrantRefusedLine, map[string]any{"level": "ERROR"}), func(record map[string]any) bool {
			return !strings.HasPrefix(fmt.Sprint(record["subject"]), "$JS.API.CONSUMER.CREATE."+bus.Stream+".") ||
				!strings.Contains(fmt.Sprint(record["error"]), `Permissions Violation for Publish to "`+fmt.Sprint(record["subject"])+`"`)
		})
	}
	const lapsedLine = "listener lease lapsed"
	lapses := func() int { return strings.Count(listener.Output.String(), lapsedLine) }
	leaseLost := func() bool {
		output := listener.Output.String()
		return strings.LastIndex(output, lapsedLine) > strings.LastIndex(output, durableGrantRefusedLine)
	}
	check := func() {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited at its refused durable create:\n%s", listener.Output.String())
		default:
		}
		lostBefore, lapsesBefore := leaseLost(), lapses()
		status, body := callListener(t, listener.port, http.MethodGet, "/healthz", "")
		if status != http.StatusServiceUnavailable {
			var health listenerwire.Health
			if err := json.Unmarshal([]byte(body), &health); err != nil || status != http.StatusOK ||
				health.Status != listenerwire.HealthDegraded || health.Role != listenerwire.RoleStandby {
				t.Fatalf("/healthz answered %d %s (%v), want 503 for the refusal or 200 as a degraded standby:\n%s", status, body, err, listener.Output.String())
			}
			unanswered := strings.Contains(health.Error, "the durable consumer: ") && !strings.Contains(health.Error, "Permissions Violation")
			if !unanswered && !lostBefore && !testwait.Holds(5*time.Second, testwait.Poll, func() bool { return lapses() > lapsesBefore }) {
				t.Fatalf("/healthz answered %d %s while the pod held the lease and the grant refused the durable's create, want 503:\n%s", status, body, listener.Output.String())
			}
		}
		if status, body := callListener(t, listener.port, http.MethodGet, "/livez", ""); status != http.StatusNoContent {
			t.Fatalf("/livez answered %d %s while the grant refused the durable's create, want 204:\n%s", status, body, listener.Output.String())
		}
	}
	waitFor(t, "the listener to name its refused durable create at ERROR", func() bool { return len(refusals()) > 0 })
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, fmt.Sprintf("the listener to name its refused durable create at its try %d", tries), func() bool {
		check()
		return len(refusals()) >= tries
	})
	if *startWatch > 0 {
		watchListenerStart(recordTime(t, refusals()[0], "ts"), check)
	}

	lapsed := lapses()
	thaw := granted.Freeze(t)
	t.Cleanup(thaw)
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, "the listener to lose its lease while the bus answers nothing", func() bool {
		check()
		return lapses() > lapsed
	})
	thaw()
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, "the listener to take its lease back and answer 503 for the refusal again", func() bool {
		check()
		status, body := callListener(t, listener.port, http.MethodGet, "/healthz", "")
		return !leaseLost() && status == http.StatusServiceUnavailable && strings.Contains(body, "Permissions Violation")
	})

	for _, line := range []string{durableRefusedLine, "durable consumer read failed; retrying"} {
		for _, record := range linesIn(listener.Output.String(), line, nil) {
			if strings.Contains(fmt.Sprint(record["error"]), "Permissions Violation") {
				t.Fatalf("the listener logged %q for a refusal of its grant, want only %q:\n%s", line, durableGrantRefusedLine, listener.Output.String())
			}
		}
	}
}

// A session relay's reply subscription, _INBOX.<id>.>, that the server refuses follows the rule a
// refused durable follows (TestAListenerWhoseGrantRefusesItsDurablesCreateStaysLiveAndUnready):
// the listener stays up and not ready, /livez 204 and /healthz 503 "starting", and opens the
// session consumers' connection and the subscription again (openStartConnection), naming the
// refusal at ERROR at each try (relayRepliesRefusedLine) with the refused subject and the
// server's text, after a wait of 1 s and then 2 s (refusedBackoff); once the subscription is let
// through, a later try opens and the listener is ready. No grant of a real server refuses that
// subscription and keeps _INBOX.<id>.*, the one every request's replies come on, since the server
// matches a subscription's > as a token any * of the grant takes; so a relay (startGate) answers
// the session consumers' subscription as a server whose grant does not carry it answers, with its
// violation. It catches a start that reads no refusal of the subscription and serves with a relay
// no reply reaches.
func TestAListenerWhoseRelaysReplySubscriptionIsRefusedNamesItAtEachTryAndStaysUnready(t *testing.T) {
	t.Parallel()
	gate := startStartGate(t, testnats.URL(t))
	gate.refuseSubscriptions("envoy-session-consumers", func(subject string) bool {
		return strings.HasPrefix(subject, "_INBOX.") && strings.HasSuffix(subject, ".>")
	})
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), gate.url, "box-no-replies", "ENVOY_INSTANCE_ID=pod-a")
	const while = "its relay's reply subscription was refused"
	refusals := func() []map[string]any {
		var refused []map[string]any
		for _, record := range linesIn(listener.Output.String(), relayRepliesRefusedLine, map[string]any{"level": "ERROR"}) {
			subject, _ := record["subject"].(string)
			text, _ := record["error"].(string)
			if strings.HasPrefix(subject, "_INBOX.") && strings.HasSuffix(subject, ".>") &&
				strings.Contains(text, `Permissions Violation for Subscription to "`+subject+`"`) {
				refused = append(refused, record)
			}
		}
		return refused
	}
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		if len(refusals()) >= 2 {
			return true
		}
		requireLiveAndStarting(t, listener, while)
		return false
	}) {
		t.Fatalf("the listener named the refused reply subscription %d times at ERROR within 30 s, want it named at each try:\n%s",
			len(refusals()), listener.Output.String())
	}
	for index, wait := range []string{"1s", "2s"} {
		if record := refusals()[index]; record["retry_in"] != wait {
			t.Fatalf("refusal %d = %v, want retry_in %s", index+1, record, wait)
		}
	}
	requireLiveAndStarting(t, listener, while)
	gate.refuseSubscriptions("envoy-session-consumers", nil)
	listener.waitHealthy(t)
}
