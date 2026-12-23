package bus

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// startClickHouseOwner starts a server and connects the stream's owner to it, logging to logs.
func startClickHouseOwner(t *testing.T, logs *capturedLogs) *Client {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()), WithLogger(logs.logger))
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
	if len(declared) != 6 {
		t.Fatalf("the declaration holds %d filters %v, want the six", len(declared), declared)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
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
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable again: %v", err)
	}
	if created := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(created) != 1 {
		t.Fatalf("the durable was created %d times, want once", len(created))
	}
	if warned := logs.recordsWithMsg(t, "ClickHouse's durable differs from this build's declaration and is left as it is"); len(warned) != 0 {
		t.Fatalf("the durable this build created was logged as differing: %v", warned)
	}
}

// A github_rate message a program publishes (PublishGithubRate) reaches ClickHouse's durable: the
// stream carries notifications.envoy.github_rate.> and the durable's filters take it, and the
// copy it hands over carries the message id, the envelope's source_event_id, as its Nats-Msg-Id.
// The control is a durable of the same declaration less that one filter, which the same message
// does not reach.
func TestAGithubRateMessageReachesClickHousesDurable(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable: %v", err)
	}
	const without = "clickhouse-without-github-rate"
	control := ClickHouseDurableConfig()
	control.Durable = without
	control.FilterSubjects = slices.DeleteFunc(control.FilterSubjects, func(filter string) bool {
		return filter == contracts.GithubRateTopicPrefix+">"
	})
	if len(control.FilterSubjects) != len(ClickHouseFilters())-1 {
		t.Fatalf("the control's filters %v hold no fewer than the declaration's %v", control.FilterSubjects, ClickHouseFilters())
	}
	if _, err := client.JS().AddConsumer(Stream, &control); err != nil {
		t.Fatalf("create the control durable: %v", err)
	}
	const id = "github-rate.dispatch.d.p/1.1.none.dispatch.1"
	item := contracts.GithubRateEnvelope("dispatch", id, contracts.GithubRateSubject(contracts.GithubRateScopeNone, "dispatch", ""),
		contracts.GithubRateSummary("dispatch", contracts.GithubRateScopeNone, "dispatch", 1, 0, 0), []byte(`{}`))
	if _, err := client.PublishGithubRate(t.Context(), item); err != nil {
		t.Fatalf("publish the github_rate message: %v", err)
	}
	for durable, want := range map[string]uint64{ClickHouseDurable: 1, without: 0} {
		info, err := client.JS().ConsumerInfo(Stream, durable)
		if err != nil {
			t.Fatalf("read %s: %v", durable, err)
		}
		if info.NumPending != want {
			t.Errorf("%s holds %d pending messages, want %d", durable, info.NumPending, want)
		}
	}
	subscription, err := client.JS().PullSubscribe("", ClickHouseDurable, nats.Bind(Stream, ClickHouseDurable))
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	messages, err := subscription.Fetch(1, nats.Context(t.Context()))
	if err != nil || len(messages) != 1 {
		t.Fatalf("fetch from the durable: %d messages, %v", len(messages), err)
	}
	if got := messages[0]; got.Subject != item.Topic || got.Header.Get(nats.MsgIdHdr) != id {
		t.Fatalf("the durable handed over %s with Nats-Msg-Id %q, want %s with %q", got.Subject, got.Header.Get(nats.MsgIdHdr), item.Topic, id)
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
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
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
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()), WithLogger(captureLogs().logger))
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
	if err != nil || sniffer.Flush() != nil {
		t.Fatalf("read the creates: %v", err)
	}
	declared := ClickHouseFilters()
	deployed := ClickHouseDurableConfig()
	deployed.FilterSubjects = declared[:len(declared)-1]
	deployed.MaxAckPending = 5
	if _, err := client.JS().AddConsumer(Stream, &deployed); err != nil {
		t.Fatalf("make the differing durable: %v", err)
	}
	if _, err := requests.NextMsg(5 * time.Second); err != nil {
		t.Fatalf("read the differing durable's own create: %v", err)
	}
	before, _ := durableFilters(t, client)
	err = client.createClickHouseDurable(t.Context(), ClickHouseDurableConfig())
	after, config := durableFilters(t, client)
	if !slices.Equal(after, before) || config.MaxAckPending != 5 {
		t.Fatalf("the create changed the durable (answer %v): filters %v (were %v), max_ack_pending %d (was 5)", err, after, before, config.MaxAckPending)
	}
	sent, readErr := requests.NextMsg(5 * time.Second)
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
	if err := client.createClickHouseDurable(t.Context(), ClickHouseDurableConfig()); err != nil {
		t.Fatalf("the first create = %v, want the durable made", err)
	}
	if err := client.createClickHouseDurable(t.Context(), ClickHouseDurableConfig()); err != nil {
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
