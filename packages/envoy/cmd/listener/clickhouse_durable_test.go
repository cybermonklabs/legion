package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countedCreates struct {
	asked int
	js    natsgo.JetStreamContext
}

func (c *countedCreates) EnsureClickHouseDurable(context.Context) error {
	c.asked++
	return nil
}

func (c *countedCreates) JS() natsgo.JetStreamContext {
	return c.js
}

type clickHouseObservationJS struct {
	natsgo.JetStreamContext
	consumer    *natsgo.ConsumerInfo
	stream      *natsgo.StreamInfo
	consumerErr error
	streamErr   error
	created     *countedCreates
}

func (js clickHouseObservationJS) ConsumerInfo(string, string, ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
	if js.created.asked == 0 {
		return nil, errors.New("read the durable before its startup check")
	}
	return js.consumer, js.consumerErr
}

func (js clickHouseObservationJS) StreamInfo(string, ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	return js.stream, js.streamErr
}

func TestOnlyAListenerThatHoldsTheConsumerCallsCreatesClickHousesDurable(t *testing.T) {
	t.Parallel()
	errUnanswered := errors.New("read the session consumers' grant: nats: timeout")
	granted := func(context.Context) (bool, error) { return true, nil }
	unanswered := func(context.Context) (bool, error) { return false, errUnanswered }
	for _, row := range []struct {
		name   string
		edge   *edgeGrant
		host   bool
		holds  func(context.Context) (bool, error)
		asked  int
		unread bool
		warned string
	}{
		{"an edge listener", &edgeGrant{}, false, granted, 0, false, ""},
		{"a host's listener", nil, true, granted, 0, false, ""},
		{"a listener whose grant read got no answer", nil, false, unanswered, 0, true, errUnanswered.Error()},
		{"a shared listener whose user holds the consumer calls", nil, false, granted, 1, false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			creates := &countedCreates{}
			creates.js = clickHouseObservationJS{
				created: creates,
				consumer: &natsgo.ConsumerInfo{Config: natsgo.ConsumerConfig{
					FilterSubjects: []string{"notifications.dispatch.>"},
				}},
				stream: &natsgo.StreamInfo{Config: natsgo.StreamConfig{Subjects: []string{"notifications.>"}}},
			}
			asked, unread := ensureClickHouseDurable(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), row.edge, row.host, row.holds, creates)
			if creates.asked != row.asked || asked != (row.asked == 1) || unread != row.unread {
				t.Fatalf("the start asked for the durable %d times (reported %t, unread %t), want %d (unread %t)", creates.asked, asked, unread, row.asked, row.unread)
			}
			warned := strings.Contains(logs.String(), "level=WARN")
			if warned != (row.warned != "") {
				t.Fatalf("the start logged %q; want a WARN: %t", logs.String(), row.warned != "")
			}
			if row.warned != "" && !strings.Contains(logs.String(), row.warned) {
				t.Fatalf("the start's WARN %q does not name the grant read's error %q", logs.String(), row.warned)
			}
		})
	}
}

// TestAStartLeavesPrivateRecordsOutOfClickHousesDurable: the stream takes a private record and then a
// public one, and the durable gets the public one alone, whether the listener's start made the
// durable or found the one of an earlier build.
func TestAStartLeavesPrivateRecordsOutOfClickHousesDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		found []string
	}{
		{"which it makes", nil},
		{"which it finds", []string{"notifications.dispatch.>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			js := client.JS()
			bustest.CarryPrivateRecords(t, js)
			if row.found != nil {
				earlier := bus.ClickHouseDurableConfig()
				earlier.FilterSubjects = row.found
				if _, err := js.AddConsumer(bus.Stream, &earlier); err != nil {
					t.Fatalf("make the earlier build's durable: %v", err)
				}
			}
			granted := func(context.Context) (bool, error) { return true, nil }
			if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, granted, client); !asked || unread {
				t.Fatalf("the start asked for the durable: %t, and read no grant: %t", asked, unread)
			}
			const public = "notifications.dispatch.record.PUB.PUB-1.plan.recorded"
			for _, subject := range []string{"private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", public} {
				if _, err := js.Publish(subject, []byte("{}")); err != nil {
					t.Fatalf("store %s: %v", subject, err)
				}
			}
			reader, err := js.PullSubscribe("", bus.ClickHouseDurable, natsgo.Bind(bus.Stream, bus.ClickHouseDurable))
			if err != nil {
				t.Fatalf("read the durable: %v", err)
			}
			messages, err := reader.Fetch(1, natsgo.Context(ctx))
			if err != nil || len(messages) != 1 || messages[0].Subject != public {
				t.Fatalf("the durable's first message: %v (%v), want the one on %s", messages, err, public)
			}
			if info, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable); err != nil || info.NumPending != 0 {
				t.Fatalf("the durable after the public record: %+v (%v), want nothing more", info, err)
			}
		})
	}
}

