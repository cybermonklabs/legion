//go:build natslive

// The atomic batch write of a stream (batch.go), made by a Client on its connection against the
// in-process nats-server v2.15.4 packages/envoy/go.mod links: a lone server for most rows and a
// three-member cluster for a write still in flight on the batch's key.

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// batchStream creates the stream name over subjects, which takes atomic batches, in the test's own
// account of the shared server, and answers a client of that account and a JetStream handle on a
// connection of the test's own.
func batchStream(t *testing.T, name string, subjects ...string) (*Client, jetstream.JetStream) {
	t.Helper()
	return streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: name, Subjects: subjects, Storage: jetstream.MemoryStorage, AllowDirect: true, AllowAtomicPublish: true})
}

// lastOf is the sequence of subject's last message in stream, 0 where it holds none.
func lastOf(t *testing.T, client *Client, stream, subject string) uint64 {
	t.Helper()
	msg, err := client.LastBySubject(testwait.Context(t), stream, subject)
	if errors.Is(err, ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the last message of %s: %v", subject, err)
	}
	return msg.Sequence
}

// streamLast is stream's last sequence.
func streamLast(t *testing.T, client *Client, stream string) uint64 {
	t.Helper()
	status, err := client.StreamStatus(testwait.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", stream, err)
	}
	return status.LastSequence
}

