//go:build odatrace

package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The held-write collision through the protocol itself, on the hooked server
// (scripts/forced-order.sh), on each of the plan's topologies (forcedorder.Topologies): a family of
// this file's own (jsFamily, KVStore) whose consumer's state write is held while Names replaces it,
// or deletes it and creates it again. The package has no build before this one to run the rows
// against, so each row's control is that build's order run raw on the same servers first: a delete
// and a create of one name under the same held write, which must lose the acknowledged state's
// messages. Before each create by start sequence a row waits until every copy of the stream stores
// its last message (forcedorder.Servers.AwaitEveryCopyStored), which only nats-server 2.10.29 needs:
// its replicas clamp a start past their own last sequence
// (TestForcedOrderACreateByStartSequenceWaitsForEveryCopyOfTheStream).
//
// Every JetStream call of these rows takes the test's own context (testwait.Context). A call whose
// context has no deadline (context.Background, t.Context, or testwait.Context under -timeout 0)
// runs under nats.go's own default instead, five seconds (jetstream.go:1277-1281), which a publish,
// a consumer create or an acknowledgement on a three-member cluster passes on a loaded runner: on
// 2026-12-17 the R3 topology of the replacement row failed in #8874's merge group with the bare line
// "context deadline exceeded" (run 50010738902, job 154161324816), before the row logged the
// control's held write, and the group behind it was rebuilt. The bound a row needs instead is the
// test binary's, which testwait gives. A read a server can leave unanswered is sent again
// (readConsumer) under a window of the row's own.

const (
	protocolMessages = 30
	protocolAcked    = 20
	protocolWindow   = 8 * time.Second
)

// protocolRig is hooked servers in a topology with testStream and the selection bucket.
type protocolRig struct {
	*forcedorder.Servers
	live      *liveStore
	whenUnled func(name string)
}

func newProtocolRig(t *testing.T, topo forcedorder.Topology) *protocolRig {
	t.Helper()
	servers := forcedorder.Start(t, topo)
	// No boundary: a boundary would start each first create no later than it, before the row's own
	// messages.
	live := newLiveStoreAt(t, servers.URL, &StoreState{Cutover: CutoverDone}, topo.Replicas)
	// No read of the bucket until the meta leader has applied it, which can be after its create
	// answered (testnats.Cluster.AwaitStreamApplied).
	if servers.Cluster != nil {
		servers.Cluster.AwaitStreamApplied(t, "$G", "KV_"+SessionBucket)
	}
	return &protocolRig{Servers: servers, live: live}
}

func (r *protocolRig) publish(t *testing.T, subject string) []uint64 {
	t.Helper()
	seqs := make([]uint64, protocolMessages)
	for i := range seqs {
		ack, err := r.live.js.Publish(testwait.Context(t), subject, fmt.Appendf(nil, "m%d", i+1))
		if err != nil {
			t.Fatal(err)
		}
		seqs[i] = ack.Sequence
	}
	return seqs
}

// heldConsumer fetches every message of consumer name once the server answers it led (awaitLed),
// acks the first protocolAcked, waits for its o.dat to hold that floor on every host, and holds,
// before its I/O, the write of the next ack.
func (r *protocolRig) heldConsumer(t *testing.T, name string, seqs []uint64) forcedorder.Held {
	t.Helper()
	ctx := testwait.Context(t)
	consumer := r.awaitLed(t, name)
	batch, err := consumer.Fetch(protocolMessages, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatalf("%s (nats-server %s): fetch %s: %v", t.Name(), natsserver.VERSION, name, err)
	}
	var msgs []jetstream.Msg
	for msg := range batch.Messages() {
		msgs = append(msgs, msg)
	}
	if err := batch.Error(); err != nil {
		t.Fatalf("%s (nats-server %s): fetch %s batch: %v (delivered %d of %d)", t.Name(), natsserver.VERSION, name, err, len(msgs), protocolMessages)
	}
	if len(msgs) != protocolMessages {
		t.Fatalf("%s delivered %d of %d", name, len(msgs), protocolMessages)
	}
	for _, msg := range msgs[:protocolAcked] {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
	}
	r.AwaitStoredFloor(t, r.live.conn, testStream, name, seqs[protocolAcked-1])
	held := r.HoldWrites(t, r.live.conn, testnats.WritePreIO, testStream, name, seqs[protocolAcked])
	if err := msgs[protocolAcked].DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	held.Reached(t)
	return held
}

