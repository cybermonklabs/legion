package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type wakeReader struct{ name, subject string }

var (
	ownPublicWakes  = wakeReader{"legion-go-CAPTURE-wake-project", "notifications.legion.capture.wake"}
	ownPrivateWakes = wakeReader{"legion-go-CAPTURE-private-wake", "private.CAPTURE.notifications.legion.wake"}
	sharedWakes     = wakeReader{"legion-go-CAPTURE-wake", "notifications.legion.wake"}
	ownWakes        = []wakeReader{ownPublicWakes, ownPrivateWakes}
)

func ownWakeStreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}}
}

func ownWakeStream(t *testing.T) (jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	js := testnats.JetStream(t)
	return js, testnats.CreateStream(t, js, ownWakeStreamConfig())
}

func DaemonLoginHub(t *testing.T, scope string, projects ...string) *testnatscallout.Hub {
	t.Helper()
	return testnatscallout.Start(t, "daemon/-/"+scope+"="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, projects...))
}

func DaemonLogin(t *testing.T, hub *testnatscallout.Hub, scoped bool, logger *slog.Logger) func(context.Context, string) (*nats.Conn, error) {
	t.Helper()
	file := daemonGrantTokenFile(t)
	options := []nats.Option{natsauth.LogEvents(logger)}
	if scoped {
		options = append(options, nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
	}
	return func(_ context.Context, name string) (*nats.Conn, error) {
		conn, err := natsauth.ConnectService([]string{hub.URL()}, file, natsauth.ServiceTokenFileKey,
			natsauth.ConnectionName(name, "0123456789abcdef0123456789abcdef01234567"), options...)
		if err == nil {
			t.Cleanup(conn.Close)
		}
		return conn, err
	}
}

func wantWakesApplied(t *testing.T, pool *pgxpool.Pool, want ...string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d wakes applied", len(want)), func() bool { return len(writeHandlers(t, pool)) >= len(want) })
	if got := writeHandlers(t, pool); !slices.Equal(got, want) {
		t.Fatalf("applied the wakes %q, want %q", got, want)
	}
}

func TestEachDaemonReadsItsProjectsOwnWakesUnderFixedNames(t *testing.T) {
	t.Parallel()
	for _, login := range []struct {
		name, scope string
		scoped      bool
	}{
		{name: "the login of every project", scope: "*"},
		{name: "the login of every project with the scoped intake", scope: "*", scoped: true},
		{name: "the login of its own project", scope: "-", scoped: true},
	} {
		for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
			t.Run(fmt.Sprintf("%s, %s names", login.name, mode), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				logs := &lockedBuffer{}
				spec := consumerSpec(logs)
				spec.Logger = slog.New(slog.NewTextHandler(logs, nil))
				spec.Names, spec.Scoped = mode, login.scoped
				hub := DaemonLoginHub(t, login.scope, spec.Project)
				admin, err := jetstream.New(hub.Admin(t))
				if err != nil {
					t.Fatal(err)
				}
				stream, err := admin.CreateStream(ctx, ownWakeStreamConfig())
				if err != nil {
					t.Fatal(err)
				}
				spec.Connect = DaemonLogin(t, hub, login.scoped, spec.Logger)
				pool := migratedPool(t)
				createWrites(t, pool)
				if mode == consumernames.ModeFresh {
					cutover(t, pool, consumernames.CutoverDone)
				}
				for _, reader := range ownWakes {
					publish(t, admin, reader.subject, nativeWakeEnvelope(t, "stored before the first start of "+reader.name))
				}

				conn, err := spec.Connect(ctx, "legion-daemon "+spec.Project)
				if err != nil {
					t.Fatalf("connect the daemon: %v\n%s", err, hub.ServiceLog())
				}
				js, err := jetstream.New(conn)
				if err != nil {
					t.Fatal(err)
				}
				consumers := openIntake(t, js, pool, spec)
				t.Cleanup(consumers.Close)
				lags := consumers.Lag(ctx)
				runConsumers(t, consumers, factMarks())
				for _, reader := range ownWakes {
					if lag := lagNamed(t, lags, reader.name); lag.Waiting != 1 {
						t.Errorf("the lag of %s before it reads = %+v, want the one wake stored before it was made", reader.name, lag)
					}
					last := publish(t, admin, reader.subject, nativeWakeEnvelope(t, "stored on "+reader.subject))
					assertAcknowledgedThrough(t, stream, reader.name, last)
					if config := consumerInfo(t, stream, reader.name).Config; config.FilterSubject != reader.subject || config.DeliverPolicy != jetstream.DeliverAllPolicy {
						t.Errorf("%s reads %q by the deliver policy %v, want %q from its beginning", reader.name, config.FilterSubject, config.DeliverPolicy, reader.subject)
					}
				}
				if applied := writeHandlers(t, pool); len(applied) != 4 {
					t.Errorf("the daemon applied %q, want both wakes of each of its two subjects", applied)
				}
				for _, name := range consumerNames(t, stream) {
					if slices.ContainsFunc(ownWakes, func(reader wakeReader) bool { return isFresh(reader.name, name) }) {
						t.Errorf("the stream holds %s, a changing name of a reader that keeps its fixed one", name)
					}
				}
				if mode == consumernames.ModeFresh {
					if current := currentName(t, pool, sharedWakes.name); !isFresh(sharedWakes.name, current) {
						t.Errorf("control: %s selects %s, want a changing name", sharedWakes.name, current)
					}
					for _, reader := range ownWakes {
						if _, _, err := storeOf(t, rigFamily(), pool).Read(ctx, reader.name); !errors.Is(err, consumernames.ErrNoRecord) {
							t.Errorf("the selection record of %s: %v, want none", reader.name, err)
						}
					}
				}
				if refused := daemonGrantRefusals(logs, hub, spec.Project); refused != "" {
					t.Errorf("the hub refused the daemon:\n%s", refused)
				}
			})
		}
	}
}

