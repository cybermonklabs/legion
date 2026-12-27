//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// queueSubjectOf is the queue subject of the rig session's context ctx.
func queueSubjectOf(ctx string) string {
	return topology.CatchupRequestsSubjectPrefix + rigSession + "." + ctx
}

// fillers writes n requests of fresh contexts into the queue and returns their request ids, for a
// test that makes a replica's readers busy with them.
func (r *rig) fillers(n int) []string {
	r.t.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = newRequestID()
		r.queue(rigSession, newContext(), own(ids[i], 0))
	}
	return ids
}

// heldOnly holds the runs of the request ids of ids alone.
func heldOnly(ids ...[]string) func(listenerwire.CatchupQueuedRequest) bool {
	var all []string
	for _, list := range ids {
		all = append(all, list...)
	}
	return func(request listenerwire.CatchupQueuedRequest) bool {
		return slices.Contains(all, request.Request.RequestID)
	}
}

// Two replicas take requests from the queue's one durable, which is the stream's only consumer:
// with more requests waiting than one replica's readers, both run some of them, and each is
// answered.
func TestEveryReplicaPullsFromTheOneDurable(t *testing.T) {
	r := newRig(t, rigConfig{})
	runs := newHeldRuns(nil)
	for i, name := range []string{"a", "b"} {
		r.start(name, i, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook(name)}})
	}
	ids := r.fillers(readerLimit + 8)
	runs.waitUntil(t, "the two replicas to run every request between them", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"]+holding["b"] == len(ids)
	})
	holding, _, _ := runs.state()
	if holding["a"] == 0 || holding["b"] == 0 {
		t.Errorf("the replicas run %v of %d requests, want each to run some", holding, len(ids))
	}
	names := r.consumers(topology.CatchupRequestsStream)
	if !slices.Equal(names, []string{topology.CatchupRequestsDurable}) {
		t.Errorf("%s has the consumers %v, want the one durable %s", topology.CatchupRequestsStream, names, topology.CatchupRequestsDurable)
	}
	runs.releaseAll()
	for _, id := range ids {
		resultOf(t, "a queued request", id, r.queuedAnswerOf(id))
	}
}

// A context whose subject of the queue holds a request has one outstanding: a second request of it,
// under another request id, is answered unavailable with the one-second retry and stores nothing,
// and never runs; the first runs and answers. Once the first has left the queue, the context's
// next request is stored and runs.
func TestASecondRequestOfAContextIsRefusedWhileOneIsOutstanding(t *testing.T) {
	r := newRig(t, rigConfig{})
	first, second := newRequestID(), newRequestID()
	runs := newHeldRuns(heldOnly([]string{first}))
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	ctx := newContext()
	c := r.client(1, ctx)
	c.send(own(first, 0))
	runs.waitUntil(t, "the first request to run", func(_, _ map[string]int, started map[string][]string) bool {
		return slices.Contains(started["a"], first)
	})
	c.send(own(second, 0))
	answer, _ := c.answerOf(second)
	refusedUnavailable(t, "a second request of a context whose subject holds one", second, answer)
	if held := r.requests().State.Msgs; held != 1 {
		t.Errorf("the queue holds %d requests after the second request of one context, want 1", held)
	}
	runs.releaseAll()
	firstAnswer, _ := c.answerOf(first)
	resultOf(t, "the first request", first, firstAnswer)
	got := c.catchUp(0)
	if len(got.attempts) == 0 {
		t.Fatalf("the context's catch-up after its first request made no attempt")
	}
	if ran := runs.startedBy(second); len(ran) != 0 {
		t.Errorf("the refused second request ran on %v", ran)
	}
}

// The endpoint finds a held request that the queue's leader cannot read. A context's first request
// runs held by Hooks, so its subject holds it, and the context sends a second, in three runs:
//   - both of the leader's last-by-subject reads of the subject miss while the request stays
//     stored: the second answers unavailable and counts reader queue, outcome persisting;
//   - only the first read misses: the second answers the ordinary refusal of a held subject and
//     counts outcome healed;
//   - the first request's run, held until the refusal, is released before the reads and its
//     acknowledgement removes the request between them: the subject is no longer listed, and
//     nothing counts.
func TestALeaderThatCannotReadAHeldRequestIsFoundAndCounted(t *testing.T) {
	r := newRig(t, rigConfig{})
	firsts := []string{newRequestID(), newRequestID(), newRequestID()}
	runs := newHeldRuns(heldOnly(firsts))
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	queueMisses := func() (healed, persisting int64) {
		return readMisses(t, a.service, catchup.ReadMissQueue, catchup.ReadMissHealed), readMisses(t, a.service, catchup.ReadMissQueue, catchup.ReadMissPersisting)
	}
	var released sync.Map
	release := func(id string) {
		if _, done := released.LoadOrStore(id, true); !done {
			runs.releaseRun(id)
		}
	}
	type seamAnswer = func(int64, func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error)
	// refused holds the first request of a context of its own, its run held, then sends a second
	// with the subject's reads answered by answer, given the subject; it fails t unless the second
	// is refused unavailable with its one-second retry, and answers how many of the subject's reads
	// the seam met and how far each queue count moved.
	refused := func(what, first string, answer func(subject string) seamAnswer) (reads, healed, persisting int64) {
		t.Helper()
		c := r.client(1, newContext())
		c.send(own(first, 0))
		runs.waitUntil(t, "the first request of "+what+" to run", func(_, _ map[string]int, started map[string][]string) bool {
			return slices.Contains(started["a"], first)
		})
		subject := queueSubjectOf(c.ctx)
		healedBefore, persistingBefore := queueMisses()
		met, restore := keySeam(t, a, topology.CatchupRequestsStream, subject, nil, answer(subject))
		second := newRequestID()
		c.send(own(second, 0))
		got, _ := c.answerOf(second)
		restore()
		refusedUnavailable(t, "the second request of "+what, second, got)
		release(first)
		firstAnswer, _ := c.answerOf(first)
		resultOf(t, "the first request of "+what, first, firstAnswer)
		healedAfter, persistingAfter := queueMisses()
		return met.Load(), healedAfter - healedBefore, persistingAfter - persistingBefore
	}

	reads, healed, persisting := refused("the run whose reads both miss", firsts[0], func(string) seamAnswer { return missEvery })
	if persisting != 1 || healed != 0 || reads != 2 {
		t.Errorf("a held request both reads missed counted %d persisting and %d healed after %d reads, want 1 persisting after two reads", persisting, healed, reads)
	}

	reads, healed, persisting = refused("the run whose first read misses", firsts[1], func(string) seamAnswer { return missFirst })
	if healed != 1 || persisting != 0 || reads != 2 {
		t.Errorf("a held request the second read found counted %d healed and %d persisting after %d reads, want 1 healed after two reads", healed, persisting, reads)
	}

	var failed atomic.Pointer[error]
	reads, healed, persisting = refused("the run acknowledged between the refusal and the reads", firsts[2], func(subject string) seamAnswer {
		return removedAtFirst(func() error {
			release(firsts[2])
			ctx := testwait.Context(t)
			for {
				status, err := (&bus.Client{Conn: r.operator}).StreamStatus(ctx, topology.CatchupRequestsStream, subject)
				if err != nil {
					return err
				}
				if len(status.Subjects) == 0 {
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Millisecond):
				}
			}
		}, &failed)
	})
	if err := failed.Load(); err != nil {
		t.Fatalf("wait for the first request's acknowledgement to remove it: %v", *err)
	}
	if healed != 0 || persisting != 0 || reads != 2 {
		t.Errorf("a held request acknowledged before the reads counted %d healed and %d persisting after %d reads, want nothing counted after two reads", healed, persisting, reads)
	}
}

