package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// censusFetched fetches through pull until it holds want messages, and fails the test once the
// shared wait gives up first. A fetch waits a third of the durable's PinnedTTL, and the server
// raises the durable's pending count a moment after it acknowledged a publish, so a loaded machine
// can leave a stored message to the next fetch; no fetch may end with an error. A message handed
// over again, once the durable's AckWait passed while a loaded machine held the loop, is kept once,
// where it was first handed over.
func censusFetched(t *testing.T, pull *CensusPull, want int) []CensusMessage {
	t.Helper()
	var fetched []CensusMessage
	return testwait.Until(t, "the census to be handed every message the row stored", func() ([]CensusMessage, bool) {
		messages, err := pull.Fetch(testwait.Context(t))
		if err != nil {
			t.Fatalf("fetch the census: %v", err)
		}
		for _, message := range messages {
			if !slices.ContainsFunc(fetched, func(earlier CensusMessage) bool { return earlier.Sequence == message.Sequence }) {
				fetched = append(fetched, message)
			}
		}
		return fetched, len(fetched) >= want
	})
}

// censusSequences is the stream sequence of each message, in the order the census was handed them.
func censusSequences(messages []CensusMessage) []uint64 {
	sequences := make([]uint64, len(messages))
	for i, message := range messages {
		sequences[i] = message.Sequence
	}
	return sequences
}

// makeCensus makes the census durable with pinnedTTL and opens its pull.
func makeCensus(t *testing.T, consumers *SessionConsumers, pinnedTTL time.Duration) *CensusPull {
	t.Helper()
	if err := consumers.MakeCensusConsumer(testwait.Context(t), pinnedTTL); err != nil {
		t.Fatalf("make the census consumer: %v", err)
	}
	pull, err := consumers.OpenCensus(testwait.Context(t))
	if err != nil {
		t.Fatalf("open the census: %v", err)
	}
	return pull
}

