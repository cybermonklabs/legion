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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
		for _, row := range []struct {
			name    string
			runs    bool
			newer   string
			applied []string
		}{
			{"lost while the daemon is stopped", false, "newer", []string{"newer"}},
			{"lost while the daemon runs", true, "newer", []string{"newer"}},
			{"with the place of a newer wake that ended early", false, "nobody", nil},
		} {
			t.Run(reader.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				pool := migratedPool(t)
				createWrites(t, pool)
				js, stream := ownWakeStream(t)
				spec := consumerSpec(&lockedBuffer{})
				spec.AckWait, spec.NakDelay = testwait.Remaining(t), time.Hour
				spec.KnowsSession = func(_ context.Context, _ pgx.Tx, session string) (bool, error) { return session != "nobody", nil }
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
				newer := publish(t, js, reader.subject, nativeWakeEnvelope(t, row.newer))
				testwait.Eventually(t, "the daemon's place at the newer wake, past the one that waits", func() (at bool) {
					if err := pool.QueryRow(ctx, `select exists (select from consumer_positions where consumer = $1 and stream_seq = $2)`,
						reader.name, int64(newer.Sequence)).Scan(&at); err != nil {
						t.Fatal(err)
					}
					return at
				})
				if row.runs {
					if err := stream.DeleteConsumer(ctx, reader.name); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the end of the run whose reader is deleted", ended); err == nil {
						t.Fatal("the run ended with no error although its reader is gone")
					}
				}
				stop()
				if !row.runs {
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
				failure, found := intakeRecordOf(t, pool, reader.name, older.Sequence)
				if !reader.kept {
					wantWakesApplied(t, pool, append(row.applied, "last")...)
					if !found || !failure.GivenUpAt.IsZero() {
						t.Errorf("the failure of the wake that is not read again is %+v (found %t), want it open for the sweep", failure, found)
					}
					return
				}
				wantWakesApplied(t, pool, append(row.applied, "older", "last")...)
				if got := place.Load(); got != int64(newer.Sequence) {
					t.Errorf("the daemon's place while it applied the older wake %d is %d, want it kept at the newer wake, %d", older.Sequence, got, newer.Sequence)
				}
				if found {
					t.Errorf("the applied wake leaves the open failure %+v", failure)
				}
			})
		}
	}
}