func TestTheListenerBesideDispatchSendsNoRequestForClickHousesDurable(t *testing.T) {
	t.Parallel()
	server, listenerURL, dispatchURL := grantHub(t)
	ctx := testwait.Context(t)
	start := func(url string) (*bus.Client, *sessionDelivery) {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		delivery, err := connectSessionDelivery([]string{url}, 0, client, newListenerDeliveryHarnessOn(t, client).config.logger, heldClient(t)...)
		if err != nil {
			t.Fatalf("open the session delivery: %v", err)
		}
		t.Cleanup(delivery.close)
		awaitConsumerDeletesAtEnd(t, delivery)
		return client, delivery
	}
	listener, listenerDelivery := start(listenerURL)
	dispatch, dispatchDelivery := start(dispatchURL)

	var dispatchLogs bytes.Buffer
	if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.NewTextHandler(&dispatchLogs, nil)), nil, false, dispatchDelivery.holdsConsumerGrant, dispatch); asked || unread {
		t.Fatalf("the listener beside envoy-dispatch asked for ClickHouse's durable (%t) or read no grant (%t)", asked, unread)
	}
	if log := server.Log(); strings.Contains(log, bus.ClickHouseDurable) {
		t.Fatalf("the server saw a request naming %s from the listener beside envoy-dispatch:\n%s", bus.ClickHouseDurable, log)
	}
	if strings.Contains(dispatchLogs.String(), "level=WARN") {
		t.Fatalf("the listener beside envoy-dispatch warned of a grant it was refused, not one it could not read: %s", dispatchLogs.String())
	}
	if _, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the durable after the dispatch listener's start: %v, want none", err)
	}

	if asked, _ := ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, listenerDelivery.holdsConsumerGrant, listener); !asked {
		t.Fatal("the listener whose user holds the consumer calls did not ask for ClickHouse's durable")
	}
	info, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatalf("read the durable the listener made: %v", err)
	}
	if got, want := slices.Sorted(slices.Values(info.Config.FilterSubjects)), slices.Sorted(slices.Values(bus.ClickHouseFilters())); !slices.Equal(got, want) {
		t.Fatalf("the listener made the durable with filters %v, want %v", got, want)
	}
	stream, err := listener.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream the listener made: %v", err)
	}
	config := info.Config
	config.FilterSubject = ""
	for _, row := range []struct {
		filters []string
		level   string
		private bool
	}{
		{[]string{"notifications.github.>"}, "INFO", false},
		{[]string{"notifications.github.>", "private.*.notifications.dispatch.record.>"}, "WARN", true},
	} {
		config.FilterSubjects = row.filters
		if _, err := listener.JS().UpdateConsumer(bus.Stream, &config); err != nil {
			t.Fatal(err)
		}
		var logs bytes.Buffer
		if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), nil, false, listenerDelivery.holdsConsumerGrant, listener); !asked || unread {
			t.Fatalf("the listener did not finish its durable check: asked=%t unread=%t", asked, unread)
		}
		observation := clickHouseObservation(t, logs.String())
		if observation["level"] != row.level || observation["filters_take_private"] != row.private || observation["private_record_lane_captured"] != true {
			t.Errorf("a durable that filters %q logged %v, want level %s, filters_take_private %t and the lane captured", row.filters, observation, row.level, row.private)
		}
		requireJSON(t, "filters", observation["filters"], row.filters)
		requireJSON(t, "stream_subjects", observation["stream_subjects"], stream.Config.Subjects)
	}
}