// abandoned delivers each batch-abandoned advisory the server publishes for stream in the test's
// account.
func abandoned(t *testing.T, client *Client, stream string) <-chan batchAbandoned {
	t.Helper()
	out := make(chan batchAbandoned, 8)
	sub, err := client.Connection().Subscribe("$JS.EVENT.ADVISORY.STREAM.BATCH_ABANDONED."+stream, func(msg *nats.Msg) {
		var advisory batchAbandoned
		if err := json.Unmarshal(msg.Data, &advisory); err == nil {
			out <- advisory
		}
	})
	if err != nil {
		t.Fatalf("subscribe to %s's abandoned batches: %v", stream, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return out
}

// batchAbandoned is nats-server's advisory of an atomic batch it dropped.
type batchAbandoned struct {
	BatchID string `json:"batch"`
	Reason  string `json:"reason"`
}

// A stop between a batch's first message and its commit stores nothing, and the server drops the
// open batch once its 10 seconds pass: its advisory names the batch's id and a timeout, and a commit
// sent under that id then is refused as incomplete and stores nothing. The same two messages sent
// again with no stop are stored together, at the two sequences the batch answers.
func TestABatchCommitsWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_WHOLE"
	client, _ := batchStream(t, stream, "batch.>")
	advisories := abandoned(t, client, stream)
	msgs := []BatchMessage{{Subject: "batch.a", Data: []byte("first")}, {Subject: "batch.b", Data: []byte("second")}}

	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	var opened string
	var stopped time.Time
	client.batchStaged = func(id string, seq int) {
		if seq == 1 {
			opened, stopped = id, time.Now()
			stop()
		}
	}
	if seqs, err := client.PublishBatch(ctx, stream, msgs); err == nil {
		t.Fatalf("the batch stopped after its first message answered %v, want an error", seqs)
	}
	client.batchStaged = nil
	if opened == "" {
		t.Fatal("the batch was stopped before the stream took its first message")
	}
	for _, msg := range msgs {
		if seq := lastOf(t, client, stream, msg.Subject); seq != 0 {
			t.Fatalf("the stopped batch left %s stored at %d, want nothing", msg.Subject, seq)
		}
	}

	advisory := testwait.Receive(t, "the server to drop the open batch", advisories)
	t.Logf("the server dropped batch %s for %q %s after the stop", advisory.BatchID, advisory.Reason, time.Since(stopped))
	if advisory.BatchID != opened || advisory.Reason != "timeout" {
		t.Fatalf("the server abandoned batch %q for %q, want %q for its timeout", advisory.BatchID, advisory.Reason, opened)
	}
	header := nats.Header{}
	header.Set("Nats-Batch-Id", opened)
	header.Set("Nats-Batch-Sequence", "2")
	header.Set("Nats-Batch-Commit", "1")
	reply, err := client.Connection().RequestMsgWithContext(testwait.Context(t), &nats.Msg{Subject: "batch.b", Header: header, Data: []byte("late commit")})
	if err != nil {
		t.Fatalf("send a commit under the dropped batch's id: %v", err)
	}
	if answer, err := readStoredAnswer(reply.Data); err != nil || answer.Error == nil {
		t.Errorf("the commit under the dropped batch's id was answered %q, want a refusal", reply.Data)
	}
	if last := streamLast(t, client, stream); last != 0 {
		t.Errorf("the dropped batch's id stored a message: the stream's last sequence is %d", last)
	}

	seqs, err := client.PublishBatch(testwait.Context(t), stream, msgs)
	if err != nil {
		t.Fatalf("the batch sent again with no stop: %v", err)
	}
	if !slices.Equal(seqs, []uint64{1, 2}) {
		t.Fatalf("the batch answered the sequences %v, want 1 and 2", seqs)
	}
	for i, msg := range msgs {
		held, err := client.LastBySubject(testwait.Context(t), stream, msg.Subject)
		if err != nil || held.Sequence != seqs[i] || string(held.Data) != string(msg.Data) {
			t.Errorf("%s holds %+v, %v; want %q at %d", msg.Subject, held, err, msg.Data, seqs[i])
		}
		if ids, ok := held.Header[jetstream.MsgIDHeader]; ok {
			t.Errorf("%s carries %s %q, want none", msg.Subject, jetstream.MsgIDHeader, ids)
		}
		if got := nats.Header(held.Header).Get(jetstream.ExpectedLastSubjSeqHeader); got != "0" {
			t.Errorf("%s carries %s %q, want 0", msg.Subject, jetstream.ExpectedLastSubjSeqHeader, got)
		}
	}
}

// A batch whose sending ends after the stream took its first message sends no further message,
// though its ctx still lives: it answers ErrBatchUnsent, and the stream stores none of it, which a
// commit sent after that end would have stored whole.
func TestABatchSendsNothingOnceItsSendingEnds(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_SENDING"
	client, _ := batchStream(t, stream, "batch.>")
	ctx := testwait.Context(t)
	sending, stop := context.WithCancel(ctx)
	defer stop()
	staged := 0
	client.batchStaged = func(_ string, seq int) {
		staged = seq
		if seq == 1 {
			stop()
		}
	}
	msgs := []BatchMessage{{Subject: "batch.a", Data: []byte("a")}, {Subject: "batch.b", Data: []byte("b")}, {Subject: "batch.c", Data: []byte("c")}}
	seqs, err := client.PublishBatchSentWithin(ctx, sending, stream, msgs)
	client.batchStaged = nil
	if !errors.Is(err, ErrBatchUnsent) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the batch whose sending ended after its first message answered %v, %v; want ErrBatchUnsent", seqs, err)
	}
	if staged != 1 {
		t.Fatalf("the stream took %d messages of the batch, want 1 before its sending ended", staged)
	}
	if last := streamLast(t, client, stream); last != 0 {
		t.Fatalf("the unsent batch stored up to %d, want nothing", last)
	}
}

// A batch whose sending ends after its send began, but before the message is handed to the
// connection, sends nothing: sending is checked on the goroutine that sends, just before the
// request, so a delay between a send's start and its dispatch, here a recorder that ends sending as
// the commit's send begins, keeps the commit unsent. It answers ErrBatchUnsent, not
// ErrUnacknowledged, and the stream stores nothing, which the commit sent would have stored.
func TestABatchWhoseSendingEndsBeforeItsDispatchSendsNothing(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_DISPATCH"
	client, _ := batchStream(t, stream, "batch.>")
	ctx := testwait.Context(t)
	sending, stop := context.WithCancel(ctx)
	defer stop()
	restore := client.RecordConditionalSendsForTest(func(ConditionalSend) { stop() })
	defer restore()
	seqs, err := client.PublishBatchSentWithin(ctx, sending, stream, []BatchMessage{{Subject: "batch.a", Data: []byte("a")}})
	if !errors.Is(err, ErrBatchUnsent) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the batch whose sending ended before its dispatch answered %v, %v; want ErrBatchUnsent", seqs, err)
	}
	if last := streamLast(t, client, stream); last != 0 {
		t.Fatalf("the unsent batch stored up to %d, want nothing", last)
	}
}

