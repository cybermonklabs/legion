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

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countedReads is ctx with the first read limit at the caller's whole wait (firstReadLimitKey),
// for a row that counts a start's requests: a read a loaded machine answers past firstReadLimit is
// then waited for rather than abandoned and read again, so the count is the requests' own. The
// caller's whole wait is the time left to ctx's deadline, the test's give-up for testwait.Context,
// and RequestTimeout for a ctx with no deadline.
func countedReads(ctx context.Context) context.Context {
	wait := RequestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		wait = time.Until(deadline)
	}
	return context.WithValue(ctx, firstReadLimitKey{}, wait)
}

// answeredStart gives a direct stream start the test's give-up span as its hang guard, as
// answered does for a client's starts. It keeps ctx's clock and deadline, including a fake the
// row moves. Under -timeout 0 it leaves the bus's own guard in place.
func answeredStart(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return withStartGuard(ctx, time.Until(end))
	}
	return ctx
}

// clockedJetStream is a connection to url, a client's whose own timers run on fake (WithClock),
// with no credential but what url carries, and a JetStream context on it whose requests wait until
// the test's own waits give up (untilGiveUp): the row needs each of them answered, so no such wait
// may end first on a loaded machine. A start on the connection arms its read limits and its hang
// guard on fake, which the row moves.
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

// setUpJetStream is a connection to url's comma-separated servers owned by a client with answered's
// waits and start guard, with no credential but what url carries. Its read limits run on the wall
// clock, and its guard and JetStream requests take the test's give-up span: the row needs its create
// or raise answered, so no such wait may end first on a loaded machine. Under -timeout 0 the client
// keeps the bus's own guard. The client closes when the test ends.
func setUpJetStream(t *testing.T, url string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	client, err := Connect(strings.Split(url, ","), answered(t, WithName(t.Name()), WithEnvironment(testnats.SeedOnly("")))...)
	if err != nil {
		t.Fatalf("connect the set-up client: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	js, err := conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the set-up JetStream on %s: %v", url, err)
	}
	return conn, js
}

// A start on a set-up connection (setUpJetStream) waits for the fact it needs until the test's own
// waits give up, as a start on a client answered builds does (WithStartHangGuard): the row needs
// that create or raise answered, so the start's hang guard may not end it first on a loaded
// machine. EnsureKeyValue and SetKeyValueMaxAge take the hang guard of the client that owns the
// connection (clientOwning, ownStartGuard), which is startHangGuard on the wall clock when no
// client owns it. The guard is read once the helper has returned, so a guard that answered sampled
// earlier is at least the time left then.
func TestASetUpConnectionsStartWaitsUntilTheTestGivesUp(t *testing.T) {
	t.Parallel()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		t.Skip("under -timeout 0 the test's waits have no end, and a start keeps the bus's own hang guard")
	}
	conn, _ := setUpJetStream(t, testnats.URL(t))
	left := time.Until(end)
	if guard := clientOwning(conn).ownStartGuard(); guard < left {
		t.Fatalf("a start on setUpJetStream's connection ends at its hang guard %s after it begins, while the test gives up %s from now", guard, left)
	}
}

// readAt receives the next read the row's fixture reports on began, requires it to have begun at
// at on the fake, and, when limit is not zero, requires its limit, limit past at, armed then: a
// start arms a read's limit before it sends the read (limitedRead), so the limit is pending once the
// fixture reports the read, as long as the fixture has not answered it. what names the read. ended
// reports whether the call under test has returned (running.ended): one that returns before the
// read begins fails the row at once (untilOrEnded), and a read the fixture reported before the call
// returned is still read, since the fixture reports each read before it answers it.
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

// heldReplyJetStream answers its first read of a stream as a read of a stream with no leader yet,
// and holds its second read, as a read the server never answers, until the row ends (released),
// saying so on held; every later read is the cluster's own. Its count is atomic, because a read the
// start abandons at its read limit runs on beside the start's next read.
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

