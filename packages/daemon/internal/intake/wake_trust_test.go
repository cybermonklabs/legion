package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Scoped intake runs under each broker entry: `daemon/-/*` keeps today's grant, `daemon/-/-` narrows it to the project.
func TestWakeTrustKeepsTheSharedPathAndAppliesEachTrustedWakeOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		private       bool
	}{
		{"public", "notifications.legion.capture.wake", false},
		{"private", "private.CAPTURE.notifications.legion.capture.wake", true},
	} {
		for _, scope := range []string{"", "*", "-"} {
			name := row.name + "/unscoped"
			if scope != "" {
				name = row.name + "/scoped under daemon/-/" + scope
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				keepsTheSharedPathAndAppliesEachTrustedWakeOnce(t, row.subject, row.private, scope)
			})
		}
	}
}

func keepsTheSharedPathAndAppliesEachTrustedWakeOnce(t *testing.T, subject string, private bool, scope string) {
	ctx := testwait.Context(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	admin, js := wakeTrustIntake(t, scope, &spec)
	const streamID = "test-wake-stream"
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.>"},
		Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: streamID}})
	pool := migratedPool(t)
	base, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	base.Close()
	const shared = "legion-go-CAPTURE-wake"
	project := projectWakeName("CAPTURE", private)
	if _, err := stream.Consumer(ctx, project); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("without an activation record, project consumer lookup = %v, want not found", err)
	}
	const good = `{"kind":"agent_message","session":"real","at":1793610000000}`
	const bad = `{"kind":"agent_message","session":"forged","at":1793610000000}`
	put := func(subject, id, payload string) uint64 {
		t.Helper()
		ack, err := admin.Publish(ctx, subject, envelopeJSON(t, id, "envoy", payload))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: project, FilterSubject: subject,
		AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverAllPolicy}); err != nil {
		t.Fatal(err)
	}
	malformed, err := admin.Publish(ctx, subject, []byte("{"))
	if err != nil {
		t.Fatal(err)
	}
	boundary := put(subject, "shared-and-project", bad)
	data, err := json.Marshal(WakeTrustRecord{Project: spec.Project, Stream: notificationStream,
		StreamID: streamID, Sequence: boundary, Private: private})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spec.WakeTrustFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	active, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	var mu sync.Mutex
	var applied []string
	handle := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		wake := fact.(ListenerWake)
		mu.Lock()
		applied = append(applied, wake.Session+":"+wake.Report)
		mu.Unlock()
		return Result{}, nil
	})
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- active.Run(run, handle) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	awaitFloor := func(name string, seq uint64) {
		testwait.Eventually(t, name+" acknowledges through the expected wake", func() bool {
			consumer, err := stream.Consumer(ctx, name)
			return err == nil && consumer.CachedInfo().AckFloor.Stream >= seq
		})
	}
	awaitFloor(project, boundary)
	family := "notifications.legion.*.wake"
	if private {
		family = "private.*.notifications.legion.*.wake"
	}
	line := logLine(logs.String(), "refused a project wake outside the committed boundary",
		"consumer="+project+" subject_family="+family, fmt.Sprintf("stream_seq=%d", malformed.Sequence))
	if line == "" || strings.Contains(line, subject) {
		t.Errorf("project wake refusal must name reader %s and only family %s at sequence %d:\n%s", project, family, malformed.Sequence, logs)
	}
	put(legionWakeSubject, "shared-and-project", good)
	sharedSeq := put(legionWakeSubject, "shared-only", good)
	put(subject, "shared-and-project", good)
	trustedMalformed, err := admin.Publish(ctx, subject, []byte("{"))
	if err != nil {
		t.Fatal(err)
	}
	projectSeq := put(subject, "project-only", good)
	awaitFloor(shared, sharedSeq)
	awaitFloor(project, projectSeq)
	mu.Lock()
	slices.Sort(applied)
	if !slices.Equal(applied, []string{"real:project-only", "real:shared-and-project", "real:shared-only"}) {
		t.Errorf("applied wakes = %v, want one real wake per event and no forged wake", applied)
	}
	mu.Unlock()
	for _, check := range []struct {
		seq  uint64
		want int
	}{{malformed.Sequence, 0}, {trustedMalformed.Sequence, 1}} {
		var failures int
		if err := pool.QueryRow(ctx, `select count(*) from intake_failures where consumer = $1 and stream_seq = $2`,
			project, int64(check.seq)).Scan(&failures); err != nil || failures != check.want {
			t.Errorf("intake failures for malformed project wake at %d = %d, %v; want %d", check.seq, failures, err, check.want)
		}
	}
}

