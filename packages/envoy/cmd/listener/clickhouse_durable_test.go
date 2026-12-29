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

func (c *countedCreates) MigrateClickHousePrivateIssueFilter(context.Context) error {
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
	config := info.Config
	config.FilterSubject = ""
	config.FilterSubjects = []string{"notifications.github.>"}
	if _, err := listener.JS().UpdateConsumer(bus.Stream, &config); err != nil {
		t.Fatal(err)
	}
	if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, listenerDelivery.holdsConsumerGrant, listener); !asked || unread {
		t.Fatalf("the listener did not finish its filter check: asked=%t unread=%t", asked, unread)
	}
	before, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	serverFilters := append([]string{}, before.Config.FilterSubjects...)
	if before.Config.FilterSubject != "" {
		serverFilters = append(serverFilters, before.Config.FilterSubject)
	}
	stream, err := listener.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	capturesPrivate := slices.ContainsFunc(stream.Config.Subjects, func(subject string) bool {
		return bus.SubjectContains(subject, "private.*.notifications.dispatch.record.>")
	})
	for range 2 {
		var logs bytes.Buffer
		if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), nil, false, listenerDelivery.holdsConsumerGrant, listener); !asked || unread {
			t.Fatalf("the listener did not finish its durable check: asked=%t unread=%t", asked, unread)
		}
		var record struct {
			Level    string   `json:"level"`
			Message  string   `json:"msg"`
			Grant    string   `json:"consumer_grant"`
			Filters  []string `json:"filters"`
			Subjects []string `json:"stream_subjects"`
			Captured bool     `json:"private_record_lane_captured"`
		}
		count := 0
		for line := range strings.SplitSeq(logs.String(), "\n") {
			if json.Unmarshal([]byte(line), &record) == nil && record.Message == "ClickHouse's durable at listener start" {
				count++
				if record.Level != "INFO" || record.Grant != "held" || !slices.Equal(record.Filters, serverFilters) ||
					!slices.Equal(record.Subjects, stream.Config.Subjects) || record.Captured != capturesPrivate {
					t.Fatalf("the startup observation differs from the server's durable and stream: %s", line)
				}
			}
		}
		if count != 1 {
			t.Fatalf("startup wrote %d durable observations, want one: %s", count, logs.String())
		}
	}
	after, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("observation replaced the durable: before %+v, after %+v, error %v", before, after, err)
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
		captured    any
	}{
		{"unchanged server state", "", []string{"notifications.dispatch.>", private}, []string{"notifications.>", private}, "held", nil, nil, true},
		{"server filters differ from the declaration", "notifications.github.>", nil, []string{"notifications.>"}, "held", nil, nil, false},
		{"unfiltered durable and broad stream capture", "", nil, []string{">"}, "held", nil, nil, true},
		{"consumer read refused", "", nil, []string{"notifications.>", private}, "held", errors.New("consumer read refused"), nil, true},
		{"stream read refused", "notifications.dispatch.>", nil, nil, "held", nil, errors.New("stream read refused"), "unknown"},
		{"consumer absent", "", nil, []string{"notifications.>", private}, "held", natsgo.ErrConsumerNotFound, nil, true},
		{"stream absent", "notifications.dispatch.>", nil, nil, "held", nil, natsgo.ErrStreamNotFound, "unknown"},
		{"grant refused", "", nil, nil, "refused", nil, nil, "unknown"},
		{"grant unread", "", nil, nil, "unknown", nil, nil, "unknown"},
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
			var observation map[string]any
			count := 0
			for line := range strings.SplitSeq(logs.String(), "\n") {
				var record map[string]any
				if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "ClickHouse's durable at listener start" {
					count++
					observation = record
				}
			}
			if count != 1 || observation["level"] != "INFO" || observation["consumer_grant"] != row.grant ||
				observation["stream"] != bus.Stream || observation["durable"] != bus.ClickHouseDurable ||
				observation["private_record_lane_captured"] != row.captured {
				t.Fatalf("startup observation = %+v (%d lines), want grant %s and capture %v: %s", observation, count, row.grant, row.captured, logs.String())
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
			for _, field := range []struct {
				name string
				want any
			}{
				{"filters", wantFilters},
				{"stream_subjects", wantSubjects},
			} {
				got, _ := json.Marshal(observation[field.name])
				want, _ := json.Marshal(field.want)
				if !bytes.Equal(got, want) {
					t.Errorf("%s = %s, want the server's %s", field.name, got, want)
				}
			}
		})
	}
}
