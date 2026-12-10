package bus

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// silentServers is how many listeners TestConnectWithContextBoundsMultipleUnresponsiveServers
// walks: each accepts and never answers, so nats.go waits its whole per-server timeout at each,
// the 5 s the outer deadline cuts connectTimeout to, and a walk of them all takes about 30 s.
const silentServers = 6

// A connect whose outer deadline passes while nats.go walks silent servers returns that deadline,
// and returns it while the walk is still under way. The row tells the two apart by the order of two
// facts, not by a time: the connect's return against the walk reaching the last of silentServers
// listeners. A connect that waited out its attempt, as one that no longer selects on its context
// during the attempt does, returns only after the walk has dialed every server, the last of them
// about 25 s after the first, and then still returns context.DeadlineExceeded from its later
// checks; so the deadline's error alone cannot tell it from a bounded one.
func TestConnectWithContextBoundsMultipleUnresponsiveServers(t *testing.T) {
	t.Parallel()
	accepted := make(chan net.Conn, 4*silentServers)
	var reached atomic.Int32
	urls := make([]string, 0, silentServers)
	for range silentServers {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for first := true; ; first = false {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				if first {
					reached.Add(1)
				}
				accepted <- conn
			}
		}()
		urls = append(urls, "nats://"+listener.Addr().String())
	}
	t.Cleanup(func() {
		for {
			select {
			case conn := <-accepted:
				_ = conn.Close()
			default:
				return
			}
		}
	})

	// The bound under test, not a wait: the connect must end at this outer deadline, given it as a
	// real context over a dial that reaches real sockets, and not with its ten attempts run out,
	// which the row asserts below.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type ended struct {
		err     error
		reached int32
	}
	result := make(chan ended, 1)
	go func() {
		conn, err := connectWithContext(ctx, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", urls, nil, nil, clock.Real(), connectCallbacks{}, nil)
		reachedAtReturn := reached.Load()
		if conn != nil {
			conn.Close()
		}
		result <- ended{err, reachedAtReturn}
	}()
	got := testwait.Receive(t, "the connect against unresponsive servers to end at its deadline", result)
	if got.err == nil {
		t.Fatal("connect unexpectedly succeeded against unresponsive servers")
	}
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("connect against unresponsive servers = %v, want its outer deadline", got.err)
	}
	if got.reached >= silentServers {
		t.Fatalf("connect returned its deadline only once the walk had reached all %d silent servers: it waited out the attempt, not its outer deadline", silentServers)
	}
}

func TestConnectWithContextDoesNotPoisonAutomaticReconnect(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)

	// The property under test is that a connect context that is done by the time the server
	// drops the connection does not poison automatic reconnect; cancel it explicitly instead of
	// racing a short dial deadline against the freshly started server.
	// It has no span of its own either: the dial can be answered late on a loaded machine with
	// nothing wrong.
	connectCtx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	reconnected := make(chan struct{}, 1)
	conn, err := connectWithContext(connectCtx, newCallbackLines(slog.Default(), "reconnect-dialer-test"), "reconnect-dialer-test", []string{uri}, nil, nil, clock.Real(), connectCallbacks{
		reconnected: func(*nats.Conn) { reconnected <- struct{}{} },
	}, nil)
	if err != nil {
		t.Fatalf("connect with deadline: %v", err)
	}
	defer conn.Close()
	cancel()
	<-connectCtx.Done()

	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	testwait.Receive(t, "the connection to reconnect on its own after its initial context expired", reconnected)
}