// A batch whose one message's expectation moved is refused whole with ErrBatchConflict: the first
// message's own subject, or the second's expected subject in its own subject's place. Each refused
// batch stores nothing. With every expectation at its subject's last sequence the batch commits,
// a move of the second message's own subject aside, and each message carries its own expectation.
func TestABatchChecksEachMessagesOwnExpectation(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_EXPECT"
	client, js := batchStream(t, stream, "batch.>")
	ctx := testwait.Context(t)
	head := storeMessage(t, js, "batch.head", nil, "head")
	a := storeMessage(t, js, "batch.a", nil, "a")
	storeMessage(t, js, "batch.b", nil, "b")
	batch := func(a, head uint64) []BatchMessage {
		return []BatchMessage{
			{Subject: "batch.a", Data: []byte("a again"), ExpectedSubjectSeq: a},
			{Subject: "batch.b", Data: []byte("b again"), ExpectedSubjectSeq: head, ExpectedSubject: "batch.head"},
		}
	}
	for _, row := range []struct {
		what string
		move string
	}{
		{"the first message's own subject", "batch.a"},
		{"the second message's expected subject", "batch.head"},
	} {
		moved := storeMessage(t, js, row.move, nil, "moved")
		before := streamLast(t, client, stream)
		seqs, err := client.PublishBatch(ctx, stream, batch(a, head))
		if !errors.Is(err, ErrBatchConflict) || errors.Is(err, ErrBatchBusy) || errors.Is(err, ErrUnacknowledged) {
			t.Errorf("the batch after %s moved = %v, %v; want ErrBatchConflict alone", row.what, seqs, err)
		}
		if after := streamLast(t, client, stream); after != before {
			t.Errorf("the batch refused after %s moved stored up to %d, past %d", row.what, after, before)
		}
		if row.move == "batch.a" {
			a = moved
		} else {
			head = moved
		}
	}
	storeMessage(t, js, "batch.b", nil, "b moved")
	before := streamLast(t, client, stream)
	seqs, err := client.PublishBatch(ctx, stream, batch(a, head))
	if err != nil {
		t.Fatalf("the batch whose second message's own subject moved, under its expected subject: %v", err)
	}
	if !slices.Equal(seqs, []uint64{before + 1, before + 2}) {
		t.Fatalf("the batch answered %v, want %d and %d", seqs, before+1, before+2)
	}
	first, err := client.LastBySubject(ctx, stream, "batch.a")
	if h := nats.Header(first.Header); err != nil || h.Get(jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(a, 10) || h.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != "" {
		t.Errorf("batch.a holds %+v, %v; want its own expectation %d and no expected subject", first, err, a)
	}
	second, err := client.LastBySubject(ctx, stream, "batch.b")
	if h := nats.Header(second.Header); err != nil || h.Get(jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(head, 10) || h.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != "batch.head" {
		t.Errorf("batch.b holds %+v, %v; want the expectation %d of batch.head", second, err, head)
	}
}

// On a stream of three copies, a batch whose key another write still replicates is refused with
// ErrBatchBusy and stores nothing (testnats.Cluster.HoldReplicatingWrite); once that write has
// landed, the batch read again and sent again commits.
func TestABatchRefusedForAKeyInFlightIsSentAgain(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_IN_FLIGHT"
	const key = "batch.k"
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{"batch.>"}, Storage: nats.FileStorage, Replicas: 3})
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	info, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	config := info.CachedInfo().Config
	config.AllowAtomicPublish = true
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("let %s take atomic batches: %v", stream, err)
	}
	cluster.MoveStreamLeader(t, stream, 0)
	client := serverClient(t, cluster.Servers[0].URL())
	last, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: key, Data: []byte("first")}, "", 0)
	if err != nil {
		t.Fatalf("the first write of %s: %v", key, err)
	}

	release := cluster.HoldReplicatingWrite(t, stream, key)
	seqs, err := client.PublishBatch(ctx, stream, []BatchMessage{{Subject: key, Data: []byte("batched"), ExpectedSubjectSeq: last}, {Subject: "batch.other", Data: []byte("beside")}})
	release()
	if !errors.Is(err, ErrBatchBusy) || errors.Is(err, ErrBatchConflict) {
		t.Fatalf("the batch beside a replicating write of %s = %v, %v; want ErrBatchBusy", key, seqs, err)
	}
	if seq := lastOf(t, client, stream, "batch.other"); seq != 0 {
		t.Fatalf("the refused batch stored batch.other at %d", seq)
	}
	again := lastOf(t, client, stream, key)
	seqs, err = client.PublishBatch(ctx, stream, []BatchMessage{{Subject: key, Data: []byte("batched"), ExpectedSubjectSeq: again}, {Subject: "batch.other", Data: []byte("beside")}})
	if err != nil {
		t.Fatalf("the batch read again at %d and sent again: %v", again, err)
	}
	if held := lastOf(t, client, stream, key); len(seqs) != 2 || held != seqs[0] {
		t.Fatalf("the batch sent again answered %v and %s holds %d", seqs, key, held)
	}
}