func TestEndedWakesWriteTheirPlaceOnceASecond(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	createWrites(t, pool)
	clock := clocktest.New(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC))
	run := productionRun(t, pool, &lockedBuffer{}, clock)
	run.spec.KnowsSession = func(_ context.Context, _ pgx.Tx, session string) (bool, error) {
		return !strings.HasPrefix(session, "nobody"), nil
	}
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if fact.(ListenerWake).Session == "fails" {
			return Result{}, errAlwaysFails
		}
		return factMarks().Apply(ctx, tx, fact)
	})
	write := func(statement string) func() {
		return func() {
			if _, err := pool.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, step := range []struct {
		name      string
		before    func()
		wake      string
		seq       uint64
		delivered uint64
		acked     bool
		place     int64
	}{
		{"the first ended wake", nil, "nobody-1", 1, 1, true, 1},
		{"the next one within the second", nil, "nobody-2", 2, 1, true, 1},
		{"an applied wake within the second", nil, "applied", 3, 1, true, 3},
		{"its copy within the second", nil, "applied", 4, 1, true, 3},
		{"a wake whose handler fails", nil, "fails", 5, 1, false, 3},
		{"the same wake within the second, ended by its other copy", write(`insert into processed_events (source, event_id) values ('envoy', 'fails')`), "fails", 5, 2, true, 5},
		{"an ended wake a second later", func() { clock.Advance(time.Second) }, "nobody-6", 6, 1, true, 6},
		{"an ended wake whose place is not written", func() {
			clock.Advance(time.Second)
			write(`alter table consumer_positions rename to consumer_positions_away`)()
		}, "nobody-7", 7, 1, false, 6},
		{"the same wake delivered again", nil, "nobody-7", 7, 2, true, 7},
	} {
		if step.before != nil {
			step.before()
		}
		delivery := newDelivery(t, ownPublicWakes.name, ownPublicWakes.subject, nativeWakeEnvelope(t, step.wake), step.seq, clock.Now()).deliveredAgain(step.delivered)
		acked := consumeDelivery(ctx, delivery, run, handler)
		write(`alter table if exists consumer_positions_away rename to consumer_positions`)()
		if acks, _, naks := delivery.asked(); acked != step.acked || acks+len(naks) != 1 || (acks == 1) != step.acked {
			t.Fatalf("%s: the delivery ended %t with %d acks and %d naks, want it acknowledged %t", step.name, acked, acks, len(naks), step.acked)
		}
		if _, open := intakeRecordOf(t, pool, ownPublicWakes.name, step.seq); open == step.acked {
			t.Fatalf("%s: the wake has an open failure %t, want %t", step.name, open, !step.acked)
		}
		if place := storedStreamSeq(t, pool, ownPublicWakes.name); place != step.place {
			t.Fatalf("%s: the daemon's place is %d, want %d", step.name, place, step.place)
		}
	}
	wantWakesApplied(t, pool, "applied")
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
			spec.AckWait, spec.NakDelay = testwait.Remaining(t), 10*time.Millisecond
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
	spec.AckWait, spec.NakDelay, spec.NakDelayCap = testwait.Remaining(t), 10*time.Millisecond, 10*time.Millisecond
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

func TestADiscardWhileACopyWaitsForTheBarrierHoldsThatCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		discard bool
		applied []string
	}{
		{"discarded while the copy waits", true, nil},
		{"control: not discarded", false, []string{"the-wake"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			createWrites(t, pool)
			js, stream := ownWakeStream(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.AckWait = testwait.Remaining(t)
			envelope := nativeWakeEnvelope(t, "the-wake")
			given := storedGiveUp(t, pool, ownPublicWakes.name, ownPublicWakes.subject, envelope, 100, 21)

			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := treelock.HoldExclusiveForTests(ctx, holder, testpg.Project); err != nil {
				t.Fatal(err)
			}
			var pid int32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			startConsume(t, js, spec, pool, factMarks())
			sent := publish(t, js, sharedWakes.subject, envelope)
			testwait.Eventually(t, "the copy to wait behind the project's barrier", func() bool {
				var waits bool
				if err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
					where $1::int = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			})
			if row.discard {
				if _, err := giveUpsOf(t, pool, spec).Discard(ctx, record.IntakeSelector{ID: given.ID}, "the operator", "nobody waits for it"); err != nil {
					t.Fatal(err)
				}
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}

			assertAcknowledgedThrough(t, stream, sharedWakes.name, sent)
			if applied := writeHandlers(t, pool); !slices.Equal(applied, row.applied) {
				t.Errorf("applied the wakes %q, want %q", applied, row.applied)
			}
			if _, marks := processedFacts(t, pool, "envoy", "the-wake"); marks != len(row.applied) {
				t.Errorf("the wake has %d marks, want %d", marks, len(row.applied))
			}
			if place := storedStreamSeq(t, pool, sharedWakes.name); place != int64(sent.Sequence) {
				t.Errorf("the daemon's place is %d, want the wake, %d", place, sent.Sequence)
			}
		})
	}
}

func TestAReplayAfterTheOtherCopyWasDiscarded(t *testing.T) {
	t.Parallel()
	ofReader := record.IntakeSelector{Consumer: sharedWakes.name, ThroughSeq: 7}
	type step struct {
		copy    string
		outcome ReplayOutcome
		applied int
	}
	for _, row := range []struct {
		name    string
		discard bool
		steps   []step
	}{
		{"of its reader skips the wake, and of its own id applies it", true,
			[]step{{"the reader", ReplayNoFact, 0}, {"the open copy", ReplayApplied, 1}}},
		{"of the discarded copy applies it, and the open copy ends as already applied", true,
			[]step{{"the discarded copy", ReplayApplied, 1}, {"the reader", ReplayAlreadyApplied, 1}}},
		{"control: with no discard the reader's applies it", false, []step{{"the reader", ReplayApplied, 1}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			createWrites(t, pool)
			spec := consumerSpec(&lockedBuffer{})
			spec.AckWait = testwait.Remaining(t)
			giveUps := giveUpsOf(t, pool, spec, factMarks())
			envelope := nativeWakeEnvelope(t, "the-wake")
			other := storedGiveUp(t, pool, ownPublicWakes.name, ownPublicWakes.subject, envelope, 100, 21)
			open := storedGiveUp(t, pool, sharedWakes.name, sharedWakes.subject, envelope, 7, 21)
			if row.discard {
				if _, err := giveUps.Discard(ctx, record.IntakeSelector{ID: other.ID}, "the operator", "nobody waits for it"); err != nil {
					t.Fatal(err)
				}
			}
			selectors := map[string]record.IntakeSelector{"the reader": ofReader, "the open copy": {ID: open.ID}, "the discarded copy": {ID: other.ID}}
			for _, step := range row.steps {
				answer, err := giveUps.Replay(ctx, selectors[step.copy], "the controller")
				if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != step.outcome || answer.Remaining != 0 {
					t.Fatalf("the replay of %s = %+v, %v; want it %s with none left", step.copy, answer, err, step.outcome)
				}
				if applied := writeCount(t, pool); applied != step.applied {
					t.Fatalf("after the replay of %s the wake is applied %d times, want %d", step.copy, applied, step.applied)
				}
				if _, marks := processedFacts(t, pool, "envoy", "the-wake"); marks != step.applied {
					t.Fatalf("after the replay of %s the wake has %d marks, want %d", step.copy, marks, step.applied)
				}
				if step.outcome != ReplayNoFact {
					continue
				}
				skipped, _ := intakeRecordOf(t, pool, sharedWakes.name, 7)
				if skipped.ClosedHow != record.IntakeDiscarded || skipped.DiscardedBy != "the controller" || skipped.DiscardedAt.IsZero() ||
					!strings.Contains(skipped.DiscardReason, fmt.Sprintf("give-up %d", other.ID)) {
					t.Fatalf("the skipped record = %+v, want it discarded by the controller for the discard of give-up %d", skipped, other.ID)
				}
			}
		})
	}
}

func TestOnlyTheCopyThatAppliedAKeptRoleWakeAsksForItsReload(t *testing.T) {
	t.Parallel()
	const role = "legion-capture-capture-208-implementer"
	const again = "an intake fact was delivered again and dropped as already applied"
	for _, row := range []struct {
		name    string
		discard bool
		refuse  int64
		reloads int64
		lines   int
	}{
		{"two copies", false, 0, 1, 0},
		{"control: the copy that applied comes back, since its first reload failed", false, 1, 2, 1},
		{"a wake that somebody discarded before its second delivery", true, 0, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			createWrites(t, pool)
			js, stream := ownWakeStream(t)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.AckWait = testwait.Remaining(t)
			var reloads atomic.Int64
			spec.HandoffIssue = func(_ context.Context, hint IssueHint, complete func(error)) bool {
				if hint.Issue != "CAPTURE-208" || !hint.Reload {
					t.Errorf("the hand-off of a kept role wake = %+v, want a reload of CAPTURE-208", hint)
				}
				if reloads.Add(1) <= row.refuse {
					complete(errors.New("Dispatch did not answer"))
				} else {
					complete(nil)
				}
				return true
			}
			envelope := envelopeJSON(t, "the-wake", "envoy", fmt.Sprintf(`{"kind":%q,"role":%q,"kept":true,"at":%d}`, ListenerWakeRole, role, time.Now().UnixMilli()))
			discard := func() error {
				given := storedGiveUp(t, pool, ownPrivateWakes.name, ownPrivateWakes.subject, envelope, 100, 21)
				_, err := giveUpsOf(t, pool, spec).Discard(ctx, record.IntakeSelector{ID: given.ID}, "the operator", "nobody waits for it")
				return err
			}
			var applies atomic.Int64
			startConsume(t, js, spec, pool, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
				if applies.Add(1) == 1 && row.discard {
					return Result{}, errors.Join(errors.New("the first delivery fails"), discard())
				}
				return factMarks().Apply(ctx, tx, fact)
			}))
			shared := publish(t, js, sharedWakes.subject, envelope)
			assertAcknowledgedThrough(t, stream, sharedWakes.name, shared)
			if failure, open := intakeRecordOf(t, pool, sharedWakes.name, shared.Sequence); open {
				t.Errorf("the acknowledged wake leaves the failure %+v", failure)
			}
			assertAcknowledgedThrough(t, stream, ownPublicWakes.name, publish(t, js, ownPublicWakes.subject, envelope))
			if got := reloads.Load(); got != row.reloads {
				t.Errorf("the issue was reloaded %d times, want %d", got, row.reloads)
			}
			if got := strings.Count(logs.String(), again); got != row.lines {
				t.Errorf("%d lines say %q, want %d:\n%s", got, again, row.lines, logs)
			}
		})
	}
}

// TestOldWakesReadAgainTakeNoFactLock and TestOnlyTheCopyThatAppliedAKeptRoleWakeAsksForItsReload keep
// an exact count behind a window far above the handler's own work: one counts how often old wakes that
// are read again take the fact lock, the other counts the reloads and the duplicate lines of a wake's
// two copies. Both set spec.AckWait to testwait.Remaining(t). Over 2,000 old wakes read again on a
// machine with 2 processors, one took 2.7 ms on average with its acknowledgement in the slowest of
// three runs, and each row of the two tests took 18 s or less with its server's start in it.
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