// testQueueAge is the queue's MaxAge in TestARequestNoReplicaTakesLeavesItsSubjectWithinTheQueueAge,
// in place of the declared hour.
const testQueueAge = 2 * time.Second

// queueExpiryTick is the longest a server takes to remove a request once its age has passed: a
// stream's file store checks its oldest message's age when that message is due, and at least every
// MaxAge or 2 seconds, the lesser, while it holds a message (nats-server's filestore.go,
// resetAgeChk), so a check that ran a moment before the request was due is followed by one within
// that span.
const queueExpiryTick = 2 * time.Second

// A request that no replica takes leaves its context's subject of the queue within the queue's
// age, so the context's next attempt is stored. With the declared age shortened to testQueueAge
// and no replica running, one request of a context empties the context's subject by its stored
// time, testQueueAge and queueExpiryTick; a replica started then stores the context's next
// attempt, runs it and answers it.
func TestARequestNoReplicaTakesLeavesItsSubjectWithinTheQueueAge(t *testing.T) {
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		// The test shortens the age the declaration sets: a declaration that sets none keeps none.
		// nats-server refuses a duplicate window longer than the age, so the window shortens with it.
		if store.Name() == topology.CatchupRequestsStream && store.Stream.MaxAge > 0 {
			store.Stream.MaxAge, store.Stream.Duplicates = testQueueAge, testQueueAge
		}
	}})
	ctx := newContext()
	first := newRequestID()
	r.queue(rigSession, ctx, own(first, 0))
	stream, err := r.js.Stream(testnats.Context(t), topology.CatchupRequestsStream)
	if err != nil {
		t.Fatalf("open %s: %v", topology.CatchupRequestsStream, err)
	}
	stored, err := stream.GetLastMsgForSubject(testnats.Context(t), queueSubjectOf(ctx))
	if err != nil {
		t.Fatalf("read the stored request %s: %v", first, err)
	}
	due := stored.Time.Add(testQueueAge + queueExpiryTick)
	if held := testwait.Until(t, "the context's subject of the queue to empty, or a reading after "+due.Format(time.RFC3339Nano), func() (bool, bool) {
		readAt := time.Now()
		_, err := stream.GetLastMsgForSubject(testnats.Context(t), queueSubjectOf(ctx))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false, true
		}
		return true, err == nil && readAt.After(due)
	}); held {
		t.Fatalf("the context's subject of the queue still held the request %s stored at %s past %s, its age %s and one expiry tick %s later", first, stored.Time.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano), testQueueAge, queueExpiryTick)
	}
	r.start("a", 0, replicaConfig{})
	next := newRequestID()
	c := r.client(1, ctx)
	c.send(own(next, 0))
	answer, _ := c.answerOf(next)
	resultOf(t, "the context's next attempt once its first request left the queue", next, answer)
}

// A retry of a stored request under its request id is a duplicate: the endpoint answers it
// unavailable, and the request keeps its place, stored once at the sequence it had, ahead of a
// request stored after it. When a reader frees, it runs before that later request, and its answer
// goes to the reply subject it was stored with.
func TestARetryWithTheSameRequestIdKeepsItsPlace(t *testing.T) {
	const otherSession = "ses_takes_another_requests_id"
	r := newRig(t, rigConfig{sessions: []string{otherSession}})
	fillers := make([]string, 0, readerLimit)
	id := newRequestID()
	runs := newHeldRuns(func(request listenerwire.CatchupQueuedRequest) bool {
		return request.Request.RequestID != id
	})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	for range readerLimit {
		id := newRequestID()
		fillers = append(fillers, id)
		r.queue(rigSession, "f"+newContext()[1:], own(id, 0))
	}
	runs.waitUntil(t, "every reader to be busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] == readerLimit
	})
	ctx := r.ownContext()
	c := r.client(1, ctx)
	otherContext, _ := r.registerContext(otherSession)
	other := r.clientOf(2, otherSession, otherContext)
	otherCopy := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: otherSession, ContextID: otherContext})
	ownCopy := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	other.send(own(id, 0))
	testwait.Until(t, "the other session to take the chosen request id first", func() (uint64, bool) {
		info := r.requests()
		return info.State.LastSeq, info.State.Msgs == readerLimit+1
	})
	c.send(own(id, 0))
	stored := testwait.Until(t, "the request to be stored", func() (uint64, bool) {
		info := r.requests()
		return info.State.LastSeq, info.State.Msgs == readerLimit+2
	})
	c.sendAs(id+"-retry", own(id, 0))
	retried, _ := c.answerOf(id + "-retry")
	refusedUnavailable(t, "a retry under a stored request's id", id, retried)
	if info := r.requests(); info.State.LastSeq != stored || info.State.Msgs != readerLimit+2 {
		t.Fatalf("after the retry the queue's last sequence is %d with %d requests, want %d with %d: the retry stored a second request", info.State.LastSeq, info.State.Msgs, stored, readerLimit+2)
	}
	later := newRequestID()
	r.queue(rigSession, "1"+newContext()[1:], own(later, 0))
	runs.releaseRun(fillers[0])
	otherAnswer, otherAt := other.answerOf(id)
	if result := resultOf(t, "the other session's stored request", id, otherAnswer); result.LastFrameSeq != otherCopy {
		t.Fatalf("other session ended at %d, want its copy at %d", result.LastFrameSeq, otherCopy)
	}
	for _, d := range other.framesOf(id, otherAt) {
		if d.frame.MailboxSession != otherSession || d.frame.MailboxContext != otherContext || d.frame.Sequence != otherCopy {
			t.Fatalf("the other session received another mailbox: %+v", d.frame)
		}
	}
	answer, atAnswer := c.answerOf(id)
	if result := resultOf(t, "the stored request", id, answer); result.LastFrameSeq != ownCopy {
		t.Fatalf("the session ended at %d, want its copy at %d", result.LastFrameSeq, ownCopy)
	}
	for _, d := range c.framesOf(id, atAnswer) {
		if d.frame.MailboxSession != rigSession || d.frame.MailboxContext != ctx || d.frame.Sequence != ownCopy {
			t.Fatalf("the session received another mailbox: %+v", d.frame)
		}
	}
	runs.releaseAll()
	resultOf(t, "the later request", later, r.queuedAnswerOf(later))
	_, _, started := runs.state()
	at, laterAt := slices.Index(started["a"], id), slices.Index(started["a"], later)
	if at < 0 || laterAt < 0 || at > laterAt {
		t.Errorf("the replica started the requests in the order %v, want the retried request %s before the later %s", started["a"], id, later)
	}
}

// A request into a full stream is answered unavailable with the one-second retry and stores
// nothing.
func TestAFullQueueAnswersUnavailableWithAOneSecondRetry(t *testing.T) {
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == topology.CatchupRequestsStream {
			store.Stream.MaxMsgs = 1
		}
	}})
	first := newRequestID()
	runs := newHeldRuns(heldOnly([]string{first}))
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	holder := r.client(1, newContext())
	holder.send(own(first, 0))
	runs.waitUntil(t, "the first request to run", func(_, _ map[string]int, started map[string][]string) bool {
		return slices.Contains(started["a"], first)
	})
	c := r.client(2, newContext())
	second := newRequestID()
	c.send(own(second, 0))
	answer, _ := c.answerOf(second)
	refusedUnavailable(t, "a request into a full queue", second, answer)
	if info := r.requests(); info.State.Msgs != 1 {
		t.Errorf("the full queue holds %d requests after the refused one, want 1", info.State.Msgs)
	}
	runs.releaseAll()
	firstAnswer, _ := holder.answerOf(first)
	resultOf(t, "the request that filled the queue", first, firstAnswer)
}

