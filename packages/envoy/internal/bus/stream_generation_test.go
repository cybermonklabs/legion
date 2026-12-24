package bus

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const generationKey = "dispatch.stream-generation"

func rawJetStream(t *testing.T, url string) nats.JetStreamContext {
	t.Helper()
	conn, err := nats.Connect(url, nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func TestAnOwningClientLeavesAStreamANewerGenerationStampedUntouched(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	urls := cluster.URLs()
	newer := nats.StreamConfig{
		Name:       Stream,
		Subjects:   []string{"notifications.github.>", "notifications.newer.>"},
		Retention:  nats.LimitsPolicy,
		MaxAge:     time.Hour,
		Duplicates: time.Minute,
		Storage:    nats.FileStorage,
		Replicas:   3,
		Metadata:   map[string]string{generationKey: strconv.Itoa(streamConfigGeneration + 1)},
	}
	cluster.CreateStream(t, newer)
	for _, tc := range []struct {
		name    string
		options []ConnectOption
	}{
		{"a client that names its replicas", []ConnectOption{WithReplicas(1)}},
		{"a client that names none", []ConnectOption{WithName("dispatch")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := ConnectOwningStream(urls, tc.options...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			got := deployedStream(t, js).Config
			if got.MaxAge != newer.MaxAge || got.Duplicates != newer.Duplicates ||
				!slices.Equal(got.Subjects, newer.Subjects) || got.Replicas != newer.Replicas {
				t.Fatalf("stream MaxAge=%s Duplicates=%s Subjects=%v Replicas=%d, want the newer build's MaxAge=%s Duplicates=%s Subjects=%v Replicas=%d",
					got.MaxAge, got.Duplicates, got.Subjects, got.Replicas, newer.MaxAge, newer.Duplicates, newer.Subjects, newer.Replicas)
			}
			if want := strconv.Itoa(streamConfigGeneration + 1); got.Metadata[generationKey] != want {
				t.Fatalf("stream generation = %q, want the newer build's %s", got.Metadata[generationKey], want)
			}
		})
	}
}

func TestPrivateWakeStaysReadableDuringThePreviousListenersRoll(t *testing.T) {
	t.Parallel()
	const subject = "private.INFRA.notifications.legion.infra.wake"
	row := streamGenerations[prePrivateWakeGeneration]
	if subjectsCapture(row.subjects, subject) {
		t.Fatalf("generation %d already carries %s and cannot serve as the refusal control", prePrivateWakeGeneration, subject)
	}
	older := *streamCfg
	older.Subjects, older.MaxAge, older.Duplicates = row.subjects, row.maxAge, row.duplicates
	older.Metadata = map[string]string{generationKey: strconv.Itoa(prePrivateWakeGeneration)}
	uri := testnats.URL(t)
	js := rawJetStream(t, uri)
	if _, err := js.AddStream(&older); err != nil {
		t.Fatalf("create generation %d stream: %v", prePrivateWakeGeneration, err)
	}
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	item := contracts.Envelope{
		EventID: "private-wake-roll", Source: "envoy", SourceEventID: "private-wake-roll",
		Topic: subject, DedupeKey: "private-wake-roll", IssuedAt: contracts.NowMillis(),
		PayloadSummary: "a private project wake", TraceID: "private-wake-roll",
		Payload: `{"kind":"agent_message","session":"ses_roll"}`,
	}
	if _, err := client.PublishStoredAck(t.Context(), subject, item, item.DedupeKey); !errors.Is(err, ErrSubjectNotDeployed) && !errors.Is(err, nats.ErrNoStreamResponse) {
		t.Fatalf("control using generation %d's subjects returned %v, want no private wake route", prePrivateWakeGeneration, err)
	}
	if got := deployedStream(t, js).State.Msgs; got != 0 {
		t.Fatalf("control stored %d messages, want none", got)
	}

	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	stamped := deployedStream(t, js).Config
	if got := stamped.Metadata[generationKey]; got != strconv.Itoa(streamConfigGeneration) {
		t.Fatalf("new listener left stream at generation %q, want %d", got, streamConfigGeneration)
	}
	// Exercise reconciliation with the old subject list too. An actual old listener
	// returns before reconciliation when it reads the new generation.
	pagesConn := testnats.Connect(t, uri)
	t.Cleanup(pagesConn.Close)
	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, consumerNamesOn(nil, pagesConn), &older, capsAnUnsetStream, atStart); err != nil {
		t.Fatal(err)
	}
	if _, err := keepStream(t.Context(), slog.Default(), js, &older, capsAnUnsetStream); err != nil {
		t.Fatal(err)
	}
	after := deployedStream(t, js).Config
	if !slices.Equal(after.Subjects, stamped.Subjects) || after.Metadata[generationKey] != stamped.Metadata[generationKey] {
		t.Fatalf("older reconcile changed generation %s's subjects: %v -> %v", stamped.Metadata[generationKey], stamped.Subjects, after.Subjects)
	}
	ack, err := owner.PublishStoredAck(t.Context(), subject, item, item.DedupeKey)
	if err != nil {
		t.Fatalf("store a private wake during the roll: %v", err)
	}
	msg, err := js.GetMsg(Stream, ack.Sequence)
	if err != nil || msg.Subject != subject {
		t.Fatalf("read the stored private wake: got %+v, error %v", msg, err)
	}
}
func TestAStreamDeletedWhileTheClientRunsIsRecreatedOnItsReconnect(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	admin := testnats.Connect(t, uri)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if err := adminJS.DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	admin.Close()

	srv.Stop(t)
	srv.Start(t)

	checker := testnats.Connect(t, uri)
	t.Cleanup(checker.Close)
	checkerJS, err := checker.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	var info *nats.StreamInfo
	testwait.UntilPolling(t, 100*time.Millisecond, "the client to recreate the stream once it reconnected (the last read is the stream read's error)", func() (string, bool) {
		read, err := checkerJS.StreamInfo(Stream)
		info = read
		return fmt.Sprint(err), err == nil
	})
	if !slices.Equal(info.Config.Subjects, streamCarriedSubjects) {
		t.Fatalf("recreated stream subjects = %v, want %v", info.Config.Subjects, streamCarriedSubjects)
	}
}

func TestATopicOnlyTheDeployedStreamCapturesIsPublishedThroughJetStream(t *testing.T) {
	t.Parallel()
	const topic = "notifications.x.y"
	if StreamCaptures(topic) {
		t.Fatalf("this build compiles a subject capturing %s; the test needs one it does not", topic)
	}
	for _, tc := range []struct {
		name    string
		connect func(urls []string, options ...ConnectOption) (*Client, error)
	}{
		{"an owning client", ConnectOwningStream},
		{"a client that owns no stream", Connect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			js := rawJetStream(t, uri)
			newer := *streamCfg
			newer.Replicas = 1
			newer.Subjects = append(slices.Clone(streamCarriedSubjects), "notifications.x.>")
			newer.Metadata = map[string]string{generationKey: "1"}
			if _, err := js.AddStream(&newer); err != nil {
				t.Fatalf("the newer build creates the stream: %v", err)
			}
			client, err := tc.connect([]string{uri})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			envelope := contracts.Envelope{
				EventID:        "evt-newer-subject",
				Source:         "dispatch",
				Topic:          topic,
				DedupeKey:      "dispatch.newer-subject.1",
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "a topic only the newer build's subjects capture",
				TraceID:        "trace-newer-subject",
			}
			for attempt, want := range []bool{false, true} {
				duplicate, err := client.PublishReportingDuplicate(envelope)
				if err != nil {
					t.Fatalf("publish %d: %v", attempt+1, err)
				}
				if duplicate != want {
					t.Fatalf("publish %d reported duplicate=%t, want %t", attempt+1, duplicate, want)
				}
			}
			msg, err := js.GetLastMsg(Stream, topic)
			if err != nil {
				t.Fatalf("the stream holds nothing on %s: %v", topic, err)
			}
			if got, want := msg.Header.Get(nats.MsgIdHdr), envelope.DedupeKey+":"+topic; got != want {
				t.Fatalf("stored MsgId = %q, want %q", got, want)
			}
			info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: topic})
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if got := info.State.Subjects[topic]; got != 1 {
				t.Fatalf("the stream holds %d messages on %s, want 1", got, topic)
			}
		})
	}
}

