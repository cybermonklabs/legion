package intake

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
			malformed, err := js.Publish(ctx, row.subject, []byte("{"))
			if err != nil {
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
			put(legionWakeSubject, "shared-and-project", good)
			sharedSeq := put(legionWakeSubject, "shared-only", good)
			put(row.subject, "shared-and-project", good)
			trustedMalformed, err := js.Publish(ctx, row.subject, []byte("{"))
			if err != nil {
				t.Fatal(err)
			}
			projectSeq := put(row.subject, "project-only", good)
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
	deliver := func(body []byte) (jetstream.Msg, *jetstream.MsgMetadata) {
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
	p := active.projectWake.Load()
	if p == nil {
		t.Fatal("project wake durable not active")
	}
	newer, newerMeta := deliver(eventBody("newer"))
	unverified, unverifiedMeta := deliver(eventBody("legacy"))
	malformedNew, malformedNewMeta := deliver([]byte("{"))
	evidence := func(message jetstream.Msg, meta *jetstream.MsgMetadata, verify bool) record.IntakeMessage {
		t.Helper()
		run := consumerRun{spec: spec}
		if verify {
			run.wakeStreamID, err = active.projectWakeEvidence(ctx, p, meta)
			if err != nil || run.wakeStreamID != streamID {
				t.Fatalf("server stream evidence = %q, %v", run.wakeStreamID, err)
			}
		}
		return run.intakeMessage(message, meta, "envoy", "")
	}
	oldRecord := storedGiveUpOf(t, pool, evidence(old, oldMeta, true), 1)
	newRecord := storedGiveUpOf(t, pool, evidence(newer, newerMeta, true), 1)
	legacyRecord := storedGiveUpOf(t, pool, evidence(unverified, unverifiedMeta, false), 1)
	oldMalformedRecord := storedUndecodableOf(t, pool, evidence(malformedOld, malformedOldMeta, true), "invalid envelope")
	newMalformedRecord := storedUndecodableOf(t, pool, evidence(malformedNew, malformedNewMeta, true), "invalid envelope")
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
	config.Sequence = newerMeta.Sequence.Stream
	write()
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wakeTrustFor(ctx, testpg.ForProject(pool), spec.Project, spec.WakeTrustFile, info); err == nil {
		t.Fatal("later capture replaced the retained boundary")
	}
	if err := os.Remove(spec.WakeTrustFile); err != nil {
		t.Fatal(err)
	}
	original, err := wakeTrustFor(ctx, testpg.ForProject(pool), spec.Project, spec.WakeTrustFile, info)
	if err != nil || original.Sequence != oldMeta.Sequence.Stream {
		t.Fatalf("retained boundary after the conflict = %+v, %v; want sequence %d", original, err, oldMeta.Sequence.Stream)
	}
}

func TestWakeTrustCommitsBeforeItCreatesTheProjectConsumer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	js := testnats.InProcessJetStream(t)
	const streamID = "wake-activation"
	const subject = "private.CAPTURE.notifications.legion.capture.wake"
	const name = "legion-go-CAPTURE-wake-project"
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
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(ctx, `lock table wake_trust in share mode`); err != nil {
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
	testwait.Eventually(t, "the activation insert waits on the database lock", func() bool {
		var waiting bool
		err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid))
			and query like 'insert into wake_trust%')`, holder).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if _, err := stream.Consumer(ctx, name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("project consumer lookup before the boundary committed = %v; want no consumer", err)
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
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	got := consumer.CachedInfo().Config
	if got.FilterSubject != subject || got.OptStartSeq != ack.Sequence+1 || got.DeliverPolicy != jetstream.DeliverByStartSequencePolicy {
		t.Fatalf("project consumer = %+v; want filter %q starting after %d", got, subject, ack.Sequence)
	}
}

func TestRecreatedWakeReadersKeepTheirOwnStartRules(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	const (
		streamID   = "wake-recreate"
		generation = "dispatch.stream-generation"
		private    = "private.CAPTURE.notifications.legion.capture.wake"
		shared     = "legion-go-CAPTURE-wake"
		project    = "legion-go-CAPTURE-wake-project"
	)
	config := jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.legion.*.wake"},
		Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: streamID, generation: "8"}}
	stream := testnats.CreateStream(t, js, config)
	pool := migratedPool(t)
	txPool := testpg.ForProject(pool)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	data, err := json.Marshal(WakeTrustRecord{Project: spec.Project, Stream: notificationStream, StreamID: streamID, Private: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spec.WakeTrustFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() *Consumers {
		t.Helper()
		readers, err := OpenConsumers(ctx, js, txPool, spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(readers.Close)
		return readers
	}
	consumer := func(name string) jetstream.Consumer {
		t.Helper()
		durable, err := stream.Consumer(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return durable
	}
	put := func(subject, id string) uint64 {
		t.Helper()
		ack, err := js.Publish(ctx, subject, envelopeJSON(t, id, "envoy", `{"kind":"agent_message","session":"real","at":1793610000000}`))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	read := func(durable jetstream.Consumer) *jetstream.MsgMetadata {
		t.Helper()
		message, err := durable.Next(jetstream.FetchMaxWait(testwait.Remaining(t)))
		if err != nil {
			t.Fatal(err)
		}
		position, err := message.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		return position
	}
	old := open()
	baseline := put(legionWakeSubject, "shared-before-pause")
	projectFloor := put(private, "project-before-pause")
	sharedPosition := read(consumer(shared))
	if sharedPosition.Sequence.Stream != baseline || read(consumer(project)).Sequence.Stream != projectFloor {
		t.Fatal("both readers must settle their own pre-pause wake")
	}
	tx, err := txPool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := record.RecordStreamPosition(ctx, tx, shared, baseline, sharedPosition.Timestamp); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	old.saveWakeFloors(ctx, make(map[string]uint64))
	var storedFloor int64
	if err := pool.QueryRow(ctx, `select stream_seq from wake_ack_floors where consumer = $1 and stream_id = $2`, project, streamID).
		Scan(&storedFloor); err != nil || uint64(storedFloor) != projectFloor {
		t.Fatalf("project checkpoint = %d, %v; want %d", storedFloor, err, projectFloor)
	}
	old.Close()

	// While readers are paused, advance the stream's generation without changing its identity.
	// A stale sequence from an earlier shared durable must not move its time-based restart.
	config.Metadata[generation] = "9"
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatal(err)
	}
	late := put(legionWakeSubject, "shared-during-pause")
	marker := put(legionWakeSubject, "shared-restart-marker")
	projectAfter := put(private, "project-during-pause")
	if _, err := pool.Exec(ctx, `insert into wake_ack_floors (consumer, stream_id, stream_seq)
		values ($1, $2, $3) on conflict (consumer, stream_id) do update set stream_seq = excluded.stream_seq`,
		shared, streamID, int64(late)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{shared, project} {
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	open()

	restartedShared := consumer(shared)
	var sharedSequences []uint64
	for range 3 {
		seq := read(restartedShared).Sequence.Stream
		sharedSequences = append(sharedSequences, seq)
		if seq == marker {
			break
		}
	}
	if !slices.Equal(sharedSequences, []uint64{baseline, late, marker}) {
		t.Errorf("shared wake restart delivered sequences %v; want [%d %d %d]", sharedSequences, baseline, late, marker)
	}
	if got := read(consumer(project)).Sequence.Stream; got != projectAfter {
		t.Errorf("project wake restart delivered sequence %d; want %d after saved floor %d", got, projectAfter, projectFloor)
	}
}