// preferredAnswersUnled bounds anEnsureWhoseHeldCandidateReadsAbsent's read of its held candidate
// while every vote of the candidate's group is held: nats-server v2.15.4's preferred member of a
// new group with no leader answers the consumer's info only until the group's node is
// lostQuorumInterval old (jetstream_api.go:5729, raft.go:333), and no member answers it after.
const preferredAnswersUnled = 10 * time.Second

type pullReadiness struct {
	Server   string
	Leader   string
	Exact    bool
	Err      error
	consumer jetstream.Consumer
}

// Ensure can answer a consumer before its servers apply its assignment, and an unled consumer
// delivers nothing (TestForcedOrderAConsumerEnsureAnsweredBeforeItIsLedIsFetchedOnceItIs). A led
// consumer's pull subscription can reach the client's server after its info does, on a different
// route. The $JS.API.> service-import wildcard also matches the pull subject but cannot serve it,
// so generic subscription interest is insufficient.
func (r *protocolRig) awaitLed(t *testing.T, name string) jetstream.Consumer {
	t.Helper()
	ctx := testwait.Context(t)
	reads := testnats.NewReadLimit()
	subject := fmt.Sprintf("$JS.API.CONSUMER.MSG.NEXT.%s.%s", testStream, name)
	what := fmt.Sprintf("%s (nats-server %s): consumer %s led, and the exact subscription of %s on the client's server",
		t.Name(), natsserver.VERSION, name, subject)
	return testwait.Until(t, what, func() (pullReadiness, bool) {
		reading := pullReadiness{Server: r.live.conn.ConnectedServerName()}
		reading.consumer, reading.Err = r.readConsumer(ctx, reads, name)
		if reading.Err != nil {
			return reading, false
		}
		info := reading.consumer.CachedInfo()
		if info.Cluster != nil {
			reading.Leader = info.Cluster.Leader
		}
		if !led(r.live.conn, info) {
			if r.whenUnled != nil {
				r.whenUnled(name)
			}
			return reading, false
		}
		reading.Exact = testnats.HasExactSubscription(t, r.live.conn, subject)
		return reading, reading.Exact
	}).consumer
}

// readConsumer reads consumer name, sent again while no server answers it (testnats.ReadAgain).
// nats-server v2.15.1 answers a CONSUMER.INFO from no member while the consumer's new group elects
// its leader, and nats.go sends a request once, so a read bound to ctx alone waits for ctx's end:
// under testwait.Context that is the test binary's deadline less its margin
// (TestForcedOrderAReadinessWaitSendsAgainAConsumerReadNoServerAnswers).
func (r *protocolRig) readConsumer(ctx context.Context, reads *testnats.ReadLimit, name string) (jetstream.Consumer, error) {
	return testnats.ReadAgain(ctx, reads, func(ctx context.Context) (jetstream.Consumer, error) {
		return r.live.js.Consumer(ctx, testStream, name)
	})
}

// releaseAndRestart waits for the replacement's own first state write on every host, releases the
// held writes, waits for each to finish, restarts the servers, and goes on with a new store
// connection, since the restart closed the old one and it does not reconnect.
func (r *protocolRig) releaseAndRestart(t *testing.T, mark int, held forcedorder.Held) {
	t.Helper()
	r.AwaitNewerWrites(t, mark, testStream, held.Stores)
	r.ReleaseAndLand(t, held)
	r.Restart(t, testStream)
	// The bucket elects independently of NAMES; its first read must not race that election.
	if r.Cluster != nil {
		r.Cluster.AwaitStreamApplied(t, "$G", "KV_"+SessionBucket)
	}
	r.live = reconnectLiveStore(t, r.URL)
}

