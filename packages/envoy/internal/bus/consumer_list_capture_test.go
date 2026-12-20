package bus

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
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
			messages, err := pull.Fetch(ctx)
			if err != nil || len(messages) == 0 {
				return fmt.Sprint(err), false
			}
			return messages[0].PinID, messages[0].PinID != ""
		})
		testwait.Until(t, fmt.Sprintf("%s's floor to reach %d", listedWake, first), func() (uint64, bool) {
			info, err := wake.Info(ctx)
			return info.AckFloor.Stream, err == nil && info.AckFloor.Stream == first
		})
		reply, err := owner.Connection().RequestWithContext(rowWait(t), consumerListSubject, []byte(`{"offset":0}`))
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
			reply, err := conn.RequestWithContext(rowWait(t), consumerListSubject, []byte(`{"offset":0}`))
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

// The fixtures of nats-server's answer to the consumer list ($JS.API.CONSUMER.LIST.<stream>), one
// file each under testdata/consumer-list, are written by the subtests of
// TestCaptureConsumerListFixtures, each by the command its file's `command` names, run from
// packages/envoy:
//
//	go test -count=1 -run '^TestCaptureConsumerListFixtures/<name>$' ./internal/bus/ -args -capture-consumer-list-dir testdata/consumer-list
//
// Biome leaves the directory as written (biome.json), so each answer keeps the bytes it was given.
var captureConsumerListDir = flag.String("capture-consumer-list-dir", "", "write the consumer list fixtures into this directory")

// consumerListFixture is one file of testdata/consumer-list: an answer to the consumer list and
// where it came from.
type consumerListFixture struct {
	// Source is "captured", an answer a nats-server sent this test, or "source-built", an answer
	// json.Marshal built from nats-server's own response type where no run here makes the server
	// send it.
	Source string `json:"source"`
	// Command is the go test command, run from packages/envoy, that writes this file.
	Command string `json:"command"`
	// ServerVersion is the version the server reported on connect (captured), or the nats-server
	// release whose code the answer mirrors (source-built).
	ServerVersion string `json:"server_version"`
	// Topology says in one sentence what ran and what state it was in.
	Topology string `json:"topology"`
	// Producer is the nats-server code path a source-built answer mirrors, as file:lines.
	Producer string                     `json:"producer,omitempty"`
	Request  consumerListFixtureRequest `json:"request"`
	// Answer is the answer's bytes exactly as the server sent them (captured) or as json.Marshal
	// produced them (source-built).
	Answer string `json:"answer"`
}

// consumerListFixtureRequest is the request a fixture's answer answers.
type consumerListFixtureRequest struct {
	Subject string `json:"subject"`
	Data    string `json:"data"`
}

const (
	capturedConsumerList    = "captured"
	sourceBuiltConsumerList = "source-built"
	// consumerListRelease is the nats-server release whose code a source-built fixture mirrors.
	consumerListRelease = "v2.15.1"
	consumerListSubject = "$JS.API.CONSUMER.LIST." + Stream
)

// loadConsumerListFixture reads testdata/consumer-list/<name>.json, failing t when the file is
// absent or does not decode.
func loadConsumerListFixture(t *testing.T, name string) consumerListFixture {
	t.Helper()
	path := filepath.Join("testdata", "consumer-list", name+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the consumer list fixture: %v", err)
	}
	var fixture consumerListFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return fixture
}

