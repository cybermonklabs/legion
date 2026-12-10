package bus

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The consumer list answers the floor counting reads (docs/architecture.md, "Service durables"):
// TestCaptureTheConsumerListAnswers writes them from the module's nats-server, and
// TestTheConsumerListReadTakesFloorsPinsAndMissingConsumers reads them as the listener decodes a
// page of the list (consumerListPage).
const (
	consumerListServerFile  = "consumer-list-v" + capturedServerVersion + "-server.json"
	consumerListClusterFile = "consumer-list-v" + capturedServerVersion + "-cluster.json"
)

// The consumers the capture on one server makes beside the census durable.
const (
	listedWake     = "legion-go-acme-wake"
	listedWakeOn   = "notifications.team.capture-wake"
	listedMulti    = "capture-multi"
	listedSession  = "ses_capture"
	listedPassOver = "p-capture"
)

// listedMultiOn are listedMulti's filter subjects.
var listedMultiOn = []string{"notifications.team.capture-a", "notifications.team.capture-b"}

// consumerListServerFixture is consumerListServerFile: the command that captures it, the server,
// the pin id the census's one fetch carried, the filtered durable's floor and the ephemeral
// consumer's name, then the server's answer to $JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS.
type consumerListServerFixture struct {
	Capture   string          `json:"capture"`
	Server    string          `json:"server"`
	Pin       string          `json:"pin"`
	WakeFloor uint64          `json:"wake_floor"`
	Ephemeral string          `json:"ephemeral"`
	Reply     json.RawMessage `json:"reply"`
}

// consumerListClusterFixture is consumerListClusterFile: the command, the server, the durable whose
// one server is down, and the hub's answer to the same request.
type consumerListClusterFixture struct {
	Capture string          `json:"capture"`
	Server  string          `json:"server"`
	Down    string          `json:"down"`
	Reply   json.RawMessage `json:"reply"`
}

// consumerListSubject is the subject of a read of the stream's consumer list.
const consumerListSubject = "$JS.API.CONSUMER.LIST." + Stream