// The census durable is the one consumer of the stream that carries the listener's own lanes
// (ListenerOwnLanes): it has no filter, so it is handed a message stored on each of them. A
// session's consumer, a listener's machine durable filtered on the notification subjects
// (StreamSubjects) as cmd/listener makes it, and a consumer whose legacy notifications.> filter
// the stream's migration rewrote (migrateLegacyConsumerFilters) are each handed first a marker
// stored after those messages, which a consumer delivering in stream order would hand over only
// after them were any carried. The migration leaves the census durable with no filter.
func TestOnlyTheCensusCarriesTheListenersOwnLanes(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_lanes"
	agent := contracts.LegacyAgentSubject(session)

	census := makeCensus(t, consumers, CensusMinPinnedTTL)
	if _, err := consumers.Ensure(ctx, session, []string{agent, "notifications.team.>"}, 0); err != nil {
		t.Fatalf("ensure the consumer of %s: %v", session, err)
	}
	admin := testnats.Connect(t, testnats.URL(t))
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	listener, err := js.CreateOrUpdateConsumer(ctx, Stream, jetstream.ConsumerConfig{
		Durable:        ListenerDurable("lanes-machine"),
		FilterSubjects: StreamSubjects(),
		AckPolicy:      jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the listener durable: %v", err)
	}
	legacy, err := js.CreateOrUpdateConsumer(ctx, Stream, jetstream.ConsumerConfig{
		Durable:       "legacy-filter",
		FilterSubject: "notifications.>",
		AckPolicy:     jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the legacy-filter consumer: %v", err)
	}
	if err := migrateLegacyConsumerFilters(ctx, owner.JS(), consumerNamesOn(owner, owner.Connection()), StreamCarriedSubjects()); err != nil {
		t.Fatalf("migrate the legacy filters: %v", err)
	}

	var stored []uint64
	for _, lane := range ListenerOwnLanes() {
		stored = append(stored, publishStored(t, owner, lane+"census", "lane"))
	}
	marker := publishStored(t, owner, agent, "marker")
	stored = append(stored, marker)

	if got := censusSequences(censusFetched(t, census, len(stored))); !slices.Equal(got, stored) {
		t.Fatalf("the census was handed sequences %v, want every lane's message and then the marker, %v", got, stored)
	}
	if got := next(t, pullSession(t, consumers, session)); got.StreamSeq != marker {
		t.Fatalf("the consumer of %s was handed sequence %d on %s first, want the marker at %d", session, got.StreamSeq, got.Subject, marker)
	}
	for _, consumer := range []jetstream.Consumer{listener, legacy} {
		msg, err := consumer.Next(jetstream.FetchContext(ctx))
		if err != nil {
			t.Fatalf("the next message of %s: %v", consumer.CachedInfo().Name, err)
		}
		metadata, err := msg.Metadata()
		if err != nil {
			t.Fatalf("the metadata of %s's message: %v", consumer.CachedInfo().Name, err)
		}
		if metadata.Sequence.Stream != marker {
			t.Fatalf("%s was handed sequence %d on %s first, want the marker at %d", consumer.CachedInfo().Name, metadata.Sequence.Stream, msg.Subject(), marker)
		}
	}
	info, err := consumers.info(ctx, CensusDurable)
	if err != nil {
		t.Fatalf("read the census consumer: %v", err)
	}
	if info.Config.FilterSubject != "" || len(info.Config.FilterSubjects) != 0 {
		t.Fatalf("the census consumer filters on %q and %q after the migration, want no filter", info.Config.FilterSubject, info.Config.FilterSubjects)
	}
}

// A census fetch reports each message's stream sequence and subject, the pin id the server put on
// its delivery (Nats-Pin-Id), which the census durable's info names as its pinned client, and its
// stored size: its subject, headers and data as the stream's own stored-message read gives them
// (STREAM.MSG.GET), so the pin id header the server adds at delivery is not in it, for a message
// stored with no header, one with one header and one with a header of two values. The fetch is one
// pull through the census's priority group for at most 256 messages, waiting at most a third of the
// durable's PinnedTTL, as a subscriber of its request subject reads it. Only MakeCensusConsumer
// makes the durable: before it, the info read and the open answer ErrCensusConsumerNotFound, and a
// PinnedTTL under CensusMinPinnedTTL makes nothing. A make of the durable that is there is answered
// as made with its own settings and refused with another PinnedTTL, and leaves it with the
// census's settings either way; the messages' own acknowledgements move its floor.
func TestACensusFetchReportsEachMessagesStoredSizeWithoutThePinHeader(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	if _, err := consumers.CensusInfo(ctx); !errors.Is(err, ErrCensusConsumerNotFound) {
		t.Fatalf("CensusInfo before the census consumer is made = %v, want ErrCensusConsumerNotFound", err)
	}
	if _, err := consumers.OpenCensus(ctx); !errors.Is(err, ErrCensusConsumerNotFound) {
		t.Fatalf("OpenCensus before the census consumer is made = %v, want ErrCensusConsumerNotFound", err)
	}
	if err := consumers.MakeCensusConsumer(ctx, CensusMinPinnedTTL-time.Millisecond); err == nil {
		t.Fatalf("MakeCensusConsumer with a PinnedTTL under %s made the consumer", CensusMinPinnedTTL)
	}
	if _, err := consumers.CensusInfo(ctx); !errors.Is(err, ErrCensusConsumerNotFound) {
		t.Fatalf("CensusInfo after a refused make = %v, want ErrCensusConsumerNotFound", err)
	}

	// Six seconds, so a fetch waits two and the pin outlasts the reads the row makes before its
	// info read names the pinned client.
	const pinnedTTL = 6 * time.Second
	census := makeCensus(t, consumers, pinnedTTL)
	if err := consumers.MakeCensusConsumer(ctx, pinnedTTL); err != nil {
		t.Fatalf("make the census consumer again with its own settings: %v", err)
	}
	if err := consumers.MakeCensusConsumer(ctx, 2*pinnedTTL); err == nil {
		t.Fatalf("make the census consumer again with a PinnedTTL of %s answered as made, want it refused", 2*pinnedTTL)
	}
	made, err := consumers.info(ctx, CensusDurable)
	if err != nil {
		t.Fatalf("read the census consumer: %v", err)
	}
	if config := made.Config; config.FilterSubject != "" || len(config.FilterSubjects) != 0 ||
		config.PriorityPolicy != jetstream.PriorityPolicyPinned || !slices.Equal(config.PriorityGroups, []string{CensusPriorityGroup}) ||
		config.PinnedTTL != pinnedTTL || config.AckWait != pinnedTTL || config.MaxAckPending != CensusMaxAckPending ||
		config.DeliverPolicy != jetstream.DeliverAllPolicy || config.AckPolicy != jetstream.AckExplicitPolicy {
		t.Fatalf("the census consumer was made with %+v, want no filter, the pinned-client policy with group %s, a PinnedTTL and AckWait of %s, %d unacknowledged messages and delivery of the whole stream",
			config, CensusPriorityGroup, pinnedTTL, CensusMaxAckPending)
	}

	watcher := testnats.Connect(t, testnats.URL(t))
	pulls, err := watcher.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + Stream + "." + CensusDurable)
	if err != nil {
		t.Fatalf("subscribe the census's pull requests: %v", err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the pull requests' subscription: %v", err)
	}

	sent := []*nats.Msg{
		{Subject: "notifications.team.census", Data: []byte("no header")},
		{Subject: contracts.LegacyAgentSubject("ses_size"), Header: nats.Header{nats.MsgIdHdr: {"census-size-1"}}, Data: []byte(`{"one":"header"}`)},
		{Subject: "notifications.github.acme.widgets.push", Header: nats.Header{nats.MsgIdHdr: {"census-size-2"}, "X-Census": {"first", "second"}}, Data: []byte("two values")},
	}
	var sequences []uint64
	for _, msg := range sent {
		ack, err := owner.JS().PublishMsg(msg)
		if err != nil {
			t.Fatalf("publish on %s: %v", msg.Subject, err)
		}
		sequences = append(sequences, ack.Sequence)
	}

	fetched := censusFetched(t, census, len(sent))
	if got := censusSequences(fetched); !slices.Equal(got, sequences) {
		t.Fatalf("the census was handed sequences %v, want %v", got, sequences)
	}
	type storedMessage struct {
		Subject string `json:"subject"`
		Header  []byte `json:"hdrs"`
		Data    []byte `json:"data"`
	}
	pin := fetched[0].PinID
	for i, message := range fetched {
		stored, err := requestStoredMessage[storedMessage](ctx, owner, CallerStoredRead, struct {
			Seq uint64 `json:"seq"`
		}{message.Sequence})
		if err != nil {
			t.Fatalf("read the stored message %d: %v", message.Sequence, err)
		}
		if i == 0 && len(stored.Header) != 0 {
			t.Fatalf("the message published with no header was stored with %q", stored.Header)
		}
		if want := len(stored.Subject) + len(stored.Header) + len(stored.Data); message.StoredSize != want {
			t.Errorf("the stored size of %d on %s = %d, want %d: its subject, %d bytes of stored headers %q and %d bytes of data",
				message.Sequence, message.Subject, message.StoredSize, want, len(stored.Header), stored.Header, len(stored.Data))
		}
		if message.Subject != stored.Subject || string(message.Data) != string(stored.Data) {
			t.Errorf("the census was handed %d as %s %q, want %s %q", message.Sequence, message.Subject, message.Data, stored.Subject, stored.Data)
		}
		if message.PinID == "" || message.PinID != pin {
			t.Errorf("the census's delivery of %d carries the pin id %q, want the batch's one pin id %q", message.Sequence, message.PinID, pin)
		}
	}
	info, err := consumers.CensusInfo(ctx)
	if err != nil {
		t.Fatalf("read the census consumer's info: %v", err)
	}
	if want := (CensusInfo{PinnedClientID: pin, Delivered: sequences[2], NumAckPending: len(sent)}); info != want {
		t.Fatalf("the census consumer's info = %+v, want %+v", info, want)
	}

	request, err := pulls.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("read the census's first pull request: %v", err)
	}
	var pull struct {
		Batch   int           `json:"batch"`
		Expires time.Duration `json:"expires"`
		Group   string        `json:"group"`
		NoWait  bool          `json:"no_wait"`
	}
	if err := json.Unmarshal(request.Data, &pull); err != nil {
		t.Fatalf("read the census's pull request %s: %v", request.Data, err)
	}
	if pull.Batch != CensusMaxAckPending || pull.Expires <= 0 || pull.Expires > pinnedTTL/3 || pull.Group != CensusPriorityGroup || pull.NoWait {
		t.Fatalf("the census's pull request = %s, want a batch of %d through group %s waiting at most %s", request.Data, CensusMaxAckPending, CensusPriorityGroup, pinnedTTL/3)
	}

	for _, message := range fetched {
		if err := message.Ack(); err != nil {
			t.Fatalf("acknowledge %d: %v", message.Sequence, err)
		}
	}
	testwait.Until(t, "the census consumer's floor to pass every acknowledged message", func() (CensusInfo, bool) {
		info, err := consumers.CensusInfo(ctx)
		if err != nil {
			t.Fatalf("read the census consumer's info: %v", err)
		}
		return info, info.AckFloor == sequences[2] && info.NumAckPending == 0
	})
}

// A census fetch sent with a pin id the server no longer pins is a loss of the hold
// (ErrCensusHoldLost, wrapping nats.go's ErrPinIDMismatch, the server's 423), not a delivery
// failure: the holder pulled nothing for the durable's PinnedTTL, the server unpinned it, and its
// next fetch, with a message stored for it, is refused and handed nothing. The fetch after that,
// which nats.go sends with no pin id, is pinned anew and handed the message under a new pin id.
func TestACensusFetchWhosePinLapsedIsALossOfHold(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	census := makeCensus(t, consumers, CensusMinPinnedTTL)

	first := publishStored(t, owner, "notifications.team.census", "first")
	held := censusFetched(t, census, 1)
	if held[0].Sequence != first || held[0].PinID == "" {
		t.Fatalf("the census was handed %d with pin id %q, want %d under a pin id", held[0].Sequence, held[0].PinID, first)
	}
	if err := held[0].Ack(); err != nil {
		t.Fatalf("acknowledge %d: %v", first, err)
	}
	testwait.Until(t, "the server to unpin the census's holder once it pulled nothing for the PinnedTTL", func() (CensusInfo, bool) {
		info, err := consumers.CensusInfo(ctx)
		if err != nil {
			t.Fatalf("read the census consumer's info: %v", err)
		}
		return info, info.PinnedClientID == ""
	})

	second := publishStored(t, owner, "notifications.team.census", "second")
	refused := testwait.Until(t, "a fetch under the lapsed pin id to be refused", func() (error, bool) {
		messages, err := census.Fetch(ctx)
		if len(messages) != 0 {
			t.Fatalf("a fetch under the lapsed pin id was handed %v", censusSequences(messages))
		}
		return err, err != nil
	})
	if !errors.Is(refused, ErrCensusHoldLost) || !errors.Is(refused, jetstream.ErrPinIDMismatch) {
		t.Fatalf("the fetch under the lapsed pin id = %v, want ErrCensusHoldLost wrapping jetstream.ErrPinIDMismatch", refused)
	}

	again := censusFetched(t, census, 1)
	if again[0].Sequence != second || again[0].PinID == "" || again[0].PinID == held[0].PinID {
		t.Fatalf("the census was handed %d with pin id %q after the refusal, want %d under a pin id other than %q", again[0].Sequence, again[0].PinID, second, held[0].PinID)
	}
}

// A cancelled census fetch must remove its reply subscription before it returns; otherwise the
// listener can drain while a fetch it no longer waits for still takes deliveries.
func TestACensusFetchCancellationDropsItsReplySubscription(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	pull := makeCensus(t, consumers, 30*time.Second)
	requests, err := owner.Connection().SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + Stream + "." + CensusDurable)
	if err != nil {
		t.Fatalf("subscribe to census pull requests: %v", err)
	}
	if err := owner.Connection().FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the pull subscription: %v", err)
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	type fetched struct {
		messages []CensusMessage
		err      error
	}
	answered := make(chan fetched, 1)
	go func() {
		messages, err := pull.Fetch(fetchCtx)
		answered <- fetched{messages: messages, err: err}
	}()
	request, err := requests.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("read the census pull request: %v", err)
	}
	cancel()
	answer := testwait.Receive(t, "the cancelled census fetch to return", answered)
	if !errors.Is(answer.err, context.Canceled) || len(answer.messages) != 0 {
		t.Fatalf("the cancelled census fetch returned %v, %v; want no messages and context.Canceled", censusSequences(answer.messages), answer.err)
	}
	if _, err := consumers.CensusInfo(ctx); err != nil {
		t.Fatalf("flush the cancelled fetch's unsubscribe: %v", err)
	}
	if subscriptions := testnats.Subscriptions(t, owner.Connection(), request.Reply); len(subscriptions) != 0 {
		t.Fatalf("the cancelled census fetch left its reply subscription: %v", subscriptions)
	}
	if messages, err := pull.Fetch(fetchCtx); !errors.Is(err, context.Canceled) || len(messages) != 0 {
		t.Fatalf("a fetch with an already-cancelled context returned %v, %v; want no messages and context.Canceled", censusSequences(messages), err)
	}
}

