package bus

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// generationKey is the stream metadata key that holds the generation of the stream's settings,
// spelled out rather than read from streamGenerationKey: every build reads the one key, so a build
// that renamed it would not see the generation another build stamped.
const generationKey = "dispatch.stream-generation"

// rawJetStream is a JetStream context on a plain connection to url, which ensures nothing, for a
// row that needs each of its requests answered: one that plays another build's process with it,
// sets up or reads a stream through it, or hands it to the code under test. Explicit native options
// must preserve other callers' connection defaults and this fixture's JetStream readiness guarantee.
// testnats.MaxWait samples its duration when this context is constructed; each request reuses it, not an
// absolute give-up time. With a test deadline, a later request can therefore wait past the shared
// give-up. A fixed wait, nats.go's own 5 s or testnats.Cluster.JetStream's 10 s, is a margin a
// loaded runner can pass, so it could fail a correct row on an answer that merely arrived late.
func rawJetStream(t *testing.T, url string, options ...nats.Option) nats.JetStreamContext {
	t.Helper()
	var conn *nats.Conn
	if len(options) == 0 {
		conn = testnats.Connect(t, url)
	} else {
		var err error
		conn, err = testnats.AwaitConnectSeed(t, url, "", options...)
		if err != nil {
			t.Fatalf("connect the raw JetStream client: %v", err)
		}
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if len(options) > 0 {
		testwait.Until(t, "JetStream to answer an account read", func() (error, bool) {
			_, err := js.AccountInfo()
			return err, err == nil
		})
	}
	return js
}

// A stream whose settings a newer build stamped keeps every one of them when a client of this
// build starts, whether it names a replica count (the listener) or not (Dispatch): the older build
// does not revert what the newer one set.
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
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, Stream)
	for _, tc := range []struct {
		name    string
		options []ConnectOption
	}{
		{"a client that names its replicas", []ConnectOption{WithReplicas(1)}},
		{"a client that names none", []ConnectOption{WithName("dispatch")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := ConnectOwningStream(urls, answered(t, tc.options...)...)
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

// The resume lane generation 3 added to the stream's subjects survives the build of the
// generation before it, which compiles that generation's subjects and carries no such lane
// (streamGenerations): this build creates the stream, stamped with its own generation and
// carrying the lane, and the older build's start and its keeper, played here with the pinned
// settings of the generation before this one, leave every subject as they found it.
//
// Playing the older build with this binary is stricter than that build is: the real one stops at
// the generation arm of its start and of its keeper, since the stream is stamped above its own
// generation, while this binary, whose generation the stream carries, runs the reconciliation
// underneath. So the lane survives both keep rules, the generation arm the older build stops at
// (ensureStreamWithConfig, keepStream) and the reconciliation it would reach without that arm,
// which keeps a deployed subject overlapping none of its own (reconcileSubjects) and removes
// none in the keeper (keptSubjects).
func TestTheResumeLaneSurvivesTheBuildOfTheGenerationBefore(t *testing.T) {
	t.Parallel()
	resumeLane := SessionResumeSubjectPrefix + ">"
	// Generation 2, named rather than derived from streamConfigGeneration: generation 3 is the
	// one that added this lane, so the build without it is that row whatever the next bump does.
	row, ok := streamGenerations[2]
	if !ok {
		t.Fatal("generation 2 has no pinned row to play the build before the resume lane with")
	}
	if slices.Contains(row.subjects, resumeLane) {
		t.Fatalf("generation %d already carries %s, so it plays no build without the lane", streamConfigGeneration-1, resumeLane)
	}
	older := *streamCfg
	older.Subjects, older.MaxAge, older.Duplicates = row.subjects, row.maxAge, row.duplicates

	uri := testnats.URL(t)
	js := rawJetStream(t, uri)
	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("this build connects: %v", err)
	}
	t.Cleanup(client.Close)
	stamped := deployedStream(t, js).Config
	if got, want := stamped.Metadata[generationKey], strconv.Itoa(streamConfigGeneration); got != want {
		t.Fatalf("stream generation = %q, want this build's %s", got, want)
	}
	if !slices.Contains(stamped.Subjects, resumeLane) {
		t.Fatalf("stream subjects = %v, want this build's stream to carry %s", stamped.Subjects, resumeLane)
	}

	ctx := answeredStart(t, testwait.Context(t))
	subjects, err := ensureStreamWithConfig(ctx, slog.Default(), js, &older, capsAnUnsetStream, atStart)
	if err != nil {
		t.Fatalf("the build before this one starts: %v", err)
	}
	if !slices.Contains(subjects, resumeLane) {
		t.Fatalf("the start of the build before this one leaves subjects %v, want %s among them", subjects, resumeLane)
	}
	if _, err := keepStream(ctx, slog.Default(), js, &older, capsAnUnsetStream); err != nil {
		t.Fatalf("the keeper of the build before this one: %v", err)
	}
	if got := deployedStream(t, js).Config.Subjects; !slices.Equal(got, stamped.Subjects) {
		t.Fatalf("stream subjects = %v after the build before this one started and kept the stream, want %v as it found them", got, stamped.Subjects)
	}
}

// A stream without a generation (a build before generations) or with an older one is reconciled
// and stamped with this build's generation.
func TestAnOwningClientStampsItsGenerationOnAnUnstampedStream(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	js := rawJetStream(t, uri)
	unstamped := *streamCfg
	unstamped.Replicas = 1
	if _, err := js.AddStream(&unstamped); err != nil {
		t.Fatalf("the previous build creates the stream: %v", err)
	}
	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if got, want := deployedStream(t, js).Config.Metadata[generationKey], strconv.Itoa(streamConfigGeneration); got != want {
		t.Fatalf("stream generation = %q, want %s", got, want)
	}
}

// A stream deleted while an owning client runs is created again when the client reconnects, so a
// stream lost while a process runs does not stay lost until the process restarts. The client
// redials every few milliseconds (WithReconnectWait) in place of the bus's second, which no verdict
// reads: the row waits for the stream to be back, however long the redial took.
func TestAStreamDeletedWhileTheClientRunsIsRecreatedOnItsReconnect(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReconnectWait(10*time.Millisecond))...)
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
	testwait.Until(t, "the client to recreate the stream once it reconnected (the last read is the stream read's error)", func() (string, bool) {
		// Each read waits pollWait's wait, not checkerJS's own, which runs to the test's give-up.
		read, err := checkerJS.StreamInfo(Stream, pollWait(checkerJS)...)
		info = read
		return fmt.Sprint(err), err == nil
	})
	if !slices.Equal(info.Config.Subjects, streamCarriedSubjects) {
		t.Fatalf("recreated stream subjects = %v, want %v", info.Config.Subjects, streamCarriedSubjects)
	}
}

