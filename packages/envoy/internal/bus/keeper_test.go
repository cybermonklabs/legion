package bus

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

const (
	testKeepInterval = 250 * time.Millisecond
	keeperByteLimit  = 2_000_000
)

type infoRead struct {
	info *nats.StreamInfo
	err  error
}

func (r infoRead) String() string { return fmt.Sprintf("%+v (%v)", r.info, r.err) }

func readOf(js nats.JetStreamContext, stream string) infoRead {
	info, err := js.StreamInfo(stream)
	return infoRead{info: info, err: err}
}

func awaitKept(t *testing.T, js nats.JetStreamContext, stream, what string, kept func(*nats.StreamInfo) bool) *nats.StreamInfo {
	t.Helper()
	return testwait.Until(t, stream+": "+what+" kept", func() (infoRead, bool) {
		read := readOf(js, stream)
		return read, read.err == nil && kept(read.info)
	}).info
}

func answeredRead(t *testing.T, js nats.JetStreamContext, stream string) infoRead {
	t.Helper()
	return testwait.Until(t, "an answered read of "+stream, func() (infoRead, bool) {
		read := readOf(js, stream)
		return read, !unanswered(read.err)
	})
}

func readStream(t *testing.T, js nats.JetStreamContext, stream string) *nats.StreamInfo {
	t.Helper()
	read := answeredRead(t, js, stream)
	if read.err != nil {
		t.Fatalf("read %s: %v", stream, read.err)
	}
	return read.info
}

func closeClient(t testing.TB, client *Client) {
	t.Helper()
	const what = "the NATS client to close and its stream keeper to end"
	if !t.Failed() {
		testwait.Returns(t, what, client.Close)
		return
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		client.Close()
	}()
	select {
	case <-closed:
	case <-time.After(testwait.CleanupShare()):
		select {
		case <-closed:
		default:
			t.Errorf("gave up waiting for %s within %s, once the test had failed", what, testwait.CleanupShare())
		}
	}
}

func keptAtSettings(id string) func(*nats.StreamInfo) bool {
	return func(info *nats.StreamInfo) bool {
		got := info.Config.Metadata[StreamIDMetadataKey]
		return info.Config.Replicas == 3 && info.Config.MaxBytes == keeperByteLimit && got != "" && (id == "" || got == id)
	}
}

func awaitRestoredLog(t *testing.T, logs *capturedLogs, wants ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the keeper's lines to restore %q", wants), func() (string, bool) {
		logged := restoredLog(t, logs)
		return logged, !slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(logged, want) })
	})
}

func restoredLog(t *testing.T, logs *capturedLogs) string {
	t.Helper()
	var fields []string
	for _, record := range logs.recordsWithMsg(t, "envoy nats keeper restored the stream") {
		if record["level"] != "WARN" || record["stream"] != Stream {
			t.Fatalf("keeper record = %v, want a WARN naming %s", record, Stream)
		}
		fields = append(fields, fmt.Sprint(record["restored"]))
	}
	return strings.Join(fields, ", ")
}