func wakeTrustIntake(t *testing.T, scope string, spec *ConsumerSpec) (admin, daemon jetstream.JetStream) {
	t.Helper()
	if scope == "" {
		js := testnats.InProcessJetStream(t)
		return js, js
	}
	spec.Scoped = true
	hub := testnatscallout.Start(t, "daemon/-/"+scope+"="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t), natsauth.ServiceTokenFileKey, t.Name(),
		nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
	if err != nil {
		t.Fatalf("connect the scoped daemon: %v\n%s", err, hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	daemon, err = jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return admin, daemon
}

func TestWakeTrustReplayRefusesOldAndUnverifiedProjectCopies(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	const streamID = "wake-replay-stream"
	const subject = "notifications.legion.capture.wake"
	const privateSubject = "private.CAPTURE.notifications.legion.capture.wake"
	const name = "legion-go-CAPTURE-wake-project"
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.legion.*.wake"}, Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: streamID}})
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = testwait.Remaining(t)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	c, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: name, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	privateCopy, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "test-private-copy", FilterSubject: privateSubject, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	deliverOn := func(c jetstream.Consumer, subject string, body []byte) (jetstream.Msg, *jetstream.MsgMetadata) {
		t.Helper()
		if _, err := js.Publish(ctx, subject, body); err != nil {
			t.Fatal(err)
		}
		message, err := c.Next(jetstream.FetchMaxWait(testwait.Remaining(t)))
		if err != nil {
			t.Fatal(err)
		}
		meta, err := message.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		return message, meta
	}
	deliver := func(body []byte) (jetstream.Msg, *jetstream.MsgMetadata) {
		t.Helper()
		return deliverOn(c, subject, body)
	}
	eventBody := func(event string) []byte {
		t.Helper()
		return envelopeJSON(t, event, "envoy", `{"kind":"agent_message","session":"real","at":1793610000000}`)
	}
	malformedOld, malformedOldMeta := deliver([]byte("{"))
	old, oldMeta := deliver(eventBody("old"))
	config := WakeTrustRecord{Project: spec.Project, Stream: notificationStream, StreamID: streamID, Sequence: oldMeta.Sequence.Stream}
	write := func() {
		t.Helper()
		data, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(spec.WakeTrustFile, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	active, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	p := active.projectWake.Load().reader(false)
	if p == nil || active.projectWake.Load().reader(true) == nil {
		t.Fatal("project wake durables not active")
	}
	newer, newerMeta := deliver(eventBody("newer"))
	unverified, unverifiedMeta := deliver(eventBody("legacy"))
	malformedNew, malformedNewMeta := deliver([]byte("{"))
	publicUnderPrivate, publicUnderPrivateMeta := deliver(eventBody("public-wake-recorded-under-the-private-reader"))
	privateUnderPublic, privateUnderPublicMeta := deliverOn(privateCopy, privateSubject, eventBody("private-wake-recorded-under-the-public-reader"))
	evidence := func(message jetstream.Msg, meta *jetstream.MsgMetadata, verify bool) record.IntakeMessage {
		t.Helper()
		run := consumerRun{spec: spec}
		if verify {
			run.wake.streamID, err = active.projectWakeEvidence(ctx, p, meta)
			if err != nil || run.wake.streamID != streamID {
				t.Fatalf("server stream evidence = %q, %v", run.wake.streamID, err)
			}
		}
		return run.intakeMessage(message, meta, "envoy", "")
	}
	oldRecord := storedGiveUpOf(t, pool, evidence(old, oldMeta, true), 1)
	newRecord := storedGiveUpOf(t, pool, evidence(newer, newerMeta, true), 1)
	legacyRecord := storedGiveUpOf(t, pool, evidence(unverified, unverifiedMeta, false), 1)
	oldMalformedRecord := storedUndecodableOf(t, pool, evidence(malformedOld, malformedOldMeta, true), "invalid envelope")
	newMalformedRecord := storedUndecodableOf(t, pool, evidence(malformedNew, malformedNewMeta, true), "invalid envelope")
	misnamed := func(message jetstream.Msg, meta *jetstream.MsgMetadata, consumer string) record.IntakeMessage {
		t.Helper()
		run := consumerRun{spec: spec}
		run.wake.streamID = streamID
		recorded := run.intakeMessage(message, meta, "envoy", "")
		recorded.Consumer = consumer
		return recorded
	}
	publicUnderPrivateRecord := storedGiveUpOf(t, pool, misnamed(publicUnderPrivate, publicUnderPrivateMeta, name+"%2"), 1)
	privateUnderPublicRecord := storedGiveUpOf(t, pool, misnamed(privateUnderPublic, privateUnderPublicMeta, name), 1)
	var got []string
	replay, err := NewGiveUps(active.Records(), handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		got = append(got, fact.(ListenerWake).Report)
		return Result{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		id   int64
		want ReplayOutcome
		err  string
	}{
		{oldRecord.ID, ReplayFailed, "above the committed boundary"},
		{legacyRecord.ID, ReplayFailed, "above the committed boundary"},
		{oldMalformedRecord.ID, ReplayFailed, "above the committed boundary"},
		{newMalformedRecord.ID, ReplayFailed, "decode Envoy envelope"},
		{publicUnderPrivateRecord.ID, ReplayFailed, "names consumer legion-go-CAPTURE-wake-project%2, not legion-go-CAPTURE-wake-project,"},
		{privateUnderPublicRecord.ID, ReplayFailed, "names consumer legion-go-CAPTURE-wake-project, not legion-go-CAPTURE-wake-project%2,"},
		{newRecord.ID, ReplayApplied, ""},
	} {
		answer, err := replay.Replay(ctx, record.IntakeSelector{ID: check.id}, "operator")
		if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != check.want {
			t.Fatalf("replay %d = %+v, %v, want %s", check.id, answer, err, check.want)
		}
		if got := answer.Replayed[0].Error; (check.err == "" && got != "") || !strings.Contains(got, check.err) {
			t.Errorf("replay %d error = %q, want %q", check.id, got, check.err)
		}
	}
	if !slices.Equal(got, []string{"newer"}) {
		t.Fatalf("wake effects during replay = %v, want only the verified wake above the boundary", got)
	}
}

const (
	wakeTestStreamID      = "wake-activation"
	wakeTestPrivate       = "private.CAPTURE.notifications.legion.capture.wake"
	wakeTestShared        = "legion-go-CAPTURE-wake"
	wakeTestProject       = "legion-go-CAPTURE-wake-project%2"
	wakeTestPublicProject = "legion-go-CAPTURE-wake-project"
)

func writeWakeTrustRecord(t *testing.T, path string, input WakeTrustRecord) {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".next", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".next", path); err != nil {
		t.Fatal(err)
	}
}

func wakeTestConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.legion.*.wake"},
		Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: wakeTestStreamID}}
}

func publishWakeTestFact(t *testing.T, js jetstream.JetStream, subject, id string) *jetstream.PubAck {
	t.Helper()
	return publish(t, js, subject, envelopeJSON(t, id, "envoy", `{"kind":"agent_message","session":"real","at":1793610000000}`))
}

func wakeTestHandler(applied chan<- string) Handler {
	return handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		applied <- fact.(ListenerWake).Report
		return Result{}, nil
	})
}

func requireWakeTestFact(t *testing.T, applied <-chan string, want string) {
	t.Helper()
	if got := testwait.Receive(t, "application of "+want, applied); got != want {
		t.Fatalf("applied %q, want %q", got, want)
	}
}

func requireProjectWakeAbsent(t *testing.T, stream jetstream.Stream) {
	t.Helper()
	if _, err := stream.Consumer(testwait.Context(t), wakeTestProject); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("project consumer lookup = %v; want no consumer", err)
	}
}

func wakeTestRecord(seq uint64) WakeTrustRecord {
	return WakeTrustRecord{Project: "CAPTURE", Stream: notificationStream, StreamID: wakeTestStreamID, Sequence: seq, Private: true}
}

func TestWakeTrustRejectsInvalidMountsWithoutRevokingAValidBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, refusal string
	}{
		{"later-valid-record", "differs from the committed record"},
		{"beyond-the-tail", "boundary is beyond the current stream"},
		{"wrong-stream", "does not name the current stream identity"},
		{"malformed", "unexpected EOF"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js := testnats.InProcessJetStream(t)
			stream := testnats.CreateStream(t, js, wakeTestConfig())
			pool := migratedPool(t)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			original := publishWakeTestFact(t, js, wakeTestPrivate, "first-boundary")
			writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(original.Sequence))
			openIntake(t, js, pool, spec).Close()
			if err := stream.DeleteConsumer(ctx, wakeTestProject); err != nil {
				t.Fatal(err)
			}
			retained := publishWakeTestFact(t, js, wakeTestPrivate, "after-original")
			replacement := wakeTestRecord(retained.Sequence)
			switch row.name {
			case "beyond-the-tail":
				replacement.Sequence++
			case "wrong-stream":
				replacement.StreamID = "another-incarnation"
			}
			if row.name == "malformed" {
				if err := os.WriteFile(spec.WakeTrustFile, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				writeWakeTrustRecord(t, spec.WakeTrustFile, replacement)
			}
			applied := make(chan string, 2)
			defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
			held := heldInfo(t, stream, wakeTestProject)
			if held == nil || held.Config.OptStartSeq != original.Sequence+1 {
				t.Fatalf("rejected mount disabled recovery at the committed boundary %d: %v", original.Sequence, held)
			}
			if line := logLine(logs.String(), "mounted project wake trust record refused", row.refusal); line == "" {
				t.Fatalf("boot did not report the rejected wake trust record:\n%s", logs)
			}
			assertAcknowledgedThrough(t, stream, wakeTestProject, retained)
			requireWakeTestFact(t, applied, "after-original")
			var boundary uint64
			if err := pool.QueryRow(ctx, `select boundary from wake_trust where project = $1 and stream_id = $2`,
				spec.Project, wakeTestStreamID).Scan(&boundary); err != nil || boundary != original.Sequence {
				t.Fatalf("committed boundary = %d, %v; want original %d", boundary, err, original.Sequence)
			}
		})
	}
}