// Requests waiting in the queue run in the order they were stored: with one reader freed, the
// replica runs them one after another in that order.
func TestQueuedRequestsRunInArrivalOrder(t *testing.T) {
	r := newRig(t, rigConfig{})
	fillers := make([]string, 2*readerLimit)
	for i := range fillers {
		fillers[i] = newRequestID()
	}
	runs := newHeldRuns(nil)
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	r.start("b", 1, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("b")}})
	for _, id := range fillers {
		r.queue(rigSession, newContext(), own(id, 0))
	}
	runs.waitUntil(t, "all 32 readers of both replicas to be busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] == readerLimit && holding["b"] == readerLimit
	})
	const waiting = 5
	ids := make([]string, waiting)
	clients := make([]*client, waiting)
	for i := range ids {
		ids[i] = newRequestID()
		clients[i] = r.client(i%3, newContext())
		clients[i].send(own(ids[i], 0))
		testwait.Until(t, "the request to be stored", func() (uint64, bool) {
			msgs := r.requests().State.Msgs
			return msgs, msgs == uint64(2*readerLimit+i+1)
		})
	}
	_, _, initial := runs.state()
	for i, id := range ids {
		replica := []string{"a", "b"}[i%2]
		runs.releaseRun(initial[replica][i/2])
		runs.waitUntil(t, "only the oldest waiting request to take the one free reader", func(holding, _ map[string]int, started map[string][]string) bool {
			seen := 0
			for _, requests := range started {
				for _, request := range requests {
					if slices.Contains(ids, request) {
						seen++
					}
				}
			}
			return seen == i+1 && holding["a"] == readerLimit && holding["b"] == readerLimit
		})
		_, _, started := runs.state()
		if !slices.Contains(started[replica], id) {
			t.Fatalf("freeing %s's one reader started %v, want the next stored request %s", replica, started[replica], id)
		}
	}
	runs.releaseAll()
	for i, id := range ids {
		answer, _ := clients[i].answerOf(id)
		resultOf(t, "a waiting request", id, answer)
	}
}

// Below MaxAckPending, handing the oldest request back can let a later one run first.
// Saturating both replicas would hide that reordering behind the durable's limit.
func TestRequestsWaitingBehindOneBusyReplicaRunInArrivalOrder(t *testing.T) {
	r := newRig(t, rigConfig{})
	runs := newHeldRuns(nil)
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	fillers := r.fillers(readerLimit)
	runs.waitUntil(t, "every reader to be busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] == readerLimit
	})
	const waiting = 5
	ids := make([]string, waiting)
	clients := make([]*client, waiting)
	for i := range ids {
		ids[i] = newRequestID()
		clients[i] = r.client(i%3, newContext())
		clients[i].send(own(ids[i], 0))
		testwait.Until(t, "the request to be stored", func() (uint64, bool) {
			msgs := r.requests().State.Msgs
			return msgs, msgs == uint64(readerLimit+i+1)
		})
	}
	for i, id := range ids {
		runs.releaseRun(fillers[i])
		runs.waitUntil(t, "one waiting request to take the freed reader", func(holding, _ map[string]int, started map[string][]string) bool {
			seen := 0
			for _, request := range started["a"] {
				if slices.Contains(ids, request) {
					seen++
				}
			}
			return seen == i+1 && holding["a"] == readerLimit
		})
		_, _, started := runs.state()
		if !slices.Contains(started["a"], id) {
			t.Fatalf("freeing one reader started %v, want the next stored request %s", started["a"], id)
		}
	}
	runs.releaseAll()
	for i, id := range ids {
		answer, _ := clients[i].answerOf(id)
		resultOf(t, "a waiting request", id, answer)
	}
}

// The replica that runs a request publishes its frames on the context's live subject, then answers
// on the reply subject the request was stored with, naming the last frame: the client receives
// every frame before the answer.
func TestTheRunningReplicaAnswersTheStoredReplyAfterItsLastFrame(t *testing.T) {
	r := newRig(t, rigConfig{})
	var mu sync.Mutex
	var stored string
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Answering: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
		mu.Lock()
		defer mu.Unlock()
		stored = request.ReplySubject
	}}})
	ctx := r.ownContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(0, ctx)
	id := newRequestID()
	c.send(own(id, 0))
	answer, at := c.answerOf(id)
	result := resultOf(t, "a catch-up request", id, answer)
	var before []uint64
	for _, f := range c.framesOf(id, at) {
		before = append(before, f.frame.Sequence)
	}
	if !slices.Equal(before, copies) {
		t.Errorf("the frames before the answer are %v, want every copy %v", before, copies)
	}
	if after := len(c.framesOf(id, -1)) - len(before); after != 0 {
		t.Errorf("%d frames came after the answer", after)
	}
	if result.LastFrameSeq != copies[len(copies)-1] {
		t.Errorf("the answer names the last frame %d, want %d", result.LastFrameSeq, copies[len(copies)-1])
	}
	mu.Lock()
	reply := stored
	mu.Unlock()
	if !strings.HasPrefix(reply, "_R_.") {
		t.Errorf("the request was stored with the reply subject %q, want the import's mapped reply under _R_.", reply)
	}
}

// No session can publish into ENVOY_CATCHUP_REQUESTS: a session's publish on its own context's
// queue subject is refused by its permissions, and the queue stores nothing.
func TestASessionCannotPublishIntoTheQueueStream(t *testing.T) {
	r := newRig(t, rigConfig{})
	ctx := newContext()
	refusals := make(chan error, 4)
	conn := r.cluster.Connect(t, 1, r.cluster.Session(t, rigSession, ctx), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		refusals <- err
	}))
	request := own(newRequestID(), 0)
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupQueuedRequest{
		SessionID: rigSession, ContextID: ctx, Request: &request, ReplySubject: "_INBOX_envoy.session.forged", ReceivedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("encode a queued request: %v", err)
	}
	subject := queueSubjectOf(ctx)
	if err := conn.Publish(subject, data); err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the session's publish: %v", err)
	}
	refusal := testwait.Receive(t, "the server's refusal of the session's publish on "+subject, refusals)
	if !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), subject) {
		t.Errorf("the session's publish on %s was answered %v, want a permissions violation naming it", subject, refusal)
	}
	if msgs := r.requests().State.Msgs; msgs != 0 {
		t.Errorf("the queue holds %d messages after a session's publish, want 0", msgs)
	}
}

// Two replicas, each with 32 readers, under more than 64 waiting requests: each runs at most 32 at
// once, the durable then holds 64 requests unacknowledged, its acknowledgement limit, and the rest
// wait in the stream until readers free, and every request is answered.
func TestTwoReplicasHoldAtMost32ReadersEachUnderMoreThan64Requests(t *testing.T) {
	r := newRig(t, rigConfig{})
	runs := newHeldRuns(nil)
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	ids := r.fillers(2*readerLimit + 6)
	runs.waitUntil(t, "replica a to have its readers busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] >= readerLimit
	})
	r.start("b", 1, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("b")}})
	runs.waitUntil(t, "the two replicas to hold the durable's 64 unacknowledged requests", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"]+holding["b"] >= 2*readerLimit
	})
	if _, most, _ := runs.state(); most["a"] > readerLimit || most["b"] > readerLimit {
		t.Fatalf("the replicas ran %v requests at most at once, want at most %d each", most, readerLimit)
	}
	testwait.Until(t, "the durable to count the requests the replicas hold and the rest waiting", func() (string, bool) {
		info := r.durable()
		return info.Name, info.NumAckPending == 2*readerLimit && info.NumPending == uint64(len(ids)-2*readerLimit)
	})
	runs.releaseAll()
	for _, id := range ids {
		resultOf(t, "a queued request", id, r.queuedAnswerOf(id))
	}
	if _, most, _ := runs.state(); most["a"] > readerLimit || most["b"] > readerLimit {
		t.Errorf("the replicas ran %v requests at most at once, want at most %d each", most, readerLimit)
	}
}