func TestTheKeeperEndsTheMixedSettingsRaceAtThreeCopiesTheByteLimitAndTheID(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	logs := captureLogs()
	const id = "deployed-id"
	deployed := *streamCfg
	deployed.Subjects = slices.Clone(streamCarriedSubjects[:len(streamCarriedSubjects)-1])
	deployed.Replicas = 1
	deployed.Metadata = map[string]string{StreamIDMetadataKey: id}
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("deploy the R1 stream with the old subjects: %v", err)
	}

	defaults := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	type settingStart struct {
		client *Client
		err    error
		left   infoRead
	}
	hookBegan := make(chan struct{})
	setting := make(chan settingStart, 1)
	defaultStart := &interleavedJetStream{JetStreamContext: js, beforeUpdate: func() {
		close(hookBegan)
		var started settingStart
		started.client, started.err = ConnectOwningStream(cluster.URLs(), WithReplicas(3), WithStreamMaxBytes(keeperByteLimit), WithKeepInterval(testKeepInterval), WithLogger(logs.logger))
		if started.err == nil {
			started.left = readOf(js, Stream)
		}
		setting <- started
	}}
	_, err := ensureStreamWithConfig(t.Context(), logs.logger, plainCalls{defaultStart}, heldNoConsumer, &defaults, capsAnUnsetStream, atStart)
	var settingClient *Client
	select {
	case <-hookBegan:
		started := testwait.Receive(t, "the setting program's start, made inside the default program's update, to return", setting)
		if settingClient = started.client; settingClient != nil {
			t.Cleanup(func() { closeClient(t, settingClient) })
		}
		if started.err != nil {
			t.Fatalf("the setting program's start: %v", started.err)
		}
		if started.left.err != nil || !keptAtSettings(id)(started.left.info) {
			t.Fatalf("the setting program's start left the stream at %v, want three copies, the byte limit and the id", started.left)
		}
	default:
	}
	if err != nil {
		t.Fatalf("the default program's start: %v", err)
	}
	if n := defaultStart.updates.Load(); n != 1 {
		t.Fatalf("the default program's start sent %d stream updates, want its one stale write", n)
	}

	awaitKept(t, js, Stream, "three copies, the byte limit and the id", keptAtSettings(id))
	if stale := *defaultStart.updateErr.Load(); stale != nil {
		if !unanswered(stale) {
			t.Fatalf("the default program's stale write: %v", stale)
		}
		t.Logf("the server left the stale write unanswered (%v): checking the end state only", stale)
		keeperPasses(t, []*Client{settingClient}, 4)
		awaitKept(t, js, Stream, "three copies, the byte limit and the id", keptAtSettings(id))
		return
	}
	awaitRestoredLog(t, logs, "replicas 1 -> 3", fmt.Sprintf("max_bytes -1 -> %d", keeperByteLimit))
}

func TestEachReleasesKeeperAddsBackItsOwnSubjectAConcurrentWriteTookAway(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	const added = "notifications.newer.>"
	limited := parseConnectOptions([]ConnectOption{WithStreamMaxBytes(keeperByteLimit)}).streamConfig()
	newer := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	newer.Subjects = append(slices.Clone(streamCarriedSubjects), added)
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, pages, &limited, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the limited program's start: %v", err)
	}
	lowered := deployedStream(t, js).Config
	lowered.MaxBytes = -1
	testnats.UpdateStream(t, js, lowered)

	type newerStarted struct {
		err  error
		left []string
	}
	hookBegan := make(chan struct{})
	newerStart := make(chan newerStarted, 1)
	keeper := &interleavedJetStream{JetStreamContext: js, beforeUpdate: func() {
		close(hookBegan)
		var started newerStarted
		if _, started.err = ensureStreamWithConfig(t.Context(), slog.Default(), js, pages, &newer, capsAnUnsetStream, atStart); started.err == nil {
			var info *nats.StreamInfo
			if info, started.err = js.StreamInfo(Stream); started.err == nil {
				started.left = info.Config.Subjects
			}
		}
		newerStart <- started
	}}
	restored, err := keepStream(t.Context(), slog.Default(), plainCalls{keeper}, &limited, capsAnUnsetStream)
	select {
	case <-hookBegan:
		got := testwait.Receive(t, "the newer release's start, made inside the keeper's update, to return", newerStart)
		if got.err != nil {
			t.Fatalf("the newer release's start: %v", got.err)
		}
		if !slices.Contains(got.left, added) {
			t.Fatalf("the newer release's start left the subjects %v, want %s among them", got.left, added)
		}
	default:
	}
	if want := []string{fmt.Sprintf("max_bytes -1 -> %d", keeperByteLimit)}; err != nil || !slices.Equal(restored, want) {
		t.Fatalf("the limited program's keeper restored %v (%v), want %v", restored, err, want)
	}
	if subjects := deployedStream(t, js).Config.Subjects; slices.Contains(subjects, added) {
		t.Fatalf("subjects %v still hold %s: the keeper's write did not land after the newer start's", subjects, added)
	}

	restored, err = keepStream(t.Context(), slog.Default(), js, &newer, capsAnUnsetStream)
	if want := []string{"subjects added " + added}; err != nil || !slices.Equal(restored, want) {
		t.Fatalf("the newer release's keeper restored %v (%v), want %v", restored, err, want)
	}
	if restored, err := keepStream(t.Context(), slog.Default(), js, &limited, capsAnUnsetStream); err != nil || len(restored) != 0 {
		t.Fatalf("the limited program's next pass restored %v (%v), want nothing", restored, err)
	}
	info := deployedStream(t, js)
	if want := newer.Subjects; !slices.Equal(info.Config.Subjects, want) || info.Config.MaxBytes != keeperByteLimit {
		t.Fatalf("stream subjects %v, byte limit %d; want %v, %d", info.Config.Subjects, info.Config.MaxBytes, want, keeperByteLimit)
	}
}

