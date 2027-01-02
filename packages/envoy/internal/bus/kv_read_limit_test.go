package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countedReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstReadLimitKey{}, RequestTimeout)
}

func clockedJetStream(t *testing.T, url string, fake *clocktest.Fake) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	client, err := Connect([]string{url}, answered(t, WithClock(fake), WithEnvironment(testnats.SeedOnly("")))...)
	if err != nil {
		t.Fatalf("connect the client the start runs on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return client.Conn, js
}

func setUpJetStream(t *testing.T, url string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the set-up JetStream on %s: %v", url, err)
	}
	return conn, js
}

func readAt(t *testing.T, fake *clocktest.Fake, began <-chan time.Time, ended func() bool, at time.Time, limit time.Duration, what string) {
	t.Helper()
	var got time.Time
	received := func() bool {
		select {
		case got = <-began:
			return true
		default:
			return false
		}
	}
	if !untilOrEnded(t, what+" to begin", ended, received) && !received() {
		t.Fatalf("the call returned before %s began", what)
	}
	if !got.Equal(at) {
		t.Fatalf("%s began at %s on the start's clock, want %s", what, got, at)
	}
	if limit != 0 {
		requireArmed(t, fake, at.Add(limit), fmt.Sprintf("%s's read limit, %s", what, limit))
	}
}

type heldReplyJetStream struct {
	nats.JetStreamContext
	reads    atomic.Int32
	held     chan struct{}
	released <-chan struct{}
}