func TestWakeTrustAnInvalidMountDoesNotAuthorizeIntake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		seed bool
	}{
		{"no-committed-row", false},
		{"committed-boundary-ahead-of-stream", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js := testnats.InProcessJetStream(t)
			stream := testnats.CreateStream(t, js, wakeTestConfig())
			pool := migratedPool(t)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			if err := os.WriteFile(spec.WakeTrustFile, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			if row.seed {
				if _, err := pool.Exec(testwait.Context(t), `insert into wake_trust (project, stream_id, boundary, private)
					values ($1, $2, 100, true)`, spec.Project, wakeTestStreamID); err != nil {
					t.Fatal(err)
				}
			}
			openIntake(t, js, pool, spec).Close()
			requireProjectWakeAbsent(t, stream)
			want := "unexpected EOF"
			if row.seed {
				want = "boundary is beyond the current stream"
			}
			if line := logLine(logs.String(), "project wake intake refused", want); line == "" {
				t.Fatalf("boot did not report the invalid activation:\n%s", logs)
			}
		})
	}
}

type wakeTrustStreamReads struct {
	jetstream.JetStream
	reads int
}

func (j *wakeTrustStreamReads) Stream(ctx context.Context, stream string) (jetstream.Stream, error) {
	j.reads++
	return j.JetStream.Stream(ctx, stream)
}

func TestWakeTrustDoesNotReadTheBrokerAgainWhileWaitingForTheFirstMount(t *testing.T) {
	t.Parallel()
	js := &wakeTrustStreamReads{JetStream: testnats.InProcessJetStream(t)}
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "absent.json")
	readers := openIntake(t, js, pool, spec)
	bootReads := js.reads
	if bootReads == 0 {
		t.Fatal("the instrument did not see the boot read")
	}
	if p, err := readers.retryProjectWake(testwait.Context(t)); p != nil || err != nil {
		t.Fatalf("retry with no mount = %v, %v; want neither a durable nor an error", p, err)
	}
	if js.reads != bootReads {
		t.Fatalf("retry with no mount or record sent %d stream reads, want none", js.reads-bootReads)
	}
	requireProjectWakeAbsent(t, stream)
}

func TestWakeTrustActivatesAfterBoot(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	applied := make(chan string, 4)
	readers := openIntake(t, js, pool, spec)
	readers.sweepEvery = 100 * time.Millisecond
	defer runConsumers(t, readers, wakeTestHandler(applied))()

	shared := publishWakeTestFact(t, js, legionWakeSubject, "shared-before-mount")
	assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
	requireWakeTestFact(t, applied, "shared-before-mount")
	boundary := publishWakeTestFact(t, js, wakeTestPrivate, "old-project-wake")
	requireProjectWakeAbsent(t, stream)
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
	after := publishWakeTestFact(t, js, wakeTestPrivate, "project-after-mount")
	ctx := testwait.Context(t)
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		var seq uint64
		err := pool.QueryRow(ctx, `select stream_seq from wake_ack_floors where consumer = $1 and stream_id = $2`,
			wakeTestProject, wakeTestStreamID).Scan(&seq)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil && seq == after.Sequence
	}) {
		t.Fatal("the late-started project durable did not reach the live sweep")
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, after)
	requireWakeTestFact(t, applied, "project-after-mount")
	shared = publishWakeTestFact(t, js, legionWakeSubject, "shared-after-mount")
	assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
	requireWakeTestFact(t, applied, "shared-after-mount")
}

func TestWakeTrustRetriesWithOnlyTheCommittedRecord(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	config := wakeTestConfig()
	config.MaxConsumers = len(fixedNames("CAPTURE")) + len(projectWakes{})
	stream := testnats.CreateStream(t, js, config)
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "occupy-last-place"}); err != nil {
		t.Fatal(err)
	}
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	first := publishWakeTestFact(t, js, wakeTestPrivate, "first-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(first.Sequence))
	openIntake(t, js, pool, spec).Close()
	requireProjectWakeAbsent(t, stream)
	if err := os.Remove(spec.WakeTrustFile); err != nil {
		t.Fatal(err)
	}
	bootLogs := &lockedBuffer{}
	spec.Logger = consumerSpec(bootLogs).Logger
	applied := make(chan string, 2)
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	if line := logLine(bootLogs.String(), "level=ERROR", "project wake intake refused", "open the project wake durable"); line == "" {
		t.Fatalf("boot did not try to open the committed project durable without its mount:\n%s", bootLogs)
	}
	requireProjectWakeAbsent(t, stream)
	if err := stream.DeleteConsumer(ctx, "occupy-last-place"); err != nil {
		t.Fatal(err)
	}
	last := publishWakeTestFact(t, js, wakeTestPrivate, "after-retry")
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		info := heldInfo(t, stream, wakeTestProject)
		return info != nil && info.AckFloor.Stream == last.Sequence
	}) {
		t.Fatal("the project durable did not retry without the wake trust mount")
	}
	requireWakeTestFact(t, applied, "after-retry")
}