func TestTheKeeperNeverPutsBackARoleLaneAStartMovedOffTheStream(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	roleLane := contracts.RoleTopicPrefix + ">"
	legacy := *streamCfg
	legacy.Subjects = append(slices.Clone(streamCarriedSubjects), roleLane)
	legacy.Metadata = map[string]string{StreamIDMetadataKey: "legacy-id"}
	if _, err := js.AddStream(&legacy); err != nil {
		t.Fatalf("deploy the stream with the role lanes: %v", err)
	}
	limited := parseConnectOptions([]ConnectOption{WithStreamMaxBytes(keeperByteLimit)}).streamConfig()
	defaults := parseConnectOptions([]ConnectOption(nil)).streamConfig()

	stale := deployedStream(t, js)
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, pages, &defaults, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the start that moves the role lanes off: %v", err)
	}
	keeper := &interleavedJetStream{JetStreamContext: js, firstRead: stale}
	restored, err := keepStream(t.Context(), slog.Default(), plainCalls{keeper}, &limited, capsAnUnsetStream)
	if err == nil || !strings.Contains(err.Error(), roleLane) || len(restored) != 0 {
		t.Fatalf("the keeper's pass on the stream it read with the role lanes = %v (%v), want an error naming %s", restored, err, roleLane)
	}
	if n := keeper.updates.Load(); n != 0 {
		t.Fatalf("the keeper sent %d stream updates, want none", n)
	}
	if subjects := deployedStream(t, js).Config.Subjects; streamCapturesRoleLanes(subjects) {
		t.Fatalf("subjects %v capture the role lanes after the start moved them off", subjects)
	}

	restored, err = keepStream(t.Context(), slog.Default(), js, &limited, capsAnUnsetStream)
	if want := []string{fmt.Sprintf("max_bytes -1 -> %d", keeperByteLimit)}; err != nil || !slices.Equal(restored, want) {
		t.Fatalf("the keeper's next pass restored %v (%v), want %v", restored, err, want)
	}
	if subjects := deployedStream(t, js).Config.Subjects; !slices.Equal(subjects, streamCarriedSubjects) {
		t.Fatalf("subjects %v after the keeper's pass, want %v", subjects, streamCarriedSubjects)
	}
}

func TestTheKeepersSubjectsAddOnlyItsOwnThatOverlapNothingDeployed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		deployed, own []string
		want          []string
	}{
		{"a missing subject", []string{"notifications.agent.>"}, []string{"notifications.agent.>", "notifications.slack.>"}, []string{"notifications.agent.>", "notifications.slack.>"}},
		{"a foreign subject", []string{"notifications.agent.>", "notifications.retired.>"}, []string{"notifications.agent.>"}, []string{"notifications.agent.>", "notifications.retired.>"}},
		{"a narrowed own subject", []string{"notifications.github.>"}, []string{"notifications.github.pr.>"}, []string{"notifications.github.>"}},
		{"a widened own subject", []string{"notifications.github.pr.>"}, []string{"notifications.github.>"}, []string{"notifications.github.pr.>"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := keptSubjects(tc.deployed, tc.own); !slices.Equal(got, tc.want) {
				t.Fatalf("keptSubjects(%v, %v) = %v, want %v", tc.deployed, tc.own, got, tc.want)
			}
		})
	}
}

func TestTwoKeepersWithDifferentSubjectListsNeverSwitchTheStream(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	alpha := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	alpha.Subjects = append(slices.Clone(streamCarriedSubjects), "notifications.alpha.>")
	beta := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	beta.Subjects = append(slices.Clone(streamCarriedSubjects), "notifications.beta.>")
	beta.Subjects[slices.Index(beta.Subjects, "notifications.github.>")] = "notifications.github.pr.>"
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, pages, &alpha, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the alpha release's start: %v", err)
	}

	restored, err := keepStream(t.Context(), slog.Default(), js, &beta, capsAnUnsetStream)
	if want := []string{"subjects added notifications.beta.>"}; err != nil || !slices.Equal(restored, want) {
		t.Fatalf("the beta release's keeper restored %v (%v), want %v", restored, err, want)
	}
	counting := &countingJetStream{JetStreamContext: js}
	for range 3 {
		for _, cfg := range []*nats.StreamConfig{&alpha, &beta} {
			if restored, err := keepStream(t.Context(), slog.Default(), plainCalls{counting}, cfg, capsAnUnsetStream); err != nil || len(restored) != 0 {
				t.Fatalf("a keeper pass with subjects %v restored %v (%v), want nothing", cfg.Subjects, restored, err)
			}
		}
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("the keepers wrote %v, want nothing", writes)
	}
	if want, subjects := append(slices.Clone(alpha.Subjects), "notifications.beta.>"), deployedStream(t, js).Config.Subjects; !slices.Equal(subjects, want) {
		t.Fatalf("subjects %v, want %v", subjects, want)
	}
}

