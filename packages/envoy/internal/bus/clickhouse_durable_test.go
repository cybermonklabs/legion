package bus

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startClickHouseOwner starts a server and connects the stream's owner to it, logging to logs.
func startClickHouseOwner(t *testing.T, logs *capturedLogs) *Client {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1), WithName(t.Name()), WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// durableFilters is every filter subject the deployed ClickHouse durable reads, sorted, and its
// configuration.
func durableFilters(t *testing.T, client *Client) ([]string, nats.ConsumerConfig) {
	t.Helper()
	info, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	slices.Sort(filters)
	return filters, info.Config
}

// A stream owner creates ClickHouse's durable once, with every declared filter, those whose lane
// the stream does not carry yet included (nats-server takes a filter the stream does not carry,
// and delivers its lane once the stream does), and the declared settings: a pull consumer with
// explicit acknowledgements, from the stream's first message, replayed at once, with no delivery
// limit, 10,000 pending and 60 s to acknowledge. Asked again, it creates nothing.
func TestClickHouseDurableIsCreatedOnceWithEveryDeclaredFilter(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	client := startClickHouseOwner(t, logs)
	declared := slices.Sorted(slices.Values(ClickHouseFilters()))
	if len(declared) != 5 {
		t.Fatalf("the declaration holds %d filters %v, want the five", len(declared), declared)
	}
	if err := client.EnsureClickHouseDurable(testwait.Context(t)); err != nil {
		t.Fatalf("ensure the durable: %v", err)
	}
	filters, got := durableFilters(t, client)
	if !slices.Equal(filters, declared) {
		t.Fatalf("the durable was created with filters %v, want every declared one %v", filters, declared)
	}
	if got.DeliverSubject != "" || got.AckPolicy != nats.AckExplicitPolicy || got.DeliverPolicy != nats.DeliverAllPolicy ||
		got.ReplayPolicy != nats.ReplayInstantPolicy || got.MaxDeliver != -1 || got.MaxAckPending != 10000 || got.AckWait != 60*time.Second {
		t.Fatalf("the durable was created as %+v, want the declared settings", got)
	}
	if err := client.EnsureClickHouseDurable(testwait.Context(t)); err != nil {
		t.Fatalf("ensure the durable again: %v", err)
	}
	if created := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(created) != 1 {
		t.Fatalf("the durable was created %d times, want once", len(created))
	}
	if warned := logs.recordsWithMsg(t, "ClickHouse's durable differs from this build's declaration and is left as it is"); len(warned) != 0 {
		t.Fatalf("the durable this build created was logged as differing: %v", warned)
	}
}

// A ClickHouse durable that exists and differs from the declaration, here one filter short and
// with another unacknowledged bound, is left exactly as it is: the ensure updates nothing, and
// logs at WARN each setting that differs.
func TestADifferingClickHouseDurableIsLoggedAndLeft(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	client := startClickHouseOwner(t, logs)
	declared := ClickHouseFilters()
	deployed := ClickHouseDurableConfig()
	deployed.FilterSubjects = declared[:len(declared)-1]
	deployed.MaxAckPending = 5
	if _, err := client.JS().AddConsumer(Stream, &deployed); err != nil {
		t.Fatalf("make the differing durable: %v", err)
	}
	before, _ := durableFilters(t, client)
	if err := client.EnsureClickHouseDurable(testwait.Context(t)); err != nil {
		t.Fatalf("ensure the differing durable: %v", err)
	}
	after, config := durableFilters(t, client)
	if !slices.Equal(after, before) || config.MaxAckPending != 5 {
		t.Fatalf("the ensure changed the durable: filters %v (were %v), max_ack_pending %d (was 5)", after, before, config.MaxAckPending)
	}
	warned := logs.recordsWithMsg(t, "ClickHouse's durable differs from this build's declaration and is left as it is")
	if len(warned) != 1 {
		t.Fatalf("the differing durable was logged %d times, want once: %v", len(warned), warned)
	}
	differs := toStrings(warned[0]["differs"])
	if !slices.Contains(differs, "filter_subjects") || !slices.Contains(differs, "max_ack_pending") {
		t.Fatalf("the WARN named %v, want filter_subjects and max_ack_pending", differs)
	}
	if created := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(created) != 0 {
		t.Fatalf("the ensure logged a create of a durable that exists: %v", created)
	}
}

// The create of ClickHouse's durable never updates one that exists, also one another listener or
// an operator made after this start's read and the create's own: the request it sends to the
// server carries action create, which the server refuses for a durable of its name with another
// configuration and changes nothing, where a request with no action updates it. Against a durable
// with one filter fewer and another unacknowledged bound, the server is sent that request and
// refuses it as one that exists, and the durable keeps its configuration. Against a durable that
// holds the declaration, the create answers with it (the control: two listeners that create
// together both succeed).
func TestTheCreateOfClickHousesDurableNeverUpdatesOneThatExists(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1), WithName(t.Name()), WithLogger(captureLogs().logger))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	sniffer, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect the request reader: %v", err)
	}
	t.Cleanup(sniffer.Close)
	requests, err := sniffer.SubscribeSync("$JS.API.CONSUMER.CREATE." + Stream + "." + ClickHouseDurable)
	if err != nil || sniffer.FlushWithContext(testnats.Context(t)) != nil {
		t.Fatalf("read the creates: %v", err)
	}
	declared := ClickHouseFilters()
	deployed := ClickHouseDurableConfig()
	deployed.FilterSubjects = declared[:len(declared)-1]
	deployed.MaxAckPending = 5
	if _, err := client.JS().AddConsumer(Stream, &deployed); err != nil {
		t.Fatalf("make the differing durable: %v", err)
	}
	if _, err := requests.NextMsgWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("read the differing durable's own create: %v", err)
	}
	before, _ := durableFilters(t, client)
	err = client.createClickHouseDurable(testwait.Context(t), ClickHouseDurableConfig())
	after, config := durableFilters(t, client)
	if !slices.Equal(after, before) || config.MaxAckPending != 5 {
		t.Fatalf("the create changed the durable (answer %v): filters %v (were %v), max_ack_pending %d (was 5)", err, after, before, config.MaxAckPending)
	}
	sent, readErr := requests.NextMsgWithContext(testnats.Context(t))
	if readErr != nil {
		t.Fatalf("the create sent the server no request (answer %v): %v", err, readErr)
	}
	var request struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(sent.Data, &request) != nil || request.Action != "create" {
		t.Fatalf("the create sent %s, want a request with action create", sent.Data)
	}
	if !errors.Is(err, jetstream.ErrConsumerExists) {
		t.Fatalf("the create over a differing durable answered %v, want the server's consumer-exists refusal", err)
	}
	if err := client.JS().DeleteConsumer(Stream, ClickHouseDurable); err != nil {
		t.Fatalf("delete the differing durable: %v", err)
	}
	if err := client.createClickHouseDurable(testwait.Context(t), ClickHouseDurableConfig()); err != nil {
		t.Fatalf("the first create = %v, want the durable made", err)
	}
	if err := client.createClickHouseDurable(testwait.Context(t), ClickHouseDurableConfig()); err != nil {
		t.Fatalf("a second create of the same declaration = %v, want it answered with the durable", err)
	}
}

// toStrings is a decoded JSON array of strings, or nil.
func toStrings(value any) []string {
	items, _ := value.([]any)
	var strings []string
	for _, item := range items {
		if s, ok := item.(string); ok {
			strings = append(strings, s)
		}
	}
	return strings
}
