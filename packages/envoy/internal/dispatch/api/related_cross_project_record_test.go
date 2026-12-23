package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// legStart is how far past the check's start its clock stands when the embedding answers and the
// cross-project leg starts, so a leg's time read from the check's start reads apart from one read
// from the leg's own start.
const legStart = 50 * time.Millisecond

// crossProjectLegCase is one case's corpus and the server its check runs on: the asking project as
// crossProjectAsker seeds it, another project whose one answered question the leg finds (offered),
// and an issue of the asking project, inserted with no write and so with no check of its own, that
// the check is recorded for (source). The seed writes run their checks on the handler's server and
// the wall clock. The case's check runs on srv, a direct server on the same database whose clock
// stands at checkStart until the case moves it, so no grace or deadline of the check ends on its own.
type crossProjectLegCase struct {
	database *store.Store
	embedder *crossProjectEmbedder
	srv      *server
	clock    *clocktest.Fake
	project  string
	source   string
	offered  string
}

func newCrossProjectLegCase(t *testing.T, project, other string) *crossProjectLegCase {
	t.Helper()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	crossProjectAsker(t, handler, database, embedder, project)
	createSuggestionProject(t, handler, other)
	owner := createSearchIssue(t, handler, other, "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)
	clock := clocktest.New(checkStart)
	srv := directServer(deps)
	srv.deps.Clock = clock
	return &crossProjectLegCase{
		database: database, embedder: embedder, srv: srv, clock: clock, project: project, offered: offered,
		source: seedRelatedTitles(t, database, project, []string{"Ledger close checklist"})[0],
	}
}

// check runs the case's check on a goroutine of its own, as a question's when question is set,
// recorded for the case's source issue, and answers the channel its answer comes on. The check runs
// past every route, so its context is given the viewer each of its transactions reads
// (snapshotViewerOf), held for no credential.
func (c *crossProjectLegCase) check(question bool) <-chan *displaymodel.Suggestions {
	input := crossProjectInput(c.project)
	input.question, input.record = question, true
	input.source = suggestionSource{kind: "issue", issueKey: c.source, actor: model.Actor{Kind: "user", ID: "alice"}}
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- c.srv.relatedCheck(withHeldViewer(context.Background(), everyProjectViewer), input)
	}()
	return answered
}

// startLeg runs the case's check as a question's and lets its embedding answer, and so its leg
// start, only once the check's clock stands legStart past the check's start.
func (c *crossProjectLegCase) startLeg(t *testing.T) <-chan *displaymodel.Suggestions {
	t.Helper()
	called, release := c.embedder.hold()
	testcleanup.Add(t, release)
	answered := c.check(true)
	testwait.Receive(t, "the check's call of the embedder", called)
	c.clock.Advance(legStart)
	release()
	return answered
}

// crossProjectLegGate stands in for the read of the case's cross-project leg
// (server.beforeCrossProjectRead), which the leg comes to once it holds its meaning-search slot:
// it tells the case the leg is there (reached), then holds the leg, whatever its context does,
// until the case answers it on answer: nil lets the read run on, an error is the read failing.
// The case's cleanup answers a leg the case left held.
type crossProjectLegGate struct {
	reached chan struct{}
	answer  chan error
}

func (c *crossProjectLegCase) gate(t *testing.T) *crossProjectLegGate {
	gate := &crossProjectLegGate{reached: make(chan struct{}, 1), answer: make(chan error, 1)}
	c.srv.beforeCrossProjectRead = func(context.Context) error {
		gate.reached <- struct{}{}
		return <-gate.answer
	}
	testcleanup.Add(t, func() {
		select {
		case gate.answer <- errors.New("the case ended with the leg held"):
		default:
		}
	})
	return gate
}

// crossProjectLegRecord is what a related_checks row holds of its check's cross-project leg.
type crossProjectLegRecord struct {
	ms      *int
	dropped *bool
	reason  *string
}

func (r crossProjectLegRecord) String() string {
	return fmt.Sprintf("cross_project_ms %s, cross_project_dropped %s, cross_project_drop_reason %s",
		nullOr(r.ms), nullOr(r.dropped), nullOr(r.reason))
}