func (js *heldReplyJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	switch js.reads.Add(1) {
	case 1:
		info, err := js.JetStreamContext.StreamInfo(stream, opts...)
		if err != nil || info.Cluster == nil {
			return info, err
		}
		leaderless := *info
		cluster := *info.Cluster
		cluster.Leader = ""
		leaderless.Cluster = &cluster
		return &leaderless, nil
	case 2:
		js.held <- struct{}{}
		<-js.released
		return nil, nats.ErrTimeout
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

func TestAStartWhoseReadOfTheLeaderIsLostAnswersWithinTheReadLimit(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	cluster := testnats.StartCluster(t, 3)
	config := &nats.KeyValueConfig{Bucket: "envoy_held_read_test", Storage: nats.FileStorage, Replicas: 3}
	setUp, setUpJS := setUpJetStream(t, cluster.Servers[0].URL())
	if _, err := EnsureKeyValue(t.Context(), setUp, setUpJS, config); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	conn, js := clockedJetStream(t, cluster.Servers[0].URL(), fake)
	held := &heldReplyJetStream{JetStreamContext: js, held: make(chan struct{}, 1), released: t.Context().Done()}
	opened := runCall(func() (KeyValue, error) { return EnsureKeyValue(t.Context(), conn, held, config) })
	testwait.Receive(t, "the start's read of the leader that the server never answers", held.held)
	endsOnlyAt(t, fake, start.Add(firstReadLimit), "the lost read's limit", opened.done)
	if _, err := opened.await(t, "the start to answer once its lost read's limit passed"); err != nil {
		t.Fatalf("a start whose read of the leader was lost: %v", err)
	}
	if reads := held.reads.Load(); reads < 3 {
		t.Fatalf("the start read the stream %d times, want the leaderless read, the lost one and one after it: this row holds nothing", reads)
	}
}

type slowReadsJetStream struct {
	nats.JetStreamContext
	clock   clock.Clock
	began   chan time.Time
	done    <-chan struct{}
	lookups atomic.Int32
}

const readDelay = 1500 * time.Millisecond

func (js *slowReadsJetStream) KeyValue(bucket string) (nats.KeyValue, error) {
	js.lookups.Add(1)
	late := js.clock.NewTimer(readDelay)
	defer late.Stop()
	js.began <- js.clock.Now()
	select {
	case <-late.C():
	case <-js.done:
		return nil, errors.New("the row ended")
	}
	return js.JetStreamContext.KeyValue(bucket)
}

func driveSlowReads(t *testing.T, fake *clocktest.Fake, began <-chan time.Time, ended func() bool, start time.Time, delay time.Duration, answered int) time.Time {
	t.Helper()
	at, limit := start, firstReadLimit
	for read := 1; answered > 0; read++ {
		readAt(t, fake, began, ended, at, limit, fmt.Sprintf("read %d", read))
		if delay < limit {
			at = at.Add(delay)
			limit = min(max(firstReadLimit, 3*delay), RequestTimeout)
			answered--
		} else {
			at = at.Add(limit)
			limit = min(2*limit, RequestTimeout)
		}
		fake.Set(at)
	}
	return at
}

func driveOpenReads(t *testing.T, fake *clocktest.Fake, start time.Time, limit, delay time.Duration, sent func(read int, at time.Time, limit time.Duration)) (answered time.Time, reads int) {
	t.Helper()
	at, answered := start, start.Add(delay)
	for read := 1; ; read++ {
		sent(read, at, limit)
		at = at.Add(limit)
		if !at.Before(answered) {
			fake.Set(answered)
			return answered, read
		}
		limit = min(2*limit, RequestTimeout)
		fake.Set(at)
	}
}

func TestAReadSentAgainTakesTheFirstAnswerOfAnyOfItsSends(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		firstEnds  error
		firstAfter time.Duration
		delay      time.Duration
		sends      int
	}{
		{"each send answered after 1 s", nil, 0, time.Second, 2},
		{"each send answered after 4 s", nil, 0, 4 * time.Second, 3},
		{"each send answered after 8 s", nil, 0, 8 * time.Second, 4},
		{"the first send lost and each later one answered after 4 s", nats.ErrTimeout, time.Hour, 4 * time.Second, 4},
		{"the first send given up after the second was sent", nats.ErrTimeout, time.Second, 4 * time.Second, 4},
		{"the first send ended by a reconnect after the second was sent", ErrReconnecting, time.Second, 4 * time.Second, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				ctx, end := context.WithCancel(withReadLimit(context.Background()))
				defer end()
				var sent atomic.Int32
				read := func() (int, error) {
					send := int(sent.Add(1))
					if send == 1 && row.firstEnds != nil {
						select {
						case <-time.After(row.firstAfter):
						case <-ctx.Done():
						}
						return 0, row.firstEnds
					}
					time.Sleep(row.delay)
					return send, nil
				}
				began := time.Now()
				got, err := readAgain(ctx, slog.New(slog.DiscardHandler), "SLOW STREAM.INFO", readLimitOf(ctx), read)
				counts, want := 1, row.delay
				if row.firstEnds != nil {
					counts, want = 2, firstReadLimit+bucketAppliedInterval+row.delay
				}
				if took := time.Since(began); err != nil || got != counts || took != want {
					t.Errorf("the read took the answer of send %d after %s (%v), want that of send %d after %s", got, took, err, counts, want)
				}
				if sends := int(sent.Load()); sends != row.sends {
					t.Errorf("the read was sent %d times, want %d", sends, row.sends)
				}
				if _, err := readAgain(ctx, slog.New(slog.DiscardHandler), "SLOW STREAM.INFO", readLimitOf(ctx), read); err != nil {
					t.Errorf("the next read = %v, want it answered", err)
				}
				if sends := int(sent.Load()) - row.sends; sends != 1 {
					t.Errorf("the next read was sent %d times, want once: the first one's answer set its limit above the delay", sends)
				}
			})
		})
	}
}

func TestAServerThatAnswersEveryReadLateIsStillWaitedFor(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	conn, js := clockedJetStream(t, testnats.URL(t), fake)
	config := &nats.KeyValueConfig{Bucket: "envoy_slow_reads_test", Storage: nats.MemoryStorage}
	if _, err := EnsureKeyValue(t.Context(), conn, js, config); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(config.Bucket) })
	slow := &slowReadsJetStream{JetStreamContext: js, clock: fake, began: make(chan time.Time, 8), done: t.Context().Done()}
	if readDelay <= firstReadLimit || readDelay >= RequestTimeout {
		t.Fatalf("readDelay %s must lie between the first read limit %s and RequestTimeout %s for this row to hold anything", readDelay, firstReadLimit, RequestTimeout)
	}
	opened := runCall(func() (KeyValue, error) { return EnsureKeyValue(t.Context(), conn, slow, config) })
	driveOpenReads(t, fake, start, firstReadLimit, readDelay, func(read int, at time.Time, limit time.Duration) {
		readAt(t, fake, slow.began, opened.ended, at, limit, fmt.Sprintf("lookup %d", read))
	})
	if _, err := opened.await(t, "the start to open the bucket once a lookup was answered"); err != nil {
		t.Fatalf("a start whose every lookup is answered %s late = %v, want it to open the bucket", readDelay, err)
	}
	if lookups := slow.lookups.Load(); lookups < 2 {
		t.Fatalf("lookups sent = %d, want the one that was answered late and one sent before its answer", lookups)
	}
}