// A topic only a newer build's subjects capture (notifications.x.>, which this build does not
// compile) is published through JetStream with its MsgId once the deployed stream captures it, by
// a client that owns the stream and by one that does not: the stream keeps one copy and reports
// the repeat a duplicate.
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
			t.Parallel()
			uri := testnats.URL(t)
			js := rawJetStream(t, uri)
			newer := *streamCfg
			newer.Replicas = 1
			newer.Subjects = append(slices.Clone(streamCarriedSubjects), "notifications.x.>")
			newer.Metadata = map[string]string{generationKey: "1"}
			if _, err := js.AddStream(&newer); err != nil {
				t.Fatalf("the newer build creates the stream: %v", err)
			}
			client, err := tc.connect([]string{uri}, answered(t)...)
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
				duplicate, err := client.PublishReportingDuplicateWithin(testwait.Context(t), envelope)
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
// subjects again every streamSubjectsRefresh, whether it owns the stream or not, and then publishes
// a topic under the new subject through JetStream with its MsgId. The read's period runs on the
// refresh's clock (WithStreamSubjectsRefreshClock), which the row makes a clocktest.Fake of its
// own: once the newer build has added its subject, the row waits for the client's first period,
// streamSubjectsRefresh after it connected, to be armed on that fake, finds the topic still sent
// over core NATS, since no read comes before its period's tick, and then moves the fake to that
// period and waits for the topic to take JetStream. A read whose period ran on the wall clock
// would arm nothing on the fake, so the wait for the period fails naming it.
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
			t.Parallel()
			uri := testnats.URL(t)
			js := rawJetStream(t, uri)
			current := *streamCfg
			current.Replicas = 1
			current.Metadata = map[string]string{generationKey: "1"}
			if _, err := js.AddStream(&current); err != nil {
				t.Fatalf("create the stream: %v", err)
			}
			start := time.Now()
			refresh := clocktest.New(start)
			client, err := tc.connect([]string{uri}, answered(t, WithStreamSubjectsRefreshClock(refresh))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if !client.UsesCoreTransport(topic) {
				t.Fatalf("%s takes JetStream before any stream captures it", topic)
			}

			addNewerSubject(t, js)
			period := start.Add(streamSubjectsRefresh)
			refresh.AwaitArmedAt(t, "the client's first read of the deployed subjects since it connected", period)
			if !client.UsesCoreTransport(topic) {
				t.Fatalf("%s takes JetStream before the refresh's clock reached the client's first read of the deployed subjects", topic)
			}
			refresh.Set(period)
			testwait.Until(t, "the client to send "+topic+" through JetStream once its refresh's clock reached its read of the deployed subjects (the last read is whether it still sent it over core NATS)", func() (bool, bool) {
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
				duplicate, err := client.PublishReportingDuplicateWithin(testwait.Context(t), envelope)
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
// at connect: an owning client through its ensure of the stream, any other through its read. A
// topic under a subject only a newer build added then takes JetStream at once, without waiting a
// streamSubjectsRefresh, which the client sets to an hour so that no such read comes in the row.
// A background client dials its first connection as nats.go redials a dropped one, so the client
// redials every few milliseconds (WithReconnectWait) in place of the bus's second, which no verdict
// reads: the row waits for the topic to take JetStream, however long the dial took.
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
			t.Parallel()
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

			client, err := tc.connect([]string{uri}, answered(t, WithConnectInBackground(), WithReconnectWait(10*time.Millisecond), WithStreamSubjectsRefresh(time.Hour))...)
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