// A batch the stream refuses because it holds its limit of open atomic batches (50 in nats-server
// v2.15.4) is refused with ErrBatchBusy and stores nothing.
func TestABatchPastTheStreamsOpenBatchesIsBusy(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_OPEN"
	client, _ := batchStream(t, stream, "batch.>")
	ctx := testwait.Context(t)
	for n := range 50 {
		header := nats.Header{}
		header.Set("Nats-Batch-Id", fmt.Sprintf("open-%02d", n))
		header.Set("Nats-Batch-Sequence", "1")
		reply, err := client.Connection().RequestMsgWithContext(ctx, &nats.Msg{Subject: "batch.open", Header: header, Data: []byte("open")})
		if err != nil || len(reply.Data) != 0 {
			t.Fatalf("open batch %d: %v, %q", n, err, reply.Data)
		}
	}
	seqs, err := client.PublishBatch(ctx, stream, []BatchMessage{{Subject: "batch.a", Data: []byte("a")}, {Subject: "batch.b", Data: []byte("b")}})
	if !errors.Is(err, ErrBatchBusy) || errors.Is(err, ErrBatchConflict) {
		t.Fatalf("the batch past the stream's open batches = %v, %v; want ErrBatchBusy", seqs, err)
	}
	if last := streamLast(t, client, stream); last != 0 {
		t.Fatalf("the refused batch stored up to %d", last)
	}
}

// A batch whose first message or whose commit is on a subject no stream captures is
// ErrNoStreamResponder beside nats.ErrNoResponders, the server's own answer, and not
// ErrUnacknowledged: the stream stores nothing of it.
func TestABatchOnASubjectNoStreamCapturesIsErrNoStreamResponder(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_UNCAPTURED"
	client, _ := batchStream(t, stream, "batch.>")
	for _, row := range []struct{ name, first, commit string }{
		{"its first message", "uncaptured.a", "batch.b"},
		{"its commit", "batch.a", "uncaptured.b"},
	} {
		seqs, err := client.PublishBatch(testwait.Context(t), stream, []BatchMessage{{Subject: row.first, Data: []byte("a")}, {Subject: row.commit, Data: []byte("b")}})
		if !errors.Is(err, ErrNoStreamResponder) || !errors.Is(err, nats.ErrNoResponders) || errors.Is(err, ErrUnacknowledged) {
			t.Errorf("the batch with %s on an uncaptured subject = %v, %v; want ErrNoStreamResponder", row.name, seqs, err)
		}
	}
	if last := streamLast(t, client, stream); last != 0 {
		t.Errorf("the batches no stream answered stored up to %d, want nothing", last)
	}
}