// killRecord is when the test cut a replica off and which one.
type killRecord struct {
	name string
	at   time.Time
}

// A replica cut off from NATS in the middle of a catch-up leaves its request to the other replica,
// which has a free reader: the request starts reading there within 15 seconds of the cut, and is
// answered from there.
func TestAKilledReplicasRequestFinishesOnTheOtherWithin15Seconds(t *testing.T) {
	r := newRig(t, rigConfig{})
	ctx := r.ownContext()
	for range 2 {
		r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	}
	id := newRequestID()
	var mu sync.Mutex
	replicas := map[string]*replica{}
	var killed *killRecord
	starts := map[string]time.Time{}
	answered := map[string]bool{}
	hooks := func(name string) catchup.Hooks {
		return catchup.Hooks{
			Started: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
				if request.Request.RequestID != id {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if _, ok := starts[name]; !ok {
					starts[name] = time.Now()
				}
			},
			Framed: func(_ context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
				if request.Request.RequestID != id {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if killed == nil {
					replicas[name].proxy.Cut()
					killed = &killRecord{name: name, at: time.Now()}
				}
			},
			Answered: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
				if request.Request.RequestID != id {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				answered[name] = true
			},
		}
	}
	for i, name := range []string{"a", "b"} {
		p := r.start(name, i, replicaConfig{hooks: hooks(name)})
		mu.Lock()
		replicas[name] = p
		mu.Unlock()
	}
	c := r.client(2, ctx)
	c.send(own(id, 0))
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the killed replica's request", id, answer)
	mu.Lock()
	if killed == nil {
		mu.Unlock()
		t.Fatalf("no replica framed the request before its answer")
	}
	survivor := "a"
	if killed.name == "a" {
		survivor = "b"
	}
	mu.Unlock()
	// The Answered hook runs once the replica has confirmed its answer reached NATS, which can be
	// after the client already holds that answer.
	testwait.Until(t, "the surviving replica's answered hook", func() (map[string]bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(answered), answered[survivor]
	})
	mu.Lock()
	defer mu.Unlock()
	started, ok := starts[survivor]
	if !ok {
		t.Fatalf("the surviving replica %s never started the request (starts %v)", survivor, starts)
	}
	if took := started.Sub(killed.at); took > 15*time.Second {
		t.Errorf("the surviving replica started the request %s after the other was cut off, want within 15s", took)
	}
	if !answered[survivor] || answered[killed.name] {
		t.Errorf("the request was answered by %v, want the surviving replica %s alone", answered, survivor)
	}
	if result.LastFrameSeq == 0 {
		t.Errorf("the surviving replica's answer names no frame: %+v", result)
	}
}

// A reader reads only to the tail it captured: a copy stored after the capture is not read, and the
// answer names the captured tail. The reader is deleted once its read ends, so ENVOY_MAILBOXES holds
// no consumer once the answer has come, and the next read takes the later copy.
func TestEveryReaderEndsAtItsCapturedTailAndIsDeleted(t *testing.T) {
	r := newRig(t, rigConfig{})
	ctx := r.ownContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	id := newRequestID()
	captured := make(chan uint64, 1)
	written := make(chan struct{})
	var once sync.Once
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Captured: func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64) {
		if request.Request.RequestID != id {
			return
		}
		once.Do(func() {
			captured <- tail
			select {
			case <-written:
			case <-ctx.Done():
			}
		})
	}}})
	c := r.client(1, ctx)
	c.send(own(id, 0))
	tail := testwait.Receive(t, "the read's capture", captured)
	later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	close(written)
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the read", id, answer)
	var read []uint64
	for _, f := range c.framesOf(id, -1) {
		read = append(read, f.frame.Sequence)
	}
	if !slices.Equal(read, copies) {
		t.Errorf("the read sent the frames %v, want the copies to its captured tail %v and not the later copy %d", read, copies, later)
	}
	if result.TailSeq != tail || result.TailSeq >= later || result.LastFrameSeq != copies[len(copies)-1] {
		t.Errorf("the answer names tail %d and last frame %d, want the captured tail %d, below the later copy %d, and the last copy %d", result.TailSeq, result.LastFrameSeq, tail, later, copies[len(copies)-1])
	}
	if readers := r.readers(); len(readers) != 0 {
		t.Errorf("ENVOY_MAILBOXES still holds the consumers %v once the answer came, want the reader deleted", readers)
	}
	deleted := false
	for _, subject := range a.subjects(t) {
		deleted = deleted || strings.HasPrefix(subject, "$JS.API.CONSUMER.DELETE."+native.MailboxStream+".")
	}
	if !deleted {
		t.Errorf("the replica sent no delete of its reader")
	}
	next := c.catchUp(copies[len(copies)-1])
	if !slices.Equal(next.handled, []uint64{later}) {
		t.Errorf("the next read handled %v, want the later copy %d", next.handled, later)
	}
}

// A request under the id of a request the service has run and acknowledged is a duplicate in the
// stream's window: it is answered unavailable with the one-second retry, stores nothing and runs
// nothing, both when the stream's duplicate answer reaches the endpoint and when the endpoint's
// first store's answer is dropped and its retry is the one answered.
func TestARequestWithTheIdOfAnAcknowledgedRequestAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	runs := newHeldRuns(func(listenerwire.CatchupQueuedRequest) bool { return false })
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	ctx := newContext()
	c := r.client(1, ctx)
	id := newRequestID()
	c.send(own(id, 0))
	first, _ := c.answerOf(id)
	resultOf(t, "the first request", id, first)
	stored := testwait.Until(t, "the first request to leave the queue", func() (uint64, bool) {
		info := r.requests()
		return info.State.LastSeq, info.State.Msgs == 0 && info.State.LastSeq > 0
	})

	c.sendAs(id+"-again", own(id, 0))
	again, _ := c.answerOf(id + "-again")
	refusedUnavailable(t, "a request under the id of an acknowledged one", id, again)

	replyPublishes := func() int {
		n := 0
		for _, subject := range a.subjects(t) {
			if strings.HasPrefix(subject, "_R_.") {
				n++
			}
		}
		return n
	}
	repliesBefore := replyPublishes()
	dropped := a.proxy.WithholdPublishAck(topology.CatchupRequestsStream, stored)
	before := a.count(t, queueSubjectOf(ctx))
	c.sendAs(id+"-dropped", own(id, 0))
	testwait.Receive(t, "the endpoint's first store answer to be held back", dropped.Held())
	testwait.Until(t, "the endpoint to send its store again", func() (int, bool) {
		sent := a.count(t, queueSubjectOf(ctx)) - before
		return sent, sent >= 2
	})
	dropped.Release()
	testwait.Until(t, "the retried endpoint to finish", func() (int64, bool) {
		n := catchup.HandlersRunning(a.service)
		return n, n == 0
	})
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the completed endpoint: %v", err)
	}
	if n := replyPublishes() - repliesBefore; n != 1 {
		t.Fatalf("the completed used-id endpoint published %d answers after its store retry, want 1 unavailable answer", n)
	}
	retried, _ := c.answerOf(id + "-dropped")
	refusedUnavailable(t, "a request under the id of an acknowledged one whose first store answer was dropped", id, retried)

	if info := r.requests(); info.State.LastSeq != stored || info.State.Msgs != 0 {
		t.Errorf("the queue's last sequence is %d with %d requests after the duplicates, want %d with none", info.State.LastSeq, info.State.Msgs, stored)
	}
	if _, _, started := runs.state(); len(slices.DeleteFunc(slices.Clone(started["a"]), func(s string) bool { return s != id })) != 1 {
		t.Errorf("the request id ran %v times, want once", started["a"])
	}
}

