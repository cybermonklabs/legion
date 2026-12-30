package main

import (
	"bytes"
	"context"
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
	asked      int
	migrated   int
	ensureErr  error
	migrateErr error
}

func (c *countedCreates) EnsureClickHouseDurable(context.Context) error {
	c.asked++
	return c.ensureErr
}

func (c *countedCreates) MigrateClickHousePrivateRecordFilter(context.Context) error {
	c.migrated++
	return c.migrateErr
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
			asked, unread := ensureClickHouseDurable(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), row.edge, row.host, row.holds, creates)
			if creates.asked != row.asked || creates.migrated != row.asked || asked != (row.asked == 1) || unread != row.unread {
				t.Fatalf("the start ensured %d times, migrated %d times (reported %t, unread %t), want %d each (unread %t)", creates.asked, creates.migrated, asked, unread, row.asked, row.unread)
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

func TestClickHouseDurableStartupReportsAFailureAndMigratesOnlyAnEnsuredDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		ensureErr, migrateErr error
		migrations            int
		failed                bool
		warned                string
	}{
		{"an ensured durable is migrated", nil, nil, 1, false, ""},
		{"a durable that could not be ensured is not migrated", errors.New("nats: timeout"), nil, 0, true, ""},
		{"a failed migration is reported", nil, errors.New("private filters overlap"), 1, true, "private filters overlap"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			client := &countedCreates{ensureErr: row.ensureErr, migrateErr: row.migrateErr}
			asked, failed := ensureClickHouseDurable(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), nil, false,
				func(context.Context) (bool, error) { return true, nil }, client)
			if !asked || failed != row.failed || client.asked != 1 || client.migrated != row.migrations {
				t.Fatalf("startup = asked %t, failed %t, %d ensures, %d migrations; want asked, failed %t, 1 ensure, %d migrations",
					asked, failed, client.asked, client.migrated, row.failed, row.migrations)
			}
			if row.warned != "" && (!strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), row.warned)) {
				t.Fatalf("startup did not report %q: %s", row.warned, logs.String())
			}
		})
	}
}

// TestAStartLetsPrivateRecordsIntoClickHousesDurable: the stream takes a private record and then a
// public one, and the durable gets both, whether the listener's start made the durable or found the
// one of an earlier build.
func TestAStartLetsPrivateRecordsIntoClickHousesDurable(t *testing.T) {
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
			if asked, incomplete := ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, granted, client); !asked || incomplete {
				t.Fatalf("the start asked for the durable: %t, and left it incomplete: %t", asked, incomplete)
			}
			subjects := []string{"private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "notifications.dispatch.record.PUB.PUB-1.plan.recorded"}
			for _, subject := range subjects {
				if _, err := js.Publish(subject, []byte("{}")); err != nil {
					t.Fatalf("store %s: %v", subject, err)
				}
			}
			reader, err := js.PullSubscribe("", bus.ClickHouseDurable, natsgo.Bind(bus.Stream, bus.ClickHouseDurable))
			if err != nil {
				t.Fatalf("read the durable: %v", err)
			}
			for _, subject := range subjects {
				messages, err := reader.Fetch(1, natsgo.Context(ctx))
				if err != nil || len(messages) != 1 || messages[0].Subject != subject {
					t.Fatalf("the durable's next message: %v (%v), want the one on %s", messages, err, subject)
				}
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
}