func TestALostReaderOfOwnWakesTakesAnOlderWakeThatWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		wakeReader
		kept bool
	}{{ownPublicWakes, true}, {ownPrivateWakes, true}, {sharedWakes, false}} {
		for _, runs := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, lost while the daemon runs %t", reader.name, runs), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				pool := migratedPool(t)
				createWrites(t, pool)
				js, stream := ownWakeStream(t)
				spec := consumerSpec(&lockedBuffer{})
				spec.NakDelay = time.Hour
				var ready atomic.Bool
				var place atomic.Int64
				handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
					if wake := fact.(ListenerWake); wake.Session == "older" {
						if !ready.Load() {
							return Result{}, errors.New("the older wake waits for its retry")
						}
						seq, err := record.StoredStreamSeq(ctx, tx, reader.name)
						if err != nil {
							return Result{}, err
						}
						place.Store(seq)
					}
					return factMarks().Apply(ctx, tx, fact)
				})
				run := func() (<-chan error, context.CancelFunc) {
					consumers := openIntake(t, js, pool, spec)
					running, cancel := context.WithCancel(ctx)
					ended := make(chan error, 1)
					go func() { ended <- consumers.Run(running, handler) }()
					return ended, cancel
				}

				ended, stop := run()
				older := publish(t, js, reader.subject, nativeWakeEnvelope(t, "older"))
				waitOpenFailures(t, pool, reader.name, older.Sequence)
				newer := publish(t, js, reader.subject, nativeWakeEnvelope(t, "newer"))
				wantWakesApplied(t, pool, "newer")
				if runs {
					if err := stream.DeleteConsumer(ctx, reader.name); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the end of the run whose reader is deleted", ended); err == nil {
						t.Fatal("the run ended with no error although its reader is gone")
					}
				}
				stop()
				if !runs {
					testwait.Receive(t, "the end of the stopped run", ended)
					if err := stream.DeleteConsumer(ctx, reader.name); err != nil {
						t.Fatal(err)
					}
				}

				ready.Store(true)
				ended, stop = run()
				defer func() {
					stop()
					testwait.Receive(t, "the end of the second run", ended)
				}()
				last := publish(t, js, reader.subject, nativeWakeEnvelope(t, "last"))
				assertAcknowledgedThrough(t, stream, reader.name, last)
				if !reader.kept {
					wantWakesApplied(t, pool, "newer", "last")
					return
				}
				wantWakesApplied(t, pool, "newer", "older", "last")
				if got := place.Load(); got != int64(newer.Sequence) {
					t.Errorf("the daemon's place while it applied the older wake %d is %d, want it kept at the newer wake, %d", older.Sequence, got, newer.Sequence)
				}
				if failure, found := intakeRecordOf(t, pool, reader.name, older.Sequence); found {
					t.Errorf("the applied wake leaves the open failure %+v", failure)
				}
			})
		}
	}
}