// A fresh request whose first store answer the test drops is stored once and runs: its retry is
// answered as a duplicate, so the endpoint answers unavailable, and the client takes that as the
// attempt's one result; the replica that runs it publishes its answer on the stored reply subject.
// The client's next attempt, under a new request id, is answered unavailable while the old request
// is on the context's subject, and runs and advances the cursor once it has left.
func TestAFreshRequestWhoseStoreAnswerIsDroppedRunsAndAnswersItsStoredReply(t *testing.T) {
	r := newRig(t, rigConfig{})
	id := newRequestID()
	release := make(chan struct{})
	var mu sync.Mutex
	var reply string
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Answering: func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
		if request.Request.RequestID != id {
			return
		}
		mu.Lock()
		reply = request.ReplySubject
		mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}})
	ctx := r.ownContext()
	copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	c := r.client(1, ctx)
	seq := r.requests().State.LastSeq + 1
	dropped := a.proxy.WithholdPublishAck(topology.CatchupRequestsStream, seq)
	c.send(own(id, 0))
	testwait.Receive(t, "the endpoint's first store answer to be held back", dropped.Held())
	testwait.Until(t, "the endpoint to send its store again", func() (int, bool) {
		sent := a.count(t, queueSubjectOf(ctx))
		return sent, sent >= 2
	})
	dropped.Release()
	answer, _ := c.answerOf(id)
	refusedUnavailable(t, "a fresh request whose first store answer was dropped", id, answer)
	if info := r.requests(); info.State.LastSeq != seq || info.State.Msgs != 1 {
		t.Fatalf("the queue's last sequence is %d with %d requests, want the request stored once at %d", info.State.LastSeq, info.State.Msgs, seq)
	}

	next := newRequestID()
	c.send(own(next, 0))
	refused, _ := c.answerOf(next)
	refusedUnavailable(t, "the next attempt while the old request is on the context's subject", next, refused)

	close(release)
	mu.Lock()
	stored := reply
	mu.Unlock()
	if stored == "" {
		t.Fatalf("the request's run reached no answer")
	}
	// The endpoint's unavailable went to the request's reply subject, which the queue stored, so
	// the run's answer is the second publish there.
	r.idle(ctx)
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the completed run: %v", err)
	}
	if n := a.count(t, stored); n != 2 {
		t.Fatalf("the acknowledged run published %d answers on %s including the endpoint's unavailable, want 2", n, stored)
	}
	got := c.catchUp(0)
	if !slices.Equal(got.handled, []uint64{copied}) || got.cursor != copied {
		t.Errorf("the next catch-up handled %v to cursor %d, want the copy %d", got.handled, got.cursor, copied)
	}
}

// A store the stream leaves unconfirmed for more than 10 seconds, its retries included, is answered
// unavailable with the one-second retry once the 10 seconds have passed.
func TestAStoreLeftUnconfirmedFor10SecondsAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	id := newRequestID()
	answering := make(chan string, 1)
	release := make(chan struct{})
	defer close(release)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Answering: func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
		if request.Request.RequestID != id {
			return
		}
		answering <- request.ReplySubject
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}})
	c := r.client(1, newContext())
	dropped := a.proxy.WithholdPublishAck(topology.CatchupRequestsStream, r.requests().State.LastSeq+1)
	sent := time.Now()
	c.send(own(id, 0))
	testwait.Receive(t, "the endpoint's store acknowledgement to be held", dropped.Held())
	stored := testwait.Receive(t, "the run to wait before answering", answering)
	testwait.Until(t, "the unconfirmed endpoint to finish", func() (int64, bool) {
		n := catchup.HandlersRunning(a.service)
		return n, n == 0
	})
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the completed endpoint: %v", err)
	}
	if n := a.count(t, stored); n != 1 {
		t.Fatalf("the completed unconfirmed-store endpoint published %d answers on %s, want 1 unavailable answer", n, stored)
	}
	answer, _ := c.answerOf(id)
	refusedUnavailable(t, "a request whose store stays unconfirmed", id, answer)
	if waited := time.Since(sent); waited < 10*time.Second {
		t.Errorf("the endpoint answered an unconfirmed store unavailable %s after the request, want once its 10s to confirm had passed", waited)
	}
}

// A request a replica takes more than Q after its receipt is answered unavailable with the
// one-second retry, and runs no read: no reader starts, and no frame goes out.
func TestARequestTakenMoreThanQAfterItsReceiptAnswersUnavailableWithNoRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	fillers := make([]string, readerLimit)
	for i := range fillers {
		fillers[i] = newRequestID()
	}
	runs := newHeldRuns(heldOnly(fillers))
	r.start("a", 0, replicaConfig{
		hooks: catchup.Hooks{Started: runs.startedHook("a")},
		env:   []string{catchup.MaxQueueAgeSetting + "=2s"},
	})
	for _, id := range fillers {
		r.queue(rigSession, newContext(), own(id, 0))
	}
	runs.waitUntil(t, "every reader to be busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] == readerLimit
	})
	ctx := newContext()
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	c := r.client(1, ctx)
	id := newRequestID()
	c.send(own(id, 0))
	testwait.Until(t, "the request to be stored", func() (uint64, bool) {
		msgs := r.requests().State.Msgs
		return msgs, msgs == readerLimit+1
	})
	testwait.Span(t, 3*time.Second, "the request must wait in the queue longer than Q, 2s, before a reader frees: its age is the claim")
	runs.releaseRun(fillers[0])
	answer, _ := c.answerOf(id)
	refusedUnavailable(t, "a request taken more than Q after its receipt", id, answer)
	if ran := runs.startedBy(id); len(ran) != 0 {
		t.Errorf("the late request started a read on %v", ran)
	}
	if frames := c.framesOf(id, -1); len(frames) != 0 {
		t.Errorf("the late request sent %d frames", len(frames))
	}
	runs.releaseAll()
}

// A request whose store the test delays by more than Q, and less than a store attempt, is taken by a
// replica at once, and answered unavailable with the one-second retry with no read: Q runs from the
// endpoint's receipt, not from the store.
func TestARequestWhoseStoreIsDelayedPastQAnswersUnavailableWithNoRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	runs := newHeldRuns(func(listenerwire.CatchupQueuedRequest) bool { return false })
	a := r.start("a", 0, replicaConfig{
		hooks: catchup.Hooks{Started: runs.startedHook("a")},
		env:   []string{catchup.MaxQueueAgeSetting + "=1s"},
	})
	ctx := newContext()
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	c := r.client(1, ctx)
	id := newRequestID()
	delayed := a.proxy.Withhold(queueSubjectOf(ctx), id)
	c.send(own(id, 0))
	testwait.Receive(t, "the request's store to be held back", delayed.Held())
	testwait.Span(t, 2*time.Second, "the store must stay delayed longer than Q, 1s, and shorter than the endpoint's 3s store attempt: the delay is the claim")
	delayed.Release()
	answer, _ := c.answerOf(id)
	refusedUnavailable(t, "a request whose store was delayed past Q", id, answer)
	testwait.Until(t, "the delayed request to leave the queue", func() (uint64, bool) {
		info := r.requests()
		return info.State.Msgs, info.State.Msgs == 0 && info.State.LastSeq > 0
	})
	if ran := runs.startedBy(id); len(ran) != 0 {
		t.Errorf("the request whose store was delayed past Q started a read on %v", ran)
	}
	if frames := c.framesOf(id, -1); len(frames) != 0 {
		t.Errorf("the request whose store was delayed past Q sent %d frames", len(frames))
	}
}

