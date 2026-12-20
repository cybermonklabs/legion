package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// censusRig is a listener's session relays over the client given, as main starts them, with its
// census store built beside them (startCensusStore) and started (censusStore.startAfterBind), and
// the delivery harness whose log the relays and the store write.
type censusRig struct {
	*sessionConsumerRig
	relays *sessionRelays
	census *censusStore
}

// newCensusRig starts the session relays of machine test-machine on client, under edge (nil for
// every listener but an edge one), with the session-consumer connections on url, and the census
// store beside them at replicas copies, its census reading the consumer list every 5 minutes, as
// a deployment's does. The rig binds no durable of its own and starts the store at once, as main
// starts it once its first bind of the listener's durable has succeeded.
func newCensusRig(t *testing.T, client *bus.Client, url string, replicas int, edge *edgeGrant) *censusRig {
	t.Helper()
	consumers := newSessionConsumerRigWithConnections(t, client, url, url, nil, nil)
	config := consumers.harness.config
	config.machineID = "test-machine"
	config.edge = edge
	relays, err := startSessionRelays(consumers.deps.consumers, config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		relays.stop(ctx)
	})
	census := startCensusStore(relays, replicas, 5*time.Minute, metrics.New())
	t.Cleanup(census.stopWatch)
	census.startAfterBind()
	return &censusRig{sessionConsumerRig: consumers, relays: relays, census: census}
}

// censusBucketMissing reports whether the server js reaches holds no census bucket.
func censusBucketMissing(t *testing.T, js natsgo.JetStreamContext) bool {
	t.Helper()
	_, err := js.StreamInfo("KV_" + bus.CensusBucket)
	if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("read the census bucket's stream: %v", err)
	}
	return err != nil
}