// A client keeps at most two batches open at once: with two held open after their first message,
// a third waits for one of them before it sends anything, and then commits; all three commit.
func TestAClientKeepsAtMostTwoBatchesOpen(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_CAP"
	client, _ := batchStream(t, stream, "batch.>")
	ctx := testwait.Context(t)
	var opened atomic.Int32
	held := make(chan int, 2)
	release := []chan struct{}{make(chan struct{}), make(chan struct{})}
	thirdOpened := make(chan struct{}, 1)
	queued := make(chan struct{}, 1)
	client.batchStaged = func(_ string, seq int) {
		if seq != 1 {
			return
		}
		n := int(opened.Add(1))
		if n > 2 {
			thirdOpened <- struct{}{}
			return
		}
		held <- n
		<-release[n-1]
	}
	client.batchQueued = func() { queued <- struct{}{} }
	send := func(n int) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := client.PublishBatch(ctx, stream, []BatchMessage{{Subject: fmt.Sprintf("batch.%d.a", n), Data: []byte("a")}, {Subject: fmt.Sprintf("batch.%d.b", n), Data: []byte("b")}})
			done <- err
		}()
		return done
	}
	first, second := send(1), send(2)
	testwait.Receive(t, "a first batch held open", held)
	testwait.Receive(t, "a second batch held open", held)
	third := send(3)
	waited := make(chan bool, 2)
	go func() {
		select {
		case <-queued:
			waited <- true
		case <-thirdOpened:
			waited <- false
		}
	}()
	if !testwait.Receive(t, "the third batch to wait or to open", waited) {
		t.Fatal("the third batch opened while two were open, want it to wait for one of them")
	}
	close(release[0])
	if err := testwait.Receive(t, "the third batch's answer", third); err != nil {
		t.Errorf("the third batch: %v", err)
	}
	close(release[1])
	for n, done := range []<-chan error{first, second} {
		if err := testwait.Receive(t, "a held batch's answer", done); err != nil {
			t.Errorf("held batch %d: %v", n+1, err)
		}
	}
	if last := streamLast(t, client, stream); last != 6 {
		t.Errorf("the three batches stored up to %d, want their six messages", last)
	}
}

func batchPair(n int) []BatchMessage {
	return []BatchMessage{{Subject: fmt.Sprintf("batch.%d.a", n), Data: []byte("a")}, {Subject: fmt.Sprintf("batch.%d.b", n), Data: []byte("b")}}
}

func stopAfterFirst(t *testing.T, client *Client, stream string, n int) {
	t.Helper()
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	client.batchStaged = func(_ string, seq int) {
		if seq == 1 {
			stop()
		}
	}
	defer func() { client.batchStaged = nil }()
	if seqs, err := client.PublishBatch(ctx, stream, batchPair(n)); !errors.Is(err, ErrBatchUnsent) {
		t.Fatalf("batch %d stopped after its first message answered %v, %v; want ErrBatchUnsent", n, seqs, err)
	}
}

type placeWatch struct {
	queued atomic.Bool
	staged atomic.Int64
}

func watchPlaces(client *Client) *placeWatch {
	w := &placeWatch{}
	client.batchQueued = func() { w.queued.Store(true) }
	client.batchStaged = func(_ string, seq int) {
		if seq == 1 {
			w.staged.CompareAndSwap(0, time.Now().UnixNano())
		}
	}
	return w
}

func (w *placeWatch) heldOpen(t *testing.T, what string, stopped time.Time) {
	t.Helper()
	if !w.queued.Load() {
		t.Errorf("%s took a place with no wait, want it to wait for one", what)
	}
	if after := time.Unix(0, w.staged.Load()).Sub(stopped); after < openBatchTimeout {
		t.Errorf("%s sent its first message %s after the stops, want %s or more, once the stream dropped the stopped batches", what, after, openBatchTimeout)
	}
}