// TestCaptureConsumerListFixtures takes, for each fixture, the answer it holds and checks the
// answer's shape. With -capture-consumer-list-dir it writes the fixture there; without it, it
// writes nothing and holds the committed fixture to the same check (keepConsumerListFixture).
//
// nats-server reports the positions of a list page in three fields: `consumers`, the records it
// answered; `missing`, the names whose record it lacks; and `offline`, name to reason, whose names
// are in `missing` too. The fixtures are the shapes of those fields a reader of the pages
// meets: answered and empty are captured from one server, all-offline from a cluster with a member
// stopped, and missing-only and offline-reason are built from nats-server's own response type,
// where no run here makes the server send them.
func TestCaptureConsumerListFixtures(t *testing.T) {
	t.Parallel()

	t.Run("answered", func(t *testing.T) {
		t.Parallel()
		conn, names := consumerListOnStream(t)
		request, answer := askConsumerList(t, conn, 0)
		keepConsumerListFixture(t, "answered", consumerListFixture{
			Source:        capturedConsumerList,
			ServerVersion: conn.ConnectedServerVersion(),
			Topology: fmt.Sprintf("One nats-server in this test process (the package's shared server, on a JetStream account of the test's own), "+
				"holding the stream %s at one copy as its owner makes it (ConnectOwningStream), with the session consumer %s that "+
				"SessionConsumers.Ensure made and the plain durable %s beside it; the list was asked from its start.", Stream, names[1], names[0]),
			Request: request,
			Answer:  string(answer),
		}, func(answer []byte) error { return answeredShape(answer, names) })
	})

	// The server clamps an offset past the list's end to its total, and answers no record there as
	// an empty array, not null (nats-server v2.15.1 server/jetstream_api.go:5448-5451, 5517-5520).
	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		conn, _ := consumerListOnStream(t)
		_, first := askConsumerList(t, conn, 0)
		listed, _, err := decodeConsumerList(first)
		if err != nil {
			t.Fatalf("the answer from the list's start: %v\n%s", err, first)
		}
		offset := listed.Total + 3
		request, answer := askConsumerList(t, conn, offset)
		keepConsumerListFixture(t, "empty", consumerListFixture{
			Source:        capturedConsumerList,
			ServerVersion: conn.ConnectedServerVersion(),
			Topology: fmt.Sprintf("One nats-server in this test process (the package's shared server, on a JetStream account of the test's own), "+
				"holding the stream %s at one copy as its owner makes it (ConnectOwningStream), with a session consumer SessionConsumers.Ensure "+
				"made and a plain listener durable, %d consumers in all; the list was asked at offset %d, 3 past its end.", Stream, listed.Total, offset),
			Request: request,
			Answer:  string(answer),
		}, func(answer []byte) error { return emptyShape(answer, listed.Total) })
	})

	t.Run("all-offline", func(t *testing.T) {
		t.Parallel()
		captureAllOffline(t, fixedName(t, "ses_all_offline"))
	})

	// When the consumer info replies the meta leader asks for do not all come within its fixed 4 s,
	// it puts the names it lacks in `missing` and adds no record for them, and `consumers` stays
	// the empty array it began as (nats-server v2.15.1 server/jetstream_cluster.go:12042-12045,
	// 12110-12124, 12144-12148). It appends those names from a map, so their order carries
	// nothing.
	t.Run("missing-only", func(t *testing.T) {
		t.Parallel()
		names := []string{fixedName(t, "ses_a"), fixedName(t, "ses_b"), fixedName(t, "ses_c")}
		keepConsumerListFixture(t, "missing-only", consumerListFixture{
			Source:        sourceBuiltConsumerList,
			ServerVersion: consumerListRelease,
			Topology: "Not captured: a clustered meta leader answers so when consumer info replies do not all come within its fixed 4 s timeout, " +
				"from hosts it still counts online; no nats-server option or API sets that timeout or makes a host withhold its reply, " +
				"so the answer is json.Marshal of nats-server's own JSApiConsumerListResponse, filled as that branch fills it for three consumers none of whose replies came.",
			Producer: "nats-server v2.15.1 server/jetstream_cluster.go:12042-12045 (consumers begins as an empty array), " +
				"12110-12124 (the info-reply timeout puts each name not answered in missing), 12144-12148 (total, limit, offset and missing)",
			Request: consumerListRequest(t, 0),
			Answer: marshalConsumerList(t, natsserver.JSApiConsumerListResponse{
				ApiResponse: natsserver.ApiResponse{Type: natsserver.JSApiConsumerListResponseType},
				ApiPaged:    natsserver.ApiPaged{Total: len(names), Offset: 0, Limit: natsserver.JSApiListLimit},
				Consumers:   []*natsserver.ConsumerInfo{},
				Missing:     names,
			}),
		}, func(answer []byte) error { return missingOnlyShape(answer, names) })
	})

	// A consumer whose host answers its info with an offline reason is put in `offline` with that
	// reason and in `missing`, with no record (nats-server v2.15.1
	// server/jetstream_cluster.go:12125-12135), as a lone server puts a consumer it loaded offline
	// (server/jetstream_api.go:5522-5531). The reason is in the form the server writes for a
	// consumer whose config requires a newer API level, read from its store or from the meta
	// group's assignment (server/jetstream.go:1361, server/jetstream_cluster.go:692).
	t.Run("offline-reason", func(t *testing.T) {
		t.Parallel()
		name := fixedName(t, "ses_offline")
		reason := fmt.Sprintf("unsupported - required API level: %s, current API level: %d", "99", natsserver.JSApiLevel)
		keepConsumerListFixture(t, "offline-reason", consumerListFixture{
			Source:        sourceBuiltConsumerList,
			ServerVersion: consumerListRelease,
			Topology: "Not captured: a server reports a consumer offline only when the consumer's config, read from the server's store or from " +
				"the meta group's assignment, requires a newer JetStream API level than the server's own or does not decode (nats-server v2.15.1 " +
				"server/jetstream.go:1354-1367, server/jetstream_cluster.go:12793-12809), and a client cannot write such a config, since the server " +
				"sets the required level on a create from the features the config uses (server/jetstream_versioning.go:141-172); it takes a newer " +
				"server's store or assignment, so the answer is json.Marshal of nats-server's own JSApiConsumerListResponse, filled as that branch " +
				"fills it for one such consumer.",
			Producer: "nats-server v2.15.1 server/jetstream_cluster.go:12042-12045 (consumers begins as an empty array), " +
				"12125-12135 (an info reply with an offline reason puts the name in offline and missing), 12144-12148 (total, limit, offset and missing); " +
				"the lone server's branch is server/jetstream_api.go:5522-5531 and the reason's form server/jetstream.go:1361",
			Request: consumerListRequest(t, 0),
			Answer: marshalConsumerList(t, natsserver.JSApiConsumerListResponse{
				ApiResponse: natsserver.ApiResponse{Type: natsserver.JSApiConsumerListResponseType},
				ApiPaged:    natsserver.ApiPaged{Total: 1, Offset: 0, Limit: natsserver.JSApiListLimit},
				Consumers:   []*natsserver.ConsumerInfo{},
				Missing:     []string{name},
				Offline:     map[string]string{name: reason},
			}),
		}, func(answer []byte) error { return offlineReasonShape(answer, name, reason) })
	})
}