func TestTheKeeperRestoresWhatAnOperatorTookAwayAndKeepsAForeignSubject(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	logs := captureLogs()
	keeper := startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(keeperByteLimit), WithKeepInterval(testKeepInterval), WithLogger(logs.logger), heldKeeperStepGuard(t))
	info := testnats.AwaitSettledStream(t, js, Stream)
	const removed = "notifications.legion.>"

	lowered := info.Config
	lowered.Replicas = 1
	lowered.MaxBytes = -1
	lowered.Metadata = maps.Clone(info.Config.Metadata)
	delete(lowered.Metadata, StreamIDMetadataKey)
	lowered.Subjects = append(slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool { return subject == removed }), "operations.foreign.>")
	lowered.MaxAge = info.Config.MaxAge + time.Hour
	lowered.Discard = nats.DiscardOld
	open := holdKeeperUpdates(t, keeper)
	testnats.UpdateStream(t, js, lowered)
	open()

	restored := awaitKept(t, js, Stream, "three copies, the byte limit and an id", keptAtSettings(""))
	if want := append(slices.Clone(lowered.Subjects), removed); !slices.Equal(restored.Config.Subjects, want) {
		t.Fatalf("subjects after the keeper's restore = %v, want %v", restored.Config.Subjects, want)
	}
	if restored.Config.MaxAge != streamCfg.MaxAge || restored.Config.Discard != nats.DiscardNew {
		t.Fatalf("age %s, discard %s after the keeper's restore; want %s, %s", restored.Config.MaxAge, restored.Config.Discard, streamCfg.MaxAge, nats.DiscardNew)
	}
	id := restored.Config.Metadata[StreamIDMetadataKey]
	if want := deployedStreamID(restored.Created); id != want {
		t.Fatalf("restored id = %q, want the derived %q", id, want)
	}
	heldFor(t, []*Client{keeper}, js, Stream, "the restored configuration", 4, func(info *nats.StreamInfo) bool {
		return reflect.DeepEqual(info.Config, restored.Config)
	})

	logged := restoredLog(t, logs)
	for _, want := range []string{
		"replicas 1 -> 3",
		fmt.Sprintf("max_bytes -1 -> %d", keeperByteLimit),
		fmt.Sprintf("max_age %s -> %s", lowered.MaxAge, streamCfg.MaxAge),
		"discard DiscardOld -> DiscardNew",
		StreamIDMetadataKey + " added as " + id,
		"subjects added " + removed,
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("the keeper's lines restored %q, want %q among them", logged, want)
		}
	}
}

func TestTheKeeperKeepsAnOperatorsRaiseOfTheByteLimitAndRaisesALowerOne(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	logs := captureLogs()
	settings := []ConnectOption{WithReplicas(3), WithStreamMaxBytes(keeperByteLimit), WithKeepInterval(testKeepInterval), WithLogger(logs.logger), heldKeeperStepGuard(t)}
	first := startOnCluster(t, cluster, settings...)
	info := testnats.AwaitSettledStream(t, js, Stream)

	raise := info.Config
	raise.MaxBytes = 4 * keeperByteLimit
	testnats.UpdateStream(t, js, raise)
	raised := testnats.AwaitSettledStream(t, js, Stream).Config
	if raised.MaxBytes != raise.MaxBytes {
		t.Fatalf("stream byte limit = %d after the operator's raise, want %d", raised.MaxBytes, raise.MaxBytes)
	}
	unchanged := func(info *nats.StreamInfo) bool { return reflect.DeepEqual(info.Config, raised) }
	heldFor(t, []*Client{first}, js, Stream, "the operator's raise", 6, unchanged)

	counting := &countingJetStream{JetStreamContext: js}
	cfg := parseConnectOptions(settings).streamConfig()
	if _, err := ensureStreamWithConfig(t.Context(), logs.logger, plainCalls{counting}, heldNoConsumer, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("start with the old limit: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a start with the old limit wrote %v, want nothing", writes)
	}
	second := startOnCluster(t, cluster, settings...)
	heldFor(t, []*Client{first, second}, js, Stream, "the operator's raise", 6, unchanged)
	if logged := restoredLog(t, logs); logged != "" {
		t.Fatalf("the keepers restored %q over the operator's raise, want nothing", logged)
	}

	lower := raised
	lower.MaxBytes = keeperByteLimit / 2
	open := holdKeeperUpdates(t, first, second)
	testnats.UpdateStream(t, js, lower)
	open()
	awaitKept(t, js, Stream, "the byte limit", func(info *nats.StreamInfo) bool { return info.Config.MaxBytes == keeperByteLimit })
	awaitRestoredLog(t, logs, fmt.Sprintf("max_bytes %d -> %d", lower.MaxBytes, keeperByteLimit))
}