func clickHouseObservation(t *testing.T, logs string) map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "ClickHouse's durable at listener start" {
			found = append(found, record)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the start wrote %d observations of the durable, want one: %s", len(found), logs)
	}
	return found[0]
}

func requireJSON(t *testing.T, name string, got, want any) {
	t.Helper()
	gotText, _ := json.Marshal(got)
	wantText, _ := json.Marshal(want)
	if !bytes.Equal(gotText, wantText) {
		t.Errorf("%s = %s, want the server's %s", name, gotText, wantText)
	}
}

func TestListenerLogsClickHouseDurableServerStateAtStartup(t *testing.T) {
	t.Parallel()
	const private = "private.*.notifications.dispatch.record.>"
	for _, row := range []struct {
		name        string
		filter      string
		filters     []string
		subjects    []string
		grant       string
		consumerErr error
		streamErr   error
		level       string
		takes       any
		captured    any
	}{
		{"public filters", "", []string{"notifications.dispatch.>", "notifications.github.>"}, []string{"notifications.>", private}, "held", nil, nil, "INFO", false, true},
		{"one public filter", "notifications.github.>", nil, []string{"notifications.>"}, "held", nil, nil, "INFO", false, false},
		{"a private filter", "", []string{"notifications.dispatch.>", private}, []string{"notifications.>", private}, "held", nil, nil, "WARN", true, true},
		{"one private filter", "private.ACME.notifications.dispatch.issue.>", nil, []string{"notifications.>"}, "held", nil, nil, "WARN", true, false},
		{"unfiltered durable and broad stream capture", "", nil, []string{">"}, "held", nil, nil, "WARN", true, true},
		{"consumer read refused", "", nil, []string{"notifications.>", private}, "held", errors.New("consumer read refused"), nil, "INFO", "unknown", true},
		{"stream read refused", "notifications.dispatch.>", nil, nil, "held", nil, errors.New("stream read refused"), "INFO", false, "unknown"},
		{"consumer absent", "", nil, []string{"notifications.>", private}, "held", natsgo.ErrConsumerNotFound, nil, "INFO", "unknown", true},
		{"stream absent", "notifications.dispatch.>", nil, nil, "held", nil, natsgo.ErrStreamNotFound, "INFO", false, "unknown"},
		{"grant refused", "", nil, nil, "refused", nil, nil, "INFO", "unknown", "unknown"},
		{"grant unread", "", nil, nil, "unknown", nil, nil, "INFO", "unknown", "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := &countedCreates{}
			client.js = clickHouseObservationJS{
				created:     client,
				consumer:    &natsgo.ConsumerInfo{Config: natsgo.ConsumerConfig{FilterSubject: row.filter, FilterSubjects: row.filters}},
				stream:      &natsgo.StreamInfo{Config: natsgo.StreamConfig{Subjects: row.subjects}},
				consumerErr: row.consumerErr,
				streamErr:   row.streamErr,
			}
			holds := func(context.Context) (bool, error) {
				if row.grant == "unknown" {
					return false, errors.New("grant read unanswered")
				}
				return row.grant == "held", nil
			}
			var logs bytes.Buffer
			ensureClickHouseDurable(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)), nil, false, holds, client)
			observation := clickHouseObservation(t, logs.String())
			if observation["level"] != row.level || observation["consumer_grant"] != row.grant ||
				observation["stream"] != bus.Stream || observation["durable"] != bus.ClickHouseDurable ||
				observation["filters_take_private"] != row.takes || observation["private_record_lane_captured"] != row.captured {
				t.Fatalf("the start logged %v, want level %s, grant %s, filters_take_private %v and capture %v", observation, row.level, row.grant, row.takes, row.captured)
			}
			var wantFilters any = "unknown"
			var wantSubjects any = "unknown"
			if row.grant == "held" {
				if row.consumerErr == nil {
					filters := append([]string{}, row.filters...)
					if row.filter != "" {
						filters = append(filters, row.filter)
					}
					wantFilters = filters
				}
				if row.streamErr == nil {
					wantSubjects = append([]string{}, row.subjects...)
				}
			}
			requireJSON(t, "filters", observation["filters"], wantFilters)
			requireJSON(t, "stream_subjects", observation["stream_subjects"], wantSubjects)
		})
	}
}