// captureAllOffline captures the answer a clustered meta leader gives for a consumer all of whose
// peers are offline, and keeps it as the all-offline fixture. A cluster of three runs a stream of
// three copies, which holds the durable name at one copy; the member hosting the durable stops,
// and the two left keep the stream's quorum and the meta group's.
//
// For such a consumer the meta leader asks no host and puts a stand-in record in `consumers` by
// hand, with the consumer's config, created time and cluster, and its name in `missing`
// (nats-server v2.15.1 server/jetstream_cluster.go:12091-12100). The record's `name` and
// `stream_name` are empty strings: ConsumerInfo's tags for them have no omitempty
// (server/consumer.go:57-58), and the stand-in sets neither.
//
// The meta leader counts a peer offline once it has the shutdown event the stopped member sent
// (remoteServerShutdown, server/events.go:1728-1734), the mark allPeersOffline reads
// (server/jetstream_cluster.go:11641-11654), and Cluster.AwaitReady returns only once the meta
// leader no longer counts the stopped member online by that mark (JetStreamClusterPeers,
// server/jetstream_cluster.go:947-974). Only the meta leader answers a list, though
// (server/jetstream_api.go:5464-5467), so a request sent while that leadership moves draws no
// answer at all, and the test cannot ask when to send again. So the request is sent again at
// every ask of a wait (testwait.Until) until an answer has the stand-in's shape; the test fails,
// writing nothing, if none does.
func captureAllOffline(t *testing.T, name string) {
	t.Helper()
	check := func(answer []byte) error { return standInShape(answer, name) }
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Replicas: 3, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the three-copy stream: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, Stream)
	created, err := js.AddConsumer(Stream, &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy, Replicas: 1})
	if err != nil {
		t.Fatalf("create the one-copy durable %s: %v", name, err)
	}
	host := -1
	if created.Cluster != nil {
		host = cluster.Member(created.Cluster.Leader)
	}
	if host < 0 {
		t.Fatalf("the durable's info names cluster %+v, no member hosting it", created.Cluster)
	}
	asking := (host + 1) % len(cluster.Servers)
	// The connection to the member asked through is made while every member runs: its open waits
	// for JetStream to answer an account info (testnats.Connect).
	member := testnats.Connect(t, cluster.Servers[asking].URL())
	t.Cleanup(member.Close)
	cluster.Servers[host].Stop(t)
	cluster.AwaitReady(t)

	request := consumerListRequest(t, 0)
	answer := awaitAnswer(t, member, request.Subject, []byte(request.Data),
		fmt.Sprintf("the consumer list, asked through member %s, to answer a stand-in record for %s, whose one host %s is stopped", cluster.Name(asking), name, cluster.Name(host)),
		check)
	keepConsumerListFixture(t, "all-offline", consumerListFixture{
		Source:        capturedConsumerList,
		ServerVersion: member.ConnectedServerVersion(),
		Topology: fmt.Sprintf("A cluster of 3 nats-servers in this test process (%s, %s and %s) holding the stream %s at 3 copies in memory "+
			"and the durable %s at 1 copy on member %s, which was stopped, leaving 2 of 3 running so the stream and the meta group kept "+
			"their quorum; the list was asked from its start through member %s.",
			cluster.Name(0), cluster.Name(1), cluster.Name(2), Stream, name, cluster.Name(host), cluster.Name(asking)),
		Request: request,
		Answer:  string(answer),
	}, check)
}