// delivered reads consumer name for protocolWindow, acking each, until it has every one of until,
// and answers the stream sequences, sorted and once each. Its read of the consumer is sent again
// while no member answers it (readConsumer), each send bounded by one run of reads, so a
// CONSUMER.INFO the server leaves unanswered costs that bound rather than the rest of the window.
// internal/bus's forcedPull reads its consumer the same way.
func (r *protocolRig) delivered(t *testing.T, name string, until []uint64) []uint64 {
	t.Helper()
	r.awaitLed(t, name)
	ctx, cancel := context.WithTimeout(context.Background(), protocolWindow)
	defer cancel()
	var seqs []uint64
	complete := func() bool {
		for _, seq := range until {
			if !slices.Contains(seqs, seq) {
				return false
			}
		}
		return true
	}
	reads := testnats.NewReadLimit()
	for ctx.Err() == nil && !complete() {
		consumer, err := r.readConsumer(ctx, reads, name)
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		batch, err := consumer.Fetch(protocolMessages, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatalf("%s (nats-server %s): fetch %s: %v", t.Name(), natsserver.VERSION, name, err)
		}
		for msg := range batch.Messages() {
			if meta, err := msg.Metadata(); err == nil {
				seqs = append(seqs, meta.Sequence.Stream)
			}
			_ = msg.Ack()
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("%s (nats-server %s): fetch %s batch: %v (delivered sequences %v)", t.Name(), natsserver.VERSION, name, err, seqs)
		}
	}
	slices.Sort(seqs)
	return slices.Compact(seqs)
}

// The same-name control must recover the predecessor's late state, which has delivered beyond the
// re-creation's start while keeping its earlier ack floor. It would otherwise deliver the first
// message the re-creation was meant to deliver.
func (r *protocolRig) sameNameControl(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	subject := "names.control"
	seqs := r.publish(t, subject)
	name := "control"
	config := jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Minute, FilterSubject: subject,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: seqs[0]}
	r.AwaitEveryCopyStored(t, r.live.conn, testStream)
	if _, err := r.live.js.CreateConsumer(ctx, testStream, config); err != nil {
		t.Fatal(err)
	}
	held := r.heldConsumer(t, name, seqs)
	mark := r.Hooks.Mark()
	if err := r.live.js.DeleteConsumer(ctx, testStream, name); err != nil {
		t.Fatal(err)
	}
	config.OptStartSeq = seqs[protocolAcked+1]
	r.AwaitEveryCopyStored(t, r.live.conn, testStream)
	if _, err := r.live.js.CreateConsumer(ctx, testStream, config); err != nil {
		t.Fatal(err)
	}
	r.releaseAndRestart(t, mark, held)
	info, err := r.live.js.Consumer(ctx, testStream, name)
	if err != nil {
		t.Fatal(err)
	}
	state := info.CachedInfo()
	if state.Delivered.Stream != seqs[protocolMessages-1] || state.AckFloor.Stream != seqs[protocolAcked] {
		t.Fatalf("control: the same-name re-creation recovered delivered %d and ack floor %d; want the predecessor's delivered %d and ack floor %d, which lose the re-creation's first message %d",
			state.Delivered.Stream, state.AckFloor.Stream, seqs[protocolMessages-1], seqs[protocolAcked], seqs[protocolAcked+1])
	}
	t.Logf("control: the same-name re-creation recovered delivered %d and ack floor %d, past its start %d", state.Delivered.Stream, state.AckFloor.Stream, seqs[protocolAcked+1])
}

// reconnectLiveStore is a liveStore on a new connection to servers that already hold the stream
// and the bucket.
func reconnectLiveStore(t *testing.T, uri string) *liveStore {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return &liveStore{conn: conn, js: js, store: NewKVStore(connRequester{conn}), family: jsFamily{js}}
}

func requireEvery(t *testing.T, got, want []uint64, what string) {
	t.Helper()
	if len(want) == 0 {
		t.Fatalf("%s: the expected message set is empty, so the row judges nothing", what)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s delivered %v after the restart; want every message it was created to deliver, %v", what, got, want)
	}
}