// Every subject of the stream's configuration is classified by whether a topic under it ever
// carries one agent session's private payload: a private one is in privateStreamSubjects, which
// POST /v1/interests/subscribe reads (ReachesPrivateStreamSubject) to refuse a session an
// interest over another session's messages, and every other is named here with the reason its
// publisher gives. Only privateStreamSubjects is production code, read by that one route, so the
// subjects deliberately left out of it live here, where they only have to force the decision. A
// subject added to the stream without one fails here, one in both lists fails, and a private
// subject the stream does not carry is a stale classification and fails too.
func TestEveryStreamSubjectIsClassifiedForInterestRegistration(t *testing.T) {
	t.Parallel()
	notPrivate := []string{
		// Dispatch's outbox: an issue's, a document's or a project's events
		// (internal/dispatch/outbox envelope), each readable on its owner in Dispatch, and
		// Dispatch's start (startup.Subject); a copy for one session goes to that session's agent
		// subject, and an issue-less message has no owner and is not published (outbox publish).
		"notifications.dispatch.>",
		// A repository's GitHub webhook events (internal/webhook github, contracts.GithubEnvelopes)
		// and the CI settlements derived from them (internal/cistore).
		"notifications.github.>",
		// A Slack channel's or thread's messages and app mentions (internal/webhook slack,
		// contracts.SlackEnvelopes).
		"notifications.slack.>",
		// A Ghost Wispr recording's events, under its recording id, not an agent session's
		// (the recorder's publishes through the listener's publish route, source ghostwispr).
		"notifications.ghostwispr.>",
		// A WhatsApp chat's messages the MCP bridge relays (internal/mcpbridge BuildEnvelope).
		"notifications.whatsapp.>",
		// A team's own topic, published by the listener's route for whoever registered it
		// (cmd/listener publishHandler): a group's lane carries no one session's private payload,
		// as its sender names the team and not a session.
		"notifications.team.>",
	}
	for _, subject := range streamCarriedSubjects {
		private, shared := slices.Contains(privateStreamSubjects, subject), slices.Contains(notPrivate, subject)
		switch {
		case !private && !shared:
			t.Errorf("stream subject %q is classified neither way: add it to privateStreamSubjects when a topic under it carries one session's payload, and to notPrivate here with the reason its publisher gives otherwise", subject)
		case private && shared:
			t.Errorf("stream subject %q is both private and not private", subject)
		}
	}
	for _, subject := range slices.Concat(privateStreamSubjects, notPrivate) {
		if !slices.Contains(streamCarriedSubjects, subject) {
			t.Errorf("the classification names %q, which is no subject of the stream", subject)
		}
	}
}

// capturedLogs collects the JSON records one test's own logger writes (captureLogs). Its writes and
// reads share a lock because the components the test gives the logger write from goroutines of
// their own while the test reads: nats.go v1.55.0 queues the disconnected and closed callbacks on
// its async dispatcher and returns without waiting for them.
type capturedLogs struct {
	logtest.Buffer
	// logger writes its records into the buffer. The test gives it to each component whose lines
	// it reads: a client (WithLogger), and a helper that takes a logger.
	logger *slog.Logger
}

// records decodes every JSON record logged so far.
func (l *capturedLogs) records(t *testing.T) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// recordsWithMsg decodes every JSON record logged so far whose msg is message.
func (l *capturedLogs) recordsWithMsg(t *testing.T, message string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, record := range l.records(t) {
		if record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

// captureLogs is a logger of the test's own, writing JSON records into the returned logs. Only the
// components the test gives logs.logger write there, so the test reads their lines alone and can
// run in parallel with the package's other tests.
func captureLogs() *capturedLogs {
	logs := &capturedLogs{}
	logs.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// streamTestJetStream is a JetStream context in an account of the test's own, with no stream yet.
func streamTestJetStream(t *testing.T) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func deployedStream(t *testing.T, js nats.JetStreamContext) *nats.StreamInfo {
	t.Helper()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	return info
}

// ListenerOwnLaneOf answers for every lane the stream carries for the listener itself, over the
// exported list of them rather than over the lanes a caller happens to remember: a lane added to
// listenerOwnStreamLanes is on ListenerOwnLanes, and so covered here and wherever a caller asks
// (the publish route's refusal, cmd/listener/api.go). The lane a topic lies under is named as
// every topic of that lane begins, which is what a refusal puts in front of its reader, and a
// topic under no lane is named "". A notification topic, and a wildcard wider than any lane, are
// no lane of the listener's.
func TestListenerOwnLaneCoversEveryLaneTheListenerOwns(t *testing.T) {
	t.Parallel()
	lanes := ListenerOwnLanes()
	if len(lanes) != len(listenerOwnStreamLanes) {
		t.Fatalf("ListenerOwnLanes() = %q, want one entry for each of %q", lanes, listenerOwnStreamLanes)
	}
	for _, lane := range lanes {
		if strings.HasSuffix(lane, ">") || !strings.HasSuffix(lane, ".") {
			t.Fatalf("the listener's lane %q is not the prefix every topic of it begins with", lane)
		}
		for _, topic := range []string{lane + ">", lane + "a-topic", lane + "a.deeper.topic", lane + "*"} {
			if got := ListenerOwnLaneOf(topic); got != lane {
				t.Errorf("ListenerOwnLaneOf(%q) = %q, want the listener's own lane %q it lies under", topic, got, lane)
			}
		}
	}
	for _, topic := range []string{
		"notifications.agent.ses_a",
		"notifications.dispatch.issue.KEY-1.ask.answered",
		ExceptionTopicPrefix + contracts.LegacyAgentSubject("ses_a"),
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.>",
		"notifications.>",
	} {
		if lane := ListenerOwnLaneOf(topic); lane != "" {
			t.Errorf("ListenerOwnLaneOf(%q) = %q, want \"\": no lane of the listener's holds every subject it matches", topic, lane)
		}
	}
}