// A batch stopped after the stream took its first message keeps its place among the client's two
// open batches until openBatchTimeout has passed after it returns, since the stream holds it open
// that long: with two stopped so, a third waits for a place, sends nothing until 10 seconds after
// the stops, and then commits. A batch the stream answered frees its place at once: after two
// batches that commit and two whose expectation the stream refuses, a fifth takes a place with no
// wait.
func TestABatchStoppedBeforeItsCommitKeepsItsPlaceUntilTheStreamDropsIt(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_PLACE"
	client, _ := batchStream(t, stream, "batch.>")
	ctx := testwait.Context(t)
	for n := range 2 {
		if _, err := client.PublishBatch(ctx, stream, batchPair(n)); err != nil {
			t.Fatalf("batch %d: %v", n, err)
		}
	}
	for n := 2; n < 4; n++ {
		refused := batchPair(n)
		refused[0].ExpectedSubjectSeq = 1
		if seqs, err := client.PublishBatch(ctx, stream, refused); !errors.Is(err, ErrBatchConflict) {
			t.Fatalf("batch %d expecting its empty first subject at 1 = %v, %v; want ErrBatchConflict", n, seqs, err)
		}
	}
	answered := watchPlaces(client)
	if _, err := client.PublishBatch(ctx, stream, batchPair(4)); err != nil {
		t.Fatalf("the batch after four the stream answered: %v", err)
	}
	if answered.queued.Load() {
		t.Errorf("the batch after two committed and two refused batches waited for a place, want each answered batch's place freed at once")
	}

	stopped := time.Now()
	for n := 5; n < 7; n++ {
		stopAfterFirst(t, client, stream, n)
	}
	held := watchPlaces(client)
	if _, err := client.PublishBatch(ctx, stream, batchPair(7)); err != nil {
		t.Fatalf("the batch after two stopped batches: %v", err)
	}
	held.heldOpen(t, "the batch after two stopped batches", stopped)
	if last := streamLast(t, client, stream); last != 8 {
		t.Errorf("the batches stored up to %d, want the eight messages of the four that committed", last)
	}
}

// A client that shares another's open batches (ShareOpenBatches) takes its places from the
// other's, as a replica's next pinned client does from the one before: with two batches of the
// other stopped after the stream took their first message, the sharing client's batch waits for a
// place, sends nothing until 10 seconds after the stops, and then commits.
func TestAClientSharingOpenBatchesWaitsForThePlacesTheOneBeforeLeftOpen(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_SHARED"
	before, _ := batchStream(t, stream, "batch.>")
	stopped := time.Now()
	for n := range 2 {
		stopAfterFirst(t, before, stream, n)
	}
	next := serverClient(t, testnats.URL(t))
	next.ShareOpenBatches(before)
	held := watchPlaces(next)
	if _, err := next.PublishBatch(testwait.Context(t), stream, batchPair(2)); err != nil {
		t.Fatalf("the sharing client's batch: %v", err)
	}
	held.heldOpen(t, "the sharing client's batch", stopped)
	if last := streamLast(t, next, stream); last != 2 {
		t.Errorf("the batches stored up to %d, want the two messages of the sharing client's", last)
	}
}

