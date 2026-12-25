//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// staleTail answers a replica's reads of ENVOY_MAILBOXES' state, while stale, with the state the
// leader answered when keep was called, as a server whose copy of the stream stopped there does.
type staleTail struct {
	mu            sync.Mutex
	newest, older bus.StreamStatus
	stale         bool
}

// status is the replica's Hooks.StreamStatus.
func (s *staleTail) status(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
	if stream != native.MailboxStream {
		return status, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stale {
		return s.older, nil
	}
	s.newest = status
	return status, nil
}

// keep keeps the state the leader answered last as the older one, and answers its last sequence.
func (s *staleTail) keep() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.older = s.newest
	return s.older.LastSequence
}

func (s *staleTail) answer(stale bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stale = stale
}

// The captured tail answered from an older state of the stream (case 29, row Q5), for an own-mailbox
// read and for a merged one: the read serves the copies up to that tail, passes over the copy stored
// past it, and its answer names that lower tail, so nothing the library counts as read is missing.
// The older tail is another session's copy, above every copy of the context the older state holds.
// Once the leader answers, the read from the first answer's cursor serves the copy past the older
// tail, and names the current one.
func TestAReadWhoseCapturedTailIsOlderNamesThatTailAndLosesNoCopy(t *testing.T) {
	stale := &staleTail{}
	v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{StreamStatus: stale.status}})
	want := []uint64{v.own(), v.own()}
	v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_catchup_another", ContextID: newContext()})
	if tail := v.c.tail().TailSeq; tail <= want[1] {
		t.Fatalf("the tail check before the older state is kept names the tail %d, want the other session's copy past %d", tail, want[1])
	}
	older := stale.keep()
	past := v.own()
	for _, read := range []struct {
		what    string
		request func(id string, from uint64) listenerwire.CatchupCatchupRequest
		// next is the cursor the library reads from after result.
		next func(result listenerwire.CatchupFramesResult) uint64
	}{
		{"an own-mailbox read", own, func(result listenerwire.CatchupFramesResult) uint64 { return result.LastFrameSeq }},
		{"a merged read", func(id string, from uint64) listenerwire.CatchupCatchupRequest { return merged(id, v.identity, from) },
			func(result listenerwire.CatchupFramesResult) uint64 { return result.TailSeq }},
	} {
		send := func(what string, from, tail uint64, want ...uint64) listenerwire.CatchupFramesResult {
			t.Helper()
			id := newRequestID()
			v.r.idle(v.n)
			v.c.send(read.request(id, from))
			answer, at := v.c.answerOf(id)
			result := resultOf(t, what, id, answer)
			var served []uint64
			for _, d := range v.c.framesOf(id, at) {
				served = append(served, d.frame.Sequence)
			}
			if result.TailSeq != tail {
				t.Errorf("%s names the tail %d, want %d", what, result.TailSeq, tail)
			}
			if !slices.Equal(served, want) || result.BoundEnded || result.LastFrameSeq != want[len(want)-1] {
				t.Errorf("%s served %v, bound ended %v, last frame %d, want %v to its tail", what, served, result.BoundEnded, result.LastFrameSeq, want)
			}
			return result
		}
		stale.answer(true)
		result := send(read.what+" whose tail read answers an older state", 0, older, want...)
		stale.answer(false)
		send(read.what+" once the leader answers", read.next(result), past, past)
	}
}