// Replace through the protocol under the predecessor's held write: the replacement, a name never
// made before, delivers every message after the predecessor's floor.
func TestForcedOrderAReplacementThroughTheProtocolUnderAHeldWriteDeliversEveryMessage(t *testing.T) {
	for _, topo := range forcedorder.Topologies {
		t.Run(topo.Name, func(t *testing.T) {
			r := newProtocolRig(t, topo)
			r.sameNameControl(t)
			ctx := testwait.Context(t)
			seqs := r.publish(t, "names.replace")
			names := r.live.names("p1")
			r.AwaitEveryCopyStored(t, r.live.conn, testStream)
			sel, _, err := names.Ensure(ctx, "ses-replace", CreateRequest{Create: r.live.family.create("ses-replace"), First: first(seqs[0])})
			if err != nil {
				t.Fatal(err)
			}
			held := r.heldConsumer(t, sel.Record.Current, seqs)
			sel, err = names.Select(ctx, "ses-replace", nil)
			if err != nil {
				t.Fatal(err)
			}
			r.AwaitEveryCopyStored(t, r.live.conn, testStream)
			mark := r.Hooks.Mark()
			replaced, err := names.Replace(ctx, sel, seqs[protocolAcked+1], r.live.family.create("ses-replace"))
			if err != nil {
				t.Fatalf("Replace: %v", err)
			}
			r.releaseAndRestart(t, mark, held)
			want := seqs[protocolAcked+1:]
			requireEvery(t, r.delivered(t, replaced.Record.Current, want), want, "the replacement")
		})
	}
}

// Delete through the protocol, then Ensure, under the deleted consumer's held write: the consumer
// created again at the start the delete saved delivers every message after the floor.
func TestForcedOrderADeleteThenEnsureThroughTheProtocolUnderAHeldWriteDeliversEveryMessage(t *testing.T) {
	for _, topo := range forcedorder.Topologies {
		t.Run(topo.Name, func(t *testing.T) {
			r := newProtocolRig(t, topo)
			r.sameNameControl(t)
			ctx := testwait.Context(t)
			seqs := r.publish(t, "names.delete")
			names := r.live.names("p1")
			r.AwaitEveryCopyStored(t, r.live.conn, testStream)
			sel, _, err := names.Ensure(ctx, "ses-delete", CreateRequest{Create: r.live.family.create("ses-delete"), First: first(seqs[0])})
			if err != nil {
				t.Fatal(err)
			}
			held := r.heldConsumer(t, sel.Record.Current, seqs)
			deleted, err := names.Delete(ctx, "ses-delete", nil)
			if err != nil || deleted.Floor != seqs[protocolAcked] {
				t.Fatalf("Delete = %+v, %v; want the floor %d", deleted, err, seqs[protocolAcked])
			}
			r.AwaitEveryCopyStored(t, r.live.conn, testStream)
			mark := r.Hooks.Mark()
			again, _, err := names.Ensure(ctx, "ses-delete", CreateRequest{Create: r.live.family.create("ses-delete"), First: first(seqs[0])})
			if err != nil {
				t.Fatal(err)
			}
			r.releaseAndRestart(t, mark, held)
			want := seqs[protocolAcked+1:]
			requireEvery(t, r.delivered(t, again.Record.Current, want), want, "the consumer created again")
		})
	}
}

// The meta-apply holds outlast Ensure's create, so Ensure answers a candidate with no leader.
// Release only when awaitLed has read that candidate unled: a fetch that skips awaitLed cannot
// release the holds and closes without the messages it must deliver. A server whose info answers
// an unapplied candidate "not found" runs anEnsureWhoseHeldCandidateReadsAbsent instead.
func TestForcedOrderAConsumerEnsureAnsweredBeforeItIsLedIsFetchedOnceItIs(t *testing.T) {
	r := newProtocolRig(t, forcedorder.Topologies[2])
	ctx := testwait.Context(t)
	seqs := r.publish(t, "names.unled")
	fresh := testnats.Where("a fresh session consumer", func(e testnats.Event) bool {
		return strings.HasPrefix(e.Consumer, "session~")
	})
	var holds []*testnats.Hold
	for _, srv := range r.Servers.Servers {
		holds = append(holds, r.Hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream(testStream), fresh))
	}
	if !forcedorder.InfoFindsAnUnappliedConsumer() {
		anEnsureWhoseHeldCandidateReadsAbsent(t, r, seqs, holds)
		return
	}
	names := r.live.names("p1")
	r.AwaitEveryCopyStored(t, r.live.conn, testStream)
	sel, _, err := names.Ensure(ctx, "ses-unled", CreateRequest{Create: r.live.family.create("ses-unled"), First: first(seqs[0])})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for _, hold := range holds {
		t.Logf("held %s", hold.Reached(t))
	}
	if info, err := r.live.js.Consumer(ctx, testStream, sel.Record.Current); err != nil || led(r.live.conn, info.CachedInfo()) {
		t.Fatalf("control: %s when Ensure answered = %v; want its info, with no leader", sel.Record.Current, err)
	}
	r.whenUnled = func(name string) {
		if name != sel.Record.Current {
			t.Fatalf("waiting for %s to lead, want the held candidate %s", name, sel.Record.Current)
		}
		r.whenUnled = nil
		for _, hold := range holds {
			hold.Release()
		}
	}
	held := r.heldConsumer(t, sel.Record.Current, seqs)
	if r.whenUnled != nil {
		t.Fatal("the fetch did not read the held candidate without a leader")
	}
	r.ReleaseAndLand(t, held)
}

