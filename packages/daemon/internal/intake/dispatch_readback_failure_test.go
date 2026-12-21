package intake

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// errFeedUnanswered is the failure of a read of Dispatch's event feed: neither a hit nor a miss.
var errFeedUnanswered = errors.New("Dispatch's event feed did not answer")

// A read of a Dispatch event that fails is no evidence either way: the message is naked to come
// again, nothing is recorded of its fact, and the next delivery applies once the read answers. A
// redelivery whose read answers that Dispatch stores no event of the id deletes the open failure
// the earlier read left, in a transaction of its own, before it acknowledges; a delete that is
// refused is a failed handling, naked below the give-up bound and given up at it, and the
// give-up's replay reads the event back. Reads that fail until the bound are given up there, and
// those that fail where the stream would delete the message before its next delivery are given up
// for the retention, as a failed preparation is; in each case the real envelope of that id, a
// stream message of its own, applies once Dispatch stores the event.
//
// The row of a status that is not 2xx takes it through the real client
// (dispatch.HTTPClient.IssueEvent) against an httptest server, so the consumer meets the error the
// daemon's reader answers, not one the test made.
func TestAFailedReadOfADispatchEventLeavesItToComeAgain(t *testing.T) {
	t.Parallel()
	t.Run("a read that fails, then answers", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.fail(errFeedUnanswered)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		requireAsked(t, first, 0, 0, 1)
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		if failure, found := r.openFailure(10); !found || failure.GivenUp() || failure.Deliveries != 1 {
			t.Errorf("intake_failures holds %+v (found %t), want the open failure of the first delivery", failure, found)
		}

		r.feed.answer()
		r.feed.store(pair.key, pair.id, pair.event)
		second := r.deliver(first.deliveredAgain(2))
		r.requireReads(t, pair.asked(), pair.asked())
		r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, second, 1, 0, 0)
		if failure, found := r.openFailure(10); found {
			t.Errorf("intake_failures holds %+v, want the open failure deleted by the fact that applied", failure)
		}
	})

	t.Run("a status that is not 2xx through the real client, then the stored event", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		stored, err := os.ReadFile(filepath.Join(readBackDir, "issue-updated.ids.json"))
		if err != nil {
			t.Fatalf("read the captured feed answer: %v", err)
		}
		var mu sync.Mutex
		var asked []string
		storing := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			asked = append(asked, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
			answers := storing
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if !answers {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"maintenance"}`))
				return
			}
			_, _ = w.Write(stored)
		}))
		t.Cleanup(server.Close)
		requireRequests := func(want ...string) {
			t.Helper()
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(asked, want) {
				t.Errorf("Dispatch was asked %q, want %q", asked, want)
			}
		}
		read := "GET /api/v1/issues/" + pair.key + "/events?ids=" + strconv.FormatInt(pair.id, 10)
		r := newReadBack(t)
		// The server's own transport, so no other test's server closes its connections
		// (docs/testing.md, "A request on http.DefaultTransport beside other tests' servers").
		r.run.spec.ReadDispatchEvent = dispatch.New(server.URL, dispatchtest.Contract, server.Client().Transport).IssueEvent

		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		requireRequests(read)
		requireAsked(t, first, 0, 0, 1)
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		if failure, found := r.openFailure(10); !found || failure.GivenUp() || failure.Deliveries != 1 {
			t.Errorf("intake_failures holds %+v (found %t), want the open failure of the first delivery", failure, found)
		}

		mu.Lock()
		storing = true
		mu.Unlock()
		second := r.deliver(first.deliveredAgain(2))
		requireRequests(read, read)
		r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, second, 1, 0, 0)
		if failure, found := r.openFailure(10); found {
			t.Errorf("intake_failures holds %+v, want the open failure deleted by the fact that applied", failure)
		}
	})

	t.Run("a read that fails, then answers that Dispatch stores no event of the id", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.fail(errFeedUnanswered)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		requireAsked(t, first, 0, 0, 1)

		r.feed.answer()
		second := first.deliveredAgain(2)
		openAtAck := r.deliverWatchingTheAck(second)
		r.requireReads(t, pair.asked(), pair.asked())
		r.requireNotStoredLine(t, notStoredWant{subject: pair.subject, eventID: pair.eventID(), read: true, issue: pair.key, seq: pair.seq})
		if openAtAck {
			t.Errorf("the message's open failure was still recorded when it was acknowledged, want it deleted first")
		}
		if failure, found := r.openFailure(10); found {
			t.Errorf("intake_failures holds %+v, want the open failure deleted and no give-up", failure)
		}
		requireAsked(t, second, 1, 0, 0)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)

		r.feed.store(pair.key, pair.id, pair.event)
		real := r.deliver(r.message(pair.subject, pair.envelope, 11, readBackStored))
		r.requireReads(t, pair.asked(), pair.asked(), pair.asked())
		r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, real, 1, 0, 0)
	})

	t.Run("a read that fails, then answers that Dispatch stores no event of the id, while the delete of the open failure is refused", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.fail(errFeedUnanswered)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		requireAsked(t, first, 0, 0, 1)

		r.feed.answer()
		r.pool.refuse.Store(true)
		second := r.deliver(first.deliveredAgain(2))
		requireAsked(t, second, 0, 0, 1)
		if failure, found := r.openFailure(10); !found || failure.GivenUp() {
			t.Errorf("intake_failures holds %+v (found %t), want the open failure still open, with no give-up", failure, found)
		}
		if r.pool.refused.Load() == 0 {
			t.Errorf("no delete of the open failure was tried, want one, refused")
		}
		r.requireNotProcessed(t)

		r.pool.refuse.Store(false)
		third := first.deliveredAgain(3)
		openAtAck := r.deliverWatchingTheAck(third)
		r.requireReads(t, pair.asked(), pair.asked(), pair.asked())
		if openAtAck {
			t.Errorf("the message's open failure was still recorded when it was acknowledged, want it deleted first")
		}
		if failure, found := r.openFailure(10); found {
			t.Errorf("intake_failures holds %+v, want the open failure deleted and no give-up", failure)
		}
		requireAsked(t, third, 1, 0, 0)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
	})

	t.Run("a read that fails, then answers that Dispatch stores no event of the id at the give-up bound, while the delete of the open failure is refused", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.run.spec.GiveUpDeliveries, r.run.spec.GiveUpAfter = 2, 0
		r.feed.fail(errFeedUnanswered)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		requireAsked(t, first, 0, 0, 1)

		r.feed.answer()
		r.pool.refuse.Store(true)
		second := r.deliver(first.deliveredAgain(2))
		requireAsked(t, second, 0, 1, 0)
		r.requireNotProcessed(t)
		given, found := r.openFailure(10)
		if !found || !given.GivenUp() || given.GiveUpReason != record.GiveUpBound {
			t.Fatalf("intake_failures holds %+v (found %t), want the message given up at the bound", given, found)
		}

		r.pool.refuse.Store(false)
		if replayed := r.replay(given.ID); replayed.Outcome != ReplayNoFact {
			t.Errorf("the replay answered %+v, want no fact", replayed)
		}
		r.requireReads(t, pair.asked(), pair.asked(), pair.asked())
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)

		r.feed.store(pair.key, pair.id, pair.event)
		real := r.deliver(r.message(pair.subject, pair.envelope, 11, readBackStored))
		r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, real, 1, 0, 0)
	})

	for _, row := range []struct {
		name string
		// stores is whether Dispatch stores the event by the replay.
		stores  bool
		outcome ReplayOutcome
		closed  record.IntakeClosedHow
	}{
		{"reads that fail until the give-up bound, replayed while Dispatch stores no event of the id", false, ReplayNoFact, record.IntakeNoFact},
		{"reads that fail until the give-up bound, replayed once Dispatch stores the event", true, ReplayApplied, record.IntakeApplied},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := readBackPair(t, "issue-updated")
			r := newReadBack(t)
			r.run.spec.GiveUpDeliveries, r.run.spec.GiveUpAfter = 2, 0
			r.feed.fail(errFeedUnanswered)
			first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
			r.requireReads(t, pair.asked())
			requireAsked(t, first, 0, 0, 1)
			second := r.deliver(first.deliveredAgain(2))
			requireAsked(t, second, 0, 1, 0)
			r.requireNothingHandled(t)
			r.requireNotProcessed(t)
			given, found := r.openFailure(10)
			if !found || !given.GivenUp() || given.GiveUpReason != record.GiveUpBound {
				t.Fatalf("intake_failures holds %+v (found %t), want the message given up at the bound", given, found)
			}

			r.feed.answer()
			if row.stores {
				r.feed.store(pair.key, pair.id, pair.event)
			}
			if replayed := r.replay(given.ID); replayed.Outcome != row.outcome {
				t.Errorf("the replay answered %+v, want %s", replayed, row.outcome)
			}
			r.requireReads(t, pair.asked(), pair.asked(), pair.asked())
			if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != row.closed {
				t.Errorf("the replayed record = %+v, want it closed as %s", closed, row.closed)
			}
			if !row.stores {
				r.requireNothingHandled(t)
				r.requireNotProcessed(t)
				return
			}
			r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
			r.requireProcessedOnce(t, pair.eventID())
		})
	}

	t.Run("a first read that fails where the stream deletes the message before its next delivery", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.fail(errFeedUnanswered)
		// Stored 30 s inside the stream's 72 hours: its next delivery, a nak delay later, falls past
		// the stream's age less RetentionMargin, as the row "a first failure the stream deletes
		// before the next delivery" of TestTheGiveUpRule stores it.
		retained := readBackNow.Add(-(notificationStreamMaxAge - 30*time.Second))
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, retained))
		r.requireReads(t, pair.asked())
		requireAsked(t, first, 0, 1, 0)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		if given, found := r.openFailure(10); !found || !given.GivenUp() || given.GiveUpReason != record.GiveUpRetention {
			t.Errorf("intake_failures holds %+v (found %t), want the message given up for the stream's retention", given, found)
		}

		r.feed.answer()
		r.feed.store(pair.key, pair.id, pair.event)
		real := r.deliver(r.message(pair.subject, pair.envelope, 11, readBackStored))
		r.requireReads(t, pair.asked(), pair.asked())
		r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, real, 1, 0, 0)
	})
}

// A give-up's replay of a Dispatch fact is read back as a live delivery is: not stored, it
// closes as no fact; stored, the stored event's fact applies; a read that fails keeps the record
// open with its error; and a fact already recorded answers already applied with no read, no
// preparation and no handler, not even its ReadFact.
func TestAReplayedDispatchGiveUpIsReadBack(t *testing.T) {
	t.Parallel()
	t.Run("not stored, it closes as no fact", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		given := r.givenUp(pair.subject, pair.envelope, 10)
		replayed := r.replay(given.ID)
		r.requireReads(t, pair.asked())
		if replayed.Outcome != ReplayNoFact {
			t.Errorf("the replay answered %+v, want no fact", replayed)
		}
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != record.IntakeNoFact {
			t.Errorf("the replayed record = %+v, want it closed as no fact", closed)
		}
	})

	t.Run("stored, the stored fact applies", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		storedEvent := storedBacklog(t, pair)
		stored := decodedEvent(t, pair.key, storedEvent)
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, storedEvent)
		given := r.givenUp(pair.subject, pair.envelope, 10)
		replayed := r.replay(given.ID)
		r.requireReads(t, pair.asked())
		if replayed.Outcome != ReplayApplied {
			t.Errorf("the replay answered %+v, want applied", replayed)
		}
		r.requirePreparedWith(t, stored)
		r.requireApplied(t, stored)
		r.requireProcessedOnce(t, pair.eventID())
		if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != record.IntakeApplied {
			t.Errorf("the replayed record = %+v, want it closed as applied", closed)
		}
	})

	t.Run("a read that fails keeps the record open", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, pair.event)
		r.feed.fail(errFeedUnanswered)
		given := r.givenUp(pair.subject, pair.envelope, 10)
		replayed := r.replay(given.ID)
		r.requireReads(t, pair.asked())
		if replayed.Outcome != ReplayFailed {
			t.Errorf("the replay answered %+v, want failed", replayed)
		}
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		if kept := replayedRecord(t, r.raw, given.ID); !kept.GivenUp() || !kept.ClosedAt.IsZero() || !strings.Contains(kept.LastError, errFeedUnanswered.Error()) {
			t.Errorf("the replayed record = %+v, want it open, keeping the read's error %q", kept, errFeedUnanswered)
		}
	})

	t.Run("a fact already recorded answers already applied with no read", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, pair.event)
		if _, err := ApplyFact(context.Background(), countedFixturePool(r.raw), "dispatch", pair.eventID(), decodedEnvelope(t, pair.subject, pair.envelope)); err != nil {
			t.Fatalf("record %s as applied: %v", pair.eventID(), err)
		}
		given := r.givenUp(pair.subject, pair.envelope, 10)
		replayed := r.replay(given.ID)
		r.requireReads(t)
		if replayed.Outcome != ReplayAlreadyApplied {
			t.Errorf("the replay answered %+v, want already applied", replayed)
		}
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != record.IntakeAlreadyApplied {
			t.Errorf("the replayed record = %+v, want it closed as already applied", closed)
		}
	})
}