// A request whose reply mapping expires before its answer, under a response threshold R the test
// shortens to 3 seconds, still has its answer published on the reply subject it was stored with,
// and on no other subject: from the moment the run holds its answer, the replica publishes on no
// subject but that one, JetStream's API, whose subjects no subscriber receives, and the ping of its
// rate slots' shares with the answers to it (slotPing). The session receives nothing, neither an
// answer nor a message on its live subject, since its mailbox holds no copy to frame.
func TestAnAnswerAfterItsReplyMappingExpiredGoesOnlyToItsStoredReplySubject(t *testing.T) {
	const threshold = 3 * time.Second
	r := newRig(t, rigConfig{responseThreshold: threshold})
	id := newRequestID()
	var mu sync.Mutex
	var reply string
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Answering: func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
		if request.Request.RequestID != id {
			return
		}
		mu.Lock()
		reply = request.ReplySubject
		mu.Unlock()
		hold := time.NewTimer(threshold + time.Second)
		defer hold.Stop()
		select {
		case <-hold.C:
		case <-ctx.Done():
		}
	}}, responseThreshold: threshold})
	c := r.client(1, newContext())
	c.send(own(id, 0))
	stored := testwait.Until(t, "the run to reach its answer", func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		return reply, reply != ""
	})
	held, heldPinned := len(a.subjects(t)), len(a.pinnedSubjects(t))
	r.idle(c.ctx)
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the acknowledged expired-mapping run: %v", err)
	}
	if n := a.count(t, stored); n != 1 {
		t.Fatalf("the acknowledged expired-mapping run published %d answers on %s, want 1", n, stored)
	}
	testwait.Span(t, time.Second, "an answer the session's expired mapping still delivered would reach it within this span; nothing marks one that does not come")
	if log := c.log.all(); len(log) != 0 {
		t.Errorf("the session received %d messages after its reply mapping expired, the first on %s, want none", len(log), log[0].msg.Subject)
	}
	for _, subject := range slices.Concat(a.subjects(t)[held:], a.pinnedSubjects(t)[heldPinned:]) {
		if subject != stored && !strings.HasPrefix(subject, "$JS.") && !slotPing(subject) {
			t.Errorf("once the run held its answer, the replica published on %s, which is neither the request's stored reply subject %s nor a JetStream API subject", subject, stored)
		}
	}
	for _, subject := range a.subjects(t) {
		if (strings.HasPrefix(subject, "_R_.") || strings.HasPrefix(subject, "_INBOX")) && subject != stored && !slotPing(subject) {
			t.Errorf("the replica published on the reply subject %s, not the request's stored %s", subject, stored)
		}
	}
}

// slotPing reports whether subject is the ping a replica sends every 30 seconds to count the
// replicas sharing the rate slots, or a replica's answer to it, which goes to an inbox under the
// catch-up identity's reply prefix: no answer to a session's request is published there.
func slotPing(subject string) bool {
	return subject == "$SRV.PING."+catchup.ServiceName || strings.HasPrefix(subject, testnats.CatchupReplyPrefix+".")
}

const shortAnswerMinute = topology.CatchupRequestsAckWait + time.Second

// A run whose answer the test holds for more than its answer minute after its reads end gives the
// answer up: the service publishes nothing for the request after the minute, and acknowledges it.
// The minute is the test's own (SetAnswerMinute), longer than the durable's AckWait as R1's one
// minute is, so the run's in-progress acknowledgements still keep the request from a second run.
func TestAnAnswerHeldPastTheAnswerMinuteIsGivenUp(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigConfig{})
	id := newRequestID()
	var mu sync.Mutex
	var reply string
	held := make(chan struct{})
	// The hold outlasts the answer's own minute, whose end the hook's context carries, and ends
	// with the test, before the service's stop.
	ended := make(chan struct{})
	a := r.start("a", 0, replicaConfig{configure: func(c *catchup.Config) { catchup.SetAnswerMinute(c, shortAnswerMinute) }, hooks: catchup.Hooks{Answering: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
		if request.Request.RequestID != id {
			return
		}
		mu.Lock()
		reply = request.ReplySubject
		mu.Unlock()
		hold := time.NewTimer(shortAnswerMinute + 2*time.Second)
		defer hold.Stop()
		select {
		case <-hold.C:
		case <-ended:
		}
		close(held)
	}}})
	t.Cleanup(func() { close(ended) })
	c := r.client(1, newContext())
	c.send(own(id, 0))
	testwait.Receive(t, "the held answer's minute to pass", held)
	testwait.Until(t, "the request to leave the queue", func() (uint64, bool) {
		info := r.requests()
		return info.State.Msgs, info.State.Msgs == 0 && info.State.LastSeq > 0
	})
	mu.Lock()
	stored := reply
	mu.Unlock()
	if n := a.count(t, stored); n != 0 {
		t.Errorf("the replica published %d answers on %s after holding it past the minute, want none", n, stored)
	}
	if answers := c.answersOf(id); len(answers) != 0 {
		t.Errorf("the client received %d answers to the given-up request", len(answers))
	}
}

// A replica cut off from NATS after it publishes an answer and before it acknowledges the request
// leaves the client one result for the attempt, the answer it published; the other replica runs the
// request again and acknowledges it.
func TestAReplicaStoppedBetweenItsAnswerAndItsAcknowledgementLeavesTheClientOneResult(t *testing.T) {
	r := newRig(t, rigConfig{})
	ctx := r.ownContext()
	copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	id := newRequestID()
	var mu sync.Mutex
	replicas := map[string]*replica{}
	stopped := ""
	reruns := map[string]string{}
	cutAnswer := make(chan struct {
		replica string
		reply   string
	}, 1)
	hooks := func(name string) catchup.Hooks {
		return catchup.Hooks{Answered: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
			if request.Request.RequestID != id {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if stopped == "" {
				stopped = name
				replicas[name].proxy.Cut()
				cutAnswer <- struct {
					replica string
					reply   string
				}{name, request.ReplySubject}
				return
			}
			reruns[name] = request.ReplySubject
		}}
	}
	for i, name := range []string{"a", "b"} {
		p := r.start(name, i, replicaConfig{hooks: hooks(name)})
		mu.Lock()
		replicas[name] = p
		mu.Unlock()
	}
	c := r.client(2, ctx)
	c.send(own(id, 0))
	cut := testwait.Receive(t, "the replica to stop at the answer/acknowledgement boundary", cutAnswer)
	if n := replicas[cut.replica].count(t, cut.reply); n != 1 {
		t.Fatalf("the stopped replica published %d answers before acknowledging on %s, want 1", n, cut.reply)
	}
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the request whose replica stopped before its acknowledgement", id, answer)
	if result.LastFrameSeq != copied {
		t.Errorf("the answer names the last frame %d, want %d", result.LastFrameSeq, copied)
	}
	rerun := testwait.Until(t, "the other replica to run the request again", func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		for name := range reruns {
			return name, name != stopped
		}
		return "", false
	})
	testwait.Until(t, "the request to leave the queue", func() (uint64, bool) {
		info := r.requests()
		return info.State.Msgs, info.State.Msgs == 0
	})
	if answers := c.answersOf(id); len(answers) != 1 {
		t.Errorf("the client received %d answers for the attempt, want the one it took", len(answers))
	}
	mu.Lock()
	reply := reruns[rerun]
	mu.Unlock()
	if n := replicas[rerun].count(t, reply); n != 1 {
		t.Errorf("the replica that ran the request again published %d answers on %s, want 1", n, reply)
	}
}