func TestTheKeeperRaisesTheBucketsItsProgramNamesBackToTheirCopies(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	logs := captureLogs()
	const listed, unlisted, missing = "envoy_keeper_listed", "envoy_keeper_unlisted", "envoy_keeper_missing"

	watcher := testnats.Connect(t, cluster.URL())
	t.Cleanup(watcher.Close)
	var missingRequests atomic.Int32
	for _, subject := range []string{"$JS.API.STREAM.UPDATE.KV_" + missing, "$JS.API.STREAM.CREATE.KV_" + missing} {
		if _, err := watcher.Subscribe(subject, func(*nats.Msg) { missingRequests.Add(1) }); err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
	}
	const marker = "envoy.keeper.test.missing-bucket-marker"
	markers := make(chan *nats.Msg, 1)
	if _, err := watcher.ChanSubscribe(marker, markers); err != nil {
		t.Fatalf("watch the marker: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch: %v", err)
	}
	cluster.AwaitInterest(t, marker)

	client := startOnCluster(t, cluster, WithReplicas(3), WithKeptBuckets(listed, missing), WithKeepInterval(testKeepInterval), WithLogger(logs.logger), heldKeeperStepGuard(t))
	opened := client.JS()
	open := holdKeeperUpdates(t, client)
	before := map[string]nats.StreamConfig{}
	for _, bucket := range []string{listed, unlisted} {
		if _, err := EnsureKeyValue(t.Context(), client.Conn, opened, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5, TTL: time.Hour}); err != nil {
			t.Fatalf("open %s at three copies: %v", bucket, err)
		}
		stream := "KV_" + bucket
		info := testnats.AwaitSettledStream(t, js, stream)
		before[bucket] = info.Config
		lowered := info.Config
		lowered.Replicas = 1
		testnats.UpdateStream(t, js, lowered)
		open()
	}

	raised := awaitKept(t, js, "KV_"+listed, "three copies", func(info *nats.StreamInfo) bool { return info.Config.Replicas == 3 })
	if !reflect.DeepEqual(raised.Config, before[listed]) {
		t.Fatalf("raised %s = %+v, want it as it was before it was lowered, %+v", listed, raised.Config, before[listed])
	}
	heldFor(t, []*Client{client}, js, "KV_"+unlisted, "one copy", 4, func(info *nats.StreamInfo) bool { return info.Config.Replicas == 1 })

	if read := answeredRead(t, js, "KV_"+missing); !errors.Is(read.err, nats.ErrStreamNotFound) {
		t.Fatalf("read KV_%s = %v, want it still missing", missing, read)
	}
	if err := client.Connection().Publish(marker, nil); err != nil {
		t.Fatalf("send the marker: %v", err)
	}
	testwait.Receive(t, "the marker the keeper's connection sent after its passes", markers)
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch: %v", err)
	}
	done := make(chan struct{})
	if err := watcher.Barrier(func() { close(done) }); err != nil {
		t.Fatalf("queue the missing bucket observation barrier: %v", err)
	}
	testwait.Receive(t, "queued missing bucket observations to finish", done)
	if n := missingRequests.Load(); n != 0 {
		t.Fatalf("the keeper sent %d create or update requests for the missing bucket, want none", n)
	}
	if failures := logs.recordsWithMsg(t, "envoy nats keeper could not raise a bucket"); len(failures) != 0 {
		t.Fatalf("the keeper logged failed raises %v, want none", failures)
	}
	raises := map[string]any{}
	for _, record := range logs.recordsWithMsg(t, "envoy nats keeper raised a bucket") {
		raises[fmt.Sprint(record["bucket"])] = record["replicas"]
	}
	if want := map[string]any{listed: "1 -> 3"}; !reflect.DeepEqual(raises, want) {
		t.Fatalf("the keeper's raises logged %v, want %v", raises, want)
	}
}

