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

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var captureConsumerListDir = flag.String("capture-consumer-list-dir", "", "write the consumer list fixtures into this directory")

type consumerListFixture struct {
	Source        string                     `json:"source"`
	Command       string                     `json:"command"`
	ServerVersion string                     `json:"server_version"`
	Topology      string                     `json:"topology"`
	Producer      string                     `json:"producer,omitempty"`
	Request       consumerListFixtureRequest `json:"request"`
	Answer        string                     `json:"answer"`
}

type consumerListFixtureRequest struct {
	Subject string `json:"subject"`
	Data    string `json:"data"`
}

const (
	capturedConsumerList    = "captured"
	sourceBuiltConsumerList = "source-built"
	consumerListRelease     = "v2.15.1"
	consumerListSubject     = "$JS.API.CONSUMER.LIST." + Stream
)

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

func askConsumerList(t *testing.T, conn *nats.Conn, offset int) (consumerListFixtureRequest, []byte) {
	t.Helper()
	request := consumerListRequest(t, offset)
	answer, err := conn.RequestWithContext(testwait.Context(t), request.Subject, []byte(request.Data))
	if err != nil {
		t.Fatalf("ask %s at offset %d: %v", request.Subject, offset, err)
	}
	return request, answer.Data
}

type answerReading struct {
	Answer string
	Why    string
}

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

func marshalConsumerList(t *testing.T, list natsserver.JSApiConsumerListResponse) string {
	t.Helper()
	answer, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("encode the consumer list answer: %v", err)
	}
	return string(answer)
}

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

func noRecords(fields map[string]json.RawMessage) error {
	if string(fields["consumers"]) != "[]" {
		return fmt.Errorf("the answer's consumers are %s, want an empty array", fields["consumers"])
	}
	return nil
}

func absent(fields map[string]json.RawMessage, field string) error {
	if value, ok := fields[field]; ok {
		return fmt.Errorf("the answer carries %s: %s", field, value)
	}
	return nil
}

func noneMissing(fields map[string]json.RawMessage) error {
	for _, field := range []string{"missing", "offline"} {
		if err := absent(fields, field); err != nil {
			return err
		}
	}
	return nil
}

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
