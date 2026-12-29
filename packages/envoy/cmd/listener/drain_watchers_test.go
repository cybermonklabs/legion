package main

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var listenerKVWatchers = map[string]string{
	"interest registry":   "envoy-listener-legacy ",
	"session registry":    "envoy-listener-legacy ",
	"known session store": "envoy-listener-legacy ",
	"role claims":         "envoy-listener-roleclaims ",
}

func TestTheListenerShutdownEndsItsKVWatchersBeforeTheDrain(t *testing.T) {
	t.Parallel()
	const instance = "drain-watchers-pod"
	binary := cmdtest.Build(t, "envoy-listener")
	for _, test := range []struct {
		name     string
		lost     bool
		replaced bool
		frozen   bool
	}{
		{name: "consumers present"},
		{name: "consumers already gone", lost: true},
		{name: "consumers replaced", replaced: true},
		{name: "connection reconnecting at the drain", frozen: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			testnats.Connect(t, uri).Close()
			listener := startListenerProcess(t, binary, uri, "drain-watchers", "ENVOY_INSTANCE_ID="+instance)
			listener.waitHealthy(t)

			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			js, err := jetstream.New(admin, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatalf("admin JetStream: %v", err)
			}
			buckets := []string{bus.InterestBucket, bus.SessionBucket}
			cacheWatcher := map[string]string{bus.InterestBucket: "interest registry", bus.SessionBucket: "session registry"}
			holds := map[string]*testnats.ConsumerHold{}
			deleted := map[string]deletedWatcher{}
			if test.replaced {
				listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
			}
			for _, bucket := range buckets {
				stream := "KV_" + bucket
				switch {
				case test.lost:
					holds[cacheWatcher[bucket]] = testnats.HoldConsumerLost(t, admin, stream, cacheWatcherConsumer(t, js, stream))
				case test.replaced:
					consumer := cacheWatcherConsumer(t, js, stream)
					deleted[bucket] = deletedWatcher{stream: stream, consumer: consumer, watcher: cacheWatcher[bucket], warmUps: warmUpLines(listener, cacheWatcher[bucket])}
					if err := js.DeleteConsumer(t.Context(), stream, consumer); err != nil {
						t.Fatalf("delete %s's watcher consumer %s: %v", bucket, consumer, err)
					}
				}
			}
			if test.replaced {
				for _, bucket := range buckets {
					awaitReplacedConsumer(t, js, listener, deleted[bucket])
				}
			}
			if test.frozen {
				thaw := srv.Freeze(t)
				t.Cleanup(thaw)
				awaitLost := func(what string, connections ...string) {
					testwait.Until(t, what, func() (string, bool) {
						output := listener.Output.String()
						return output, !slices.ContainsFunc(connections, func(name string) bool {
							lost, _ := clientConnection(output, name)
							return !lost
						})
					})
				}
				awaitLost("the listener's main and store connections to read as lost under the frozen server", listenerConnections(instance)...)
				srv.Stop(t)
				thaw()
				awaitLost("the listener's session-consumer and role lane connections to read as lost once the server stopped", "envoy-session-consumers", "envoy-role-lane")
			}

			listener.Terminate(t)
			listener.WaitExit(t, "SIGTERM")
			output := listener.Output.String()
			if !strings.Contains(output, "envoy-listener shutdown complete") {
				t.Fatalf("the listener did not finish its ordered shutdown:\n%s", output)
			}
			for _, line := range strings.Split(output, "\n") {
				if errorLine.MatchString(line) {
					t.Fatalf("the shutdown logged an error: %s", line)
				}
			}
			everyRecord := func(map[string]any) bool { return true }
			lostAtDrain, remade := false, false
			leftToServer := 0
			for watcher, connection := range listenerKVWatchers {
				lost, again := clientConnection(output, connection+instance)
				lostAtDrain, remade = lostAtDrain || lost, remade || again
				ended := countRecords(listener, watcher+" watcher ended", everyRecord) > 0
				left := countRecords(listener, watcher+" watcher's consumer was left to the server: the connection was lost before its delete", everyRecord) > 0
				switch {
				case left && lost:
					leftToServer++
				case ended && !left:
				default:
					t.Fatalf("the shutdown did not end the %s watcher itself (no line from its end):\n%s", watcher, output)
				}
			}
			if test.frozen {
				for _, name := range listenerConnections(instance) {
					if countRecords(listener, "nats drain error", func(record map[string]any) bool {
						text, _ := record["error"].(string)
						return record["name"] == name && strings.HasSuffix(text, natsgo.ErrConnectionReconnecting.Error())
					}) == 0 {
						t.Fatalf("the drain did not find %s reconnecting:\n%s", name, output)
					}
				}
				if leftToServer != len(listenerKVWatchers) {
					t.Fatalf("a watcher's end did not say its consumer was left to the server:\n%s", output)
				}
				return
			}
			if lostAtDrain {
				t.Logf("a store connection of the listener was still lost at the drain, so the row reads only that each watcher's end said its consumer was left to the server")
				return
			}
			gone := func(watcher string) bool {
				return countRecords(listener, watcher+" watcher's consumer was already gone at its end", everyRecord) > 0
			}
			if test.replaced {
				if slices.ContainsFunc(slices.Collect(maps.Keys(listenerKVWatchers)), gone) {
					t.Fatalf("a watcher's consumer was still gone at its end, so no replacement stood in its place:\n%s", output)
				}
				return
			}
			if test.lost && remade {
				t.Logf("a store connection of the listener was lost and made again before the drain, which made every watcher again: the row does not require its consumers found gone")
			} else if test.lost {
				for _, bucket := range buckets {
					watcher := cacheWatcher[bucket]
					if holds[watcher].Replaced(t) {
						t.Logf("nats.go replaced the %s watcher's held consumer: the row reads that replacement's end", watcher)
						continue
					}
					if !gone(watcher) {
						t.Fatalf("the %s watcher's end did not find its consumer gone:\n%s", watcher, output)
					}
				}
			}
			for _, bucket := range buckets {
				if left := consumersLeft(t, js, "KV_"+bucket); len(left) != 0 {
					t.Fatalf("%s carries consumers %v after the shutdown, want none", bucket, left)
				}
			}
		})
	}
}