// A run that publishes one frame and is then cut off from NATS, so that the server delivers the
// request to the second replica, makes two chains of one request interleave on the live subject.
// The client, which follows the library's rule, ends the attempt at the chain's break, takes no
// later answer for it, and asks again from its durable cursor under a new request id; that attempt
// completes with every copy handled once and none lost.
func TestInterleavedChainsEndTheAttemptAndTheNextHandlesEachCopyOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	ctx := r.ownContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	var mu sync.Mutex
	replicas := map[string]*replica{}
	var c *client
	cut := ""
	hooks := func(name string) catchup.Hooks {
		return catchup.Hooks{Framed: func(ctx context.Context, _ listenerwire.CatchupQueuedRequest, _ uint64) {
			mu.Lock()
			first := cut == ""
			if first {
				cut = name
			}
			watching := c
			mu.Unlock()
			if !first {
				return
			}
			// The first frame reaches the client before the replica that sent it is cut off.
			for {
				log, changed := watching.log.read()
				if slices.ContainsFunc(log, delivery.isFrame) {
					break
				}
				select {
				case <-changed:
				case <-ctx.Done():
					return
				}
			}
			mu.Lock()
			defer mu.Unlock()
			replicas[name].proxy.Cut()
		}}
	}
	for i, name := range []string{"a", "b"} {
		p := r.start(name, i, replicaConfig{hooks: hooks(name)})
		mu.Lock()
		replicas[name] = p
		mu.Unlock()
	}
	watching := r.client(2, ctx)
	mu.Lock()
	c = watching
	mu.Unlock()
	got := watching.catchUp(0)
	if !slices.Equal(got.handled, copies) {
		t.Errorf("the client handled %v, want each copy once, %v", got.handled, copies)
	}
	if len(got.attempts) < 2 {
		t.Fatalf("the catch-up completed in %d attempt, want the first to end at the chain's break", len(got.attempts))
	}
	seen := map[uint64]int{}
	for _, f := range watching.framesOf(got.attempts[0], -1) {
		seen[f.frame.Sequence]++
	}
	if seen[copies[0]] < 2 {
		t.Errorf("the first attempt's frames are of the copies %v, want two chains that each sent the first copy", seen)
	}
}

// The service refuses to start under a queue durable whose AckWait is 11 seconds, naming the
// durable and its AckWait, and refuses a response threshold R equal to Q + 2S + D + 1 minute,
// naming R's setting, both when it reads its settings and when it is given them; the defaults
// start.
func TestStartRefusesAnAckWaitOf11SecondsAndAThresholdAtTheQueueBoundsSum(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == topology.CatchupRequestsStream {
			store.Consumers[0].Config.AckWait = 11 * time.Second
		}
		catchuptest.Create(t, cluster, store)
	}
	err := catchuptest.New(t, cluster).Start(testnats.Context(t))
	if err == nil || !strings.Contains(err.Error(), topology.CatchupRequestsDurable) || !strings.Contains(err.Error(), "AckWait 11s") {
		t.Errorf("the start under a durable whose AckWait is 11s returned %v, want a refusal naming the durable %s and its AckWait", err, topology.CatchupRequestsDurable)
	}

	atSum := (5*time.Minute + 2*contracts.ClockSkewBound + 5*time.Minute + time.Minute).String()
	_, err = catchup.ReadSettings(catchuptest.Environ(t, cluster, catchup.ResponseThresholdSetting+"="+atSum))
	if err == nil || !strings.Contains(err.Error(), catchup.ResponseThresholdSetting) {
		t.Errorf("reading R %s, the default Q + 2S + D + 1 minute, returned %v, want a refusal naming %s", atSum, err, catchup.ResponseThresholdSetting)
	}
	values, err := catchup.ReadSettings(catchuptest.Environ(t, cluster))
	if err != nil {
		t.Fatalf("read the default settings: %v", err)
	}
	values.ResponseThreshold = values.MaxQueueAge + 2*contracts.ClockSkewBound + values.ReadBound + time.Minute
	if _, err := catchup.New(catchup.Config{Settings: values, HubGate: catchuptest.HubGate(t)}); err == nil || !strings.Contains(err.Error(), catchup.ResponseThresholdSetting) {
		t.Errorf("making the service with R at Q + 2S + D + 1 minute returned %v, want a refusal naming %s", err, catchup.ResponseThresholdSetting)
	}

	operator, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	declared := topology.CatchupRequestsFixedSettings(2).Consumers[0].Config
	if _, err := operator.UpdateConsumer(topology.CatchupRequestsStream, &declared, natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("give the durable its declared AckWait: %v", err)
	}
	service := catchuptest.Start(t, cluster)
	if health := service.Health(); health.Status != listenerwire.HealthHealthy {
		t.Errorf("the service under the default settings and the declared durable reports %+v, want healthy", health)
	}
}

// A run longer than the durable's AckWait keeps its request in progress, so no second replica,
// though it has free readers, is offered it: the request starts once, and is answered.
//
// This row counts deliveries, which is its claim (docs/testing/a-test-asserts-no-count-of-work-a-
// broker-may-repeat.md). Its window is the durable's 10-second AckWait; the run sends its first
// in-progress acknowledgement a third of that, about 3.3 seconds, after it starts, and the server
// starts the window again at each, so a report would have to come more than 6.7 seconds late for
// the server to deliver the request again.
func TestARunLongerThanAckWaitReachesNoSecondReplica(t *testing.T) {
	r := newRig(t, rigConfig{})
	id := newRequestID()
	runs := newHeldRuns(heldOnly([]string{id}))
	for i, name := range []string{"a", "b"} {
		r.start(name, i, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook(name)}})
	}
	r.queue(rigSession, newContext(), own(id, 0))
	runs.waitUntil(t, "the request to start", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"]+holding["b"] == 1
	})
	testwait.Span(t, 13*time.Second, "the run must outlast the durable's 10s AckWait for a second replica to be offered it: its length is the claim")
	runs.releaseRun(id)
	resultOf(t, "the long run", id, r.queuedAnswerOf(id))
	_, _, started := runs.state()
	starts := 0
	for _, ids := range started {
		for _, started := range ids {
			if started == id {
				starts++
			}
		}
	}
	if starts != 1 {
		t.Errorf("the run longer than AckWait started %d times (%v), want once", starts, started)
	}
}

// A replica whose 32 readers are all busy pulls no request while one waits in the stream: the
// durable holds 32 requests unacknowledged and the 33rd waiting, with no pull of the replica's
// outstanding. Once a reader ends, the replica pulls the waiting request and runs it.
func TestABusyReplicaPullsNoRequestUntilAReaderEnds(t *testing.T) {
	r := newRig(t, rigConfig{})
	runs := newHeldRuns(nil)
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	ids := r.fillers(readerLimit + 1)
	runs.waitUntil(t, "every reader to be busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] >= readerLimit
	})
	testwait.Span(t, 2*time.Second, "a replica that pulled with no free reader would have taken the waiting request by now; no event marks a pull that does not happen")
	info := r.durable()
	if info.NumAckPending != readerLimit || info.NumPending != 1 || info.NumWaiting != 0 {
		t.Fatalf("with every reader busy the durable holds %d unacknowledged, %d waiting and %d pulls, want %d, 1 and none", info.NumAckPending, info.NumPending, info.NumWaiting, readerLimit)
	}
	_, _, started := runs.state()
	var waiting string
	for _, id := range ids {
		if !slices.Contains(started["a"], id) {
			waiting = id
		}
	}
	runs.releaseRun(started["a"][0])
	runs.waitUntil(t, "the replica to run the waiting request once a reader ends", func(_, _ map[string]int, started map[string][]string) bool {
		return slices.Contains(started["a"], waiting)
	})
	runs.releaseAll()
	for _, id := range ids {
		resultOf(t, "a queued request", id, r.queuedAnswerOf(id))
	}
}

