package cistore

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storedAsk is head's read request as the bucket's stream leader holds it, and false where it
// holds none.
func storedAsk(t *testing.T, s *Store, head cievidence.Head) (cievidence.ReadRequest, uint64, bool) {
	t.Helper()
	revision, asked := askedAt(t, s, head)
	if !asked {
		return cievidence.ReadRequest{}, revision, false
	}
	entry, err := s.kv().GetFromLeader(testwait.Context(t), cievidence.AskKey(head))
	if err != nil {
		t.Fatalf("read the read request of %s: %v", head, err)
	}
	var request cievidence.ReadRequest
	if err := json.Unmarshal(entry.Value(), &request); err != nil {
		t.Fatalf("decode the read request of %s: %v", head, err)
	}
	return request, entry.Revision(), true
}

// A read request the fold writes holds the evidence sequence it stands at (seq). A renewal never
// lowers it: one delayed past a newer renewal writes nothing, while a renewal at the same or a
// later sequence writes the request again. A source write's renewal leaves a reader's request,
// which holds no sequence, as the reader wrote it; an answer's renewal writes over it, since that
// answer's delete would otherwise take the reader's request with the cause the answer left.
func TestARenewalNeverLowersTheRequestsSequence(t *testing.T) {
	s, _, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	head := evidenceHead(o)
	ctx := testwait.Context(t)
	for _, step := range []struct {
		seq  uint64
		want uint64
	}{{12, 12}, {10, 12}, {12, 12}, {13, 13}} {
		_, before, _ := storedAsk(t, s, head)
		if err := s.renewAsk(ctx, head, askGuarded, step.seq, false); err != nil {
			t.Fatal(err)
		}
		request, revision, ok := storedAsk(t, s, head)
		if !ok || request.Seq != step.want {
			t.Fatalf("a renewal at %d left the request %+v (held %t), want it at %d", step.seq, request, ok, step.want)
		}
		if lowered := step.seq < step.want; lowered != (revision == before) {
			t.Fatalf("a renewal at %d moved the request from revision %d to %d; a renewal that would lower it writes nothing, any other writes", step.seq, before, revision)
		}
	}

	reader := cievidence.Head{Owner: head.Owner, Repo: head.Repo, SHA: "0123456789abcdef0123456789abcdef01234567"}
	if put, err := kvask.Ask(ctx, s.kv().WatchHandle(), cievidence.ReadRequest{Head: reader, Reason: "backfill", AskedAt: evidenceReadTime()}); err != nil || !put {
		t.Fatalf("a reader's ask put %t, %v", put, err)
	}
	asked, at, _ := storedAsk(t, s, reader)
	if err := s.renewAsk(ctx, reader, askGuarded, 5, false); err != nil {
		t.Fatal(err)
	}
	if kept, revision, _ := storedAsk(t, s, reader); kept != asked || revision != at {
		t.Fatalf("a source write's renewal moved the reader's request %+v at %d to %+v at %d, want it as the reader wrote it", asked, at, kept, revision)
	}
	if err := s.renewAsk(ctx, reader, askGuarded, 6, true); err != nil {
		t.Fatal(err)
	}
	if renewed, _, _ := storedAsk(t, s, reader); renewed.Seq != 6 || renewed.Reason != askGuarded {
		t.Fatalf("an answer's renewal left the reader's request as %+v, want it written over at 6", renewed)
	}
}

// listedAskOf is head's one read request of the contract as Dispatch lists it (Writer.Asks),
// failing t unless the listing holds that one alone.
func listedAskOf(t *testing.T, w *Writer, head cievidence.Head) AskedRead {
	t.Helper()
	asks, err := w.Asks(t.Context())
	if err != nil || len(asks) != 1 || asks[0].Head != head {
		t.Fatalf("Dispatch's listing of the read requests is %+v (%v), want %s's alone", asks, err, head)
	}
	return asks[0]
}

// answerAt records a whole read answer of o's head at boundary, returning the run as o gives it.
func answerAt(t *testing.T, w *Writer, o contracts.CIObservation, boundary uint64) uint64 {
	t.Helper()
	answered, _, err := w.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: evidenceHead(o),
		Read: cievidence.ReadPoint{Boundary: boundary, ReadAt: evidenceReadTime()}, CheckRuns: []cievidence.CheckRun{evidenceRun(o)}})
	if err != nil {
		t.Fatal(err)
	}
	return answered
}