type lostUpdateJetStream struct {
	nats.JetStreamContext
	updated   atomic.Bool
	readsLost atomic.Int32
	held      chan struct{}
	released  <-chan struct{}
}

func (js *lostUpdateJetStream) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.updated.CompareAndSwap(false, true) {
		if _, err := js.JetStreamContext.UpdateStream(cfg, opts...); err != nil {
			return nil, err
		}
		return nil, nats.ErrTimeout
	}
	return js.JetStreamContext.UpdateStream(cfg, opts...)
}

func (js *lostUpdateJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.updated.Load() && js.readsLost.Add(1) == 1 {
		js.held <- struct{}{}
		<-js.released
		return nil, nats.ErrTimeout
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

func TestARaiseWhoseAnswerAndNextReadAreLostStillLands(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	cluster := testnats.StartCluster(t, 3)
	const bucket = "envoy_lost_update_test"
	setUp, setUpJS := setUpJetStream(t, cluster.Servers[0].URL())
	if _, err := EnsureKeyValue(t.Context(), setUp, setUpJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	conn, js := clockedJetStream(t, cluster.Servers[0].URL(), fake)
	lost := &lostUpdateJetStream{JetStreamContext: js, held: make(chan struct{}, 1), released: t.Context().Done()}
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, lost, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	})
	testwait.Receive(t, "the first read after the raise, which the server never answers", lost.held)
	moveTo(t, fake, start.Add(firstReadLimit), "the lost read's limit")
	if _, err := raised.await(t, "the raise to land once the lost read's limit passed"); err != nil {
		t.Fatalf("a raise whose answer and next read were lost = %v, want it to land", err)
	}
	if !lost.updated.Load() || lost.readsLost.Load() < 2 {
		t.Fatalf("the raise was sent %v and read %d times after it, want it sent and read again after the lost read: this row holds nothing",
			lost.updated.Load(), lost.readsLost.Load())
	}
}

type scriptedReads struct {
	nats.JetStreamContext
	script []string
	reads  atomic.Int32
	clock  clock.Clock
	began  chan time.Time
	done   <-chan struct{}
}

func (s *scriptedReads) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	clk := cmp.Or(s.clock, clock.Real())
	step := "leader"
	if n := int(s.reads.Add(1)) - 1; n < len(s.script) {
		step = s.script[n]
	}
	if s.began != nil {
		s.began <- clk.Now()
	}
	info := servingStreamInfo(stream)
	switch step {
	case "lost":
		held := clk.NewTimer(RequestTimeout)
		defer held.Stop()
		select {
		case <-held.C():
		case <-s.done:
		}
		return nil, nats.ErrTimeout
	case "leaderless":
		info.Cluster.Leader, info.Cluster.LeaderSince = "", nil
	case "unserved":
		info.Cluster.LeaderSince = nil
	case "missing":
		return nil, nats.ErrStreamNotFound
	}
	return info, nil
}

func servingStreamInfo(stream string) *nats.StreamInfo {
	since := time.Now().Add(-time.Second)
	return &nats.StreamInfo{Config: nats.StreamConfig{Name: stream, Replicas: 3}, Cluster: &nats.ClusterInfo{Leader: "n1", LeaderSince: &since}}
}

func TestAnAnsweredReadSetsTheReadLimitBack(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	reads := &scriptedReads{script: []string{"lost", "lost", "leaderless", "lost"}, clock: fake, began: make(chan time.Time, 8), done: t.Context().Done()}
	waited := runCall(func() (struct{}, error) {
		return struct{}{}, awaitStreamLeader(startReads(t.Context(), fake), slog.Default(), reads, afterOpen, "KV_envoy_limit_back_test")
	})
	readAt(t, fake, reads.began, waited.ended, start, firstReadLimit, "the first read, which is lost")
	first := start.Add(firstReadLimit)
	fake.Set(first)
	readAt(t, fake, reads.began, waited.ended, first, 2*firstReadLimit, "the second read, lost too")
	second := first.Add(2 * firstReadLimit)
	fake.Set(second)
	readAt(t, fake, reads.began, waited.ended, second, 0, "the third read, which finds no leader yet")
	readAt(t, fake, reads.began, waited.ended, second, firstReadLimit, "the fourth read, lost after an answered one")
	last := second.Add(firstReadLimit)
	standJustBefore(t, fake, last, "the last lost read's limit, set back to the first")
	requireNothingYet(t, reads.began, "the read after the last lost one")
	fake.Set(last)
	readAt(t, fake, reads.began, waited.ended, last, 0, "the fifth read, which finds the leader")
	if _, err := waited.await(t, "the wait to end once the leader was read"); err != nil {
		t.Fatalf("a wait whose leader came after lost reads = %v, want nil", err)
	}
	if got := reads.reads.Load(); got != 5 {
		t.Fatalf("the wait read the stream %d times, want 5: the script holds nothing otherwise", got)
	}
}