var busTextLine = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} (?:DEBUG|INFO|WARN|ERROR) (.*)$`)

func busRecords(output string, msgs ...string) []map[string]string {
	var records []map[string]string
	for line := range strings.SplitSeq(output, "\n") {
		match := busTextLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		for _, msg := range msgs {
			rest, found := strings.CutPrefix(match[1], msg)
			if !found || (rest != "" && !strings.HasPrefix(rest, " ")) {
				continue
			}
			fields := map[string]string{}
			for rest = strings.TrimPrefix(rest, " "); rest != ""; {
				key, after, found := strings.Cut(rest, "=")
				if !found || key == "" || strings.ContainsAny(key, ` "`) {
					fields = nil
					break
				}
				value, next, _ := strings.Cut(after, " ")
				if strings.HasPrefix(after, `"`) {
					literal, err := strconv.QuotedPrefix(after)
					if err != nil {
						fields = nil
						break
					}
					value, _ = strconv.Unquote(literal)
					next = strings.TrimPrefix(after[len(literal):], " ")
				}
				fields[key], rest = value, next
			}
			if fields != nil {
				fields["msg"] = msg
				records = append(records, fields)
			}
			break
		}
	}
	return records
}

func mainConnection(output, instance string) (lostAtDrain, remade bool) {
	return clientConnection(output, "envoy-listener "+instance)
}

func clientConnection(output, name string) (lost, remade bool) {
	for _, fields := range busRecords(output, "envoy nats disconnected", "envoy nats reconnected") {
		switch {
		case fields["name"] != name:
		case fields["msg"] == "envoy nats reconnected":
			lost, remade = false, true
		case fields["error"] != "":
			lost = true
		}
	}
	return lost, remade
}

func streamConsumerInfos(t *testing.T, js jetstream.JetStream, name string) []*jetstream.ConsumerInfo {
	t.Helper()
	infos, err := bus.ListConsumers(testwait.Context(t), js.Conn(), name)
	if err != nil {
		t.Fatalf("list %s's consumers: %v", name, err)
	}
	return infos
}

func replacedByNATS(consumer *jetstream.ConsumerInfo) bool {
	return consumer.Config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy
}

func watcherConsumer(consumer *jetstream.ConsumerInfo) bool {
	return !consumer.Config.HeadersOnly && consumer.Config.DeliverPolicy == jetstream.DeliverLastPerSubjectPolicy
}

func cacheWatcherConsumer(t *testing.T, js jetstream.JetStream, stream string) string {
	t.Helper()
	var watchers []string
	for _, consumer := range streamConsumerInfos(t, js, stream) {
		if watcherConsumer(consumer) {
			watchers = append(watchers, consumer.Name)
		}
	}
	if len(watchers) != 1 {
		t.Fatalf("%s carries %d consumers that read values from each key's last record (%v), want its cache watcher's one", stream, len(watchers), watchers)
	}
	return watchers[0]
}

type deletedWatcher struct {
	stream, consumer, watcher string
	warmUps                   int
}

func warmUpLines(listener *listenerProcess, watcher string) int {
	return countRecords(listener, watcher+" cache warm-up", func(map[string]any) bool { return true })
}

func awaitReplacedConsumer(t *testing.T, js jetstream.JetStream, listener *listenerProcess, deleted deletedWatcher) {
	t.Helper()
	ctx := testwait.Context(t)
	reading := "no listing answered"
	by := testwait.Until(t, "a consumer on "+deleted.stream+" in the place of the watcher consumer "+deleted.consumer+" deleted from it: one of nats.go's, or the "+deleted.watcher+" watcher's own under a new name once the watcher stands on it", func() (string, bool) {
		installed := warmUpLines(listener, deleted.watcher) > deleted.warmUps
		consumers, err := bus.ListConsumers(ctx, js.Conn(), deleted.stream)
		if err != nil {
			if ctx.Err() != nil {
				return reading + "; the listing the give-up ended: " + err.Error(), false
			}
			t.Fatalf("list %s's consumers: %v", deleted.stream, err)
		}
		listed := make([]string, 0, len(consumers))
		for _, consumer := range consumers {
			switch {
			case replacedByNATS(consumer):
				return "nats.go's ordered consumer " + consumer.Name, true
			case installed && consumer.Name != deleted.consumer && watcherConsumer(consumer):
				return "the watcher's own consumer " + consumer.Name + ", made again by the listener, so this run does not judge nats.go's reset", true
			}
			listed = append(listed, consumer.Name+" ("+consumer.Config.DeliverPolicy.String()+", headers only "+strconv.FormatBool(consumer.Config.HeadersOnly)+")")
		}
		reading = "consumers [" + strings.Join(listed, ", ") + "]; the " + deleted.watcher + " watcher logged a warm-up since the delete: " + strconv.FormatBool(installed)
		return reading, false
	})
	t.Logf("%s: the deleted watcher consumer %s was replaced by %s", deleted.stream, deleted.consumer, by)
}

func consumersLeft(t *testing.T, js jetstream.JetStream, stream string) []string {
	t.Helper()
	var left []string
	for _, consumer := range streamConsumerInfos(t, js, stream) {
		if !replacedByNATS(consumer) {
			left = append(left, consumer.Name)
		}
	}
	return left
}
