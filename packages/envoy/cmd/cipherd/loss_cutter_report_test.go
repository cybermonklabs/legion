//go:build unix

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const cutterReportMessage = "broker: the NATS connection cutter checked the hub servers"

//nolint:paralleltest // the hourly case captures the process's default logger.
func TestTheCutterReportsEachNamedServerThatAnswers(t *testing.T) {
	s := newLossStand(t)
	live, toBreak := s.hubs[0], s.hubs[2]
	names := []string{"n1", "n3"}
	s.start(t, []string{offersNative, startsOnNative, "BROKER_NATS_URLS=" + live.URL()})
	holder := s.member(t, "report-holder").enters(t, "ses_report_holder", s.entrance(0), s.publicProject(t))

	var replies cutterListReplies
	brokenLink := startForwarder(t)
	brokenLink.route(strings.TrimPrefix(toBreak.URL(), "nats://"))
	urls := []string{
		replies.watch(t, s.door, live.URL()),
		replies.watch(t, s.door, "nats://"+strings.TrimPrefix(brokenLink.url, "http://")),
	}
	settings := []string{offersNative, startsOnNative,
		"BROKER_NATS_URLS=" + strings.Join(urls, ","),
		"BROKER_NATS_SERVER_NAMES=" + strings.Join(names, ","),
	}
	requireNoEnd := func(t *testing.T, log string) {
		t.Helper()
		s.requireStays(t, holder.conn, holder.since, holder.name)
		if cuts := recordsWith(log, cutOfOne, nil); len(cuts) != 0 {
			t.Errorf("the report caused %d connection cut attempts, want none", len(cuts))
		}
		if ends := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts`); ends != 0 {
			t.Errorf("the report left %d cut rows, want none", ends)
		}
	}
	startup := func(t *testing.T, answered, silent []string) {
		t.Helper()
		before := replies.snapshot()
		broker := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings)})
		broker.AwaitRecord(t, cutSignedIn, map[string]any{"server": "n1"})
		if len(silent) == 0 {
			broker.AwaitRecord(t, cutSignedIn, map[string]any{"server": "n3"})
		}
		found := testwait.Holds(8*time.Second, 20*time.Millisecond, func() bool {
			return len(recordsWith(broker.Log(), cutterReportMessage, nil)) > 0
		})
		requireNoEnd(t, broker.Log())
		if !found {
			t.Fatalf("startup: no cutter responder report after sign-in; whole lists before=%v after=%v", before, replies.snapshot())
		}
		requireCutterReports(t, "startup", broker.Log(), 1, answered, silent)
		replies.requireChange(t, "startup", before, answered, silent)
	}
	t.Run("healthy-startup", func(t *testing.T) {
		startup(t, names, nil)
	})
	t.Run("hourly", func(t *testing.T) {
		var output logtest.Buffer
		logtest.SetDefault(t, slog.NewJSONHandler(&output, &slog.HandlerOptions{
			ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
				if attr.Key == slog.MessageKey {
					attr.Key = "message"
				}
				return attr
			},
		}))
		tokenFile := writeTempFile(t, "report-token", []byte(s.platformToken(t, cutBroker)+"\n"))
		schema := valueOf[string](t, s.cutStand, `select current_schema()`)
		login := &loginDatabase{Database: &logindb.Database{Pool: s.db, Schema: schema}}
		cfg := config.NATSCallout{URLs: urls, ServerNames: names, ServiceTokenFile: tokenFile}
		cutter, err := newConnectionCut(cfg, login, s.db, oauthstore.New(s.db), metrics.New())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			cutter.closer.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		for _, name := range names {
			testwait.WithinPolling(t, 8*time.Second, 20*time.Millisecond, "the cutter to sign in at "+name, func() bool {
				return len(recordsWith(output.String(), cutSignedIn, map[string]any{"server": name})) > 0
			})
		}
		now := clocktest.New(time.Now())
		cutter.looks.clock = clocktest.WithNow(clock.Real(), now.Now)
		previousReports := 0
		for _, step := range []struct {
			name    string
			advance time.Duration
			reports int
		}{
			{"start", 0, 1},
			{"one second before the hour", time.Hour - time.Second, 1},
			{"one hour after start", time.Second, 2},
			{"one second before the second hour", time.Hour - time.Second, 2},
			{"two hours after start", time.Second, 3},
		} {
			before := replies.snapshot()
			now.Advance(step.advance)
			if err := cutter.looks.look(ctx); err != nil {
				t.Fatalf("%s: cutter look: %v", step.name, err)
			}
			requireNoEnd(t, output.String())
			requireCutterReports(t, step.name, output.String(), step.reports, names, nil)
			if step.reports == previousReports {
				replies.requireChange(t, step.name, before, nil, names)
			} else {
				replies.requireChange(t, step.name, before, names, nil)
			}
			previousReports = step.reports
		}
	})
	t.Run("broken-link", func(t *testing.T) {
		brokenLink.takeAway(false)
		s.routes.takeAway(false)
		testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "n1 to lose its route to n3", func() bool {
			return !live.RoutedTo(t)[toBreak.Name()]
		})
		startup(t, []string{"n1"}, []string{"n3"})
	})
}

func requireCutterReports(t *testing.T, when, log string, count int, answered, silent []string) {
	t.Helper()
	reports := recordsWith(log, cutterReportMessage, nil)
	if len(reports) != count {
		t.Errorf("%s: got %d cutter responder reports, want %d", when, len(reports), count)
	}
	for _, record := range reports {
		for field, want := range map[string][]string{"answered": answered, "silent": silent} {
			values, listed := record[field].([]any)
			got := make([]string, len(values))
			for i, value := range values {
				got[i], _ = value.(string)
			}
			slices.Sort(got)
			if !listed || !slices.Equal(got, want) {
				t.Errorf("%s: cutter report %s=%v, want %v", when, field, record[field], want)
			}
		}
	}
}

// cutterListReplies counts complete lists by the responding server in replies sent to the cutter.
type cutterListReplies struct {
	mu     sync.Mutex
	counts map[string]int
}

func (r *cutterListReplies) snapshot() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.counts)
}

func (r *cutterListReplies) requireChange(t *testing.T, when string, before map[string]int, answered, silent []string) {
	t.Helper()
	after := r.snapshot()
	for _, name := range answered {
		if after[name] <= before[name] {
			t.Errorf("%s: the cutter received no whole list from %s (before=%v, after=%v)", when, name, before, after)
		}
	}
	for _, name := range silent {
		if after[name] != before[name] {
			t.Errorf("%s: the cutter received a whole list from %s (before=%v, after=%v)", when, name, before, after)
		}
	}
}

func (r *cutterListReplies) watch(t *testing.T, door *hubDoor, target string) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			serving.Go(func() {
				defer client.Close()
				server, err := net.DialTimeout("tcp", strings.TrimPrefix(target, "nats://"), time.Second)
				if err != nil {
					return
				}
				defer door.opened(client, server)()
				go func() {
					_, _ = io.Copy(server, client)
					_ = server.Close()
				}()
				lines := bufio.NewReader(server)
				for {
					line, payload, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
					if err != nil {
						return
					}
					if len(payload) > 0 && strings.HasPrefix(fields[1], natsgrant.ConnectionCutInbox+".") {
						r.countList(fields, payload)
					}
					if _, err := client.Write(append(line, payload...)); err != nil {
						return
					}
				}
			})
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		serving.Wait()
	})
	return "nats://" + listener.Addr().String()
}

func (r *cutterListReplies) countList(fields []string, payload []byte) {
	if fields[0] == "HMSG" {
		header, err := strconv.Atoi(fields[len(fields)-2])
		if err != nil || header < 0 || header > len(payload) {
			return
		}
		payload = payload[header:]
	}
	var reply struct {
		Server struct {
			Name string `json:"name"`
		} `json:"server"`
		Data *struct {
			Total       *int              `json:"total"`
			Connections []json.RawMessage `json:"connections"`
		} `json:"data"`
		Error *struct{} `json:"error"`
	}
	if json.Unmarshal(payload, &reply) != nil || reply.Server.Name == "" || reply.Error != nil ||
		reply.Data == nil || reply.Data.Total == nil || len(reply.Data.Connections) != *reply.Data.Total {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = make(map[string]int)
	}
	r.counts[reply.Server.Name]++
}
