package intake

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWakeTrustKeepsTheSharedPathAndAppliesEachTrustedWakeOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		private       bool
	}{
		{"public", "notifications.legion.capture.wake", false},
		{"private", "private.CAPTURE.notifications.legion.capture.wake", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js := testnats.InProcessJetStream(t)
			const streamID = "test-wake-stream"
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream,
				Subjects: []string{"notifications.>", "private.*.notifications.legion.*.wake"},
				Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: streamID}})
			pool := migratedPool(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			base, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatal(err)
			}
			base.Close()
			const shared, project = "legion-go-CAPTURE-wake", "legion-go-CAPTURE-wake-project"
			if _, err := stream.Consumer(ctx, project); !errors.Is(err, jetstream.ErrConsumerNotFound) {
				t.Fatalf("without an activation record, project consumer lookup = %v, want not found", err)
			}
			const good = `{"kind":"agent_message","session":"real","at":1793610000000}`
			const bad = `{"kind":"agent_message","session":"forged","at":1793610000000}`
			put := func(subject, id, payload string) uint64 {
				t.Helper()
				ack, err := js.Publish(ctx, subject, envelopeJSON(t, id, "envoy", payload))
				if err != nil {
					t.Fatal(err)
				}
				return ack.Sequence
			}
			// A retained consumer can have an older position than the trust record. Deliver
			// the pre-boundary forgery through JetStream to exercise refusal, not merely the
			// start position of a newly created durable.
			if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: project, FilterSubject: row.subject,
				AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverAllPolicy}); err != nil {
				t.Fatal(err)
			}
			boundary := put(row.subject, "shared-and-project", bad)
			data, err := json.Marshal(WakeTrustRecord{Project: spec.Project, Stream: notificationStream,
				StreamID: streamID, Sequence: boundary, Private: row.private})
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
			// If the genuine shared copy runs first, the event mark can hide a broken boundary.
			awaitFloor(project, boundary)
			sharedSeq := put(legionWakeSubject, "shared-and-project", good)
			put(row.subject, "shared-and-project", good)
			projectSeq := put(row.subject, "project-only", good)
			awaitFloor(shared, sharedSeq)
			awaitFloor(project, projectSeq)
			mu.Lock()
			slices.Sort(applied)
			if !slices.Equal(applied, []string{"real:project-only", "real:shared-and-project"}) {
				t.Errorf("applied wakes = %v, want one real wake per event and no forged wake", applied)
			}
			mu.Unlock()
		})
	}
}

func TestWakeTrustReplayRefusesOldAndUnverifiedProjectCopies(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	const streamID = "wake-replay-stream"
	const subject = "notifications.legion.capture.wake"
	const name = "legion-go-CAPTURE-wake-project"
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>"}, Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: streamID}})
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = testwait.Remaining(t)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	c, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: name, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(event string) (jetstream.Msg, *jetstream.MsgMetadata) {
		t.Helper()
		if _, err := js.Publish(ctx, subject, envelopeJSON(t, event, "envoy", `{"kind":"agent_message","session":"real","at":1793610000000}`)); err != nil {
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
	old, oldMeta := deliver("old")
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
	p := active.projectWake.Load()
	if p == nil {
		t.Fatal("project wake durable not active")
	}
	newer, newerMeta := deliver("newer")
	unverified, unverifiedMeta := deliver("legacy")
	save := func(message jetstream.Msg, meta *jetstream.MsgMetadata, verify bool) record.IntakeFailure {
		t.Helper()
		run := consumerRun{spec: spec}
		if verify {
			run.wakeStreamID, err = active.projectWakeEvidence(ctx, p, meta)
			if err != nil || run.wakeStreamID != streamID {
				t.Fatalf("server stream evidence = %q, %v", run.wakeStreamID, err)
			}
		}
		return storedGiveUpOf(t, pool, run.intakeMessage(message, meta, "envoy", ""), 1)
	}
	oldRecord := save(old, oldMeta, true)
	newRecord := save(newer, newerMeta, true)
	legacyRecord := save(unverified, unverifiedMeta, false)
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
	}{{oldRecord.ID, ReplayFailed}, {legacyRecord.ID, ReplayFailed}, {newRecord.ID, ReplayApplied}} {
		answer, err := replay.Replay(ctx, record.IntakeSelector{ID: check.id}, "operator")
		if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != check.want {
			t.Fatalf("replay %d = %+v, %v, want %s", check.id, answer, err, check.want)
		}
	}
	if !slices.Equal(got, []string{"newer"}) {
		t.Fatalf("wake effects during replay = %v, want only the verified wake above the boundary", got)
	}
	config.Sequence = newerMeta.Sequence.Stream
	write()
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wakeTrustFor(ctx, testpg.ForProject(pool), spec.Project, spec.WakeTrustFile, info); err == nil {
		t.Fatal("later capture replaced the retained boundary")
	}
}