// A bucket a program adds once it has opened it (KeepBucket) is raised by the keeper from its
// next pass on, as one named at the connect is (WithKeptBuckets): the listener names its state
// bucket there, since a pod whose NATS user lacks the grant for it opens none and must not have
// the keeper refused on it every period. Until it is added the keeper leaves it alone.
func TestTheKeeperRaisesABucketItsProgramAddsAfterTheStart(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	const added = "envoy_keeper_added"
	client := startOnCluster(t, cluster, WithReplicas(3), WithKeepInterval(testKeepInterval))
	if _, err := EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: added, Storage: nats.FileStorage, Replicas: 3, History: 5, TTL: time.Hour}); err != nil {
		t.Fatalf("open %s at three copies: %v", added, err)
	}
	stream := "KV_" + added
	info := testnats.AwaitSettledStream(t, js, stream)
	lowered := info.Config
	lowered.Replicas = 1
	testnats.UpdateStream(t, js, lowered)
	heldFor(t, []*Client{client}, js, stream, "one copy", 4, func(info *nats.StreamInfo) bool { return info.Config.Replicas == 1 })

	client.KeepBucket(added)
	awaitKept(t, js, stream, "three copies", func(info *nats.StreamInfo) bool { return info.Config.Replicas == 3 })
}

func TestAKeeperWithTheDefaultSettingsSendsNoUpdate(t *testing.T) {
	t.Parallel()
	const marker = "envoy.keeper.test.marker"
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(keeperByteLimit))
	testnats.AwaitSettledStream(t, js, Stream)

	watcher := testnats.Connect(t, cluster.URL())
	t.Cleanup(watcher.Close)
	updates, err := watcher.SubscribeSync("$JS.API.STREAM.UPDATE.>")
	if err != nil {
		t.Fatalf("watch stream updates: %v", err)
	}
	markers := make(chan *nats.Msg, 1)
	if _, err := watcher.ChanSubscribe(marker, markers); err != nil {
		t.Fatalf("watch the marker: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch: %v", err)
	}
	cluster.AwaitInterest(t, marker)
	sent := func() int {
		n, _, err := updates.Pending()
		if err != nil {
			t.Fatalf("read the watch's count: %v", err)
		}
		return n
	}

	client := startOnCluster(t, cluster, WithKeptBuckets("envoy_keeper_default"), WithKeepInterval(testKeepInterval))
	if _, err := EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: "envoy_keeper_default", Storage: nats.FileStorage}); err != nil {
		t.Fatalf("open a bucket at the default copies: %v", err)
	}
	keeperPasses(t, []*Client{client}, 6)
	if err := client.Connection().Publish(marker, nil); err != nil {
		t.Fatalf("send the marker: %v", err)
	}
	testwait.Receive(t, "the marker the keeper's connection sent after its passes", markers)
	if n := sent(); n != 0 {
		t.Fatalf("the default program sent %d stream updates, want none", n)
	}

	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	testnats.UpdateStream(t, js, info.Config)
	testwait.Until(t, "the watch to see the update sent to the stream", func() (int, bool) {
		n := sent()
		return n, n > 0
	})
}

