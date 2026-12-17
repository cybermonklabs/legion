package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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

// streamCarries is each of filters that a subject of the deployed stream holds.
func streamCarries(t *testing.T, client *Client, filters []string) []string {
	t.Helper()
	stream, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return slices.DeleteFunc(slices.Clone(filters), func(filter string) bool {
		return !slices.ContainsFunc(stream.Config.Subjects, func(subject string) bool { return SubjectContains(subject, filter) })
	})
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

// A stream owner creates ClickHouse's durable once, with its declared configuration
// (ClickHouseDurableConfig) over the declared filters the stream carries: a pull consumer, explicit
// acknowledgements, 10,000 pending and 60 s to acknowledge. Asked again, it creates nothing. A
// durable whose other settings differ is left as it is, and named at WARN with the setting that
// differs.
//
// It fails on a build with no ClickHouse durable (main), where neither the declaration nor the
// ensure exists.
func TestClickHouseDurableIsCreatedOnceAndLeftAsItIs(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	client := startClickHouseOwner(t, logs)
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable: %v", err)
	}
	carried := slices.Sorted(slices.Values(streamCarries(t, client, ClickHouseFilters())))
	if len(carried) == 0 {
		t.Fatal("the stream carries none of the declared filters: the check would compare nothing")
	}
	filters, got := durableFilters(t, client)
	if !slices.Equal(filters, carried) || got.DeliverSubject != "" || got.AckPolicy != nats.AckExplicitPolicy ||
		got.MaxAckPending != 10000 || got.AckWait != 60*time.Second {
		t.Fatalf("the durable was created as %+v with filters %v, want filters %v and the declared settings", got, filters, carried)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable again: %v", err)
	}
	if created := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(created) != 1 {
		t.Fatalf("the durable was created %d times, want once", len(created))
	}
	changed := got
	changed.MaxAckPending = 5
	if _, err := client.JS().UpdateConsumer(Stream, &changed); err != nil {
		t.Fatalf("change the durable: %v", err)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the changed durable: %v", err)
	}
	if _, after := durableFilters(t, client); after.MaxAckPending != 5 {
		t.Fatalf("the ensure changed the durable back: max_ack_pending %d", after.MaxAckPending)
	}
	warned := logs.recordsWithMsg(t, "ClickHouse's durable differs from this build's declaration and is left as it is")
	if len(warned) != 1 || !slices.Contains(toStrings(warned[0]["differs"]), "max_ack_pending") {
		t.Fatalf("the differing durable was logged %v, want one WARN naming max_ack_pending", warned)
	}
}

// A declared filter whose subject the stream comes to carry after the durable was made (a lane a
// later build adds, as the listener's record of a refused message's end) is added to the existing
// durable at the next ensure, whichever build rolled out first. The ensure adds and nothing else: a
// filter an operator added stays, and so does a setting an operator changed. A second ensure adds
// nothing more.
//
// It fails on a build whose ensure never changes an existing durable: the filter stays missing.
func TestClickHouseDurableGainsAFilterTheStreamComesToCarry(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	client := startClickHouseOwner(t, logs)
	js := client.JS()
	declared := ClickHouseFilters()
	later := declared[len(declared)-1]
	stream, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	// The stream as an earlier build made it: without the lane of the last declared filter.
	earlier := stream.Config
	earlier.Subjects = slices.DeleteFunc(slices.Clone(earlier.Subjects), func(subject string) bool { return subject == later })
	if slices.ContainsFunc(earlier.Subjects, func(subject string) bool { return SubjectContains(subject, later) }) {
		t.Fatalf("a subject wider than %s holds it, so no earlier stream lacks it: %v", later, earlier.Subjects)
	}
	if _, err := js.UpdateStream(&earlier); err != nil {
		t.Fatalf("make the earlier stream: %v", err)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable on the earlier stream: %v", err)
	}
	before, deployed := durableFilters(t, client)
	if slices.Contains(before, later) || len(before) == 0 {
		t.Fatalf("on the earlier stream the durable reads %v, want the declared filters but %s", before, later)
	}
	// An operator's own changes, which the ensure must keep.
	const operatorFilter = "notifications.slack.>"
	operated := deployed
	operated.FilterSubject, operated.FilterSubjects = "", append(slices.Clone(before), operatorFilter)
	operated.MaxAckPending = 5
	if _, err := js.UpdateConsumer(Stream, &operated); err != nil {
		t.Fatalf("make the operator's changes: %v", err)
	}
	// The later build's stream carries the lane.
	current := earlier
	current.Subjects = append(slices.Clone(earlier.Subjects), later)
	if _, err := js.UpdateStream(&current); err != nil {
		t.Fatalf("add the lane to the stream: %v", err)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable on the later stream: %v", err)
	}
	after, config := durableFilters(t, client)
	want := slices.Sorted(slices.Values(append(slices.Clone(before), operatorFilter, later)))
	if !slices.Equal(after, want) {
		t.Fatalf("after the stream came to carry %s the durable reads %v, want %v", later, after, want)
	}
	if config.MaxAckPending != 5 {
		t.Fatalf("the ensure changed the operator's max_ack_pending to %d", config.MaxAckPending)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable again: %v", err)
	}
	added := logs.recordsWithMsg(t, "added to ClickHouse's durable the filters the stream now carries")
	if len(added) != 1 || !slices.Equal(toStrings(added[0]["added"]), []string{later}) {
		t.Fatalf("the additions were logged %v, want one naming only %s", added, later)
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
