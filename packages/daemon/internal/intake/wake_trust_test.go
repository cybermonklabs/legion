package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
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
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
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
			family := "notifications.legion.*.wake"
			if row.private {
				family = "private.*.notifications.legion.*.wake"
			}
			line := logLine(logs.String(), "refused a project wake outside the committed boundary",
				"subject_family="+family, fmt.Sprintf("stream_seq=%d", malformed.Sequence))
			if line == "" || strings.Contains(line, row.subject) {
				t.Errorf("project wake refusal must name only family %s at sequence %d:\n%s", family, malformed.Sequence, logs)
			}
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
}

const (
	wakeTestStreamID = "wake-activation"
	wakeTestPrivate  = "private.CAPTURE.notifications.legion.capture.wake"
	wakeTestShared   = "legion-go-CAPTURE-wake"
	wakeTestProject  = "legion-go-CAPTURE-wake-project"
)

func writeWakeTrustRecord(t *testing.T, path string, input WakeTrustRecord) {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	// Match a ConfigMap update: the reader sees either the old record or the complete new one.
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

func TestWakeTrustPrivacyChangeAndDurableLoss(t *testing.T) {
	t.Parallel()
	subjectOf := func(private bool) string {
		if private {
			return wakeTestPrivate
		}
		return "notifications.legion.capture.wake"
	}
	for _, fresh := range []bool{false, true} {
		for _, change := range []struct {
			name     string
			from, to bool
			lost     bool
		}{
			{"refuse-public-to-private", false, true, false},
			{"refuse-private-to-public", true, false, false},
			{"missing-public-to-private", false, true, true},
			{"missing-private-to-public", true, false, true},
		} {
			mode := "fixed"
			if fresh {
				mode = "fresh"
			}
			t.Run(mode+"/"+change.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				pool := migratedPool(t)
				logs := &lockedBuffer{}
				spec := consumerSpec(logs)
				var js jetstream.JetStream
				if fresh {
					cutover(t, pool, consumernames.CutoverDone)
					js = testnats.JetStream(t)
					spec = freshSpec(t, logs, js)
				} else {
					js = testnats.InProcessJetStream(t)
				}
				spec.Logger = slog.New(slog.NewJSONHandler(logs, nil))
				stream := testnats.CreateStream(t, js, wakeTestConfig())
				spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
				type boundaryRow struct {
					version  string
					boundary int64
					rows     int
				}
				readBoundaryRow := func() boundaryRow {
					t.Helper()
					var row boundaryRow
					if err := pool.QueryRow(ctx, `select xmin::text || ' ' || ctid::text, boundary, count(*) over ()
						from wake_trust where project = $1`, spec.Project).Scan(&row.version, &row.boundary, &row.rows); err != nil {
						t.Fatalf("read the committed boundary row: %v", err)
					}
					return row
				}
				boundary := publishWakeTestFact(t, js, subjectOf(change.from), "at-the-boundary")
				mount := wakeTestRecord(boundary.Sequence)
				mount.Private = change.from
				writeWakeTrustRecord(t, spec.WakeTrustFile, mount)
				applied := make(chan string, 8)
				requireStoredFloor := func(want uint64) {
					t.Helper()
					if fresh {
						floor := selectionOf(t, pool, wakeTestProject).LastFloor
						if floor == nil || floor.Floor != want {
							t.Fatalf("selected project wake floor = %+v; want %d", floor, want)
						}
					}
					var seq uint64
					if err := pool.QueryRow(ctx, `select stream_seq from wake_ack_floors where consumer = $1 and stream_id = $2`,
						wakeTestProject, wakeTestStreamID).Scan(&seq); err != nil {
						t.Fatalf("read the stored project wake floor: %v", err)
					}
					if seq != want {
						t.Fatalf("stored project wake floor = %d; want %d", seq, want)
					}
				}

				first := openIntake(t, js, pool, spec)
				physical, shared := wakeTestProject, wakeTestShared
				if fresh {
					physical, shared = currentName(t, pool, wakeTestProject), currentName(t, pool, wakeTestShared)
				}
				stop := runConsumers(t, first, wakeTestHandler(applied))
				publishWakeTestFact(t, js, subjectOf(change.from), "before-the-change")
				requireWakeTestFact(t, applied, "before-the-change")
				carried := publishWakeTestFact(t, js, legionWakeSubject, "carried-on-both")
				publishWakeTestFact(t, js, subjectOf(change.to), "carried-on-both")
				publishWakeTestFact(t, js, subjectOf(change.to), "below-the-old-delivery")
				above := publishWakeTestFact(t, js, subjectOf(change.from), "old-delivered-above")
				firstApplied := []string{testwait.Receive(t, "a wake of the first start", applied), testwait.Receive(t, "a wake of the first start", applied)}
				slices.Sort(firstApplied)
				if !slices.Equal(firstApplied, []string{"carried-on-both", "old-delivered-above"}) {
					t.Fatalf("first start applied %v; want the carried wake from the shared subject and the old-subject wake", firstApplied)
				}
				assertAcknowledgedThrough(t, stream, shared, carried)
				assertAcknowledgedThrough(t, stream, physical, above)
				first.saveWakeFloors(ctx, make(map[string]uint64))
				requireStoredFloor(above.Sequence)
				stop()
				first.Close()
				held := heldInfo(t, stream, physical)
				committed := readBoundaryRow()
				if held == nil || committed.rows != 1 || uint64(committed.boundary) != boundary.Sequence {
					t.Fatalf("first start left durable %v and boundary row %+v; want one row at %d", held, committed, boundary.Sequence)
				}

				if change.lost {
					if err := stream.DeleteConsumer(ctx, physical); err != nil {
						t.Fatal(err)
					}
				}
				var changes, deletes, pulls *nats.Subscription
				if !change.lost {
					changes = watchWakeBrokerCalls(t, js.Conn(), "$JS.API.CONSUMER.CREATE."+notificationStream+"."+physical+".>")
					deletes = watchWakeBrokerCalls(t, js.Conn(), "$JS.API.CONSUMER.DELETE."+notificationStream+"."+physical)
					pulls = watchWakeBrokerCalls(t, js.Conn(), "$JS.API.CONSUMER.MSG.NEXT."+notificationStream+"."+physical)
				}
				after := publishWakeTestFact(t, js, subjectOf(change.to), "new-subject-after-the-change")
				mount.Private = change.to
				writeWakeTrustRecord(t, spec.WakeTrustFile, mount)
				second := openIntake(t, js, pool, spec)
				if change.lost {
					if fresh {
						physical = currentName(t, pool, wakeTestProject)
					}
					defer runConsumers(t, second, wakeTestHandler(applied))()
					assertAcknowledgedThrough(t, stream, physical, after)
					got := drainWakeTestFacts(applied)
					if !slices.Equal(got, []string{"below-the-old-delivery", "new-subject-after-the-change"}) {
						t.Errorf("recreated durable applied %v; want the wake below the old filter's floor and the later wake once each", got)
					}
					info := heldInfo(t, stream, physical)
					if info == nil || info.Config.FilterSubject != subjectOf(change.to) || info.Config.OptStartSeq != boundary.Sequence+1 {
						t.Errorf("recreated durable = %+v; want mounted filter %q starting at boundary plus one (%d)", info, subjectOf(change.to), boundary.Sequence+1)
					}
				} else {
					for i := range 2 {
						if i > 0 {
							second = openIntake(t, js, pool, spec)
						}
						stop := runConsumers(t, second, wakeTestHandler(applied))
						sharedWake := publishWakeTestFact(t, js, legionWakeSubject, fmt.Sprintf("shared-during-refusal-%d", i))
						assertAcknowledgedThrough(t, stream, shared, sharedWake)
						waiting := publishWakeTestFact(t, js, subjectOf(change.to), fmt.Sprintf("waiting-during-refusal-%d", i))
						testwait.WithinPolling(t, 10*time.Second, testwait.Poll,
							"the mounted subject adds to the closed durable's backlog", func() bool {
								info := heldInfo(t, stream, physical)
								return info != nil && info.NumPending == uint64(i+2)
							})
						stop()
						if p := second.projectWake.Load(); p != nil {
							t.Errorf("refused privacy opened project intake for %q", p.subject)
						}
						if i == 0 {
							for range 2 {
								if p, err := second.retryProjectWake(ctx); p != nil || err == nil {
									t.Errorf("retry with the same refused privacy returned %v, %v; want closed project intake", p, err)
								}
							}
						}
						second.Close()
						info := heldInfo(t, stream, physical)
						requireWakeStallInputs(t, info, held.AckFloor.Stream)
						if info.Config.FilterSubject != subjectOf(change.to) || !info.Created.Equal(held.Created) ||
							info.Delivered.Consumer != held.Delivered.Consumer || info.Delivered.Stream != held.Delivered.Stream ||
							info.Config.OptStartSeq != held.Config.OptStartSeq || info.NumAckPending != 0 ||
							info.Delivered.Stream >= waiting.Sequence {
							t.Errorf("refused move left %+v; want the same consumer and position, on %q without delivering wake %d", info, subjectOf(change.to), waiting.Sequence)
						}
						requireStoredFloor(above.Sequence)
						if got := drainWakeTestFacts(applied); !slices.Equal(got, []string{fmt.Sprintf("shared-during-refusal-%d", i)}) {
							t.Errorf("while the project lane was closed, applied %v; want only shared intake", got)
						}
					}
					if err := js.Conn().FlushWithContext(ctx); err != nil {
						t.Fatal(err)
					}
					requireWakeBrokerCalls(t, changes, 1)
					requireWakeBrokerCalls(t, deletes, 0)
					requireWakeBrokerCalls(t, pulls, 0)
					from, to := "notifications.legion.*.wake", "private.*.notifications.legion.*.wake"
					if change.from {
						from, to = to, from
					}
					requireWakePrivacyRefusalLog(t, logs.String(), from, to, boundary.Sequence)
				}
				if row := readBoundaryRow(); row != committed {
					t.Fatalf("boundary row after restart = %+v; want the first start's row untouched, %+v", row, committed)
				}
			})
		}
	}
}