// consumerListOnStream makes, on the stream as its owner makes it on the package's shared server
// (sessionConsumersOnStream), a session consumer through SessionConsumers.Ensure and a listener's
// durable, and returns a connection of the test's own to that account with the two names in the
// order the list answers them: the list is sorted by name, and `listener-` sorts before `s-`. The
// Ensure is made under the shared wait's context (testwait.Context), not under the bound the code
// under it arms for a caller with no deadline, and an Ensure that sent nothing because the session
// consumers' client read its connection down (connForRequest), which a loaded runner can read for
// a connection that is up, is made again once the connection is back (madeAgainOnceBack).
func consumerListOnStream(t *testing.T) (*nats.Conn, []string) {
	t.Helper()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_consumer_list"
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure the session consumer: %v", err)
	}
	listener := ListenerDurable("capture-machine")
	if _, err := owner.JS().AddConsumer(Stream, &nats.ConsumerConfig{Durable: listener, AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable %s: %v", listener, err)
	}
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	return conn, []string{listener, fixedName(t, session)}
}

// consumerListRequest is the request for the list's page at offset, with the body
// SessionConsumers.listConsumerPage sends.
func consumerListRequest(t *testing.T, offset int) consumerListFixtureRequest {
	t.Helper()
	data, err := json.Marshal(struct {
		Offset int `json:"offset"`
	}{offset})
	if err != nil {
		t.Fatalf("encode the request: %v", err)
	}
	return consumerListFixtureRequest{Subject: consumerListSubject, Data: string(data)}
}

// askConsumerList sends the request for the page at offset on conn and returns it with the
// answer's bytes, waiting for the answer until the shared give-up (testwait.Context).
func askConsumerList(t *testing.T, conn *nats.Conn, offset int) (consumerListFixtureRequest, []byte) {
	t.Helper()
	request := consumerListRequest(t, offset)
	answer, err := conn.RequestWithContext(testwait.Context(t), request.Subject, []byte(request.Data))
	if err != nil {
		t.Fatalf("ask %s at offset %d: %v", request.Subject, offset, err)
	}
	return request, answer.Data
}

// answerReading is what awaitAnswer read last: the answer, or the send's error, and why it was not
// taken.
type answerReading struct {
	Answer string
	Why    string
}