// A retry of the project durable whose trust transaction waits past the ack wait still opens the
// durable on that attempt: the retry is no message's work, so a message's ack wait does not bound it.
func TestWakeTrustRetryOpensTheProjectDurableWhenItsTransactionOutlastsTheAckWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	first := publishWakeTestFact(t, js, wakeTestPrivate, "slow-trust-boundary")
	applied := make(chan string, 2)
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(ctx, "lock table wake_trust in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(first.Sequence))
	testwait.Eventually(t, "the retry's trust transaction to wait on the wake trust table", func() bool {
		var waiting int
		if err := pool.QueryRow(ctx, `select count(*) from pg_locks l join pg_class c on c.oid = l.relation
			where c.relname = 'wake_trust' and not l.granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting > 0
	})
	time.Sleep(2 * spec.AckWait)
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(3*time.Second, testwait.Poll, func() bool { return heldInfo(t, stream, wakeTestProject) != nil }) {
		t.Fatalf("the retry whose trust transaction waited past the ack wait did not open the project durable; log:\n%s", logs)
	}
	publishWakeTestFact(t, js, wakeTestPrivate, "after-slow-trust")
	requireWakeTestFact(t, applied, "after-slow-trust")
}

func TestWakeTrustGivesBackAWakeUntilItsStreamCanBeVerified(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	config := wakeTestConfig()
	stream := testnats.CreateStream(t, js, config)
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.AckWait = 30 * time.Second
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(0))
	applied := make(chan string, 2)
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	config.Metadata[consumernames.StreamIdentityMetadataKey] = "unverified-wake-stream"
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatal(err)
	}
	wake := publishWakeTestFact(t, js, wakeTestPrivate, "verify-before-apply")
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		info := heldInfo(t, stream, wakeTestProject)
		return info != nil && info.AckFloor.Stream < wake.Sequence && info.Delivered.Consumer >= 2
	}) {
		t.Fatal("the unverified project wake was not redelivered before AckWait")
	}
	line := logLine(logs.String(), "project wake stream could not be verified",
		"subject_family=private.*.notifications.legion.*.wake", fmt.Sprintf("stream_seq=%d", wake.Sequence))
	if line == "" || strings.Contains(line, wakeTestPrivate) {
		t.Errorf("stream verification refusal must name the family and sequence without the private subject:\n%s", logs)
	}
	if failure := unverifiedWakeFailure(t, pool, wakeTestProject, wake.Sequence); failure.givenUp || !strings.Contains(failure.lastError, "stream identity") {
		t.Errorf("open failure of the unverified wake = %+v, want an open record of the stream identity refusal", failure)
	}
	select {
	case got := <-applied:
		t.Fatalf("unverified wake applied: %q", got)
	default:
	}
	if _, err := js.UpdateStream(ctx, wakeTestConfig()); err != nil {
		t.Fatal(err)
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, wake)
	requireWakeTestFact(t, applied, "verify-before-apply")
	testwait.Eventually(t, "the verified wake to clear its open failure", func() bool {
		var open int
		if err := pool.QueryRow(ctx, `select count(*) from intake_failures where consumer = $1 and stream_seq = $2`,
			wakeTestProject, int64(wake.Sequence)).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open == 0
	})
}

type wakeStreamRead struct {
	jetstream.JetStream
	beforeRead func(context.Context) error
}

func (r wakeStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if err := r.beforeRead(ctx); err != nil {
		return nil, err
	}
	return r.JetStream.Stream(ctx, name)
}

func TestWakeTrustReplayAcceptsAGiveUpAfterVerificationRecovers(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.AckWait = 5 * time.Second
	spec.GiveUpDeliveries, spec.GiveUpAfter = 3, time.Nanosecond
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(0))
	readers := openIntake(t, js, pool, spec)
	defer readers.Close()
	var firstRead sync.Once
	readers.js = wakeStreamRead{js, func(context.Context) (err error) {
		firstRead.Do(func() {
			err = &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "stream read temporarily unavailable"}
		})
		return err
	}}

	const report = "verified-after-redelivery"
	var attempted []string
	stop := runConsumers(t, readers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		attempted = append(attempted, fact.(ListenerWake).Report)
		return Result{}, errAlwaysFails
	}))
	defer stop()
	wake := publishWakeTestFact(t, js, wakeTestPrivate, report)
	given := waitGivenUp(t, pool, wakeTestProject, wake.Sequence)
	assertAcknowledgedThrough(t, stream, wakeTestProject, wake)
	stop()
	if line := logLine(logs.String(), "project wake stream could not be verified", "stream read temporarily unavailable", "deliveries=1"); line == "" {
		t.Fatalf("the first delivery did not report the transient STREAM.INFO error:\n%s", logs)
	}
	if !slices.Equal(attempted, []string{report, report}) ||
		given.GiveUpReason != record.GiveUpBound || given.Deliveries != 3 || !strings.Contains(given.LastError, errAlwaysFails.Error()) {
		t.Fatalf("give-up = %q on delivery %d with error %q, handler attempts %v; want the bound after two verified handler failures",
			given.GiveUpReason, given.Deliveries, given.LastError, attempted)
	}
	if given.WakeStreamID != wakeTestStreamID {
		t.Errorf("give-up stream identity = %q, want the verified identity %q", given.WakeStreamID, wakeTestStreamID)
	}
	applied := make(chan string, 1)
	replay, err := NewGiveUps(readers.Records(), wakeTestHandler(applied))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := replay.Replay(ctx, record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("operator replay after verification recovered = %+v, %v; want the wake applied", answer, err)
	}
	requireWakeTestFact(t, applied, report)
}

// Each delivery on the project wake durable is judged by its own stream check: a verified wake lends
// its stream identity to no later wake, and a wake whose check failed holds back no later one.
func TestWakeTrustJudgesEachDeliveryByItsOwnStreamCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		firstVerified bool
	}{
		{name: "a verified wake, then one whose check fails", firstVerified: true},
		{name: "a wake whose check fails, then a verified one"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judgesEachDeliveryByItsOwnStreamCheck(t, row.firstVerified)
		})
	}
}

func judgesEachDeliveryByItsOwnStreamCheck(t *testing.T, firstVerified bool) {
	js := testnats.InProcessJetStream(t)
	testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.AckWait = 5 * time.Second
	spec.NakDelay = time.Second
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(0))
	readers := openIntake(t, js, pool, spec)
	defer readers.Close()
	var failing atomic.Bool
	failing.Store(!firstVerified)
	readers.js = wakeStreamRead{js, func(context.Context) error {
		if !failing.Load() {
			return nil
		}
		if !firstVerified {
			failing.Store(false)
		}
		return &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "stream read temporarily unavailable"}
	}}
	first := publishWakeTestFact(t, js, wakeTestPrivate, "first")
	second := publishWakeTestFact(t, js, wakeTestPrivate, "second")
	applied := make(chan string, 2)
	defer runConsumers(t, readers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		report := fact.(ListenerWake).Report
		if report == "first" && firstVerified {
			failing.Store(true)
		}
		applied <- report
		return Result{}, nil
	}))()
	refused := func(wake *jetstream.PubAck) bool {
		return logLine(logs.String(), "project wake stream could not be verified", "stream read temporarily unavailable",
			fmt.Sprintf("stream_seq=%d", wake.Sequence), "deliveries=1") != ""
	}

	if firstVerified {
		requireWakeTestFact(t, applied, "first")
		testwait.Eventually(t, "the second wake's first delivery to be judged", func() bool { return refused(second) || len(applied) > 0 })
		if len(applied) > 0 {
			t.Fatalf("the second wake was applied on its first delivery, whose own stream check failed: the first wake's check stood in for it\n%s", logs)
		}
		failing.Store(false)
		requireWakeTestFact(t, applied, "second")
		return
	}
	testwait.Eventually(t, "the second wake's first delivery to be judged", func() bool {
		_, failed := intakeRecordOf(t, pool, wakeTestProject, second.Sequence)
		return failed || len(applied) > 0
	})
	if len(applied) == 0 || !refused(first) || refused(second) {
		t.Fatalf("after the first wake's check failed and the second's passed: %d applied, first refused %t, second refused %t; want the second applied on its own check\n%s",
			len(applied), refused(first), refused(second), logs)
	}
	requireWakeTestFact(t, applied, "second")
	requireWakeTestFact(t, applied, "first")
}

func TestWakeTrustLeavesACancelledStreamCheckForTheNextStart(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	config := wakeTestConfig()
	config.MaxAge = time.Hour
	stream := testnats.CreateStream(t, js, config)
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 2 * time.Second
	spec.NakDelay = 2 * time.Second
	spec.RetentionMargin = config.MaxAge - time.Second
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(0))
	readers := openIntake(t, js, pool, spec)
	defer readers.Close()
	entered := make(chan struct{}, 1)
	interrupted := make(chan error, 1)
	readers.js = wakeStreamRead{js, func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		err := ctx.Err()
		interrupted <- err
		return fmt.Errorf("read project wake stream: %w", err)
	}}

	const report = "judge-after-restart"
	applied := make(chan string, 2)
	stop := runConsumers(t, readers, wakeTestHandler(applied))
	defer stop()
	wake := publishWakeTestFact(t, js, wakeTestPrivate, report)
	testwait.Receive(t, "the first delivery's stream check", entered)
	stop()
	readers.Close()
	if err := testwait.Receive(t, "the interrupted stream check", interrupted); !errors.Is(err, context.Canceled) {
		t.Fatalf("stream check ended with %v, want cancellation by the stop", err)
	}
	if failure, ok := intakeRecordOf(t, pool, wakeTestProject, wake.Sequence); ok {
		t.Errorf("cancelled stream check wrote failure %d (give-up reason %q, identity %q), want no failure record",
			failure.ID, failure.GiveUpReason, failure.WakeStreamID)
	}
	info := heldInfo(t, stream, wakeTestProject)
	if info.AckFloor.Stream >= wake.Sequence || info.NumAckPending != 1 || len(applied) != 0 {
		t.Fatalf("after the stop: ack floor %d, ack pending %d, handler calls %d; want the wake left pending",
			info.AckFloor.Stream, info.NumAckPending, len(applied))
	}

	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	assertAcknowledgedThrough(t, stream, wakeTestProject, wake)
	requireWakeTestFact(t, applied, report)
}

func TestASeededScopedSplitLaneRestartsAtItsStoredTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	openIntake(t, js, pool, spec).Close()
	const split = "legion-go-CAPTURE-private-wake"
	if err := stream.DeleteConsumer(ctx, split); err != nil {
		t.Fatal(err)
	}
	publishWakeTestFact(t, js, "private.CAPTURE.notifications.legion.wake", "earlier-split-lane")
	point := publishWakeTestFact(t, js, "private.CAPTURE.notifications.legion.wake", "stored-split-lane")
	message, err := stream.GetMsg(ctx, point.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	start := message.Time.Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, $2, $3)`,
		split, int64(point.Sequence), start); err != nil {
		t.Fatal(err)
	}
	openIntake(t, js, pool, spec).Close()
	got := heldInfo(t, stream, split).Config
	if got.DeliverPolicy != jetstream.DeliverByStartTimePolicy || got.OptStartTime == nil || !got.OptStartTime.Equal(start) || got.OptStartSeq != 0 {
		t.Errorf("recreated split lane starts with policy %v, time %v, sequence %d; want start time %v and no sequence",
			got.DeliverPolicy, got.OptStartTime, got.OptStartSeq, start)
	}
}

func TestWakeTrustGivesUpAWakeWhoseStreamStaysUnverified(t *testing.T) {
	t.Parallel()
	for _, lane := range []struct {
		name, subject string
		private       bool
	}{
		{"public", "notifications.legion.capture.wake", false},
		{"private", wakeTestPrivate, true},
	} {
		for _, payload := range []struct {
			name string
			data func(*testing.T) []byte
		}{
			{"valid", func(t *testing.T) []byte {
				return envelopeJSON(t, "never-verified", "envoy", `{"kind":"agent_message","session":"real","at":1793610000000}`)
			}},
			{"malformed", func(*testing.T) []byte { return []byte("{") }},
		} {
			t.Run(lane.name+"/"+payload.name, func(t *testing.T) {
				t.Parallel()
				givesUpAWakeWhoseStreamStaysUnverified(t, lane.subject, lane.private, payload.data(t))
			})
		}
	}
}

func givesUpAWakeWhoseStreamStaysUnverified(t *testing.T, subject string, private bool, data []byte) {
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	config := wakeTestConfig()
	stream := testnats.CreateStream(t, js, config)
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 30 * time.Second
	spec.GiveUpDeliveries, spec.GiveUpAfter = 3, time.Nanosecond
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	trust := wakeTestRecord(0)
	trust.Private = private
	name := projectWakeName("CAPTURE", private)
	writeWakeTrustRecord(t, spec.WakeTrustFile, trust)
	applied := make(chan string, 2)
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, wakeTestHandler(applied))()
	config.Metadata[consumernames.StreamIdentityMetadataKey] = "unverified-wake-stream"
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatal(err)
	}
	wake := publish(t, js, subject, data)
	var failure unverifiedFailure
	testwait.Eventually(t, "the unverified project wake to be given up", func() bool {
		failure = unverifiedWakeFailure(t, pool, name, wake.Sequence)
		return failure.givenUp
	})
	if failure.reason != string(record.GiveUpBound) || failure.deliveries != spec.GiveUpDeliveries || !strings.Contains(failure.lastError, "stream identity") {
		t.Errorf("give-up of the unverified wake = %+v, want reason %q at delivery %d and the stream identity refusal",
			failure, record.GiveUpBound, spec.GiveUpDeliveries)
	}
	if failure.eventSource != "" {
		t.Errorf("the unverified wake's record names event source %q, want none: its payload is not decoded", failure.eventSource)
	}
	if failure.eventID != "" {
		t.Errorf("the unverified wake's record names event ID %q, want none: its payload is not decoded", failure.eventID)
	}
	if failure.noticeID == 0 {
		t.Errorf("the unverified wake was given up with no notice: %+v", failure)
	}
	if failure.wakeStreamID != "" {
		t.Errorf("the unverified wake's record names stream identity %q, want none: operator replay must refuse it", failure.wakeStreamID)
	}
	assertAcknowledgedThrough(t, stream, name, wake)
	select {
	case got := <-applied:
		t.Fatalf("unverified wake applied: %q", got)
	default:
	}
	if _, err := js.UpdateStream(ctx, wakeTestConfig()); err != nil {
		t.Fatal(err)
	}
	replay, err := NewGiveUps(consumers.Records(), wakeTestHandler(applied))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := replay.Replay(ctx, record.IntakeSelector{ID: failure.id}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayFailed ||
		!strings.Contains(answer.Replayed[0].Error, "above the committed boundary") {
		t.Errorf("replay of the given-up wake once its stream verifies = %+v, %v; want it refused above the committed boundary", answer, err)
	}
	select {
	case got := <-applied:
		t.Fatalf("replay applied the unverified wake: %q", got)
	default:
	}
}

type unverifiedFailure struct {
	lastError, reason, eventSource, eventID, wakeStreamID string
	id, noticeID                                          int64
	deliveries                                            int
	givenUp                                               bool
}

func unverifiedWakeFailure(t *testing.T, pool *pgxpool.Pool, consumer string, seq uint64) unverifiedFailure {
	t.Helper()
	ctx := testwait.Context(t)
	var failure unverifiedFailure
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		err := pool.QueryRow(ctx, `select id, last_error, coalesce(give_up_reason, ''), coalesce(event_source, ''), coalesce(event_id, ''),
			coalesce(wake_stream_id, ''), deliveries, coalesce(notice_id, 0), given_up_at is not null
			from intake_failures where consumer = $1 and stream_seq = $2`, consumer, int64(seq)).Scan(
			&failure.id, &failure.lastError, &failure.reason, &failure.eventSource, &failure.eventID, &failure.wakeStreamID,
			&failure.deliveries, &failure.noticeID, &failure.givenUp)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	}) {
		t.Fatalf("the unverified project wake at stream sequence %d left no intake failure", seq)
	}
	return failure
}