func drainWakeTestFacts(applied <-chan string) []string {
	var got []string
	for {
		select {
		case report := <-applied:
			got = append(got, report)
		default:
			slices.Sort(got)
			return got
		}
	}
}

func watchWakeBrokerCalls(t *testing.T, conn *nats.Conn, subject string) *nats.Subscription {
	t.Helper()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return sub
}

func requireWakeBrokerCalls(t *testing.T, sub *nats.Subscription, want int) {
	t.Helper()
	if got, _, err := sub.Pending(); err != nil || got != want {
		t.Errorf("broker calls on %q = %d, %v; want %d", sub.Subject, got, err, want)
	}
}

func requireWakeStallInputs(t *testing.T, info *jetstream.ConsumerInfo, floor uint64) {
	t.Helper()
	if info == nil || info.NumPending+uint64(info.NumAckPending) == 0 || info.AckFloor.Stream != floor {
		t.Fatalf("owner-lane-stall inputs = %+v; want outstanding messages and an unchanged acknowledgement floor of %d", info, floor)
	}
}

func requireWakePrivacyRefusalLog(t *testing.T, logs, from, to string, boundary uint64) {
	t.Helper()
	for line := range strings.SplitSeq(logs, "\n") {
		var entry struct {
			Level             string `json:"level"`
			From              string `json:"from_family"`
			To                string `json:"to_family"`
			CommittedSequence uint64 `json:"committed_boundary"`
			MountedSequence   uint64 `json:"mounted_last_sequence"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Level == "ERROR" &&
			entry.From == from && entry.To == to && entry.CommittedSequence == boundary && entry.MountedSequence == boundary {
			return
		}
	}
	t.Errorf("missing ERROR with subject families %q -> %q and both boundaries at %d:\n%s", from, to, boundary, logs)
}

func TestWakeTrustRejectsInvalidMountsWithoutRevokingAValidBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, refusal string
	}{
		{"later-valid-record", "differs from the committed boundary"},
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
			first := heldInfo(t, stream, wakeTestProject)
			if first == nil {
				t.Fatal("the first start did not open the project durable")
			}
			if row.name == "later-valid-record" || row.name == "malformed" {
				if err := stream.DeleteConsumer(ctx, wakeTestProject); err != nil {
					t.Fatal(err)
				}
			}
			retained := publishWakeTestFact(t, js, wakeTestPrivate, "after-original")
			replacement := wakeTestRecord(retained.Sequence)
			switch row.name {
			case "beyond-the-tail":
				replacement.Private = false
				replacement.Sequence++
			case "wrong-stream":
				replacement.Private = false
				replacement.StreamID = "another-incarnation"
			}
			if row.name == "malformed" {
				if err := os.WriteFile(spec.WakeTrustFile, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				writeWakeTrustRecord(t, spec.WakeTrustFile, replacement)
			}
			mounted := fmt.Sprintf("mounted project=CAPTURE stream=%s envoy_stream_id=%s last_sequence=%d private=%t",
				notificationStream, replacement.StreamID, replacement.Sequence, replacement.Private)
			if row.name == "malformed" {
				mounted = "mounted unreadable"
			}
			applied := make(chan string, 2)
			defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
			if line := logLine(logs.String(), "level=ERROR", "mounted project wake trust record refused", row.refusal,
				fmt.Sprintf("committed project=CAPTURE stream_id=%s boundary=%d", wakeTestStreamID, original.Sequence), mounted); line == "" {
				t.Fatalf("boot did not report the rejected wake trust record with both records:\n%s", logs)
			}
			switch row.name {
			case "later-valid-record":
				held := heldInfo(t, stream, wakeTestProject)
				requireWakeStallInputs(t, held, original.Sequence)
				if held.Config.FilterSubject != wakeTestPrivate || held.NumPending != 1 || held.NumAckPending != 0 {
					t.Fatalf("closed durable after the refused boundary = %+v; want one undelivered wake on %q", held, wakeTestPrivate)
				}
			case "malformed":
				requireProjectWakeAbsent(t, stream)
			default:
				held := heldInfo(t, stream, wakeTestProject)
				if held == nil || held.Config.FilterSubject != wakeTestPrivate || !held.Created.Equal(first.Created) {
					t.Fatalf("invalid mount changed the live durable: %+v; want the existing instance on %q", held, wakeTestPrivate)
				}
			}
			writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(original.Sequence))
			assertAcknowledgedThrough(t, stream, wakeTestProject, retained)
			if held := heldInfo(t, stream, wakeTestProject); held == nil || held.Config.OptStartSeq != original.Sequence+1 {
				t.Fatalf("a rejected mount moved recovery off the committed boundary %d: %v", original.Sequence, held)
			}
			requireWakeTestFact(t, applied, "after-original")
			var boundary uint64
			if err := pool.QueryRow(ctx, `select boundary from wake_trust where project = $1 and stream_id = $2`,
				spec.Project, wakeTestStreamID).Scan(&boundary); err != nil || boundary != original.Sequence {
				t.Fatalf("committed boundary = %d, %v; want original %d", boundary, err, original.Sequence)
			}
		})
	}
}

func TestWakeTrustARefusedMountPointsTheClosedDurableAtTheMountedPrivacy(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, "notifications.legion.capture.wake", "at-the-boundary")
	mount := wakeTestRecord(boundary.Sequence)
	mount.Private = false
	writeWakeTrustRecord(t, spec.WakeTrustFile, mount)
	openIntake(t, js, pool, spec).Close()
	waiting := publishWakeTestFact(t, js, wakeTestPrivate, "waiting-on-the-closed-durable")
	refused := mount
	refused.Private, refused.Sequence = true, waiting.Sequence
	writeWakeTrustRecord(t, spec.WakeTrustFile, refused)
	applied := make(chan string, 2)
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	if line := logLine(logs.String(), "level=ERROR", "mounted project wake trust record refused",
		fmt.Sprintf("committed project=CAPTURE stream_id=%s boundary=%d", wakeTestStreamID, boundary.Sequence),
		fmt.Sprintf("mounted project=CAPTURE stream=%s envoy_stream_id=%s last_sequence=%d private=true",
			notificationStream, wakeTestStreamID, waiting.Sequence)); line == "" {
		t.Fatalf("boot did not report the refused mount with both records:\n%s", logs)
	}
	held := heldInfo(t, stream, wakeTestProject)
	if held == nil || held.Config.FilterSubject != wakeTestPrivate || held.NumPending != 1 || held.NumAckPending != 0 ||
		held.AckFloor.Stream != boundary.Sequence {
		t.Fatalf("closed durable after a refused private mount = %+v; want the private wake pending on %q over floor %d",
			held, wakeTestPrivate, boundary.Sequence)
	}
	select {
	case report := <-applied:
		t.Fatalf("closed project wake intake applied %q", report)
	default:
	}
	shared := publishWakeTestFact(t, js, legionWakeSubject, "shared-after-refusal")
	assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
	requireWakeTestFact(t, applied, "shared-after-refusal")
	requireWakeStallInputs(t, heldInfo(t, stream, wakeTestProject), boundary.Sequence)
	writeWakeTrustRecord(t, spec.WakeTrustFile, mount)
	resumed := publishWakeTestFact(t, js, "notifications.legion.capture.wake", "resumed-on-the-original-subject")
	assertAcknowledgedThrough(t, stream, wakeTestProject, resumed)
	requireWakeTestFact(t, applied, "resumed-on-the-original-subject")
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
				if _, err := pool.Exec(testwait.Context(t), `insert into wake_trust (project, stream_id, boundary)
					values ($1, $2, 100)`, spec.Project, wakeTestStreamID); err != nil {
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

func TestWakeTrustKeepsProjectIntakeClosedUntilAMountGivesItsPrivacy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	config := wakeTestConfig()
	config.MaxConsumers = 4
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
	// The boot commits the boundary but the broker has no place for another durable.
	requireProjectWakeAbsent(t, stream)
	if err := os.Remove(spec.WakeTrustFile); err != nil {
		t.Fatal(err)
	}
	bootLogs := &lockedBuffer{}
	spec.Logger = consumerSpec(bootLogs).Logger
	applied := make(chan string, 2)
	defer startConsume(t, js, spec, pool, wakeTestHandler(applied))()
	if line := logLine(bootLogs.String(), "level=ERROR", "project wake intake refused", "no wake trust record is mounted"); line == "" {
		t.Fatalf("boot did not report the closed project wake intake:\n%s", bootLogs)
	}
	if line := logLine(bootLogs.String(), "open the project wake durable"); line != "" {
		t.Fatalf("boot tried to open the project durable with no mount to give its privacy:\n%s", bootLogs)
	}
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(first.Sequence))
	testwait.Eventually(t, "the retry opens the project durable once the mount is back", func() bool {
		return logLine(bootLogs.String(), "level=ERROR", "project wake intake refused", "open the project wake durable") != ""
	})
	requireProjectWakeAbsent(t, stream)
	if err := stream.DeleteConsumer(ctx, "occupy-last-place"); err != nil {
		t.Fatal(err)
	}
	last := publishWakeTestFact(t, js, wakeTestPrivate, "after-retry")
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		info := heldInfo(t, stream, wakeTestProject)
		return info != nil && info.AckFloor.Stream == last.Sequence
	}) {
		t.Fatalf("the project durable did not retry once the broker had a place for it; boot log:\n%s", bootLogs)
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
	// Hold the table past the ack wait, so an attempt that the ack wait bounds ends before the lock does.
	time.Sleep(2 * spec.AckWait)
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// The next attempt after a refused one comes 10 s later, so 3 s tells the two apart.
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

func TestFreshProjectWakeDurableResumesAfterItsSelectedFloor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, id := freshJetStream(t)
	const subject = "notifications.legion.capture.wake"
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, subject, "before-fresh-boundary")
	writeWakeTrustRecord(t, spec.WakeTrustFile, WakeTrustRecord{Project: spec.Project, Stream: notificationStream,
		StreamID: id, Sequence: boundary.Sequence})
	floor := publishWakeTestFact(t, js, subject, "after-fresh-boundary")
	readers := openIntake(t, js, pool, spec)
	selected := selectionOf(t, pool, wakeTestProject)
	current := selected.Current
	if selected.Start != boundary.Sequence+1 {
		t.Fatalf("fresh project wake durable reserved %d, want the first sequence after boundary %d", selected.Start, boundary.Sequence)
	}
	if !isFresh(wakeTestProject, current) {
		t.Fatalf("project wake selection = %q, want a fresh physical name", current)
	}
	requireProjectWakeAbsent(t, stream)
	info := heldInfo(t, stream, current)
	if info == nil || info.Config.FilterSubject != subject || info.Config.OptStartSeq != boundary.Sequence+1 {
		t.Fatalf("fresh project wake durable = %v, want filter %q starting after %d", info, subject, boundary.Sequence)
	}
	applied := make(chan string, 4)
	stop := runConsumers(t, readers, wakeTestHandler(applied))
	requireWakeTestFact(t, applied, "after-fresh-boundary")
	assertAcknowledgedThrough(t, stream, current, floor)
	readers.saveWakeFloors(ctx, make(map[string]uint64))
	if got := selectionOf(t, pool, wakeTestProject).LastFloor; got == nil || got.Name != current ||
		got.StreamID != sentinelStreamID || got.Floor != floor.Sequence {
		t.Fatalf("selected project wake floor = %+v, want %s/%s at %d", got, sentinelStreamID, current, floor.Sequence)
	}
	stop()
	readers.Close()
	if err := stream.DeleteConsumer(ctx, current); err != nil {
		t.Fatal(err)
	}
	later := publishWakeTestFact(t, js, subject, "after-fresh-restart")
	defer runConsumers(t, openIntake(t, js, pool, spec), wakeTestHandler(applied))()
	next := selectionOf(t, pool, wakeTestProject).Current
	info = heldInfo(t, stream, next)
	if next == current || info == nil || info.Config.OptStartSeq != floor.Sequence+1 {
		t.Fatalf("fresh project wake durable did not restart after selected floor %d: %v", floor.Sequence, info)
	}
	assertAcknowledgedThrough(t, stream, next, later)
	requireWakeTestFact(t, applied, "after-fresh-restart")
}