// A start that finds a bucket whose stream reads as having no leader yet waits for the leader,
// and a read of that wait the server never answers costs it its read limit and not the caller's
// whole ten second wait: the leader is there all along, so the start answers once the lost read's
// limit, firstReadLimit, has passed on the client's clock, and not before, with one more read after
// it and no further move of that clock. The bucket is created, and its first leader elected, on a
// connection of its own, whose start's limits read the wall clock (setUpJetStream): that start's
// reads are the cluster's, which a member can leave unanswered while it elects.
func TestAStartWhoseReadOfTheLeaderIsLostAnswersWithinTheReadLimit(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	config := &nats.KeyValueConfig{Bucket: "envoy_held_read_test", Storage: nats.FileStorage, Replicas: 3}
	setUp, setUpJS := setUpJetStream(t, cluster.Servers[0].URL())
	if _, err := EnsureKeyValue(t.Context(), setUp, setUpJS, config); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+config.Bucket)
	conn, js := clockedJetStream(t, cluster.Servers[0].URL(), fake)
	held := &heldReplyJetStream{JetStreamContext: js, held: make(chan struct{}, 1), released: t.Context().Done()}
	opened := runCall(func() (KeyValue, error) { return EnsureKeyValue(t.Context(), conn, held, config) })
	testwait.Receive(t, "the start's read of the leader that the server never answers", held.held)
	// Nothing has moved the start's clock, so the lost read began at start.
	endsOnlyAt(t, fake, start.Add(firstReadLimit), "the lost read's limit", opened.done)
	if _, err := opened.await(t, "the start to answer once its lost read's limit passed"); err != nil {
		t.Fatalf("a start whose read of the leader was lost: %v", err)
	}
	if reads := held.reads.Load(); reads < 3 {
		t.Fatalf("the start read the stream %d times, want the leaderless read, the lost one and one after it: this row holds nothing", reads)
	}
}

// slowReadsJetStream answers every lookup of a bucket readDelay late on clock, a fake the row
// moves, and reports on began when each lookup began there: a server that answers, only slower than
// any read limit before the last few. A lookup still waiting when the row ends (done) answers
// nothing.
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

// driveSlowReads moves fake through a run of reads, from start, of a server that answers each read
// delay late, the fixture reporting each read on began: each read is given up at its limit,
// firstReadLimit and twice that after each read given up, until a read whose limit outlasts delay,
// which is answered delay after it began; the read after an answered one is waited for up to three
// times that answer's delay. It requires each read to begin where the one before it ended, with that
// limit armed (readAt), until answered reads have been answered, and returns the moment the last
// answer came, where it leaves fake. ended is the call's (running.ended), so a call that returns
// before a read it should still make fails the row at once.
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

// The read limit decides no result: a server that answers every read later than the first limit
// is still waited for, since each read left unanswered doubles the next one's limit, and the start
// opens its bucket rather than end at its hang guard over reads the server was answering. The
// limits and the server's delay run on one clock, the client's, which the row moves: the first two
// lookups are given up at firstReadLimit and twice that, and the third, whose limit is four times
// it, is answered readDelay after it began.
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
	driveSlowReads(t, fake, slow.began, opened.ended, start, readDelay, 1)
	if _, err := opened.await(t, "the start to open the bucket once a lookup was answered"); err != nil {
		t.Fatalf("a start whose every lookup is answered %s late = %v, want it to open the bucket", readDelay, err)
	}
	if lookups := slow.lookups.Load(); lookups < 2 {
		t.Fatalf("lookups sent = %d, want the ones the first limits cut and the one that was waited for", lookups)
	}
}

// lostUpdateJetStream applies its first stream update and answers it nats.ErrTimeout, as nats.go
// answers an update the server applied while it elected a leader and never answered, and holds
// the first read after that update, as a read the server never answers, until the row ends
// (released), saying so on held; every other request is the cluster's own.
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

// A raise the server applied and never answered, whose first read afterwards is lost too, still
// succeeds: the read that tells a raise that landed from one that did not is a read of the
// stream's state, sent again past its read limit (updateStream), where one lost read reported the
// raise that landed as one that failed, "raise KV_<bucket>: ENVOY_NATS_REPLICAS=3: nats: timeout".
// The lost read is given up at its read limit, firstReadLimit, on the client's clock, which the row
// moves there once the read is held.
// It then waits for the raised stream to serve and advances the clock once before the start's
// guard to retry any pending reads the group left unanswered during its first election
// (retryReadsOnceServing). A later lost read gets no further move and fails at the test's give-up.
func TestARaiseWhoseAnswerAndNextReadAreLostStillLands(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	const bucket = "envoy_lost_update_test"
	// The bucket is created on a connection of its own, whose start's limits read the wall clock
	// (setUpJetStream).
	setUp, setUpJS := setUpJetStream(t, cluster.Servers[0].URL())
	if _, err := EnsureKeyValue(t.Context(), setUp, setUpJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)
	conn, js := clockedJetStream(t, cluster.Servers[0].URL(), fake)
	lost := &lostUpdateJetStream{JetStreamContext: js, held: make(chan struct{}, 1), released: t.Context().Done()}
	ctx := t.Context()
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(ctx, conn, lost, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	})
	testwait.Receive(t, "the first read after the raise, which the server never answers", lost.held)
	moveTo(t, fake, start.Add(firstReadLimit), "the lost read's limit")
	retryReadsOnceServing(t, fake, start.Add(clientOwning(conn).ownStartGuard()), raised.ended, cluster, "KV_"+bucket, 3)
	if _, err := raised.await(t, "the raise to land once the lost read's limit passed"); err != nil {
		t.Fatalf("a raise whose answer and next read were lost = %v, want it to land", err)
	}
	if !lost.updated.Load() || lost.readsLost.Load() < 2 {
		t.Fatalf("the raise was sent %v and read %d times after it, want it sent and read again after the lost read: this row holds nothing",
			lost.updated.Load(), lost.readsLost.Load())
	}
}