// A batch whose first message the stream takes only after the batch has returned unanswered keeps
// its place until openBatchTimeout after the stream's late answer, since the stream holds a batch
// open that long after the last message it takes: the first messages of two batches are held on
// their way to the server past their callers' one-second deadline, and sent on once a third batch,
// queued behind the two, has given up at its own one-second deadline; a fourth batch then waits for
// a place and sends nothing until openBatchTimeout after they were sent on, the server drops both
// held batches at its timeout, and the fourth commits.
func TestABatchWhoseFirstMessageArrivesLateKeepsItsPlaceUntilTheStreamDropsIt(t *testing.T) {
	t.Parallel()
	const stream = "BATCH_LATE"
	owner, _ := batchStream(t, stream, "batch.>")
	advisories := abandoned(t, owner, stream)
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client := serverClient(t, proxy.URL())
	held := []*testnats.Withheld{proxy.Withhold("batch.0.a", ""), proxy.Withhold("batch.1.a", "")}
	unanswered := make(chan error, 2)
	for n := range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
			defer cancel()
			_, err := client.PublishBatch(ctx, stream, batchPair(n))
			unanswered <- err
		}()
	}
	for _, w := range held {
		testwait.Receive(t, "a batch's first message held on its way to the server", w.Held())
	}
	for range 2 {
		if err := testwait.Receive(t, "a batch whose first message is held", unanswered); err == nil {
			t.Fatal("a batch whose first message never reached the server committed")
		}
	}
	queued := make(chan struct{}, 1)
	client.batchQueued = func() { queued <- struct{}{} }
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
	_, err := client.PublishBatch(ctx, stream, batchPair(2))
	cancel()
	if err == nil {
		t.Fatal("a third batch took a place while the two held batches kept theirs")
	}
	testwait.Receive(t, "the third batch to wait for a place", queued)
	sentOn := time.Now()
	for _, w := range held {
		w.Release()
	}
	places := watchPlaces(client)
	if _, err := client.PublishBatch(testwait.Context(t), stream, batchPair(3)); err != nil {
		t.Fatalf("the batch after the two held ones: %v", err)
	}
	places.heldOpen(t, "the batch after two whose first messages reached the stream late", sentOn)
	for range 2 {
		if advisory := testwait.Receive(t, "the server to drop a held batch", advisories); advisory.Reason != "timeout" {
			t.Errorf("the server dropped a held batch for %q, want its timeout", advisory.Reason)
		}
	}
	if last := streamLast(t, owner, stream); last != 2 {
		t.Errorf("the batches stored up to %d, want only the two messages of the one that committed", last)
	}
}

// A bucket's stream at its byte limit refuses a two-message batch at its commit with
// ErrBucketFull beside ErrStreamRefused: nats-server v2.15.4 answers the commit 10077, "maximum
// bytes exceeded", and stores neither message, so the stream's last sequence does not move.
func TestABatchRefusedByAFullBucketIsErrBucketFull(t *testing.T) {
	t.Parallel()
	const bucket = "batch_full"
	stream := "KV_" + bucket
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{
		Name: stream, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, MaxBytes: 16 << 10, Discard: jetstream.DiscardNew,
		Storage: jetstream.MemoryStorage, AllowDirect: true, AllowRollup: true, DenyDelete: true, AllowMsgTTL: true, AllowAtomicPublish: true,
	})
	legacy, err := js.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.FillStream(t, legacy, stream, "$KV."+bucket+".fill")
	before := streamLast(t, client, stream)
	seqs, err := client.PublishBatch(testwait.Context(t), stream, []BatchMessage{{Subject: "$KV." + bucket + ".s.a", Data: []byte("slot")}, {Subject: "$KV." + bucket + ".h.a", Data: []byte("head")}})
	t.Logf("the batch at the byte limit was answered %v", err)
	var answer *jetstream.APIError
	if !errors.Is(err, ErrBucketFull) || !errors.Is(err, ErrStreamRefused) || !errors.As(err, &answer) || answer.ErrorCode != jsStreamStoreFailed || answer.Description != maxBytesExceeded {
		t.Fatalf("the batch to the full bucket = %v, %v; want ErrBucketFull beside the stream's 10077 %q", seqs, err, maxBytesExceeded)
	}
	for _, subject := range []string{"$KV." + bucket + ".s.a", "$KV." + bucket + ".h.a"} {
		if seq := lastOf(t, client, stream, subject); seq != 0 {
			t.Errorf("the refused batch stored %s at %d", subject, seq)
		}
	}
	if after := streamLast(t, client, stream); after != before {
		t.Errorf("the refused batch moved the stream's last sequence from %d to %d", before, after)
	}
}