func nullOr[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

func samePointee[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// requireLeg fails the case unless the one related_checks row of its source records want.
func (c *crossProjectLegCase) requireLeg(t *testing.T, want crossProjectLegRecord) {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(), `
		select cross_project_ms, cross_project_dropped, cross_project_drop_reason
		  from related_checks where source_issue_key = $1`, c.source)
	if err != nil {
		t.Fatalf("read the check's related_checks row: %v", err)
	}
	defer rows.Close()
	var got []crossProjectLegRecord
	for rows.Next() {
		var row crossProjectLegRecord
		if err := rows.Scan(&row.ms, &row.dropped, &row.reason); err != nil {
			t.Fatalf("scan the check's related_checks row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check's related_checks row: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("the check of %s left %d related_checks rows (%v), want one", c.source, len(got), got)
	}
	if row := got[0]; !samePointee(row.ms, want.ms) || !samePointee(row.dropped, want.dropped) || !samePointee(row.reason, want.reason) {
		t.Fatalf("the check's related_checks row records %s, want %s", row, want)
	}
}

// The related-item check of a question records its cross-project leg in its related_checks row:
// the leg's own time from its start to its answer, or to the end of the check's wait for it,
// whether the check's answer carries nothing of it, and why. Each case's check runs on a fake
// clock the case moves, so each time is exact: a leg that answers 120 ms after it started is
// recorded at 120 ms and not dropped; a leg whose read fails 80 ms after it started at 80 ms,
// read_failed; a leg the grace ends while it reads, or while it still waits for a meaning-search
// slot, at the whole grace, grace_ended or slot_wait. A check whose write is not a question runs
// no leg, and a question's check whose meaning stage falls back to keywords waits for none, so
// each records null in all three.
//
// The leg starts once the embedding answers, legStart after the check's start, so a time read
// from the check's start would read legStart more. The leg's read is held where it holds its slot
// (server.beforeCrossProjectRead) until the case lets it run on or fail. The leg that waits for
// a slot waits behind a later question that asked for a place before it, as one edit's later
// questions take places in the order they ask (TestRelatedLegQueuedBehindLaterQuestionsSaysItWaitedForASlot).
//
// The store's refusal of the leg's connection mark, no_connection, is no case here: both marks are
// taken on the one meaning context one after the other, and a refusal of the first ends the
// meaning stage before the leg's is asked for.
func TestADroppedCrossProjectLegIsRecordedWithItsReasonAndTime(t *testing.T) {
	t.Parallel()
	graceEnd := checkStart.Add(legStart + crossProjectGrace)
	const answeredAfter, failedAfter = 120 * time.Millisecond, 80 * time.Millisecond

	t.Run("a leg that answers inside its grace", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGIN", "LEGINO")
		gate := c.gate(t)
		answered := c.startLeg(t)
		testwait.Receive(t, "the leg to come to its read", gate.reached)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", graceEnd)
		c.clock.Advance(answeredAfter)
		gate.answer <- nil
		suggestions := testwait.Receive(t, "the check's answer once its leg answered", answered)
		if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{c.offered}) {
			t.Fatalf("the check offered %v of the other project, want %s, what its leg answered", ids, c.offered)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(answeredAfter.Milliseconds())), dropped: new(false)})
	})

	t.Run("a leg whose read fails", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGFAIL", "LEGFAILO")
		gate := c.gate(t)
		answered := c.startLeg(t)
		testwait.Receive(t, "the leg to come to its read", gate.reached)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", graceEnd)
		c.clock.Advance(failedAfter)
		gate.answer <- errors.New("the other projects' read failed")
		suggestions := testwait.Receive(t, "the check's answer once its leg failed", answered)
		if suggestions.Search != relatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(failedAfter.Milliseconds())), dropped: new(true), reason: new("read_failed")})
	})

	t.Run("a leg its grace ends while it reads", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGCUT", "LEGCUTO")
		gate := c.gate(t)
		answered := c.startLeg(t)
		testwait.Receive(t, "the leg to come to its read", gate.reached)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", graceEnd)
		c.clock.Set(graceEnd)
		suggestions := testwait.Receive(t, "the check's answer once its clock reached the grace", answered)
		if suggestions.Search != relatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(crossProjectGrace.Milliseconds())), dropped: new(true), reason: new("grace_ended")})
	})

	t.Run("a leg its grace ends while it waits for a slot", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGSLOT", "LEGSLOTO")
		// reads counts the check's reads of its clock: the third, after the check's start and its
		// stages' start, is its keyword stage's answer, by which the stage's match is in hand.
		var reads atomic.Int64
		c.srv.deps.Clock = clocktest.WithNow(c.clock, func() time.Time {
			// Capture the time before the counter lets the case go on.
			at := c.clock.Now()
			reads.Add(1)
			return at
		})
		// Two places stand for two earlier questions' stages, and the check's stage takes the third
		// for its embedding. With its match in hand by the time the embedding answers, the stage
		// keeps that place through its meaning statement and gives it back as it answers.
		places := c.srv.meaningSearchSlots().relatedWork
		if err := places.Acquire(t.Context(), 2); err != nil {
			t.Fatalf("hold two internal places for the earlier questions: %v", err)
		}
		called, release := c.embedder.hold()
		testcleanup.Add(t, release)
		answered := c.check(true)
		testwait.Receive(t, "the check's call of the embedder, in the last internal place", called)
		testwait.Until(t, "the keyword stage's answer, the check's third read of its clock", func() (int64, bool) {
			read := reads.Load()
			return read, read >= 3
		})
		later := make(chan error, 1)
		go func() { later <- places.Acquire(t.Context(), 1) }()
		waitUntil(t, "the later question to wait for a place", func() bool { return placeIsQueued(places) })
		release()
		if err := testwait.Receive(t, "the later question's place, once the stage gave its own back", later); err != nil {
			t.Fatalf("the later question took no place once the stage answered: %v", err)
		}
		// Every place is held now, by the case's three, so only the leg can be waiting.
		waitUntil(t, "the leg to wait for a place", func() bool { return placeIsQueued(places) })
		slotGrace := checkStart.Add(crossProjectGrace)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", slotGrace)
		c.clock.Set(slotGrace)
		suggestions := testwait.Receive(t, "the check's answer once its clock reached the grace", answered)
		places.Release(3)
		if suggestions.Search != relatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(crossProjectGrace.Milliseconds())), dropped: new(true), reason: new("slot_wait")})
	})

	t.Run("a question's check whose meaning stage falls back to keywords", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGBACK", "LEGBACKO")
		// The check's embedder answers its question with a vector of three values, against which no
		// stored vector of 1,536 can be measured, so the stage's meaning statement fails once its
		// embedding has answered and its leg has started, and the stage gives way to the keyword
		// search, saying its meaning search failed.
		c.srv.deps.Embedder = shortQueryEmbedder{Embedder: c.srv.deps.Embedder}
		suggestions := testwait.Receive(t, "the check's answer", c.check(true))
		if suggestions.Search != relatedKeywordsOnly || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by keywords alone with nothing of the other project", suggestions)
		}
		if rows := readRelatedCheckRows(t, c.database, "source_issue_key = $1", c.source); len(rows) != 1 ||
			rows[0].Reason == nil || *rows[0].Reason != relatedReasonMeaningFailed {
			t.Fatalf("related_checks = %+v, want one row whose reason is %s", rows, relatedReasonMeaningFailed)
		}
		c.requireLeg(t, crossProjectLegRecord{})
	})

	t.Run("a write that is not a question", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGNONE", "LEGNONEO")
		suggestions := testwait.Receive(t, "the check's answer", c.check(false))
		if suggestions.Search != relatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{})
	})
}

// shortQueryEmbedder answers every query with a vector of three values, and every other text as
// the embedder it holds does.
type shortQueryEmbedder struct{ embed.Embedder }

func (e shortQueryEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType != embed.InputQuery {
		return e.Embedder.Embed(ctx, texts, inputType)
	}
	vectors := make([][]float32, len(texts))
	for index := range texts {
		vectors[index] = []float32{1, 0, 0}
	}
	return vectors, nil
}