// scriptedReads answers each read of a stream as script says, in order, and as a stream with a
// leader that serves once the script is spent: "lost" holds the reply for RequestTimeout on clock,
// or until done closes, and then answers nats.ErrTimeout, as a read the server lost does,
// "leaderless" answers a three-copy stream with no leader yet, "unserved" one whose new leader is
// named and takes no write yet (no LeaderSince, leaderNotServing), and "missing" answers
// nats.ErrStreamNotFound, as a member that has not applied a create does. No server is behind it.
// clock is the wall clock when nil, and done, when nil, never closes; began, when not nil, has the
// moment on clock each read began. The count is atomic because a read the wait abandons at its
// limit runs on beside the next one.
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

// servingStreamInfo is a read of a three-copy stream led by n1, which has taken writes since a
// second ago: the read a leader that has applied its first entry as leader answers.
func servingStreamInfo(stream string) *nats.StreamInfo {
	since := time.Now().Add(-time.Second)
	return &nats.StreamInfo{Config: nats.StreamConfig{Name: stream, Replicas: 3}, Cluster: &nats.ClusterInfo{Leader: "n1", LeaderSince: &since}}
}

// A wait whose first reads are lost and then answered sets its read limit back after the answer, so
// a read lost later in the same wait costs the first limit again and not the doubled one: here two
// lost reads, a read that finds no leader yet, a lost read, and the read that finds the leader. Had
// the limit stayed doubled, the third lost read would have cost four times firstReadLimit, 2.52 s,
// and after four such reads the caller's whole ten second wait. The limits run on the clock of the
// wait's run of reads, which the row moves past each limit once the read it bounds has begun: the
// last lost read's limit is armed at firstReadLimit, its read still waits just before it, and the
// read after it comes, and finds the leader, once the clock reaches it.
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

// A read of the stream answered "stream not found" is a member that has not applied a create yet
// only after a create, so the wait reads again then and the next read finds the leader. After a
// raise, or after a read that found the stream, the stream is gone, and the wait ends on that
// answer at once (streamStep.awaitsApply).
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

// slowReads answers every read of a stream delay after it began on clock, a fake the row moves,
// and reports on began when each read began there: as a three-copy stream with no leader for a
// read that began before leaderFrom, and with a leader for one that began after it. A read still
// waiting when the row ends (done) answers nothing. No server is behind it.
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

// A server that answers every read late is waited for at a limit above its delay once it has
// answered one read, so no later read is cut and read again: the limit after an answered read is
// three times that read's time. Here every read takes 3 s, and the stream has a leader for the reads
// that begin 6 s in: the first three reads are cut at 630 ms, 1.26 s and 2.52 s, the fourth, begun
// at 4.41 s, is answered at 7.41 s and finds no leader, and the next, begun then under a limit of
// 9 s, is answered at 10.41 s and finds it. A limit set back to 630 ms after that first answer would
// cut the fifth read 630 ms after it began, which driveSlowReads finds as that read's limit not
// armed 9 s after it began (readAt). The limits and the server's delay run on one clock, which the
// row moves from each read's limit or answer to the next, requiring each limit armed as the read
// begins.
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

// The steps of one start share one run of reads (withReadLimit), so a delay the first step's reads
// measured holds for the next step's first read: here a server answers every read 3 s late, a read
// sent again until it is answered (readAgain) learns the delay over three cut reads, and the leader
// wait after it (awaitStreamLeader) waits for its first read at three times that delay and finds the
// leader in one read. A step that learnt the delay again would cut its first read firstReadLimit
// after it began, which driveSlowReads finds as that read's limit not armed 9 s after it began
// (readAt). The limits and the server's delay run on one clock, the run's, which the row moves from
// each read's limit or answer to the next, requiring each limit armed as the read begins: the leader
// wait's first read is armed at 9 s.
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
	answeredAt := driveSlowReads(t, fake, reads.began, steps.ended, start, reads.delay, 2)
	if _, err := steps.await(t, "the two steps to end once the leader was read"); err != nil {
		t.Fatalf("%v after %s", err, answeredAt.Sub(start))
	}
	if readLimitOf(ctx) != readLimitOf(ctx) {
		t.Fatal("two reads of one context's run of reads found two runs")
	}
}