func TestAStreamNotFoundIsReadAgainOnlyAfterACreate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		step      streamStep
		readAgain bool
	}{{afterCreate, true}, {afterRaise, false}, {afterOpen, false}} {
		t.Run(row.step.String(), func(t *testing.T) {
			t.Parallel()
			reads := &scriptedReads{script: []string{"missing"}}
			err := awaitStreamLeader(t.Context(), slog.Default(), reads, row.step, "KV_envoy_missing_test")
			switch {
			case row.readAgain && (err != nil || reads.reads.Load() != 2):
				t.Fatalf("after %s: the wait = %v after %d reads, want nil after 2: the member had not applied the create", row.step, err, reads.reads.Load())
			case !row.readAgain && (!errors.Is(err, nats.ErrStreamNotFound) || reads.reads.Load() != 1):
				t.Fatalf("after %s: the wait = %v after %d reads, want nats.ErrStreamNotFound after 1: the stream is gone", row.step, err, reads.reads.Load())
			}
		})
	}
}

type slowReads struct {
	nats.JetStreamContext
	delay      time.Duration
	leaderFrom time.Time
	clock      clock.Clock
	began      chan time.Time
	done       <-chan struct{}
}

func (s *slowReads) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	began := s.clock.Now()
	late := s.clock.NewTimer(s.delay)
	defer late.Stop()
	s.began <- began
	select {
	case <-late.C():
	case <-s.done:
		return nil, errors.New("the row ended")
	}
	info := servingStreamInfo(stream)
	if began.Before(s.leaderFrom) {
		info.Cluster.Leader, info.Cluster.LeaderSince = "", nil
	}
	return info, nil
}

func TestAServerThatAnswersEveryReadLateKeepsALimitAboveItsDelay(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	reads := &slowReads{delay: 3 * time.Second, leaderFrom: start.Add(6 * time.Second), clock: fake, began: make(chan time.Time, 8), done: t.Context().Done()}
	waited := runCall(func() (struct{}, error) {
		return struct{}{}, awaitStreamLeader(startReads(t.Context(), fake), slog.Default(), reads, afterOpen, "KV_envoy_slow_reads_test")
	})
	answeredAt := driveSlowReads(t, fake, reads.began, waited.ended, start, reads.delay, 2)
	if _, err := waited.await(t, "the wait to end once a read found the leader"); err != nil {
		t.Fatalf("a wait on a server that answers every read 3 s late = %v after %s, want the leader: the limit after an answered read stays above the server's delay", err, answeredAt.Sub(start))
	}
}

func TestTheStepsOfOneStartShareOneRunOfReads(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	reads := &slowReads{delay: 3 * time.Second, clock: fake, began: make(chan time.Time, 8), done: t.Context().Done()}
	ctx := startReads(t.Context(), fake)
	steps := runCall(func() (struct{}, error) {
		if _, err := readAgain(ctx, slog.Default(), "KV_envoy_shared_run_test STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) {
			return reads.StreamInfo("KV_envoy_shared_run_test")
		}); err != nil {
			return struct{}{}, fmt.Errorf("the first step's read = %w, want it answered", err)
		}
		if err := awaitStreamLeader(ctx, slog.Default(), reads, afterOpen, "KV_envoy_shared_run_test"); err != nil {
			return struct{}{}, fmt.Errorf("the leader wait after it = %w, want the leader in one read: the steps share the run of reads", err)
		}
		return struct{}{}, nil
	})
	answeredAt, _ := driveOpenReads(t, fake, start, firstReadLimit, reads.delay, func(read int, at time.Time, limit time.Duration) {
		readAt(t, fake, reads.began, steps.ended, at, limit, fmt.Sprintf("read %d of the first step", read))
	})
	readAt(t, fake, reads.began, steps.ended, answeredAt, 3*reads.delay, "the leader wait's read")
	fake.Set(answeredAt.Add(reads.delay))
	if _, err := steps.await(t, "the two steps to end once the leader was read"); err != nil {
		t.Fatalf("%v after %s", err, answeredAt.Sub(start))
	}
}

