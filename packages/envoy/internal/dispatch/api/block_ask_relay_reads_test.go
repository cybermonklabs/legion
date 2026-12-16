package api

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// liveFrameSlack is how much longer than the relay's own bound on a document read
// (liveDocumentReadTimeout) a live frame's encode may take before the test calls it unbounded:
// the encode also reads the ask's document stamp from the database before it reads the document.
const liveFrameSlack = 10 * time.Second

// heldDocumentReads is a document service whose read of the blocks of asks in the document held
// (AskRenderings) answers only once the read's context ends, as a read of a failed room waits for
// the room's eviction and a cold read for its fold, and then answers that context's error, as the
// service does. It keeps what each such read saw of its context. Every other read is the
// service's own.
type heldDocumentReads struct {
	docs.API
	held string
	mu   sync.Mutex
	seen []heldDocumentRead
}

// heldDocumentRead is what one held read saw of its context: when the read began, its deadline,
// where bounded says it has one, and whether it carries the mark docs.WithoutRecoveryWait sets.
type heldDocumentRead struct {
	began          time.Time
	deadline       time.Time
	bounded        bool
	noRecoveryWait bool
}

func (d *heldDocumentReads) AskRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string]docs.AskBlockRendering, error) {
	if artifactID != d.held {
		return d.API.AskRenderings(ctx, artifactID, blockIDs)
	}
	deadline, bounded := ctx.Deadline()
	read := heldDocumentRead{began: time.Now(), deadline: deadline, bounded: bounded, noRecoveryWait: !docs.WaitsForRoomRecovery(ctx)}
	d.mu.Lock()
	d.seen = append(d.seen, read)
	d.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}

// reads is every held read so far.
func (d *heldDocumentReads) reads() []heldDocumentRead {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]heldDocumentRead(nil), d.seen...)
}

// liveEventTrees is the reader of one live event alone: a page of one (liveEventPage).
func (s *server) liveEventTrees(ctx context.Context) *displayTreeReader {
	return s.liveEventPage(ctx).trees()
}

// A live frame's read of a block ask's document - the relay's and a subscription's replay's, each
// of which encodes one event at a time on a context with no deadline - waits for that document no
// longer than the relay's own bound (liveDocumentReadTimeout), and waits for no failed room's
// recovery (docs.WithoutRecoveryWait), so one slow document holds no subscriber's frames for a cold
// fold's minute or a failed room's eviction. A read that ends at that bound draws the event's
// question as its row's flat text and marks the reader degraded, and fails no frame, since the
// frame's own context has not ended (drawsFromRows). A later event of the same page on that
// document - here the same event again - does not read it, and draws its row's flat text at once,
// degraded too: the page waits for the document one bound, not one for each of its events. On the
// ordinary build, whose document's stamp reads no math, no frame reads the document, and each
// draws the same flat text, not degraded.
func TestALiveFramesDocumentReadEndsAtTheRelaysOwnBound(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy, and the test
	// holds a live frame's encode to a wall-clock bound.
	eachBuild(t, func(t *testing.T, creating bool) {
		question := "Ship $x^2$ now?"
		if creating {
			question = "Ship x^2 now?"
		}
		handler, database, served := blockAskServer(t)
		issue, askID := seedBlockAsk(t, handler, "A live read held", "ship",
			":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n- Yes\n- No\n:::\n", question)
		event := model.Event{Type: "ask.opened"}
		var payload json.RawMessage
		if err := database.Pool.QueryRow(t.Context(), `select id, payload from events where type = $1 and payload->>'id' = $2`,
			event.Type, askID).Scan(&event.ID, &payload); err != nil {
			t.Fatalf("read the block ask's %s event: %v", event.Type, err)
		}
		event.Payload = payload
		documents := &heldDocumentReads{API: served.deps.Docs, held: issue.PrimaryArtifactID}
		served.deps.Docs = documents

		ctx := t.Context()
		if _, bounded := ctx.Deadline(); bounded || !docs.WaitsForRoomRecovery(ctx) {
			t.Fatalf("the frame's own context has a deadline (%t) or waits for no room's recovery (%t), want neither, as the relay's", bounded, !docs.WaitsForRoomRecovery(ctx))
		}
		page := served.liveEventPage(ctx)
		// encode encodes the event through the page's next reader, which must return within bound,
		// and answers the reader.
		encode := func(what string, bound time.Duration) *displayTreeReader {
			t.Helper()
			reader := page.trees()
			type encoded struct {
				frame []byte
				err   error
			}
			done, finished := make(chan encoded, 1), make(chan struct{})
			go func() {
				defer close(finished)
				frame, err := encodeLiveEvent(event, reader)
				done <- encoded{frame, err}
			}()
			// The test's context ends before its cleanups run, and with it a held read nothing else ended.
			testcleanup.Add(t, func() { testwait.Receive(t, "the live frame's encode to return", finished) })
			got, returned := testwait.Within(done, bound)
			if !returned {
				t.Fatalf("%s had not returned %s after it began, with its document read held until its context ends", what, bound)
			}
			if got.err != nil {
				t.Fatalf("%s, whose document read ended at the relay's bound, failed: %v", what, got.err)
			}
			var frame struct {
				Trees map[string]json.RawMessage `json:"trees"`
			}
			if err := json.Unmarshal(got.frame, &frame); err != nil {
				t.Fatalf("decode %s %s: %v", what, got.frame, err)
			}
			requireFlatTree(t, what+"'s payload.question", frame.Trees["payload.question"], question)
			return reader
		}
		first := encode("the page's first frame", liveDocumentReadTimeout+liveFrameSlack)
		second := encode("the page's second frame on the same document", liveDocumentReadTimeout)

		reads := documents.reads()
		if !creating {
			if len(reads) != 0 || first.degradedAnswer() || second.degradedAnswer() {
				t.Fatalf("the ordinary build's frames read the document %d time(s) and are degraded: %t, %t, want no read and neither degraded",
					len(reads), first.degradedAnswer(), second.degradedAnswer())
			}
			return
		}
		if len(reads) != 1 {
			t.Fatalf("the page's two frames read the block ask's document %d time(s), want once", len(reads))
		}
		read := reads[0]
		if !read.bounded || read.deadline.Sub(read.began) > liveDocumentReadTimeout {
			t.Fatalf("the frame's document read began with a deadline %s after it (bounded: %t), want one at most the relay's %s",
				read.deadline.Sub(read.began), read.bounded, liveDocumentReadTimeout)
		}
		if !read.noRecoveryWait {
			t.Fatal("the frame's document read would wait for a failed room's recovery, want it marked docs.WithoutRecoveryWait")
		}
		if !first.degradedAnswer() || !second.degradedAnswer() {
			t.Fatalf("the page's frames drew their question from the row degraded: %t, %t, want both marked degraded",
				first.degradedAnswer(), second.degradedAnswer())
		}
	})
}