// A queue in which each of a client's requests waits longer than the durable's 10-second AckWait,
// behind 32 busy readers, while the client waits for each answer: each request runs once a reader
// frees, and the client's durable cursor advances through every request.
func TestAQueuedClientAdvancesThroughEveryRequestWaitingLongerThanAckWait(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigConfig{})
	ctx := r.ownContext()
	runs := newHeldRuns(func(request listenerwire.CatchupQueuedRequest) bool { return request.ContextID != ctx })
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	filler := func() string {
		id := newRequestID()
		r.queue(rigSession, newContext(), own(id, 0))
		return id
	}
	var fillers []string
	for range readerLimit {
		fillers = append(fillers, filler())
	}
	runs.waitUntil(t, "every reader to be busy", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["a"] == readerLimit
	})
	c := r.client(1, ctx)
	cursor := uint64(0)
	for round := range 2 {
		// The previous round's request has left the context's subject before the next is sent.
		r.idle(ctx)
		copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
		id := newRequestID()
		sent := time.Now()
		c.send(own(id, cursor))
		testwait.Until(t, "the request to be stored", func() (uint64, bool) {
			msgs := r.requests().State.Msgs
			return msgs, msgs == readerLimit+1
		})
		// The next filler waits behind the request, to take the reader the request frees.
		fillers = append(fillers, filler())
		testwait.Span(t, topology.CatchupRequestsAckWait+time.Second, "the request must wait in the queue longer than the durable's AckWait: its wait is the claim")
		runs.releaseRun(fillers[round])
		answer, _ := c.answerOf(id)
		result := resultOf(t, "a request that waited longer than AckWait", id, answer)
		if waited := time.Since(sent); waited <= topology.CatchupRequestsAckWait {
			t.Errorf("round %d's request was answered %s after it was sent, want after more than the durable's AckWait %s", round, waited, topology.CatchupRequestsAckWait)
		}
		if result.LastFrameSeq != copied {
			t.Fatalf("round %d's answer names the last frame %d, want the copy %d", round, result.LastFrameSeq, copied)
		}
		frames := c.framesOf(id, -1)
		if len(frames) != 1 || frames[0].frame.Sequence != copied || frames[0].frame.LastSequence != cursor {
			t.Fatalf("round %d's frames are %v, want the copy %d after the cursor %d", round, frames, copied, cursor)
		}
		cursor = copied
	}
	runs.releaseAll()
}

func TestTwoSessionsSendingOneRequestIdAreEachServedFromTheirOwnMailbox(t *testing.T) {
	const otherSession = "ses_takes_another_requests_id"
	r := newRig(t, rigConfig{sessions: []string{otherSession}})
	id := newRequestID()
	runs := newHeldRuns(heldOnly([]string{id}))
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Started: runs.startedHook("a")}})
	otherContext, _ := r.registerContext(otherSession)
	first, second := r.ownContext(), r.ownContext()
	type sender struct {
		sid, ctx string
		c        *client
		copied   uint64
	}
	senders := []*sender{{sid: otherSession, ctx: otherContext}, {sid: rigSession, ctx: first}, {sid: rigSession, ctx: second}}
	stream, err := r.js.Stream(testnats.Context(t), topology.CatchupRequestsStream)
	if err != nil {
		t.Fatalf("read %s: %v", topology.CatchupRequestsStream, err)
	}
	for _, s := range senders {
		s.c = r.clientOf(1, s.sid, s.ctx)
		s.copied = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: s.sid, ContextID: s.ctx})
		before := r.requests().State.LastSeq
		s.c.send(own(id, 0))
		seq := testwait.Until(t, "the request of "+s.sid+"."+s.ctx+" to be stored or answered", func() (uint64, bool) {
			if len(s.c.answersOf(id)) != 0 {
				return 0, true
			}
			last := r.requests().State.LastSeq
			return last, last > before
		})
		if seq == 0 {
			t.Fatalf("the request of %s.%s under the shared id was answered %+v before its run, want it stored beside the others", s.sid, s.ctx, s.c.answersOf(id))
		}
		msg, err := stream.GetMsg(testnats.Context(t), seq)
		if err != nil {
			t.Fatalf("read the stored request at %d of %s: %v", seq, topology.CatchupRequestsStream, err)
		}
		subject, msgID := topology.CatchupRequestsSubjectPrefix+s.sid+"."+s.ctx, s.sid+"."+s.ctx+"."+id
		if got := msg.Header.Get(native.HeaderNatsMsgID); msg.Subject != subject || got != msgID {
			t.Errorf("the request of %s.%s was stored on %s under the Nats-Msg-Id %q, want %s under %q", s.sid, s.ctx, msg.Subject, got, subject, msgID)
		}
	}
	runs.releaseAll()
	for _, s := range senders {
		answer, at := s.c.answerOf(id)
		if result := resultOf(t, "the request of "+s.sid+"."+s.ctx+" under the shared id", id, answer); result.LastFrameSeq != s.copied {
			t.Fatalf("the request of %s.%s ended at %d, want its copy at %d", s.sid, s.ctx, result.LastFrameSeq, s.copied)
		}
		frames := s.c.framesOf(id, at)
		if len(frames) == 0 {
			t.Fatalf("the request of %s.%s was answered with no frame, want its copy at %d", s.sid, s.ctx, s.copied)
		}
		for _, d := range frames {
			if d.frame.MailboxSession != s.sid || d.frame.MailboxContext != s.ctx || d.frame.Sequence != s.copied {
				t.Fatalf("the request of %s.%s received another mailbox's frame: %+v", s.sid, s.ctx, d.frame)
			}
		}
	}
}

// A stop of serving that takes its turn only once the replica serves again keeps the queue's and
// the owner retirements' consumptions, which the next serving's start found running: the stop is
// held before its turn while the gate closes and opens again, the start then ends with both
// running, and the stop that runs after it leaves both running, so the replica still takes a
// catch-up request from the queue and answers it.
func TestALateStopOfServingKeepsTheConsumptionsTheNextServingTook(t *testing.T) {
	r := newRig(t, rigConfig{})
	var armed, watching atomic.Bool
	dropping, release := make(chan struct{}, 1), make(chan struct{})
	settled := make(chan bool, 4)
	var startup atomic.Int32
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		WorkDropping: func(ctx context.Context) {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			dropping <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
		WorkSettled: func(_ context.Context, running bool) {
			if watching.Load() {
				settled <- running
			} else {
				startup.Add(1)
			}
		},
	}})
	testwait.Until(t, "both starts of the consumptions as the replica comes up, its own and its registration's, to settle", func() (int32, bool) {
		n := startup.Load()
		return n, n >= 2
	})
	watching.Store(true)
	armed.Store(true)
	catchup.SetReplyPrefixForTest(a.service, false)
	testwait.Receive(t, "the stop of serving before its turn", dropping)
	catchup.SetReplyPrefixForTest(a.service, true)
	if !testwait.Receive(t, "the next serving's start of the consumptions", settled) {
		t.Fatal("the next serving's start ended with a consumption stopped")
	}
	close(release)
	if !testwait.Receive(t, "the late stop's turn", settled) {
		t.Fatal("the stop that took its turn once the replica served again stopped its consumptions")
	}
	watching.Store(false)
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
	cid := r.ownContext()
	tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, _ := c.answerOf(id)
	if result := resultOf(t, "the request after the late stop", id, answer); result.LastFrameSeq != tail {
		t.Errorf("the request after the late stop was answered %s, want its copy %d", encoded(answer), tail)
	}
}