// awaitAnswer sends request to subject on conn at every ask of a wait (testwait.Until) and returns
// the first answer accept takes (accept answers nil). An answer accept refuses is passed over, and
// the wait's failure prints the last one and why. The answers come to one subscription of their
// own, read without waiting at each ask, so a request the server leaves unanswered holds nothing
// up. It is in this untagged file so that the capture-tagged kv_stored_keys_capture_test.go, which
// builds with the untagged files, waits through it too (answerTo).
func awaitAnswer(t *testing.T, conn *nats.Conn, subject string, request []byte, what string, accept func([]byte) error) []byte {
	t.Helper()
	answers := make(chan *nats.Msg, 1024)
	sub, err := conn.ChanSubscribe(nats.NewInbox(), answers)
	if err != nil {
		t.Fatalf("subscribe to the answers: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	var taken []byte
	last := answerReading{Why: "no answer has come"}
	testwait.Until(t, what, func() (answerReading, bool) {
		if err := conn.PublishRequest(subject, sub.Subject, request); err != nil {
			last = answerReading{Why: fmt.Sprintf("send: %v", err)}
			return last, false
		}
		for {
			select {
			case answer := <-answers:
				if err := accept(answer.Data); err != nil {
					last = answerReading{Answer: string(answer.Data), Why: err.Error()}
					continue
				}
				taken = answer.Data
				return answerReading{Answer: string(answer.Data)}, true
			default:
				return last, false
			}
		}
	})
	return taken
}

// marshalConsumerList is json.Marshal of list, as the server encodes its answer
// (nats-server v2.15.1 server/jetstream_api.go:1509-1515).
func marshalConsumerList(t *testing.T, list natsserver.JSApiConsumerListResponse) string {
	t.Helper()
	answer, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("encode the consumer list answer: %v", err)
	}
	return string(answer)
}

// keepConsumerListFixture checks fixture's answer with check and sets the command that writes it.
// With -capture-consumer-list-dir it then writes the fixture to <dir>/<name>.json. Without the
// flag it writes nothing, and holds the committed testdata/consumer-list/<name>.json to this run:
// a source-built file must be exactly what this run built, and a captured one must answer the same
// request and pass the same check, since its timestamps, and in a cluster the member stopped, differ
// from run to run.
func keepConsumerListFixture(t *testing.T, name string, fixture consumerListFixture, check func(answer []byte) error) {
	t.Helper()
	fixture.Command = fmt.Sprintf("go test -count=1 -run '^TestCaptureConsumerListFixtures/%s$' ./internal/bus/ -args -capture-consumer-list-dir testdata/consumer-list", name)
	if err := check([]byte(fixture.Answer)); err != nil {
		t.Fatalf("the %s answer: %v\n%s", fixture.Source, err, fixture.Answer)
	}
	if dir := *captureConsumerListDir; dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
		raw, err := json.MarshalIndent(fixture, "", "  ")
		if err != nil {
			t.Fatalf("encode the fixture: %v", err)
		}
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("wrote %s: %s", path, fixture.Answer)
		return
	}
	committed := loadConsumerListFixture(t, name)
	if fixture.Source == sourceBuiltConsumerList {
		if committed != fixture {
			t.Fatalf("testdata/consumer-list/%s.json is not what this test builds; run %s from packages/envoy\ncommitted: %+v\nbuilt:     %+v", name, fixture.Command, committed, fixture)
		}
		return
	}
	if committed.Source != fixture.Source || committed.Command != fixture.Command || committed.Request != fixture.Request {
		t.Fatalf("testdata/consumer-list/%s.json is a %s answer by %q to %+v, want a %s answer by %q to %+v",
			name, committed.Source, committed.Command, committed.Request, fixture.Source, fixture.Command, fixture.Request)
	}
	if err := check([]byte(committed.Answer)); err != nil {
		t.Fatalf("the committed answer of testdata/consumer-list/%s.json: %v\n%s", name, err, committed.Answer)
	}
}