func TestAClientFollowsASubjectANewerBuildAddsWhileItRuns(t *testing.T) {
	t.Parallel()
	const topic = "notifications.x.y"
	for _, tc := range []struct {
		name    string
		connect func(urls []string, options ...ConnectOption) (*Client, error)
	}{
		{"an owning client", ConnectOwningStream},
		{"a client that owns no stream", Connect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			js := rawJetStream(t, uri)
			current := *streamCfg
			current.Replicas = 1
			current.Metadata = map[string]string{generationKey: "1"}
			if _, err := js.AddStream(&current); err != nil {
				t.Fatalf("create the stream: %v", err)
			}
			client, err := tc.connect([]string{uri}, WithStreamSubjectsRefresh(50*time.Millisecond))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if !client.UsesCoreTransport(topic) {
				t.Fatalf("%s takes JetStream before any stream captures it", topic)
			}

			addNewerSubject(t, js)
			testwait.Until(t, "the client to send "+topic+" through JetStream once the stream captured it (the last read is whether it still sent it over core NATS)", func() (bool, bool) {
				core := client.UsesCoreTransport(topic)
				return core, !core
			})
			envelope := contracts.Envelope{
				EventID:        "evt-followed-subject",
				Source:         "dispatch",
				Topic:          topic,
				DedupeKey:      "dispatch.followed-subject.1",
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "a topic under a subject added while the client ran",
				TraceID:        "trace-followed-subject",
			}
			for attempt, want := range []bool{false, true} {
				duplicate, err := client.PublishReportingDuplicate(envelope)
				if err != nil {
					t.Fatalf("publish %d: %v", attempt+1, err)
				}
				if duplicate != want {
					t.Fatalf("publish %d reported duplicate=%t, want %t", attempt+1, duplicate, want)
				}
			}
		})
	}
}

func TestABackgroundClientReadsTheDeployedSubjectsAtItsFirstConnection(t *testing.T) {
	t.Parallel()
	const topic = "notifications.x.y"
	for _, tc := range []struct {
		name    string
		connect func(urls []string, options ...ConnectOption) (*Client, error)
	}{
		{"an owning client", ConnectOwningStream},
		{"a client that owns no stream", Connect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			js := rawJetStream(t, uri)
			newer := *streamCfg
			newer.Replicas = 1
			newer.Subjects = append(slices.Clone(streamCarriedSubjects), "notifications.x.>")
			newer.Metadata = map[string]string{generationKey: "2"}
			if _, err := js.AddStream(&newer); err != nil {
				t.Fatalf("the newer build creates the stream: %v", err)
			}
			srv.Stop(t)

			client, err := tc.connect([]string{uri}, WithConnectInBackground(), WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect while the server is down: %v", err)
			}
			t.Cleanup(client.Close)
			if !client.UsesCoreTransport(topic) {
				t.Fatalf("%s takes JetStream before the client has read any stream", topic)
			}

			srv.Start(t)
			testwait.Until(t, "the client to send "+topic+" through JetStream once the server came up (the last read is whether it still sent it over core NATS)", func() (bool, bool) {
				core := client.UsesCoreTransport(topic)
				return core, !core
			})
		})
	}
}