func TestStoppingTheClientStopsItsKeeper(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		stop func(*Client)
	}{
		{name: "close", stop: (*Client).Close},
		{name: "drain", stop: func(client *Client) { _ = client.Drain(5 * time.Second) }},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			cluster, js := startClusterJetStream(t)
			logs := captureLogs()
			client := startOnCluster(t, cluster, WithReplicas(3), WithKeepInterval(testKeepInterval), WithLogger(logs.logger))
			info := testnats.AwaitSettledStream(t, js, Stream)

			entered := make(chan struct{})
			client.mu.Lock()
			conn := client.Conn
			closed := conn.StatusChanged(nats.CLOSED)
			t.Cleanup(func() { conn.RemoveStatusListener(closed) })
			client.js = plainCalls{&interleavedJetStream{JetStreamContext: client.js, beforeUpdate: func() {
				close(entered)
				<-closed
			}}}
			client.mu.Unlock()
			keeperPasses(t, []*Client{client}, 1)
			lowered := info.Config
			lowered.Replicas = 1
			testnats.UpdateStream(t, js, lowered)
			testwait.Receive(t, "the keeper's update of the lowered stream", entered)

			stopped := make(chan struct{})
			go func() {
				stop.stop(client)
				close(stopped)
			}()
			testwait.Receive(t, stop.name+" of the client to return", stopped)
			select {
			case <-client.keeperDone:
			default:
				t.Fatalf("%s returned with the keeper still running", stop.name)
			}
			if failures := logs.recordsWithMsg(t, "envoy nats keeper could not restore the stream"); len(failures) != 0 {
				t.Fatalf("the keeper logged %v for the pass the stop interrupted, want nothing", failures)
			}
			if info := readStream(t, js, Stream); info.Config.Replicas != 1 {
				t.Fatalf("the stream after the stop = %+v, want one copy", info)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKeeperOfABackgroundClientRunsNoPassBeforeItsFirstReconcile(t *testing.T) {
	t.Parallel()
	const replaced, replacing = "notifications.github.*", "notifications.github.>"
	srv, uri := testnats.Start(t)
	deploy := testnats.Connect(t, uri)
	js, err := deploy.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	deployed := *streamCfg
	deployed.Subjects = slices.Clone(streamCarriedSubjects)
	deployed.Subjects[slices.Index(deployed.Subjects, replacing)] = replaced
	deployed.Metadata = map[string]string{StreamIDMetadataKey: "deployed-id"}
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("deploy the stream holding %s: %v", replaced, err)
	}
	deploy.Close()
	srv.Stop(t)

	logs := captureLogs()
	client, err := ConnectOwningStream([]string{uri}, WithConnectInBackground(), WithStreamMaxBytes(keeperByteLimit), WithKeepInterval(time.Millisecond), WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect owning the stream while the server is down: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	srv.Start(t)

	reader := testnats.Connect(t, uri)
	t.Cleanup(reader.Close)
	if js, err = reader.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	reconciled := func(info *nats.StreamInfo) bool {
		return slices.Contains(info.Config.Subjects, replacing) && !slices.Contains(info.Config.Subjects, replaced)
	}
	testwait.Until(t, fmt.Sprintf("the first connection's reconcile to replace %s with %s", replaced, replacing), func() (infoRead, bool) {
		read := readOf(js, Stream)
		return read, read.err == nil && reconciled(read.info)
	})
	keeperPasses(t, []*Client{client}, 100)
	if info := readStream(t, js, Stream); !reconciled(info) {
		t.Fatalf("the stream after a hundred keeper passes = %+v, want %s kept and %s gone", info, replacing, replaced)
	}
	if failures := logs.recordsWithMsg(t, "envoy nats keeper could not restore the stream"); len(failures) != 0 {
		t.Fatalf("the keeper logged %v, want no pass before the reconcile", failures)
	}
}

func TestStoppingABackgroundClientBeforeItsFirstConnectionStartsNoKeeper(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		stop func(*Client)
	}{
		{name: "close", stop: (*Client).Close},
		{name: "drain", stop: func(client *Client) { _ = client.Drain(5 * time.Second) }},
	} {
		t.Run(stop.name, func(t *testing.T) {
			uri, dials := dialsCounted(t)
			client, err := ConnectOwningStream([]string{uri}, WithConnectInBackground(), WithKeepInterval(time.Millisecond))
			if err != nil {
				t.Fatalf("connect owning the stream while no server answers: %v", err)
			}
			testwait.Until(t, "the background client's dial loop to dial again after its first dial", func() (string, bool) {
				n := dials.Load()
				return fmt.Sprintf("%d dials", n), n >= 2
			})
			stopped := make(chan struct{})
			go func() {
				stop.stop(client)
				close(stopped)
			}()
			testwait.Receive(t, stop.name+" of a client that never connected to return", stopped)
			client.mu.Lock()
			started := client.keeperDone != nil
			client.mu.Unlock()
			if started {
				t.Fatalf("a client that never reconciled the stream started a keeper")
			}
		})
	}
}

func dialsCounted(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the client's dials: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var dials atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = conn.Close()
		}
	}()
	return "nats://" + listener.Addr().String(), &dials
}