// Dispatch's answer of a request deletes the head's request where the answer's boundary B, the
// evidence sequence read before the read, is at or above the request's seq: the listed one, and
// one a redelivery put again during the read for no new change. A request a change committed
// during the read put again holds a seq past B and stays, whether the answer renewed it at its own
// sequence or not; so does one that replaced a covered request between Dispatch's read of it and
// its delete. A reader's request, with no seq, goes only at its listed revision.
func TestDoneAskingDeletesOnlyARequestItsAnswersBoundaryCovers(t *testing.T) {
	t.Run("a redelivery renews the request during the read", func(t *testing.T) {
		s, w, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		head := evidenceHead(o)
		observeEvidence(t, s, o)
		listed := listedAskOf(t, w, head)
		boundary := boundaryOf(t, w, head)
		observeEvidence(t, s, o)
		if renewed, _ := askedAt(t, s, head); renewed <= listed.Revision {
			t.Fatalf("the redelivery left the request at %d, want it put again past the listed %d", renewed, listed.Revision)
		}
		answerAt(t, w, o, boundary)
		if err := w.DoneAsking(t.Context(), listed, boundary); err != nil {
			t.Fatal(err)
		}
		noAsks(t, w)
	})

	t.Run("a change committed during the read keeps its request", func(t *testing.T) {
		s, w, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		head := evidenceHead(o)
		observeEvidence(t, s, o)
		listed := listedAskOf(t, w, head)
		boundary := boundaryOf(t, w, head)
		observeEvidence(t, s, queuedAfter(o))
		put, _, _ := storedAsk(t, s, head)
		answered := answerAt(t, w, o, boundary)
		if put.Seq <= boundary || put.Seq >= answered {
			t.Fatalf("the change during the read put the request at seq %d, want it between the boundary %d and the answer's %d", put.Seq, boundary, answered)
		}
		if err := w.DoneAsking(t.Context(), listed, boundary); err != nil {
			t.Fatal(err)
		}
		if request, _, ok := storedAsk(t, s, head); !ok || request.Seq != put.Seq {
			t.Fatalf("the request after the answer is %+v (held %t), want the one the change put at %d", request, ok, put.Seq)
		}
	})

	t.Run("a cause newer than the boundary renews the request at the answer", func(t *testing.T) {
		s, w, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		head := evidenceHead(o)
		observeEvidence(t, s, o)
		listed := listedAskOf(t, w, head)
		boundary := boundaryOf(t, w, head)
		differing := o
		differing.Conclusion = "failure"
		observeEvidence(t, s, differing)
		answered := answerAt(t, w, o, boundary)
		if err := w.DoneAsking(t.Context(), listed, boundary); err != nil {
			t.Fatal(err)
		}
		if request, _, ok := storedAsk(t, s, head); !ok || request.Seq != answered {
			t.Fatalf("the request after the answer is %+v (held %t), want it renewed at the answer's %d", request, ok, answered)
		}
	})

	t.Run("a covered request replaced past the boundary before the delete stays", func(t *testing.T) {
		s, w, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		head := evidenceHead(o)
		observeEvidence(t, s, o)
		listed := listedAskOf(t, w, head)
		covered, err := s.kv().NewestFromLeader(testwait.Context(t), cievidence.AskKey(head))
		if err != nil || covered.Revision() != listed.Revision {
			t.Fatalf("read the listed request: %v, %v", covered, err)
		}
		boundary := boundaryOf(t, w, head)
		observeEvidence(t, s, o)
		observeEvidence(t, s, queuedAfter(o))
		put, _, _ := storedAsk(t, s, head)
		answerAt(t, w, o, boundary)
		// Dispatch's read after its listed delete is refused answers the covered request, which the
		// change's request has replaced by the time its delete is sent.
		ask := wrapAsks(t, w.store, head, nil)
		ask.next(nil, nil, nil, covered)
		if err := w.DoneAsking(t.Context(), listed, boundary); err != nil {
			t.Fatal(err)
		}
		if request, _, ok := storedAsk(t, s, head); !ok || request.Seq != put.Seq || put.Seq <= boundary {
			t.Fatalf("the request after the answer is %+v (held %t), want the one the change put at %d past the boundary %d", request, ok, put.Seq, boundary)
		}
	})

	t.Run("a reader's request put again stays", func(t *testing.T) {
		s, w, _ := evidenceRig(t)
		head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: "0123456789abcdef0123456789abcdef01234567"}
		ask := func() {
			if err := s.kv().WatchHandle().Delete(t.Context(), cievidence.AskKey(head)); err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
				t.Fatal(err)
			}
			if put, err := kvask.Ask(t.Context(), s.kv().WatchHandle(), cievidence.ReadRequest{Head: head, Reason: "backfill", AskedAt: evidenceReadTime()}); err != nil || !put {
				t.Fatalf("a reader's ask put %t, %v", put, err)
			}
		}
		ask()
		listed := listedAskOf(t, w, head)
		ask()
		if err := w.DoneAsking(t.Context(), listed, 1<<40); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := storedAsk(t, s, head); !ok {
			t.Fatal("the answer deleted the reader's request put again after its listing")
		}
	})
}