func TestAFreshDaemonTakesTheWakesThatWaitUnderAnEarlierChangingName(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	createWrites(t, pool)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream := ownWakeStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	earlier, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatal(err)
	}
	generation, err := earlier.open(ctx, jetstream.ConsumerConfig{Durable: ownPrivateWakes.name, FilterSubject: ownPrivateWakes.subject, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	publish(t, js, ownPrivateWakes.subject, nativeWakeEnvelope(t, "applied"))
	waiting := publish(t, js, ownPrivateWakes.subject, nativeWakeEnvelope(t, "waiting"))
	message, err := generation.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into processed_events (source, event_id) values ('envoy', 'applied')`); err != nil {
		t.Fatal(err)
	}
	earlier.close()

	startConsume(t, js, spec, pool, factMarks())
	assertAcknowledgedThrough(t, stream, ownPrivateWakes.name, waiting)
	wantWakesApplied(t, pool, "waiting")
}

func TestAWakeStoredOnTwoSubjectsActsOnceByItsID(t *testing.T) {
	t.Parallel()
	for _, reader := range ownWakes {
		for _, row := range []struct {
			name string
			ids  [2]string
			want int
		}{
			{"one id", [2]string{"the-wake", "the-wake"}, 1},
			{"control: two ids", [2]string{"the-wake", "another-wake"}, 2},
		} {
			t.Run(reader.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				createWrites(t, pool)
				js, stream := ownWakeStream(t)
				startConsume(t, js, consumerSpec(&lockedBuffer{}), pool, factMarks())
				shared := publish(t, js, sharedWakes.subject, nativeWakeEnvelope(t, row.ids[0]))
				own := publish(t, js, reader.subject, nativeWakeEnvelope(t, row.ids[1]))
				assertAcknowledgedThrough(t, stream, sharedWakes.name, shared)
				assertAcknowledgedThrough(t, stream, reader.name, own)
				if got := writeCount(t, pool); got != row.want {
					t.Fatalf("the two copies acted %d times, want %d", got, row.want)
				}
			})
		}
	}
}

func TestADiscardedWakeStaysDiscarded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ reader, copied wakeReader }{
		{ownPublicWakes, sharedWakes}, {ownPrivateWakes, sharedWakes}, {sharedWakes, ownPublicWakes},
	} {
		reader := row.reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			createWrites(t, pool)
			js, stream := ownWakeStream(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.GiveUpDeliveries, spec.GiveUpAfter = 1, time.Nanosecond
			spec.NakDelay = 10 * time.Millisecond
			var broken atomic.Bool
			broken.Store(true)
			handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
				if broken.Load() {
					return Result{}, errAlwaysFails
				}
				return factMarks().Apply(ctx, tx, fact)
			})
			stop := startConsume(t, js, spec, pool, handler)
			envelope := nativeWakeEnvelope(t, "discarded")
			sent := publish(t, js, reader.subject, envelope)
			given := waitGivenUp(t, pool, reader.name, sent.Sequence)
			stop()
			giveUps := giveUpsOf(t, pool, spec, handler)
			if _, err := giveUps.Discard(ctx, record.IntakeSelector{ID: given.ID}, "the operator", "nobody waits for it"); err != nil {
				t.Fatalf("discard the give-up: %v", err)
			}

			broken.Store(false)
			if err := stream.DeleteConsumer(ctx, reader.name); err != nil {
				t.Fatal(err)
			}
			startConsume(t, js, spec, pool, handler)
			copied := publish(t, js, row.copied.subject, envelope)
			later := publish(t, js, reader.subject, nativeWakeEnvelope(t, "later"))
			assertAcknowledgedThrough(t, stream, row.copied.name, copied)
			assertAcknowledgedThrough(t, stream, reader.name, later)
			wantWakesApplied(t, pool, "later")
			if _, marks := processedFacts(t, pool, "envoy", "discarded"); marks != 0 {
				t.Fatalf("the discarded wake has %d marks, want none, or its replay applies nothing", marks)
			}

			answer, err := giveUps.Replay(ctx, record.IntakeSelector{ID: given.ID}, "the operator")
			if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
				t.Fatalf("the replay of the discarded give-up = %+v, %v; want it applied", answer, err)
			}
			wantWakesApplied(t, pool, "later", "discarded")
		})
	}
}

func TestAGivenUpWakeIsTriedOnceWhereItsReaderIsLost(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	js, stream := ownWakeStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelay, spec.NakDelayCap = 10*time.Millisecond, 10*time.Millisecond
	spec.GiveUpDeliveries, spec.GiveUpAfter = 3, time.Nanosecond
	var tries atomic.Int64
	fails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		tries.Add(1)
		return Result{}, errAlwaysFails
	})
	stop := startConsume(t, js, spec, pool, fails)
	sent := publish(t, js, ownPublicWakes.subject, nativeWakeEnvelope(t, "given up"))
	given := waitGivenUp(t, pool, ownPublicWakes.name, sent.Sequence)
	stop()
	before := tries.Load()
	if err := stream.DeleteConsumer(ctx, ownPublicWakes.name); err != nil {
		t.Fatal(err)
	}
	startConsume(t, js, spec, pool, fails)
	assertAcknowledgedThrough(t, stream, ownPublicWakes.name, sent)
	if again := tries.Load() - before; again != 1 {
		t.Errorf("the lost reader tried the wake it had given up %d times, want once", again)
	}
	if records := intakeRecords(t, pool); len(records) != 1 || records[0].ID != given.ID || !records[0].GivenUpAt.Equal(given.GivenUpAt) {
		t.Errorf("the give-ups after the reader was lost = %+v, want the one of before, %+v", records, given)
	}
}

func TestAnotherProjectsDiscardHoldsNoWakeOfThisProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := ownWakeStream(t)
	spec := consumerSpec(&lockedBuffer{})
	envelope := nativeWakeEnvelope(t, "shared")
	other := storedGiveUp(t, pool, "legion-go-OTHER-wake", sharedWakes.subject, envelope, 7, 21)
	if _, err := pool.Exec(ctx, `update intake_failures set project = 'OTHER', closed_at = now(), closed_how = 'discarded', closed_by = 'the operator',
		discarded_at = now(), discarded_by = 'the operator', discard_reason = 'nobody waits for it' where id = $1`, other.ID); err != nil {
		t.Fatal(err)
	}
	startConsume(t, js, spec, pool, factMarks())
	assertAcknowledgedThrough(t, stream, sharedWakes.name, publish(t, js, sharedWakes.subject, envelope))
	wantWakesApplied(t, pool, "shared")
}

func TestOldWakesReadAgainTakeNoFactLock(t *testing.T) {
	t.Parallel()
	const old, unknown = 20, 5
	nobodys := func(session string) bool { return strings.HasPrefix(session, "nobody") }
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if wake, ok := fact.(ListenerWake); ok && nobodys(wake.Session) {
			return Result{Unspent: true}, nil
		}
		return factMarks().Apply(ctx, tx, fact)
	})
	for _, reader := range ownWakes {
		for _, row := range []struct {
			name  string
			knows func(context.Context, pgx.Tx, string) (bool, error)
			locks int64
		}{
			{"the sessions looked up", func(_ context.Context, _ pgx.Tx, session string) (bool, error) { return !nobodys(session), nil }, 0},
			{"control: no session looked up", nil, unknown},
		} {
			t.Run(reader.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				pool := migratedPool(t)
				createWrites(t, pool)
				js, stream := ownWakeStream(t)
				spec := consumerSpec(&lockedBuffer{})
				spec.AckWait, spec.KnowsSession = testwait.Remaining(t), row.knows
				stop := startConsume(t, js, spec, pool, handler)
				for number := range old {
					publish(t, js, reader.subject, nativeWakeEnvelope(t, fmt.Sprintf("old-%d", number)))
				}
				var last *jetstream.PubAck
				for number := range unknown {
					last = publish(t, js, reader.subject, nativeWakeEnvelope(t, fmt.Sprintf("nobody-%d", number)))
				}
				assertAcknowledgedThrough(t, stream, reader.name, last)
				if place := storedStreamSeq(t, pool, reader.name); place != int64(last.Sequence) {
					t.Errorf("the daemon's place after the wake %d of a session nobody holds is %d, want that wake", last.Sequence, place)
				}
				stop()
				dropped := nativeWakeEnvelope(t, "discarded")
				given := storedGiveUp(t, pool, reader.name, reader.subject, dropped, last.Sequence+100, 21)
				if _, err := giveUpsOf(t, pool, spec).Discard(ctx, record.IntakeSelector{ID: given.ID}, "the operator", "nobody waits for it"); err != nil {
					t.Fatal(err)
				}
				last = publish(t, js, reader.subject, dropped)
				if err := stream.DeleteConsumer(ctx, reader.name); err != nil {
					t.Fatal(err)
				}

				locks := &factLocks{}
				traced := pool.Config().Copy()
				traced.ConnConfig.Tracer = locks
				counted, err := pgxpool.NewWithConfig(ctx, traced)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(counted.Close)
				stop = startConsume(t, js, spec, counted, handler)
				defer stop()
				assertAcknowledgedThrough(t, stream, reader.name, last)
				if taken := locks.taken.Load(); taken != row.locks {
					t.Errorf("%d wakes applied before, %d of sessions nobody holds and one discarded took the fact lock %d times, want %d", old, unknown, taken, row.locks)
				}
				if applied := writeCount(t, pool); applied != old {
					t.Errorf("%d wakes stand applied after they were read again, want the %d of the first run", applied, old)
				}
				if _, marks := processedFacts(t, pool, "envoy", "nobody-0"); marks != 0 {
					t.Errorf("a wake of a session nobody holds has %d marks, want none", marks)
				}
				assertAcknowledgedThrough(t, stream, reader.name, publish(t, js, reader.subject, nativeWakeEnvelope(t, "new")))
				if taken, applied := locks.taken.Load(), writeCount(t, pool); applied != old+1 || taken <= row.locks {
					t.Errorf("control: after a new wake %d are applied and the fact lock was taken %d times, want %d and more than %d", applied, taken, old+1, row.locks)
				}
			})
		}
	}
}

func TestADiscardedWakeStaysDiscardedWhereTheReadOfItsDiscardFailsFirst(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := ownWakeStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	envelope := nativeWakeEnvelope(t, "discarded")
	given := storedGiveUp(t, pool, ownPublicWakes.name, ownPublicWakes.subject, envelope, 100, 21)
	if _, err := giveUpsOf(t, pool, spec).Discard(ctx, record.IntakeSelector{ID: given.ID}, "the operator", "nobody waits for it"); err != nil {
		t.Fatal(err)
	}
	startConsume(t, js, spec, pool, factMarks())

	if _, err := pool.Exec(ctx, `alter table intake_failures rename column closed_how to closed_how_unread`); err != nil {
		t.Fatal(err)
	}
	sent := publish(t, js, ownPublicWakes.subject, envelope)
	testwait.Eventually(t, "the wake returned by the failed read, or applied", func() bool {
		return logLine(logs.String(), "read whether the wake still has work", "closed_how", "retry_in") != "" || writeCount(t, pool) != 0
	})
	if _, err := pool.Exec(ctx, `alter table intake_failures rename column closed_how_unread to closed_how`); err != nil {
		t.Fatal(err)
	}
	assertAcknowledgedThrough(t, stream, ownPublicWakes.name, sent)
	if applied := writeHandlers(t, pool); len(applied) != 0 {
		t.Fatalf("applied %q after the read of the discard failed, want nothing", applied)
	}
	assertAcknowledgedThrough(t, stream, ownPublicWakes.name, publish(t, js, ownPublicWakes.subject, nativeWakeEnvelope(t, "new")))
	wantWakesApplied(t, pool, "new")
}

func TestTheProjectsOwnWakeSubjectsDecodeAsItsWakes(t *testing.T) {
	t.Parallel()
	data := nativeWakeEnvelope(t, "session-1")
	for _, row := range []struct {
		subject string
		wake    bool
	}{
		{sharedWakes.subject, true},
		{ownPublicWakes.subject, true},
		{ownPrivateWakes.subject, true},
		{"notifications.legion.other.wake", false},
		{"private.OTHER.notifications.legion.wake", false},
		{"private.CAPTURE.notifications.legion.other.wake", false},
	} {
		decoded, err := decodeMessage(row.subject, "CAPTURE", data, nil)
		_, wake := decoded.Fact.(ListenerWake)
		if wake != row.wake || (err == nil) != row.wake {
			t.Errorf("a wake on %s decodes as %#v, %v; want a wake of CAPTURE %t", row.subject, decoded.Fact, err, row.wake)
		}
	}
}

func TestAFreshDaemonStillWatchesItsDispatchGenerationsConnection(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, _, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	var dispatch atomic.Pointer[nats.Conn]
	connect := spec.Connect
	spec.Connect = func(ctx context.Context, name string) (*nats.Conn, error) {
		conn, err := connect(ctx, name)
		if err == nil && strings.HasPrefix(name, dispatchConsumerName(spec.Project)+"/") {
			dispatch.Store(conn)
		}
		return conn, err
	}
	var gaps atomic.Int64
	spec.DispatchGap = func() { gaps.Add(1) }
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	opened := gaps.Load()
	watching, stop := context.WithCancel(testwait.Context(t))
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		consumers.WatchTaskDispatchConnection(watching)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the end of the watch", ended)
	})
	testwait.Eventually(t, "the watch begun", func() bool { return gaps.Load() > opened })
	begun := gaps.Load()
	if err := dispatch.Load().ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the roster asked for after the Dispatch generation's connection came back", func() bool { return gaps.Load() > begun })
}