// listedNamed reports whether list holds a consumer read under name.
func listedNamed(list ConsumerList, name string) bool {
	return slices.ContainsFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return info.Name == name })
}

// consumerListReading is what a read of the consumer list gave, for a wait's give-up line: the
// names it read, the ones it names missing and the offline ones with their reasons, or its error.
func consumerListReading(list ConsumerList, err error) string {
	if err != nil {
		return err.Error()
	}
	names := make([]string, len(list.Consumers))
	for i, info := range list.Consumers {
		names[i] = info.Name
	}
	return fmt.Sprintf("consumers %q, missing %q, offline %q", names, list.Missing, list.Offline)
}

// hubWithALoneDurable starts a three-server hub with the stream at three copies and, on it, the
// three-copy durable svc-kept, the one-copy durable svc-lone and a three-copy durable for each name
// of extra. It returns the hub, an admin JetStream on it, the session consumers connected to the
// two servers svc-lone's leader is not on, and the index of that leader's server, which the row
// stops (Server.Stop) and then waits for the hub to have a meta leader among the running servers
// (Cluster.AwaitReady): the stopped one can have led it, and only the meta leader answers a
// consumer list and a missing consumer's info.
func hubWithALoneDurable(t *testing.T, extra ...string) (*testnats.Cluster, jetstream.JetStream, *SessionConsumers, int) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	admin := testnats.Connect(t, cluster.URL())
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	for _, name := range append([]string{"svc-kept"}, extra...) {
		if _, err := js.CreateOrUpdateConsumer(ctx, Stream, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	lone, err := js.CreateOrUpdateConsumer(ctx, Stream, jetstream.ConsumerConfig{Durable: "svc-lone", AckPolicy: jetstream.AckExplicitPolicy, Replicas: 1})
	if err != nil {
		t.Fatalf("create svc-lone: %v", err)
	}
	leader := testwait.Until(t, "svc-lone to have a leader", func() (string, bool) {
		info, err := lone.Info(ctx)
		if err != nil || info.Cluster == nil {
			return "", false
		}
		return info.Cluster.Leader, info.Cluster.Leader != ""
	})
	down := cluster.Member(leader)
	var up []string
	for i, server := range cluster.Servers {
		if i != down {
			up = append(up, server.URL())
		}
	}
	consumers, err := ConnectSessionConsumers(up, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	return cluster, js, consumers, down
}

// The consumer list read keeps the server's missing names: on a three-server hub, a one-copy
// durable whose one server is down is named missing and is not among the consumers the read
// lists, although the server's answer places an entry for it there with its configuration and
// none of its position, while a three-copy durable beside it is listed.
func TestTheConsumerListNamesAConsumerWhoseServersAreDownAsMissing(t *testing.T) {
	t.Parallel()
	cluster, _, consumers, down := hubWithALoneDurable(t)
	ctx := testwait.Context(t)
	cluster.Servers[down].Stop(t)
	cluster.AwaitReady(t)

	var list ConsumerList
	testwait.Until(t, "the consumer list to name svc-lone missing and list svc-kept", func() (string, bool) {
		read, err := consumers.ListConsumers(ctx)
		if err != nil {
			return consumerListReading(read, err), false
		}
		list = read
		return consumerListReading(read, nil), slices.Contains(read.Missing, "svc-lone") && listedNamed(read, "svc-kept")
	})
	if listedNamed(list, "svc-lone") {
		t.Fatalf("the consumer list reads %s: svc-lone among the consumers it read, beside naming it missing", consumerListReading(list, nil))
	}
	if reason, offline := list.Offline["svc-lone"]; offline {
		t.Fatalf("the consumer list names svc-lone offline (%q), want it missing alone", reason)
	}
}

// ConsumerGone answers true only where the server answers that it holds no such consumer, as for a
// durable deleted, and false for a durable the hub holds. For a one-copy durable whose one server
// is down, which the consumer list names missing, it does not answer true: the hub's meta leader
// answers that the durable is offline, or no server answers its info. So neither a missing name
// nor a name the list leaves out is a deletion, and this read is the proof of one. That last read
// waits at most RequestTimeout, the bus's own wait for one answer, since an info nobody answers is
// one of the outcomes the row takes.
func TestAConsumerIsGoneOnlyWhenTheServerSaysItHoldsNone(t *testing.T) {
	t.Parallel()
	cluster, js, consumers, down := hubWithALoneDurable(t, "svc-deleted")
	ctx := testwait.Context(t)
	if err := js.DeleteConsumer(ctx, Stream, "svc-deleted"); err != nil {
		t.Fatalf("delete svc-deleted: %v", err)
	}
	for _, row := range []struct {
		name string
		gone bool
	}{{"svc-deleted", true}, {"svc-kept", false}, {"svc-lone", false}} {
		if gone, err := consumers.ConsumerGone(ctx, row.name); err != nil || gone != row.gone {
			t.Fatalf("ConsumerGone(%s) = %t, %v; want %t", row.name, gone, err, row.gone)
		}
	}

	cluster.Servers[down].Stop(t)
	cluster.AwaitReady(t)
	read, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	gone, err := consumers.ConsumerGone(read, "svc-lone")
	if gone {
		t.Fatalf("ConsumerGone(svc-lone) with its one server down = true, %v; want no deletion", err)
	}
	t.Logf("ConsumerGone(svc-lone) with its one server down = %t, %v", gone, err)
}

// The consumer list read keeps the server's offline names with their reasons: a durable whose
// stored configuration this server cannot run, as one a newer server writes (a required API level
// above this server's), is named offline with the reason the server gives, and missing, and is not
// among the consumers the read lists; ConsumerGone answers that the server holds it. The server
// reads that configuration from its store at its start: the row stops it, raises the level in the
// durable's stored configuration (meta.inf, its metadata's _nats.req.level), and starts it again.
func TestTheConsumerListNamesAnUnsupportedConsumerAsOffline(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	ctx := testwait.Context(t)
	admin := testnats.Connect(t, uri)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: Stream, Subjects: StreamCarriedSubjects()}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	const name = "svc-newer"
	if _, err := js.CreateOrUpdateConsumer(ctx, Stream, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	account := testnats.ConnAccount(t, admin)
	server.Stop(t)

	path := filepath.Join(server.StoreDir(), "jetstream", account, "streams", Stream, "obs", name, "meta.inf")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	metadata := map[string]string{}
	if raw, ok := stored["metadata"]; ok {
		if err := json.Unmarshal(raw, &metadata); err != nil {
			t.Fatalf("read the metadata of %s: %v", path, err)
		}
	}
	metadata["_nats.req.level"] = "999"
	if stored["metadata"], err = json.Marshal(metadata); err != nil {
		t.Fatalf("write the metadata: %v", err)
	}
	if data, err = json.Marshal(stored); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	server.Start(t)

	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	list, err := consumers.ListConsumers(ctx)
	if err != nil {
		t.Fatalf("list the consumers: %v", err)
	}
	if list.Offline[name] == "" || !slices.Contains(list.Missing, name) || listedNamed(list, name) {
		t.Fatalf("the consumer list = %+v, want %s offline with the server's reason, missing, and not among the consumers read", list, name)
	}
	t.Logf("the server's reason for %s: %s", name, list.Offline[name])
	if gone, err := consumers.ConsumerGone(ctx, name); err != nil || gone {
		t.Fatalf("ConsumerGone(%s) of the offline durable = %t, %v; want false, held", name, gone, err)
	}
}

// StoredSubjects hands each message the stream stores in the interval it is asked for, once and in
// stream order, with its subject, and nothing for a sequence the stream removed; it reads nothing
// past the interval's end, ends at the stream's last message when asked past it, and reads nothing
// at all for an empty interval. While it reads, a read of the consumer list meets its consumer,
// which names no durable, so is no service durable, and which the server deletes once nothing
// reads it for storedSubjectsIdle; the read deletes it itself once it returns.
func TestStoredSubjectsHandsEachStoredMessageOfItsIntervalOnce(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	subjects := []string{"notifications.team.stored-a", "notifications.team.stored-b"}
	var stored []uint64
	for i := range 6 {
		stored = append(stored, publishStored(t, owner, subjects[i%2], fmt.Sprintf("stored %d", i)))
	}
	if err := owner.JS().DeleteMsg(Stream, stored[2]); err != nil {
		t.Fatalf("delete %d: %v", stored[2], err)
	}
	type handed struct {
		sequence uint64
		subject  string
	}
	met := false
	read := func(from, through uint64) []handed {
		t.Helper()
		var got []handed
		if err := consumers.StoredSubjects(ctx, from, through, func(sequence uint64, subject string) {
			got = append(got, handed{sequence, subject})
			if met {
				return
			}
			met = true
			list, err := consumers.ListConsumers(ctx)
			if err != nil {
				t.Fatalf("list the consumers during a read: %v", err)
			}
			i := slices.IndexFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return strings.HasPrefix(info.Name, storedSubjectsPrefix) })
			if i < 0 {
				t.Fatalf("UNKNOWN: a read of the consumer list during a read of the stored subjects reads %s, with no read consumer", consumerListReading(list, nil))
			}
			reader := list.Consumers[i]
			if IsServiceDurable(reader) || reader.Config.Durable != "" || reader.Config.InactiveThreshold != storedSubjectsIdle {
				t.Fatalf("the read consumer %s names the durable %q with an inactive threshold of %s, want none, no service durable, and %s", reader.Name, reader.Config.Durable, reader.Config.InactiveThreshold, storedSubjectsIdle)
			}
		}); err != nil {
			t.Fatalf("StoredSubjects(%d, %d): %v", from, through, err)
		}
		return got
	}
	want := []handed{{stored[1], subjects[1]}, {stored[3], subjects[1]}, {stored[4], subjects[0]}}
	if got := read(stored[1], stored[4]); !slices.Equal(got, want) {
		t.Fatalf("StoredSubjects(%d, %d) handed %+v, want %+v", stored[1], stored[4], got, want)
	}
	if got := read(stored[4], stored[5]+10); !slices.Equal(got, []handed{{stored[4], subjects[0]}, {stored[5], subjects[1]}}) {
		t.Fatalf("StoredSubjects past the last message handed %+v, want the last two", got)
	}
	if got := read(stored[3], stored[1]); len(got) != 0 {
		t.Fatalf("StoredSubjects of an empty interval handed %+v, want nothing", got)
	}
	list, err := consumers.ListConsumers(ctx)
	if err != nil {
		t.Fatalf("list the consumers: %v", err)
	}
	for _, info := range list.Consumers {
		if IsServiceDurable(info) || strings.HasPrefix(info.Name, storedSubjectsPrefix) {
			t.Fatalf("a read of the stored subjects left the consumer %s (durable %q)", info.Name, info.Config.Durable)
		}
	}
}