// anEnsureWhoseHeldCandidateReadsAbsent is the row's order on a server whose info answers a
// consumer no member has applied "not found" (nats-server v2.15.4): the held candidate's create
// ends at its bound, its info answers not found, and Ensure retires it and reserves a fresh
// candidate. The holds are released at that reservation (Config.Reserved, before the fresh
// candidate's create is sent), so the held candidate is applied after all, beside the fresh one,
// and the votes of its Raft group are held there on every copy but the candidate's
// (testnats.VoteRequest), so it has no leader. Ensure answers the fresh candidate; the held one
// stays retired while the server holds it, until Cleanup deletes it, once its votes are released
// and it is led, and drops it from the record, after which the stream holds no consumer of the
// logical name that the record does not name; and the fresh one delivers every message from the
// start the first create was given. The controls: the server answers the held candidate's info
// "not found" when the fresh one is reserved, so the retirement followed that answer; and while its
// votes are held the held candidate answers its info with no leader, the moment in which a delete
// would be applied and never answered.
func anEnsureWhoseHeldCandidateReadsAbsent(t *testing.T, r *protocolRig, seqs []uint64, holds []*testnats.Hold) {
	t.Helper()
	ctx := testwait.Context(t)
	const logical = "ses-unled"
	names := r.live.names("p1")
	held, fresh := "", ""
	var votes []*testnats.Hold
	names.cfg.Reserved = func(ctx context.Context, _ string, op Op) error {
		if held == "" {
			held = op.Candidate
			return nil
		}
		fresh = op.Candidate
		group := ""
		for _, hold := range holds {
			event := hold.Reached(t)
			t.Logf("held %s", event)
			if event.Consumer != held {
				t.Fatalf("a hold parked the apply of %s, want the first candidate %s's on every member", event.Consumer, held)
			}
			if group == "" {
				group = event.Group
			}
			if event.Group == "" || event.Group != group {
				t.Fatalf("the apply of %s gives it the Raft group %q, want the one group %q on every member", held, event.Group, group)
			}
		}
		// No member has made the held candidate's Raft group while its apply is parked, so these
		// holds are armed before the group's first vote: one on each copy but the candidate's, which
		// keeps the group from electing a leader until they are released.
		for range holds[1:] {
			votes = append(votes, r.Hooks.Hold(testnats.VoteRequest, testnats.RaftGroup(group)))
		}
		if _, err := r.live.js.Consumer(ctx, testStream, held); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("control: the info of the held candidate %s when %s was reserved = %v, want %v", held, fresh, err, jetstream.ErrConsumerNotFound)
		}
		for _, hold := range holds {
			hold.Release()
		}
		for _, vote := range votes {
			t.Logf("held %s", vote.Reached(t))
		}
		// Control: the order run 50493234252 fell into, its test-arm64 leg 11 hung on. While the
		// group has no leader its preferred member answers the held candidate's info
		// (jsConsumerInfoRequest, nats-server v2.15.4 jetstream_api.go:5725-5741), and no member
		// answers its delete (processClusterDeleteConsumer, jetstream_cluster.go:8279-8283).
		answer, cancel := context.WithTimeout(ctx, preferredAnswersUnled)
		defer cancel()
		consumer, err := r.readConsumer(answer, testnats.NewReadLimit(), held)
		if err != nil {
			t.Fatalf("control: the info of the held candidate %s while its group's votes are held = %v, want an answer with no leader", held, err)
		}
		if info := consumer.CachedInfo(); led(r.live.conn, info) {
			t.Fatalf("control: the held candidate %s answered led by %s while its group's votes are held, want no leader", held, info.Cluster.Leader)
		}
		t.Logf("control: the held candidate %s answered with no leader while its group's votes are held", held)
		return nil
	}
	r.AwaitEveryCopyStored(t, r.live.conn, testStream)
	sel, _, err := names.Ensure(ctx, logical, CreateRequest{Create: r.live.family.create(logical), First: first(seqs[0])})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if fresh == "" || sel.Record.Current != fresh {
		t.Fatalf("Ensure answered %s, want a fresh candidate reserved in place of the held %s (reserved %q)", sel.Record.Current, held, fresh)
	}
	// Only the candidate's leader answers Cleanup's delete (processClusterDeleteConsumer, nats-server
	// v2.15.4 jetstream_cluster.go:8279-8283): a delete sent while the group has none is applied and
	// never answered, and Cleanup waits for its answer to the test's own bound, as run 50493234252
	// did for 7m53s. So the row lets the group vote, and deletes the candidate once it is led, not
	// once it answers, which its preferred member does with no leader.
	for _, vote := range votes {
		vote.Release()
	}
	r.awaitLed(t, held)
	if record, _, err := r.live.store.Read(ctx, logical); err != nil || record.Current != fresh || !slices.Contains(record.Retired, held) {
		t.Fatalf("the record while the server holds %s = %+v, %v; want current %s and %s retired", held, record, err, fresh, held)
	}
	if deleted, err := names.Cleanup(ctx, logical); err != nil || deleted != 1 {
		t.Fatalf("Cleanup = %d, %v; want the held candidate %s deleted", deleted, err, held)
	}
	if record, _, err := r.live.store.Read(ctx, logical); err != nil || record.Current != fresh || slices.Contains(record.Retired, held) {
		t.Fatalf("the record after the cleanup = %+v, %v; want current %s and %s dropped", record, err, fresh, held)
	}
	if got := r.consumersOf(t, logical); !slices.Equal(got, []string{fresh}) {
		t.Fatalf("after the cleanup the stream holds %v for %s, want only the current %s", got, logical, fresh)
	}
	r.awaitLed(t, fresh)
	if got := r.delivered(t, fresh, seqs); !slices.Equal(got, seqs) {
		t.Fatalf("the fresh candidate %s delivered %v; want every message from the first create's start, %v", fresh, got, seqs)
	}
}