func TestARefusedResendEndsTheWaitOnlyWithNoEarlierSendOpen(t *testing.T) {
	t.Parallel()
	for _, refusal := range []error{ErrReconnecting, nats.ErrReconnectBufExceeded} {
		for _, row := range []struct {
			name      string
			firstTook time.Duration
			firstErr  error
			want      time.Duration
			wantErr   error
			sends     int32
		}{
			{"the first send is answered later", time.Second, nil, time.Second, nil, 2},
			{"the first send has ended", 100 * time.Millisecond, nats.ErrTimeout, 100*time.Millisecond + bucketAppliedInterval, refusal, 2},
			{"the first send ends later without an answer", time.Second, nats.ErrTimeout, time.Second + bucketAppliedInterval, nil, 3},
		} {
			t.Run(refusal.Error()+", "+row.name, func(t *testing.T) {
				testwait.Bubble(t, func(t testing.TB) {
					ctx := withReadLimit(context.Background())
					var sent atomic.Int32
					began := time.Now()
					_, err := readAgain(ctx, slog.New(slog.DiscardHandler), "REFUSED STREAM.INFO", readLimitOf(ctx), func() (int, error) {
						switch send := int(sent.Add(1)); send {
						case 1:
							time.Sleep(row.firstTook)
							return send, row.firstErr
						case 2:
							return 0, refusal
						default:
							return send, nil
						}
					})
					if took := time.Since(began); took != row.want || !errors.Is(err, row.wantErr) {
						t.Errorf("the read ended after %s with %v, want %s and %v", took, err, row.want, row.wantErr)
					}
					if sends := sent.Load(); sends != row.sends {
						t.Errorf("the read was sent %d times, want %d", sends, row.sends)
					}
				})
			})
		}
	}
}

func firstReadBehind(t *testing.T, first error) string {
	t.Helper()
	logs := captureLogs()
	reads := &answeringStreamInfo{answer: first}
	if err := awaitStreamLeader(startReads(testwait.Context(t), clocktest.New(time.Now())), logs.logger, reads, afterOpen, "KV_envoy_first_read"); err != nil {
		t.Fatalf("the leader wait whose first read answered %v = %v, want nil once the second read found the leader", first, err)
	}
	if stated := logs.recordsWithMsg(t, "envoy nats stream has no leader yet, waiting"); len(stated) != 0 {
		t.Fatalf("the leader wait whose first read answered %v logged %v, want no line saying the stream has no leader: no read showed that", first, stated)
	}
	waiting := logs.recordsWithMsg(t, "envoy nats stream not read yet, waiting")
	if len(waiting) != 1 {
		t.Fatalf("the leader wait logged %v, want one line saying it waits for a read of the stream", waiting)
	}
	behind, _ := waiting[0]["behind"].(string)
	return behind
}

func TestALeaderWaitsReadNATSRefusedBeforeItLeftIsCalledRefused(t *testing.T) {
	t.Parallel()
	if behind := firstReadBehind(t, reconnectingSend{refusal: nats.ErrReconnectBufExceeded}); !strings.HasPrefix(behind, "the stream's read was refused before it was sent") {
		t.Fatalf("the leader wait says %q of a read nats.go refused before it left, want that it was refused before it was sent", behind)
	}
}

func TestALeaderWaitsReadThatTimedOutWhileNATSReconnectedDrewNoAnswer(t *testing.T) {
	t.Parallel()
	if behind := firstReadBehind(t, reconnectingSend{refusal: nats.ErrTimeout}); !strings.HasPrefix(behind, "the stream's read drew no answer") {
		t.Fatalf("the leader wait says %q of a read that timed out while NATS reconnected, want that it drew no answer", behind)
	}
}

func TestALimitedReadThatTimedOutWhileNATSReconnectedRaisesTheLimit(t *testing.T) {
	t.Parallel()
	limit := &readLimit{first: firstReadLimit, limit: firstReadLimit, clock: clocktest.New(time.Now())}
	_, _, answered, err := limitedRead(testwait.Context(t), limit, func() (struct{}, error) {
		return struct{}{}, reconnectingSend{refusal: nats.ErrTimeout}
	})
	if !answered || !errors.Is(err, nats.ErrTimeout) || limit.limit != 2*firstReadLimit {
		t.Fatalf("a read that timed out while NATS reconnected answered %t with %v and left the limit at %s, want the timeout and the limit raised to %s", answered, err, limit.limit, 2*firstReadLimit)
	}
}