func TestWakeTrustCommitsBeforeItCreatesTheProjectConsumer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	js := testnats.InProcessJetStream(t)
	const streamID = "wake-activation"
	const subject = "private.CAPTURE.notifications.legion.capture.wake"
	const name = "legion-go-CAPTURE-wake-project%2"
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.legion.*.wake"},
		Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: streamID}})
	ack, err := js.Publish(ctx, subject, []byte("{"))
	if err != nil {
		t.Fatal(err)
	}
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	data, err := json.Marshal(WakeTrustRecord{Project: spec.Project, Stream: notificationStream,
		StreamID: streamID, Sequence: ack.Sequence, Private: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spec.WakeTrustFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `create function hold_wake_trust_commit() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(40276, 1); return null; end $$;
		create constraint trigger hold_wake_trust_commit after insert on wake_trust
		deferrable initially deferred for each row execute function hold_wake_trust_commit()`); err != nil {
		t.Fatal(err)
	}
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(ctx, `select pg_advisory_xact_lock(40276, 1)`); err != nil {
		t.Fatal(err)
	}
	var holder int
	if err := hold.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		active, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
		if active != nil {
			active.Close()
		}
		done <- err
	}()
	testwait.Eventually(t, "the activation commit waits on the deferred trigger", func() bool {
		var waiting bool
		err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid))
			and lower(query) = 'commit')`, holder).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	for _, reader := range []string{"legion-go-CAPTURE-wake-project", name} {
		if _, err := stream.Consumer(ctx, reader); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("project consumer %s lookup before the boundary committed = %v; want no consumer", reader, err)
		}
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the daemon opens its wake consumers", done); err != nil {
		t.Fatal(err)
	}
	var boundary int64
	if err := pool.QueryRow(ctx, `select boundary from wake_trust where project = $1 and stream_id = $2`,
		spec.Project, streamID).Scan(&boundary); err != nil || uint64(boundary) != ack.Sequence {
		t.Fatalf("committed boundary = %d, %v; want sequence %d", boundary, err, ack.Sequence)
	}
	for _, reader := range []struct{ name, subject string }{
		{"legion-go-CAPTURE-wake-project", "notifications.legion.capture.wake"},
		{name, subject},
	} {
		consumer, err := stream.Consumer(ctx, reader.name)
		if err != nil {
			t.Fatal(err)
		}
		got := consumer.CachedInfo().Config
		if got.FilterSubject != reader.subject || got.OptStartSeq != ack.Sequence+1 || got.DeliverPolicy != jetstream.DeliverByStartSequencePolicy {
			t.Fatalf("project consumer %s = %+v; want filter %q starting after %d", reader.name, got, reader.subject, ack.Sequence)
		}
	}
}

// A committed wake trust record opens both project wake durables whatever its privacy, each on its
// own subject at the boundary. A wake on the subject the record's privacy does not name, published
// after the boundary, is applied once, and the wake at the boundary is not.
func TestWakeTrustOpensBothProjectWakeDurablesWhateverTheRecordsPrivacy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		recordPrivate, wakePrivate bool
	}{
		{"private-record-public-wake", true, false},
		{"public-record-private-wake", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js := testnats.InProcessJetStream(t)
			stream := testnats.CreateStream(t, js, wakeTestConfig())
			pool := migratedPool(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			subject, name := "notifications.legion.capture.wake", wakeTestPublicProject
			if row.wakePrivate {
				subject, name = wakeTestPrivate, wakeTestProject
			}
			boundary := publishWakeTestFact(t, js, subject, "at-the-boundary")
			trust := wakeTestRecord(boundary.Sequence)
			trust.Private = row.recordPrivate
			writeWakeTrustRecord(t, spec.WakeTrustFile, trust)
			applied := make(chan string, 2)
			defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
			for _, reader := range []struct{ name, subject string }{
				{wakeTestPublicProject, "notifications.legion.capture.wake"},
				{wakeTestProject, wakeTestPrivate},
			} {
				if info := heldInfo(t, stream, reader.name); info == nil || info.Config.FilterSubject != reader.subject || info.Config.OptStartSeq != boundary.Sequence+1 {
					t.Fatalf("project wake durable %s = %+v; want it on %s from sequence %d", reader.name, info, reader.subject, boundary.Sequence+1)
				}
			}
			after := publishWakeTestFact(t, js, subject, "after-the-boundary")
			assertAcknowledgedThrough(t, stream, name, after)
			requireWakeTestFact(t, applied, "after-the-boundary")
			select {
			case got := <-applied:
				t.Fatalf("applied %q as well; want only the wake after the boundary, once", got)
			default:
			}
		})
	}
}

// A project wake durable that is already on the other project wake subject is refused at the start,
// not updated: the start writes one line that names the durable and both filters, opens no project
// wake intake, and leaves the durable's filter as it found it.
func TestAProjectWakeDurableOnTheOtherSubjectIsRefusedNotUpdated(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, own, other string }{
		{wakeTestPublicProject, "notifications.legion.capture.wake", wakeTestPrivate},
		{wakeTestProject, wakeTestPrivate, "notifications.legion.capture.wake"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js := testnats.InProcessJetStream(t)
			stream := testnats.CreateStream(t, js, wakeTestConfig())
			pool := migratedPool(t)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			boundary := publishWakeTestFact(t, js, wakeTestPrivate, "before-mount")
			writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
			if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: row.name, FilterSubject: row.other,
				AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
				t.Fatal(err)
			}
			readers := openIntake(t, js, pool, spec)
			defer readers.Close()
			if pair := readers.projectWake.Load(); pair != nil {
				t.Errorf("the start opened project wake intake beside %s on the other subject", row.name)
			}
			if info := heldInfo(t, stream, row.name); info == nil || info.Config.FilterSubject != row.other {
				t.Fatalf("the start left %s as %+v; want it still on %s", row.name, info, row.other)
			}
			var refusals []string
			for line := range strings.SplitSeq(logs.String(), "\n") {
				if strings.Contains(line, "project wake intake refused") {
					refusals = append(refusals, line)
				}
			}
			if want := row.name + " reads " + row.other + " on the server, not its own subject " + row.own; len(refusals) != 1 || !strings.Contains(refusals[0], want) {
				t.Fatalf("the start's refusal lines = %q; want one that holds %q", refusals, want)
			}
		})
	}
}

// A project wake durable that is already on its own subject is bound as the server holds it: the
// start sends no update, so an ack wait other than the daemon's stays as it was.
func TestAPresentProjectWakeDurableIsBoundNotUpdated(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, wakeTestPrivate, "at-the-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
	held := spec.AckWait + 17*time.Second
	readers := []struct{ name, subject string }{
		{wakeTestPublicProject, "notifications.legion.capture.wake"},
		{wakeTestProject, wakeTestPrivate},
	}
	for _, reader := range readers {
		if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: reader.name, FilterSubject: reader.subject,
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: held, DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
			OptStartSeq: boundary.Sequence + 1}); err != nil {
			t.Fatal(err)
		}
	}
	intake := openIntake(t, js, pool, spec)
	defer intake.Close()
	if intake.projectWake.Load() == nil {
		t.Fatal("the start opened no project wake intake on the two durables, each on its own subject")
	}
	for _, reader := range readers {
		if info := heldInfo(t, stream, reader.name); info == nil || info.Config.FilterSubject != reader.subject || info.Config.AckWait != held {
			t.Fatalf("the start left %s as %+v; want it on %s with the ack wait %s it held", reader.name, info, reader.subject, held)
		}
	}
}

// After the start, a project wake durable whose filter moved to the other project wake subject is
// refused where the daemon reads it again: the lookup after its consume ends gives up at once, and
// the info read behind its lag, the failure sweep and its saved floor answers an error.
func TestAProjectWakeDurableWhoseFilterMovedIsRefusedWhereItIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, wakeTestPrivate, "at-the-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
	readers := openIntake(t, js, pool, spec)
	defer readers.Close()
	if readers.projectWake.Load() == nil {
		t.Fatal("the start opened no project wake intake")
	}
	moved := heldInfo(t, stream, wakeTestPublicProject).Config
	moved.FilterSubject = wakeTestPrivate
	if _, err := stream.UpdateConsumer(ctx, moved); err != nil {
		t.Fatal(err)
	}
	lookup, stopLookup := context.WithTimeout(ctx, testwait.Bounded(t, 30*time.Second, time.Second))
	defer stopLookup()
	if _, err := lookUpAgain(lookup, readers.lookup(wakeTestPublicProject), wakeTestPublicProject, spec.Logger); !errors.Is(err, errWakeReaderFilter) {
		t.Errorf("the lookup of %s on %s = %v; want a refusal that ends its reading", wakeTestPublicProject, wakeTestPrivate, err)
	}
	if info, err := readers.consumerInfo(ctx, wakeTestPublicProject); !errors.Is(err, errWakeReaderFilter) {
		t.Errorf("the info read of %s on %s = %+v, %v; want a refusal", wakeTestPublicProject, wakeTestPrivate, info, err)
	}
	if _, err := readers.consumerInfo(ctx, wakeTestProject); err != nil {
		t.Errorf("control: the info read of %s on its own subject: %v", wakeTestProject, err)
	}
}

// A project wake durable that delivers a message outside its own subject leaves it unacknowledged,
// and its reading ends Run with an error that names the durable and the subject's family, not the
// private subject.
func TestAProjectWakeDurableLeavesAMessageOutsideItsSubjectAndEndsRun(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, wakeTestPrivate, "at-the-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
	readers := openIntake(t, js, pool, spec)
	defer readers.Close()
	running, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- readers.Run(running, wakeTestHandler(make(chan string, 2))) }()
	moved := heldInfo(t, stream, wakeTestPublicProject).Config
	moved.FilterSubject = wakeTestPrivate
	if _, err := stream.UpdateConsumer(ctx, moved); err != nil {
		t.Fatal(err)
	}
	wake := publishWakeTestFact(t, js, wakeTestPrivate, "outside-the-public-reader")
	err := testwait.ReceiveWithin(t, testwait.Bounded(t, time.Minute, time.Second), "Run's end", "the public reader refuses the delivery outside its subject", ended)
	if !errors.Is(err, errWakeReaderFilter) || !strings.Contains(err.Error(), wakeTestPublicProject) || strings.Contains(err.Error(), wakeTestPrivate) {
		t.Fatalf("Run = %v; want a refusal that names %s and not %s", err, wakeTestPublicProject, wakeTestPrivate)
	}
	if info := heldInfo(t, stream, wakeTestPublicProject); info == nil || info.AckFloor.Stream >= wake.Sequence {
		t.Fatalf("%s = %+v; want stream sequence %d unacknowledged", wakeTestPublicProject, info, wake.Sequence)
	}
	line := logLine(logs.String(), "level=ERROR", "outside its own subject", "consumer="+wakeTestPublicProject,
		"subject_family=private.*.notifications.legion.*.wake", fmt.Sprintf("stream_seq=%d", wake.Sequence))
	if line == "" || strings.Contains(line, wakeTestPrivate) {
		t.Fatalf("want one error line that names %s, the family and sequence %d, and not the private subject:\n%s", wakeTestPublicProject, wake.Sequence, logs)
	}
}

// In consumer_names: fresh, a project wake reader whose consume ends after a delivery with the
// header Nats-Pin-Id looks its durable up again under its literal name and reads on, through Run.
func TestFreshProjectWakeReadersReadOnAfterAPinnedWake(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js := testnats.JetStream(t)
	id := consumernames.FreshName("stream")
	config := wakeTestConfig()
	config.Metadata = map[string]string{consumernames.StreamIdentityMetadataKey: id}
	stream := testnats.CreateStream(t, js, config)
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	readers := []struct{ name, subject, event string }{
		{wakeTestPublicProject, "notifications.legion.capture.wake", "public"},
		{wakeTestProject, wakeTestPrivate, "private"},
	}
	boundary := publishWakeTestFact(t, js, readers[0].subject, "before-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, WakeTrustRecord{Project: spec.Project, Stream: notificationStream,
		StreamID: id, Sequence: boundary.Sequence})
	applied := make(chan string, 8)
	defer runConsumers(t, openIntake(t, js, pool, spec), wakeTestHandler(applied))()
	receive := func(stage string, want []string) {
		t.Helper()
		got := make([]string, 0, len(want))
		for range want {
			got = append(got, testwait.ReceiveWithin(t, testwait.Bounded(t, time.Minute, time.Second), stage, "each reader reads on after its pinned wake", applied))
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: applied %v, want %v", stage, got, want)
		}
	}
	for _, reader := range readers {
		message := &nats.Msg{Subject: reader.subject, Header: nats.Header{pinHeader: {"x"}},
			Data: envelopeJSON(t, "pinned-"+reader.event, "envoy", `{"kind":"agent_message","session":"real","at":1793610000000}`)}
		if _, err := js.PublishMsg(ctx, message); err != nil {
			t.Fatal(err)
		}
	}
	receive("the pinned wakes", []string{"pinned-private", "pinned-public"})
	after := make([]*jetstream.PubAck, len(readers))
	for i, reader := range readers {
		after[i] = publishWakeTestFact(t, js, reader.subject, "after-pin-"+reader.event)
	}
	receive("the wakes after the pinned ones", []string{"after-pin-private", "after-pin-public"})
	for i, reader := range readers {
		assertAcknowledgedThrough(t, stream, reader.name, after[i])
	}
}

func TestMissingSharedWakeDurableRestartsAtItsStoredTimeAndWarns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "absent.json")
	openIntake(t, js, pool, spec).Close()
	if err := stream.DeleteConsumer(ctx, wakeTestShared); err != nil {
		t.Fatal(err)
	}
	first := publishWakeTestFact(t, js, legionWakeSubject, "first-retained-shared-wake")
	start := time.Now().Add(-100 * time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 9000, $2)`,
		wakeTestShared, start); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into wake_ack_floors (consumer, stream_id, stream_seq) values ($1, $2, $3)`,
		wakeTestShared, wakeTestStreamID, int64(first.Sequence)); err != nil {
		t.Fatal(err)
	}
	applied := make(chan string, 1)
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	info := heldInfo(t, stream, wakeTestShared)
	if info == nil || info.Config.DeliverPolicy != jetstream.DeliverByStartTimePolicy ||
		info.Config.OptStartTime == nil || !info.Config.OptStartTime.Equal(start) {
		t.Fatalf("shared wake durable did not restart at its stored time %s: %v", start, info)
	}
	if line := logLine(logs.String(), "level=INFO", "consumer="+wakeTestShared, "created at the last message it applied"); line == "" {
		t.Errorf("missing shared wake recreation info:\n%s", logs)
	}
	if line := logLine(logs.String(), "level=WARN", "consumer="+wakeTestShared, "may have been missed"); line == "" {
		t.Errorf("missing shared wake gap warning:\n%s", logs)
	}
	assertAcknowledgedThrough(t, stream, wakeTestShared, first)
	requireWakeTestFact(t, applied, "first-retained-shared-wake")
}

func TestMissingProjectWakeDurableResumesAfterItsStoredFloor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(0))
	readers := openIntake(t, js, pool, spec)
	applied := make(chan string, 4)
	stop := runConsumers(t, readers, wakeTestHandler(applied))
	shared := publishWakeTestFact(t, js, legionWakeSubject, "shared-before-pause")
	requireWakeTestFact(t, applied, "shared-before-pause")
	floor := publishWakeTestFact(t, js, wakeTestPrivate, "project-before-pause")
	requireWakeTestFact(t, applied, "project-before-pause")
	assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
	assertAcknowledgedThrough(t, stream, wakeTestProject, floor)
	readers.saveWakeFloors(ctx, make(map[string]uint64))
	var storedFloor uint64
	if err := pool.QueryRow(ctx, `select stream_seq from wake_ack_floors where consumer = $1 and stream_id = $2`,
		wakeTestProject, wakeTestStreamID).Scan(&storedFloor); err != nil || storedFloor != floor.Sequence {
		t.Fatalf("project checkpoint = %d, %v; want %d", storedFloor, err, floor.Sequence)
	}
	var sharedRows int
	if err := pool.QueryRow(ctx, `select count(*) from wake_ack_floors where consumer = $1`, wakeTestShared).Scan(&sharedRows); err != nil || sharedRows != 0 {
		t.Fatalf("shared wake acknowledgement floor rows = %d, %v; want none", sharedRows, err)
	}
	stop()
	readers.Close()
	if err := stream.DeleteConsumer(ctx, wakeTestProject); err != nil {
		t.Fatal(err)
	}
	later := publishWakeTestFact(t, js, wakeTestPrivate, "project-after-pause")
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	info := heldInfo(t, stream, wakeTestProject)
	if info == nil || info.Config.OptStartSeq != floor.Sequence+1 {
		t.Fatalf("project wake durable did not restart after saved floor %d: %v", floor.Sequence, info)
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, later)
	requireWakeTestFact(t, applied, "project-after-pause")
}

// In consumer_names: fresh the two project wake durables keep their literal names, as in the fixed
// mode: no generation name, no selection record. A restart keeps each one's name and filter, and
// after an operator deletes both, the next start creates each again under its literal name after
// its own saved acknowledgement floor.
func TestFreshProjectWakeDurablesKeepTheirLiteralNamesAndResumeAfterTheirSavedFloors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js := testnats.JetStream(t)
	id := consumernames.FreshName("stream")
	config := wakeTestConfig()
	config.Metadata = map[string]string{consumernames.StreamIdentityMetadataKey: id}
	stream := testnats.CreateStream(t, js, config)
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	readers := []struct{ name, subject, event string }{
		{wakeTestPublicProject, "notifications.legion.capture.wake", "public"},
		{wakeTestProject, wakeTestPrivate, "private"},
	}
	boundary := publishWakeTestFact(t, js, readers[0].subject, "before-fresh-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, WakeTrustRecord{Project: spec.Project, Stream: notificationStream,
		StreamID: id, Sequence: boundary.Sequence})
	literal := func(stage string) []jetstream.ConsumerConfig {
		t.Helper()
		configs := make([]jetstream.ConsumerConfig, len(readers))
		for i, reader := range readers {
			info := heldInfo(t, stream, reader.name)
			if info == nil || info.Name != reader.name || info.Config.FilterSubject != reader.subject {
				t.Fatalf("%s: project wake durable %s = %+v, want it under its literal name on %s", stage, reader.name, info, reader.subject)
			}
			configs[i] = info.Config
		}
		for _, name := range consumerNames(t, stream) {
			if strings.HasPrefix(name, wakeTestPublicProject) && strings.Contains(name, "~") {
				t.Fatalf("%s: the stream holds %s, a generation name of a project wake durable", stage, name)
			}
		}
		family := rigFamily()
		var records int
		if err := pool.QueryRow(ctx, `select count(*) from intake_consumers where logical = $1 or logical = $2`,
			consumernames.PGKey(family, readers[0].name), consumernames.PGKey(family, readers[1].name)).Scan(&records); err != nil || records != 0 {
			t.Fatalf("%s: selection records of the project wake durables = %d, %v; want none", stage, records, err)
		}
		return configs
	}
	floors := make([]*jetstream.PubAck, len(readers))
	for i, reader := range readers {
		floors[i] = publishWakeTestFact(t, js, reader.subject, "after-fresh-boundary-"+reader.event)
	}
	first := openIntake(t, js, pool, spec)
	configs := literal("the first start")
	for i, reader := range readers {
		if configs[i].OptStartSeq != boundary.Sequence+1 {
			t.Fatalf("project wake durable %s starts at %d, want the first sequence after boundary %d", reader.name, configs[i].OptStartSeq, boundary.Sequence)
		}
	}
	for _, reader := range readers {
		if _, err := first.names.again(ctx, reader.name); err == nil {
			t.Fatalf("control: the fresh naming found %s under its literal name, so this check cannot tell the lookups apart", reader.name)
		}
		lookup, stopLookup := context.WithTimeout(ctx, testwait.Bounded(t, 30*time.Second, time.Second))
		again, err := lookUpAgain(lookup, first.lookup(reader.name), reader.name, spec.Logger)
		stopLookup()
		if err != nil {
			t.Fatalf("the lookup of project wake durable %s after its consume ended: %v", reader.name, err)
		}
		if got := again.CachedInfo().Name; got != reader.name {
			t.Fatalf("the lookup of project wake durable %s after its consume ended found %s", reader.name, got)
		}
	}
	applied := make(chan string, 4)
	stop := runConsumers(t, first, wakeTestHandler(applied))
	requireBoth := func(prefix string) {
		t.Helper()
		got := []string{testwait.Receive(t, "a project wake", applied), testwait.Receive(t, "a project wake", applied)}
		slices.Sort(got)
		if want := []string{prefix + "-private", prefix + "-public"}; !slices.Equal(got, want) {
			t.Fatalf("applied %v, want %v", got, want)
		}
	}
	requireBoth("after-fresh-boundary")
	for i, reader := range readers {
		assertAcknowledgedThrough(t, stream, reader.name, floors[i])
	}
	first.saveWakeFloors(ctx, make(map[string]uint64))
	for i, reader := range readers {
		var saved uint64
		if err := pool.QueryRow(ctx, `select stream_seq from wake_ack_floors where consumer = $1 and stream_id = $2`,
			reader.name, id).Scan(&saved); err != nil || saved != floors[i].Sequence {
			t.Fatalf("saved floor of %s = %d, %v; want %d", reader.name, saved, err, floors[i].Sequence)
		}
	}
	stop()
	first.Close()

	openIntake(t, js, pool, spec).Close()
	for i, restarted := range literal("a restart") {
		if restarted.Durable != configs[i].Durable || restarted.FilterSubject != configs[i].FilterSubject ||
			restarted.DeliverPolicy != configs[i].DeliverPolicy || restarted.OptStartSeq != configs[i].OptStartSeq {
			t.Fatalf("a restart changed project wake durable %s from %+v to %+v", readers[i].name, configs[i], restarted)
		}
	}

	later := make([]*jetstream.PubAck, len(readers))
	for i, reader := range readers {
		if err := stream.DeleteConsumer(ctx, reader.name); err != nil {
			t.Fatal(err)
		}
		later[i] = publishWakeTestFact(t, js, reader.subject, "after-fresh-restart-"+reader.event)
	}
	defer runConsumers(t, openIntake(t, js, pool, spec), wakeTestHandler(applied))()
	for i, recreated := range literal("the start after an operator deleted both") {
		if recreated.OptStartSeq != floors[i].Sequence+1 {
			t.Fatalf("project wake durable %s starts at %d, want the first sequence after its saved floor %d", readers[i].name, recreated.OptStartSeq, floors[i].Sequence)
		}
	}
	requireBoth("after-fresh-restart")
	for i, reader := range readers {
		assertAcknowledgedThrough(t, stream, reader.name, later[i])
	}
}