// TestCaptureTheConsumerListAnswers writes consumerListServerFile and consumerListClusterFile under
// -capture, and skips without it: the first page of the stream's consumer list, as the module's
// nats-server answers the read ListConsumers makes, on one server where the census durable pins
// the one client its fetch came from and the stream holds a filtered durable whose floor moved, a
// durable with filter subjects, a session consumer, a passed-over counter and an ephemeral
// consumer; and on a hub of three servers where the one server of a one-copy durable is down.
func TestCaptureTheConsumerListAnswers(t *testing.T) {
	t.Parallel()
	if !*captureFixtures {
		t.Skip("writes testdata/" + consumerListServerFile + " and testdata/" + consumerListClusterFile + " under -capture")
	}
	t.Run("one server", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		owner, consumers := sessionConsumersOnStream(t)
		js, err := jetstream.New(owner.Connection(), testnats.RequestTimeout(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		if err := consumers.MakeCensusConsumer(ctx, CensusMinPinnedTTL); err != nil {
			t.Fatalf("make the census durable: %v", err)
		}
		wake, err := js.CreateConsumer(ctx, Stream, jetstream.ConsumerConfig{Durable: listedWake, FilterSubject: listedWakeOn, AckPolicy: jetstream.AckExplicitPolicy})
		if err != nil {
			t.Fatalf("create %s: %v", listedWake, err)
		}
		session, _ := SessionConsumerName(listedSession)
		for _, config := range []jetstream.ConsumerConfig{
			{Durable: listedMulti, FilterSubjects: listedMultiOn, AckPolicy: jetstream.AckExplicitPolicy},
			{Durable: session, FilterSubject: listedWakeOn, AckPolicy: jetstream.AckExplicitPolicy},
			{Name: listedPassOver, FilterSubject: listedWakeOn, AckPolicy: jetstream.AckExplicitPolicy},
		} {
			if _, err := js.CreateConsumer(ctx, Stream, config); err != nil {
				t.Fatalf("create %+v: %v", config, err)
			}
		}
		ephemeral, err := js.CreateConsumer(ctx, Stream, jetstream.ConsumerConfig{AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Hour})
		if err != nil {
			t.Fatalf("create the ephemeral consumer: %v", err)
		}
		first := publishStored(t, owner, listedWakeOn, "the first")
		publishStored(t, owner, listedWakeOn, "the second")
		batch, err := wake.Fetch(1, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatalf("pull %s: %v", listedWake, err)
		}
		for msg := range batch.Messages() {
			if err := msg.DoubleAck(ctx); err != nil {
				t.Fatalf("acknowledge on %s: %v", listedWake, err)
			}
		}
		pull, err := consumers.OpenCensus(ctx)
		if err != nil {
			t.Fatalf("open the census: %v", err)
		}
		pin := testwait.Until(t, "the census to be pinned to its one client", func() (string, bool) {
			messages, err := pull.Fetch()
			if err != nil || len(messages) == 0 {
				return fmt.Sprint(err), false
			}
			return messages[0].PinID, messages[0].PinID != ""
		})
		testwait.Until(t, fmt.Sprintf("%s's floor to reach %d", listedWake, first), func() (uint64, bool) {
			info, err := wake.Info(ctx)
			return info.AckFloor.Stream, err == nil && info.AckFloor.Stream == first
		})
		reply, err := owner.Connection().RequestWithContext(forgedWait(t), consumerListSubject, []byte(`{"offset":0}`))
		if err != nil {
			t.Fatalf("read the consumer list: %v", err)
		}
		writeFixture(t, owner.Connection(), consumerListServerFile, consumerListServerFixture{
			Capture:   "go test -count=1 -run '^TestCaptureTheConsumerListAnswers$' ./internal/bus/ -capture",
			Server:    capturedServer,
			Pin:       pin,
			WakeFloor: first,
			Ephemeral: ephemeral.CachedInfo().Name,
			Reply:     json.RawMessage(reply.Data),
		})
	})
	t.Run("a hub with a server down", func(t *testing.T) {
		t.Parallel()
		cluster, _, _, down := hubWithALoneDurable(t)
		cluster.Servers[down].Stop(t)
		cluster.AwaitReady(t)
		var up string
		for i, server := range cluster.Servers {
			if i != down {
				up = server.URL()
			}
		}
		conn := testnats.Connect(t, up)
		reply := testwait.Until(t, "the hub's consumer list to name svc-lone missing", func() ([]byte, bool) {
			reply, err := conn.RequestWithContext(forgedWait(t), consumerListSubject, []byte(`{"offset":0}`))
			if err != nil {
				return nil, false
			}
			var page consumerListPage
			return reply.Data, json.Unmarshal(reply.Data, &page) == nil && slices.Contains(page.Missing, "svc-lone")
		})
		writeFixture(t, conn, consumerListClusterFile, consumerListClusterFixture{
			Capture: "go test -count=1 -run '^TestCaptureTheConsumerListAnswers$' ./internal/bus/ -capture",
			Server:  capturedServer,
			Down:    "svc-lone",
			Reply:   json.RawMessage(reply),
		})
	})
}

// readConsumerListFixture decodes the fixture name into fixture and its reply into a page as the
// listener decodes one.
func readConsumerListFixture(t *testing.T, name string, fixture any, reply func() json.RawMessage) consumerListPage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	if err := json.Unmarshal(data, fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	var page consumerListPage
	if err := json.Unmarshal(reply(), &page); err != nil {
		t.Fatalf("decode the captured answer: %v", err)
	}
	if page.Error != nil {
		t.Fatalf("the captured answer is the error %v", page.Error)
	}
	return page
}

// The consumer list page the listener decodes (consumerListPage), as the module's nats-server
// answers it, carries what the floor counting reads of each consumer: the census durable's pinned
// client, which the listener holding the count compares with its census messages' pin id; each
// durable's acknowledgement floor (AckFloor.Stream), Created and filters; which consumers are
// service durables (IsServiceDurable) - the filtered durable and the one with filter subjects, and
// not the census, the session consumer, the passed-over counter or the ephemeral consumer; and, on
// a hub with a server down, the one-copy durable on it named missing, with no position read.
func TestTheConsumerListReadTakesFloorsPinsAndMissingConsumers(t *testing.T) {
	t.Parallel()
	t.Run("one server", func(t *testing.T) {
		t.Parallel()
		var fixture consumerListServerFixture
		page := readConsumerListFixture(t, consumerListServerFile, &fixture, func() json.RawMessage { return fixture.Reply })
		byName := map[string]*jetstream.ConsumerInfo{}
		for _, info := range page.Consumers {
			byName[info.Name] = info
		}
		session, _ := SessionConsumerName(listedSession)
		want := map[string]bool{CensusDurable: false, listedWake: true, listedMulti: true, session: false, listedPassOver: false, fixture.Ephemeral: false}
		for name, service := range want {
			info := byName[name]
			if info == nil {
				t.Fatalf("the captured page holds no consumer %s: %v", name, slices.Sorted(maps.Keys(byName)))
			}
			if got := IsServiceDurable(info); got != service {
				t.Fatalf("IsServiceDurable(%s) = %t, want %t", name, got, service)
			}
		}
		pinned := ""
		for _, group := range byName[CensusDurable].PriorityGroups {
			if group.Group == CensusPriorityGroup {
				pinned = group.PinnedClientID
			}
		}
		if pinned == "" || pinned != fixture.Pin {
			t.Fatalf("the census durable's entry pins %q, want the pin id %q its fetch carried", pinned, fixture.Pin)
		}
		wake := byName[listedWake]
		if wake.AckFloor.Stream != fixture.WakeFloor || wake.Created.IsZero() || wake.Config.FilterSubject != listedWakeOn {
			t.Fatalf("%s's entry reads floor %d, Created %s and filter %q, want floor %d, a Created and filter %q", listedWake, wake.AckFloor.Stream, wake.Created, wake.Config.FilterSubject, fixture.WakeFloor, listedWakeOn)
		}
		if multi := byName[listedMulti]; multi.Config.FilterSubject != "" || !slices.Equal(multi.Config.FilterSubjects, listedMultiOn) {
			t.Fatalf("%s's entry reads filter %q and filter subjects %v, want none and %v", listedMulti, multi.Config.FilterSubject, multi.Config.FilterSubjects, listedMultiOn)
		}
	})
	t.Run("a hub with a server down", func(t *testing.T) {
		t.Parallel()
		var fixture consumerListClusterFixture
		page := readConsumerListFixture(t, consumerListClusterFile, &fixture, func() json.RawMessage { return fixture.Reply })
		if !slices.Contains(page.Missing, fixture.Down) {
			t.Fatalf("the captured page names %v missing, want %s", page.Missing, fixture.Down)
		}
		for _, info := range page.Consumers {
			if info.Name == fixture.Down {
				t.Fatalf("the captured page reads %s, whose server is down, as %+v", fixture.Down, info)
			}
		}
	})
}
