package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

// If this test fails because it is brittle, delete it.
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

func TestAReadOfClickHousesDurableThatNoServerAnswersIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	_, uri := testnats.Start(t)
	other, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()), WithLogger(captureLogs().logger))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(other.Close)
	if err := other.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("make the durable the start reads: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.INFO", Stream, ClickHouseDurable))
	client := relayedClient(t, relay, WithClock(fake))

	relay.Arm(1)
	ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
	awaitSent(t, relay, 1, "the start's first read of the durable, which the relay drops")
	moveToUnlessEnded(t, fake, start.Add(firstReadLimit), "the lost read's limit", ensured.ended)
	if _, err := ensured.await(t, "the start to go on once the lost read's limit passed"); err != nil {
		t.Fatalf("a start whose first read of the durable drew no answer = %v, want it to read again and go on", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("reads sent = %d, want 2: the lost one and the one that answered", sends)
	}
}

func TestACreateOfClickHousesDurableAfterASlowReadHasItsOwnTimeAndIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	_, uri := testnats.Start(t)
	creates := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.CREATE", Stream, ClickHouseDurable))
	reads := testnats.StartUnansweredRelayOn(t, creates.URL(), jsAPI("CONSUMER.INFO", Stream, ClickHouseDurable))
	client, logs := ownerBeforeItsRetention(t, reads.URL(), fake)

	const lostReads = 4
	reads.Arm(lostReads)
	creates.Arm(1)
	ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
	at, limit := start, firstReadLimit
	for read := 1; read <= lostReads; read++ {
		at = at.Add(limit)
		limit *= 2
		awaitSent(t, reads, read, "a read of the durable that the relay drops")
		moveToUnlessEnded(t, fake, at, fmt.Sprintf("the limit of lost read %d", read), ensured.ended)
	}
	awaitSent(t, creates, 1, "the create, which the relay drops")
	at = at.Add(firstReadLimit)
	if spent := at.Sub(start); spent <= RequestTimeout {
		t.Fatalf("the lost create's limit ends %s after the start, want it past the read's own %s", spent, RequestTimeout)
	}
	moveToUnlessEnded(t, fake, at, "the lost create's limit", ensured.ended)
	if _, err := ensured.await(t, "the start to go on once the lost create's limit passed"); err != nil {
		t.Fatalf("a start whose create drew no answer after a slow read = %v, want it to send the create again and go on", err)
	}
	if sends := creates.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that answered", sends)
	}
	if created := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(created) != 1 {
		t.Fatalf("the durable was logged as created %d times, want once", len(created))
	}
}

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
	const id = "github-rate.dispatch.d.p/1.1.none.dispatch.1"
	item := contracts.GithubRateEnvelope("dispatch", id, contracts.GithubRateSubject(contracts.GithubRateScopeNone, "dispatch", ""),
		contracts.GithubRateSummary("dispatch", contracts.GithubRateScopeNone, "dispatch", 1, 0, 0), []byte(`{}`))
	if _, err := client.PublishGithubRate(t.Context(), item); err != nil {
		t.Fatalf("publish the github_rate message: %v", err)
	}
	if _, err := client.JS().AddConsumer(Stream, &control); err != nil {
		t.Fatalf("create the control durable: %v", err)
	}
	pending := func(durable string) uint64 {
		t.Helper()
		info, err := client.JS().ConsumerInfo(Stream, durable)
		if err != nil {
			t.Fatalf("read %s: %v", durable, err)
		}
		return info.NumPending
	}
	held := testwait.Until(t, "ClickHouse's durable to count the message", func() (uint64, bool) {
		held := pending(ClickHouseDurable)
		return held, held >= 1
	})
	if held != 1 {
		t.Errorf("%s holds %d pending messages, want 1", ClickHouseDurable, held)
	}
	if held := pending(without); held != 0 {
		t.Errorf("%s, created after the message was stored, holds %d pending messages, want 0", without, held)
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
	stream, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if stream.State.Msgs != 1 {
		t.Fatalf("the notification stream holds %d messages, want one GitHub rate message", stream.State.Msgs)
	}
}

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

// If this test fails because it is brittle, delete it.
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