// A listener's census store opens its bucket once the listener holds the session consumers' grant,
// which its own bounded probe of that grant reads from the server at the store's start
// (censusStore.startAfterBind, sessionDelivery.holdsConsumerGrant), with no session registered and
// no relay running. It creates the bucket at the deployment's copies and registers it with the
// keeper the client's connect started (bus.Client.KeepBucket): an operator's lowering of the
// bucket to one copy is raised back to three by that keeper, which no bucket of the connect's
// WithKeptBuckets list names.
func TestTheCensusStoreOpensOnceTheListenerGivesConsumerDeliveryAndItsKeeperRaisesTheBucket(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	url := cluster.Servers[0].URL()
	client, err := bus.ConnectOwningStream(cluster.URLs(), heldClient(t, bus.WithReplicas(3), bus.WithKeepInterval(200*time.Millisecond))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	rig := newCensusRig(t, client, url, 3, nil)

	waitFor(t, "the census store's open once its probe found the session consumers' grant", func() bool {
		return strings.Contains(rig.harness.logs.String(), "the census bucket is open")
	})
	select {
	case <-rig.relays.delivery.consumerGrantReady():
	default:
		t.Fatal("the census store opened its bucket while the listener held no evidence of the session consumers' grant")
	}
	stream := "KV_" + bus.CensusBucket
	settled := testnats.AwaitSettledStream(t, js, stream)
	if config := settled.Config; config.Replicas != 3 || config.MaxMsgsPerSubject != 1 || config.MaxAge != 0 || config.Storage != natsgo.FileStorage {
		t.Fatalf("the census store created %+v, want three copies on file storage, one entry of history and no maximum age", config)
	}
	lowered := settled.Config
	lowered.Replicas = 1
	testnats.UpdateStream(t, js, lowered)
	waitFor(t, "the keeper to raise the census bucket back to three copies", func() bool {
		info, err := js.StreamInfo(stream)
		return err == nil && info.Config.Replicas == 3
	})
}

// A listener connecting as a user that holds a host's grant (natsgrant.Host) - every call of the
// listener's grant but those Host lacks, the session consumers' and the census bucket's among them -
// is refused its census store's probe of the session consumers' grant, so the store asks the server
// for nothing of its own: no census bucket exists, no log line names one, and its keeper was handed
// no census bucket to read.
func TestAHostGrantedListenerMakesNoCensusCall(t *testing.T) {
	t.Parallel()
	const machineID = "test-machine"
	host := natsgrant.Host(machineID).Publish
	var denied []string
	for _, subject := range natsgrant.Listener(machineID).Publish {
		if !slices.Contains(host, subject) {
			denied = append(denied, strconv.Quote(subject))
		}
	}
	if !slices.Contains(denied, strconv.Quote("$JS.API.STREAM.CREATE.KV_"+bus.CensusBucket)) {
		t.Fatal("natsgrant.Host holds the census bucket's create, or natsgrant.Listener does not")
	}
	_, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin },
    { user: host, password: host, permissions: { publish: { allow: [">"], deny: [%s] }, subscribe: { allow: [">"] } } }
  ]
}
`, strings.Join(denied, ", ")), []string{"-js"}, false)
	url := asUser(t, uri, "host")
	busLogs := &cmdtest.LockedBuffer{}
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1), bus.WithLogger(slog.New(slog.NewJSONHandler(busLogs, nil))))...)
	if err != nil {
		t.Fatalf("connect the listener as the host's user: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newCensusRig(t, client, url, 1, nil)

	waitFor(t, "the refusal of the census store's probe of the session consumers' grant", func() bool {
		return strings.Contains(rig.harness.logs.String(), "the NATS user may not manage session consumers")
	})
	select {
	case <-rig.relays.delivery.consumerGrantReady():
		t.Fatal("a listener under a host's grant holds the consumer grant's evidence")
	default:
	}
	if rig.census.store.Opened() {
		t.Fatal("the census store of a listener under a host's grant opened its bucket")
	}
	admin := testnats.Connect(t, asUser(t, uri, "admin"))
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo("KV_" + bus.CensusBucket); err == nil {
		t.Fatal("a census bucket exists under a listener whose grant does not carry it")
	}
	if logs := busLogs.String(); strings.Contains(logs, bus.CensusBucket) {
		t.Fatalf("the listener's connections named the census bucket:\n%s", logs)
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, "census") {
		t.Fatalf("the listener under a host's grant logged of its census store, which asks nothing:\n%s", logs)
	}
}

// A listener process makes no census call before its first bind of its own durable
// (censusStore.startAfterBind): no request on the census bucket's stream and no read of the
// stream's consumer list of its own. The start's create of ClickHouse's durable reads the session
// consumers' grant before the bind (ensureClickHouseDurable), with the probe
// (sessionDelivery.holdsConsumerGrant) that is one read of the consumer list, and the census takes
// that answer. Held at listener-before-bind, the listener has sent the recorder its start's
// requests: that probe, followed by the read of ClickHouse's durable, and no other read of the
// consumer list. Released, it binds and is ready, and its census, held before its first fetch, has
// opened. The recorder, which keeps the requests in the order the server received them, then holds
// the census's first read of the consumer list after the create of the listener's durable, which
// only the bind after the release sends: the order, not a wait through the hold, shows that no
// census read came during the hold.
func TestAListenerMakesNoCensusCallUntilItsDurableIsBound(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	_, uri := testnats.Start(t)
	const machine, prefix = "census-after-bind", "_INBOX_census_after_bind"
	consumerList := "$JS.API.CONSUMER.LIST." + bus.Stream
	durableCreate := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + bus.ListenerDurable(machine)
	recorder := testnats.RecordJSAPI(t, uri, prefix)
	recorded := func() []string {
		t.Helper()
		if err := recorder.Flush(testwait.Context(t)); err != nil {
			t.Fatalf("flush the JetStream API recorder: %v", err)
		}
		return recorder.Subjects()[prefix]
	}
	listener := listenertest.Start(t, listenertest.Options{
		Binary: binary, NATSURL: uri, MachineID: machine, Token: listenerTestToken,
		Env: []string{"ENVOY_INBOX_PREFIX=" + prefix}, Observe: true,
		Holds: []string{listenertest.BarrierListenerBeforeBind, listenertest.BarrierCensusBeforeFetch},
	})

	listener.Control.Await(t, 0, "the start to hold before the durable's bind", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierListenerBeforeBind
	})
	held := recorded()
	if len(held) == 0 {
		t.Fatalf("the recorder holds no request under %s while the bind is held, though the listener's start makes some", prefix)
	}
	probe := slices.Index(held, consumerList)
	for i, subject := range held {
		if subject == durableCreate || strings.Contains(subject, "KV_"+bus.CensusBucket) || (subject == consumerList && i != probe) {
			t.Fatalf("the listener held before its durable's bind sent %s:\n%s", subject, strings.Join(held, "\n"))
		}
	}
	if clickHouseInfo := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ClickHouseDurable; probe >= 0 && !slices.Contains(held[probe+1:], clickHouseInfo) {
		t.Fatalf("the read of the consumer list at %d before the bind is no probe for ClickHouse's durable, whose read %s follows it:\n%s", probe, clickHouseInfo, strings.Join(held, "\n"))
	}

	for _, hold := range listener.Control.Holds(t) {
		if hold.Barrier == listenertest.BarrierListenerBeforeBind {
			listener.Control.Release(t, hold.ID)
		}
	}
	listener.WaitForOutput(t, readyLine)
	listener.Control.Await(t, 0, "the census, started at the bind, to probe the grant, open and wait before its first fetch", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	subjects := recorded()
	created, listed := slices.Index(subjects, durableCreate), -1
	if after := slices.Index(subjects[len(held):], consumerList); after >= 0 {
		listed = len(held) + after
	}
	if created < 0 || listed < created {
		t.Fatalf("of the %d requests recorded, the durable's create is at %d and the census's first read of the consumer list at %d, want both, the read after the create:\n%s",
			len(subjects), created, listed, strings.Join(subjects, "\n"))
	}
	t.Logf("of the %d requests recorded, %d during the hold: the durable's create is at %d and the census's first read of the consumer list at %d",
		len(subjects), len(held), created, listed)
	listener.Stopped(t)
}

// An edge listener runs no census store: startCensusStore answers nil, whose start and stop do
// nothing, so no hook of the client, no keeper registration and no open of the bucket is ever made
// for it, though the server would let it.
func TestAnEdgeListenerRunsNoCensusStore(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newCensusRig(t, client, url, 1, testEdgeGrant(t, metrics.New()))
	if rig.census != nil {
		t.Fatal("an edge listener started a census store")
	}
	rig.census.stopWatch()
	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if !censusBucketMissing(t, js) {
		t.Fatal("an edge listener's start created the census bucket")
	}
}