// decodeConsumerList decodes answer as a consumer list answer, with its top-level fields as sent,
// and refuses an answer of another type, an error, or a page limit other than the server's.
func decodeConsumerList(answer []byte) (natsserver.JSApiConsumerListResponse, map[string]json.RawMessage, error) {
	var list natsserver.JSApiConsumerListResponse
	if err := json.Unmarshal(answer, &list); err != nil {
		return list, nil, fmt.Errorf("decode the answer: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer, &fields); err != nil {
		return list, nil, fmt.Errorf("decode the answer's fields: %w", err)
	}
	if list.Type != natsserver.JSApiConsumerListResponseType {
		return list, fields, fmt.Errorf("the answer's type is %q, want %q", list.Type, natsserver.JSApiConsumerListResponseType)
	}
	if list.Error != nil {
		return list, fields, fmt.Errorf("the answer is the error %v", list.Error)
	}
	if list.Limit != natsserver.JSApiListLimit {
		return list, fields, fmt.Errorf("the answer's limit is %d, want %d", list.Limit, natsserver.JSApiListLimit)
	}
	return list, fields, nil
}

// noRecords refuses an answer whose `consumers` is not an empty array.
func noRecords(fields map[string]json.RawMessage) error {
	if string(fields["consumers"]) != "[]" {
		return fmt.Errorf("the answer's consumers are %s, want an empty array", fields["consumers"])
	}
	return nil
}

// absent refuses an answer that carries field.
func absent(fields map[string]json.RawMessage, field string) error {
	if value, ok := fields[field]; ok {
		return fmt.Errorf("the answer carries %s: %s", field, value)
	}
	return nil
}

// noneMissing refuses an answer that carries `missing` or `offline`.
func noneMissing(fields map[string]json.RawMessage) error {
	for _, field := range []string{"missing", "offline"} {
		if err := absent(fields, field); err != nil {
			return err
		}
	}
	return nil
}

// answeredShape holds answer to a page from the list's start answering a record, with its config,
// for each of names, in order, and nothing missing.
func answeredShape(answer []byte, names []string) error {
	list, fields, err := decodeConsumerList(answer)
	if err != nil {
		return err
	}
	if list.Total != len(names) || list.Offset != 0 {
		return fmt.Errorf("the answer's total is %d and its offset %d, want %d and 0", list.Total, list.Offset, len(names))
	}
	listed := make([]string, len(list.Consumers))
	for i, info := range list.Consumers {
		if info == nil || info.Config == nil {
			return fmt.Errorf("the answer's record %d holds no config", i)
		}
		listed[i] = info.Name
	}
	if !slices.Equal(listed, names) {
		return fmt.Errorf("the answer's records name %q, want %q", listed, names)
	}
	return noneMissing(fields)
}

// emptyShape holds answer to a page past the end of a list of total consumers: no record, an
// offset clamped to total, and nothing missing.
func emptyShape(answer []byte, total int) error {
	list, fields, err := decodeConsumerList(answer)
	if err != nil {
		return err
	}
	if err := noRecords(fields); err != nil {
		return err
	}
	if list.Total != total || list.Offset != total {
		return fmt.Errorf("the answer's total is %d and its offset %d, want %d and the offset clamped to it", list.Total, list.Offset, total)
	}
	return noneMissing(fields)
}

// standInShape holds answer to the stand-in for name, a consumer of one copy whose host is offline:
// one record whose `name` and `stream_name` are empty, whose config is name's, with its created time
// and cluster set, and name once in `missing`.
func standInShape(answer []byte, name string) error {
	list, fields, err := decodeConsumerList(answer)
	if err != nil {
		return err
	}
	if list.Total != 1 || list.Offset != 0 {
		return fmt.Errorf("the answer's total is %d and its offset %d, want 1 and 0", list.Total, list.Offset)
	}
	var records []map[string]json.RawMessage
	if err := json.Unmarshal(fields["consumers"], &records); err != nil || len(records) != 1 {
		return fmt.Errorf("the answer's consumers are %s, want the one stand-in record", fields["consumers"])
	}
	for _, field := range []string{"name", "stream_name"} {
		if value := string(records[0][field]); value != `""` {
			return fmt.Errorf("the record's %s is %q, want the empty string", field, value)
		}
	}
	info := list.Consumers[0]
	if info.Config == nil || info.Config.Durable != name || info.Config.Name != name {
		return fmt.Errorf("the record's config is %+v, want durable %s's", info.Config, name)
	}
	if info.Created.IsZero() || info.Cluster == nil {
		return fmt.Errorf("the record's created time is %v and its cluster %+v, want both set", info.Created, info.Cluster)
	}
	if !slices.Equal(list.Missing, []string{name}) {
		return fmt.Errorf("the answer's missing names are %q, want %q once", list.Missing, name)
	}
	return absent(fields, "offline")
}

// missingOnlyShape holds answer to a page from the list's start with no record and each of names
// in `missing`, in any order, and nothing offline.
func missingOnlyShape(answer []byte, names []string) error {
	list, fields, err := decodeConsumerList(answer)
	if err != nil {
		return err
	}
	if err := noRecords(fields); err != nil {
		return err
	}
	if list.Total != len(names) || list.Offset != 0 {
		return fmt.Errorf("the answer's total is %d and its offset %d, want %d and 0", list.Total, list.Offset, len(names))
	}
	if !slices.Equal(slices.Sorted(slices.Values(list.Missing)), slices.Sorted(slices.Values(names))) {
		return fmt.Errorf("the answer's missing names are %q, want %q in any order", list.Missing, names)
	}
	return absent(fields, "offline")
}

// offlineReasonShape holds answer to a page from the list's start with no record, name offline
// for reason, and name once in `missing`.
func offlineReasonShape(answer []byte, name, reason string) error {
	list, fields, err := decodeConsumerList(answer)
	if err != nil {
		return err
	}
	if err := noRecords(fields); err != nil {
		return err
	}
	if list.Total != 1 || list.Offset != 0 {
		return fmt.Errorf("the answer's total is %d and its offset %d, want 1 and 0", list.Total, list.Offset)
	}
	if want := map[string]string{name: reason}; !maps.Equal(list.Offline, want) {
		return fmt.Errorf("the answer's offline consumers are %q, want %q", list.Offline, want)
	}
	if !slices.Equal(list.Missing, []string{name}) {
		return fmt.Errorf("the answer's missing names are %q, want %q once", list.Missing, name)
	}
	return nil
}
