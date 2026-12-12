package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// generationKey is the stream metadata key that holds the generation of the stream's settings, as
// a stream a newer build made carries it.
const generationKey = "dispatch.stream-generation"

// testStreamConfig is the notification stream as this build compiles its subjects, age, duplicate
// window and discard, with no limits: the stream a test makes itself to play a deployed one.
func testStreamConfig() nats.StreamConfig {
	return nats.StreamConfig{
		Name:       Stream,
		Subjects:   slices.Clone(streamCarriedSubjects),
		Retention:  nats.LimitsPolicy,
		MaxAge:     streamDuplicateWindow,
		Duplicates: streamDuplicateWindow,
		Discard:    nats.DiscardNew,
		Storage:    nats.FileStorage,
	}
}

// rawJetStream is a JetStream context on a plain connection to url, which ensures nothing: the
// test plays another build's process with it. Its requests have no span of their own, since an
// answer can come late on a loaded machine with nothing wrong: they end at the test binary's
// deadline (testnats.MaxWait).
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

// A topic only a newer build's subjects capture (notifications.x.>, which this build does not
// compile) is published through JetStream with its MsgId once the deployed stream captures it, by
// a client: the stream keeps one copy and reports the repeat a duplicate.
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
		{"a client that owns no stream", Connect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			js := rawJetStream(t, uri)
			newer := testStreamConfig()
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

// A client follows a subject a newer build adds while the client runs: it reads the deployed
// subjects again every streamSubjectsRefresh, and then publishes
// a topic under the new subject through JetStream with its MsgId.
func TestAClientFollowsASubjectANewerBuildAddsWhileItRuns(t *testing.T) {
	t.Parallel()
	const topic = "notifications.x.y"
	for _, tc := range []struct {
		name    string
		connect func(urls []string, options ...ConnectOption) (*Client, error)
	}{
		{"a client that owns no stream", Connect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			js := rawJetStream(t, uri)
			current := testStreamConfig()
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

// A client that connects in the background (WithConnectInBackground) while its server is down
// reads the deployed stream's subjects at its first connection, as a client that waits reads them
// at connect, through its read. A
// topic under a subject only a newer build added then takes JetStream at once, without waiting a
// streamSubjectsRefresh.
func TestABackgroundClientReadsTheDeployedSubjectsAtItsFirstConnection(t *testing.T) {
	t.Parallel()
	const topic = "notifications.x.y"
	for _, tc := range []struct {
		name    string
		connect func(urls []string, options ...ConnectOption) (*Client, error)
	}{
		{"a client that owns no stream", Connect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			js := rawJetStream(t, uri)
			newer := testStreamConfig()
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