func TestAStartsStreamWaitWhoseReadsDrewNoAnswerSaysSoAndNamesNoStateItDidNotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, unread string
		wait         func(ctx context.Context, js nats.JetStreamContext, stream string) error
	}{
		{"the leader wait", "no leader", func(ctx context.Context, js nats.JetStreamContext, stream string) error {
			return awaitStreamLeader(ctx, slog.New(slog.DiscardHandler), js, afterCreate, stream)
		}},
		{"the copies wait", "not current", func(ctx context.Context, js nats.JetStreamContext, stream string) error {
			return awaitReplicasCurrent(ctx, slog.New(slog.DiscardHandler), js, stream, 3)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			began := make(chan time.Time, 8)
			reads := &scriptedReads{script: []string{"lost", "lost", "lost"}, clock: fake, began: began, done: t.Context().Done()}
			guard := start.Add(firstReadLimit + firstReadLimit/2)
			ctx, cancel := hangGuard(startReads(t.Context(), fake), guard.Sub(start))
			defer cancel()
			waited := runCall(func() (struct{}, error) { return struct{}{}, row.wait(ctx, reads, "KV_envoy_unread_state") })
			testwait.Receive(t, "the first read to begin", began)
			moveTo(t, fake, start.Add(firstReadLimit), "the first read's limit")
			testwait.Receive(t, "the second read to begin once the first drew no answer", began)
			endsOnlyAt(t, fake, guard, "the wait's guard", waited.done)
			err := waited.err
			if err == nil || !strings.Contains(err.Error(), "drew no answer") || strings.Contains(err.Error(), row.unread) {
				t.Fatalf("%s whose reads drew no answer = %v, want it to say the read drew no answer, not %q", row.name, err, row.unread)
			}
		})
	}
}

func TestALeaderWaitEndingWithAReadInFlightGivesTheLastAnsweredReadAndSaysTheNextDidNotAnswer(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	began := make(chan time.Time, 8)
	reads := &scriptedReads{script: []string{"leaderless", "lost"}, clock: fake, began: began, done: t.Context().Done()}
	guard := start.Add(firstReadLimit / 2)
	ctx, cancel := hangGuard(startReads(t.Context(), fake), guard.Sub(start))
	defer cancel()
	waited := runCall(func() (struct{}, error) {
		return struct{}{}, awaitStreamLeader(ctx, slog.New(slog.DiscardHandler), reads, afterCreate, "KV_envoy_read_in_flight")
	})
	testwait.Receive(t, "the first read to begin", began)
	testwait.Receive(t, "the second read to begin once the first found no leader", began)
	endsOnlyAt(t, fake, guard, "the wait's guard", waited.done)
	err := waited.err
	if text := fmt.Sprint(err); err == nil || !strings.Contains(text, "the stream has no leader yet") || !strings.Contains(text, "the next read did not answer") || strings.Contains(text, "when the wait ended") {
		t.Fatalf("a leader wait that ended with its second read in flight, after a first read found no leader, = %v, want it to give what that first read saw and say the next read did not answer, not to give that as the stream's state when the wait ended", err)
	}
}

func TestAnApplyWaitWhoseLastReadDrewNoAnswerDoesNotSayTheMemberHadNotApplied(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var reads atomic.Int32
	_, err := awaitApplied(ctx, slog.New(slog.DiscardHandler), "the bucket", "envoy nats kv bucket not applied yet, waiting", slog.String("bucket", "envoy_unread"), BucketMissing, func() (struct{}, error) {
		if reads.Add(1) == 1 {
			return struct{}{}, nats.ErrStreamNotFound
		}
		cancel()
		return struct{}{}, fmt.Errorf("1 sends drew no answer when the wait ended: %w: %w", nats.ErrTimeout, context.Canceled)
	})
	if !errors.Is(err, nats.ErrStreamNotFound) || !errors.Is(err, nats.ErrTimeout) || strings.Contains(err.Error(), "had not applied") {
		t.Fatalf("an apply wait whose read after a miss drew no answer = %v, want the miss and the unanswered read, without saying the member had not applied the bucket", err)
	}
}