// consumersOf is every consumer of testStream that names logical in its metadata, sorted.
func (r *protocolRig) consumersOf(t *testing.T, logical string) []string {
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := r.live.js.Stream(ctx, testStream)
	if err != nil {
		t.Fatal(err)
	}
	lister := stream.ListConsumers(ctx)
	var names []string
	for info := range lister.Info() {
		if info.Config.Metadata[LogicalMetadataKey] == logical {
			names = append(names, info.Name)
		}
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list the consumers of %s: %v", testStream, err)
	}
	slices.Sort(names)
	return names
}

// On nats-server 2.10.29 a replica that creates a consumer with no stored state clamps a start past
// its own last stream sequence to that sequence plus one, and writes it as the consumer's state
// (forcedorder.ClampsStartToReplicaLast); once that replica leads the consumer it delivers from
// there. The wait the rows make before each create by start sequence
// (forcedorder.Servers.AwaitEveryCopyStored) closes that. Held here, on R3: one follower's store
// of the stream's next message. The control, run first: with the follower held under 30 messages,
// a consumer created at the 22nd of them writes, as its start, the follower's own last sequence
// there, and the sequence before the 22nd on the other two members. Then, with the follower held
// again under 30 more, the wait returns only once the hold is released, and a consumer created
// after it writes the sequence before its start on every member.
func TestForcedOrderACreateByStartSequenceWaitsForEveryCopyOfTheStream(t *testing.T) {
	if !forcedorder.ClampsStartToReplicaLast() {
		t.Skipf("nats-server %s's replicas take a consumer's start sequence as its create gives it, so no create waits for them", natsserver.VERSION)
	}
	r := newProtocolRig(t, forcedorder.Topologies[2])
	ctx := testwait.Context(t)
	stored := r.publish(t, "names.lag")
	stream, err := r.live.js.Stream(ctx, testStream)
	if err != nil {
		t.Fatal(err)
	}
	leader := ""
	if info := stream.CachedInfo(); info.Cluster != nil {
		leader = info.Cluster.Leader
	}
	var follower *testnats.Server
	for _, srv := range r.Servers.Servers {
		if leader != "" && srv.Name() != leader {
			follower = srv
			break
		}
	}
	if follower == nil {
		t.Fatalf("%s names no leader that leaves a follower among the members: %+v", testStream, stream.CachedInfo().Cluster)
	}
	// lagging holds the follower's store of the message after last, publishes protocolMessages more,
	// and answers their sequences once the hold is reached.
	lagging := func(last uint64) ([]uint64, *testnats.Hold) {
		hold := r.Hooks.Hold(testnats.StreamApply, testnats.OnServer(follower), testnats.Stream(testStream),
			testnats.Where(fmt.Sprintf("sequence %d", last+1), func(e testnats.Event) bool { return e.Seq == last+1 && !e.Recovering }))
		seqs := r.publish(t, "names.lag")
		t.Logf("held %s", hold.Reached(t))
		return seqs, hold
	}
	create := func(name string, start uint64) <-chan error {
		created := make(chan error, 1)
		go func() {
			_, err := r.live.js.CreateConsumer(ctx, testStream, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy,
				FilterSubject: "names.lag", DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: start})
			created <- err
		}()
		return created
	}
	// written is the start srv wrote as consumer's state at its creation: its first state write's
	// delivered stream sequence, the sequence before the first it will deliver.
	written := func(srv *testnats.Server, consumer string) uint64 {
		e := r.Hooks.Await(t, testnats.WritePreIO, testnats.OnServer(srv), testnats.Consumer(consumer))
		if e.State == nil {
			t.Fatalf("%s's first state write on %s carries no state: %s", consumer, srv.Name(), e)
		}
		return e.State.Delivered.Stream
	}

	seqs, hold := lagging(stored[len(stored)-1])
	// The create reply waits on consumer leadership while the held follower's initial state
	// is already observable.
	created := create("lagged", seqs[protocolAcked+1])
	if got, want := written(follower, "lagged"), stored[len(stored)-1]; got != want {
		t.Fatalf("control: created at %d while %s had stored through %d, the consumer's start there is after %d, want after %d: this server did not clamp it, so the row judges nothing",
			seqs[protocolAcked+1], follower.Name(), want, got, want)
	}
	for _, srv := range r.Servers.Servers {
		if got, want := written(srv, "lagged"), seqs[protocolAcked+1]-1; srv != follower && got != want {
			t.Fatalf("control: created at %d, the consumer's start on %s, which stored every message, is after %d, want after %d", seqs[protocolAcked+1], srv.Name(), got, want)
		}
	}
	t.Logf("control: created at %d while %s had stored through %d, its start there is after %d", seqs[protocolAcked+1], follower.Name(), stored[len(stored)-1], stored[len(stored)-1])
	hold.Release()
	if err := <-created; err != nil {
		t.Fatalf("create lagged at %d: %v", seqs[protocolAcked+1], err)
	}

	seqs2, hold := lagging(seqs[len(seqs)-1])
	r.Cluster.OnStoredRead = func(err error) {
		if err != nil && strings.Contains(err.Error(), follower.Name()+" at ") {
			hold.Release()
		}
	}
	r.AwaitEveryCopyStored(t, r.live.conn, testStream)
	r.Cluster.OnStoredRead = nil
	if !hold.Released() {
		t.Fatalf("the wait returned while %s's store of %d was held, short of the stream's last %d", follower.Name(), seqs[len(seqs)-1]+1, seqs2[len(seqs2)-1])
	}
	if err := <-create("waited", seqs2[protocolAcked+1]); err != nil {
		t.Fatalf("create waited at %d: %v", seqs2[protocolAcked+1], err)
	}
	for _, srv := range r.Servers.Servers {
		if got, want := written(srv, "waited"), seqs2[protocolAcked+1]-1; got != want {
			t.Fatalf("created at %d after the wait, the consumer's start on %s is after %d, want after %d", seqs2[protocolAcked+1], srv.Name(), got, want)
		}
	}
}

// led reports whether info, a consumer's info as the server conn is connected to answers it, shows
// the consumer led: on a cluster, a leader in its cluster information, which a member that has not
// applied the consumer's assignment leaves out; a lone server's consumer has no Raft group and is
// led once it answers.
func led(conn *natsgo.Conn, info *jetstream.ConsumerInfo) bool {
	if conn.ConnectedClusterName() == "" {
		return true
	}
	return info.Cluster != nil && info.Cluster.Leader != ""
}
