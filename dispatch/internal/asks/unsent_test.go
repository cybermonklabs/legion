package asks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/writequeue"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestAReopeningTakesBackTheAnswerQueuedBeforeIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	ask := seedAsk(t, database, question("Who follows?"))
	x := begin(t, database)
	for _, settlement := range []struct {
		from   string
		change Change
		leaves string
	}{
		{StateOpen, Answered(model.AskAnswer{User: alice.ID, Text: new("Ship it on Monday."), At: followLockAt}), StateAnswered},
		{StateAnswered, Reopened(), StateOpen},
	} {
		change := by(settlement.change, alice, followLockAt)
		change.From = settlement.from
		settled, err := x.unsent.planSettle(ctx, ask, change)
		if err != nil {
			t.Fatalf("plan the ask %s: %v", settlement.leaves, err)
		}
		if err := x.writes.Queue(func(b *store.WriteBatch) error {
			if err := settled.queue(b); err != nil {
				return err
			}
			graphstore.QueueCaused(b, settled.Held, graphstore.NoEvent)
			return nil
		}); err != nil {
			t.Fatalf("queue the ask %s: %v", settlement.leaves, err)
		}
		if last, planned := x.unsent.Settled(ask); !planned || last.State != settlement.leaves {
			t.Fatalf("the transaction leaves the ask %q (%t), want %s", last.State, planned, settlement.leaves)
		}
	}
	x.commit()

	stated := statedAnswer(t, database, ask)
	if want := []string{graphstore.TupleAnswerState + "=" + StateOpen}; !slices.Equal(stated, want) {
		t.Fatalf("the reopened ask's node states %q, want %q: the answer queued before the reopening is taken back", stated, want)
	}
}

func TestUnsentAnswersNothingOnceTheQueueWent(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	named := model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1}
	block, approval := seedAsk(t, database, blockQuestion(document)), seedAsk(t, database, request(named))
	quoting := question("Who follows the crew?")
	quoting.Anchor = &model.Anchor{ArtifactID: document, Quote: "the crew"}
	quote := seedAsk(t, database, quoting)

	x := begin(t, database)
	x.wrote(rewordTo("Who follows the crew?")(ctx, x.unsent, x.lock, block))
	x.wrote(settleTo(NowCarried(model.AskAnswer{User: alice.ID, Selected: []string{"Approve"}, At: followLockAt}, alice))(ctx, x.unsent, x.lock, approval))
	refreshed, err := RefreshAnchors(ctx, x.unsent, x.lock, []RefreshedAnchor{{ID: quote, Quote: "a crew"}}, alice)
	if err != nil {
		t.Fatal(err)
	}
	x.wrote(Ask{}, refreshed[0], nil)
	kept := func() map[string]bool {
		_, settled := x.unsent.Settled(approval)
		return map[string]bool{
			"Blocks": len(x.unsent.Blocks(document)) > 0, "Approval": x.unsent.Approval(document) != nil, "Settled": settled,
			"Anchors": len(x.unsent.Anchors(document)) > 0,
		}
	}
	for reader, answers := range kept() {
		if !answers {
			t.Errorf("%s answers nothing while the queue waits", reader)
		}
	}
	if err := x.writes.Send(ctx); err != nil {
		t.Fatalf("send the queue: %v", err)
	}
	for reader, answers := range kept() {
		if answers {
			t.Errorf("%s answers from the queue after it went", reader)
		}
	}
	if _, _, err := rewordTo("Who leads?")(ctx, x.unsent, x.lock, block); !errors.Is(err, writequeue.ErrSealed) {
		t.Errorf("a write after the queue went: %v, want ErrSealed", err)
	}
}

func TestTheRequestOfADocumentIsTheNewestThatTheTransactionLeavesOpen(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	const older, newer, none = "the older request", "the newer request", "no request"
	approve := NowCarried(model.AskAnswer{User: alice.ID, Selected: []string{"Approve"}, At: followLockAt}, alice)
	leftResolved := NowLeftResolved(Resolution(model.AskResolutionWithdrawn, "Because.", alice, followLockAt))
	for _, row := range []struct {
		name            string
		withdrawn, does string
		how             func(document string) write
		finds           string
	}{
		{"the older one opens again", older, older, func(string) write { return settleTo(NowReopened(alice, followLockAt)) }, newer},
		{"the newer one opens again", newer, newer, func(string) write { return settleTo(NowReopened(alice, followLockAt)) }, newer},
		{"the older one stays closed", older, older, func(string) write { return settleTo(leftResolved) }, newer},
		{"the newer one closes with its issue", "", newer, func(string) write { return settleTo(withdrawn()) }, older},
		{"the older one moves to a new version", "", older, func(document string) write {
			return renewTo(model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 2, RequestedVersion: 1})
		}, older},
		{"the older one is answered", "", older, func(string) write { return settleTo(approve) }, none},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := seedDocument(t, database, row.name)
			ids := map[string]string{"": ""}
			for index, name := range []string{older, newer} {
				ask := request(model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1})
				ask.At = followLockAt.Add(time.Duration(index) * time.Hour)
				ids[name] = seedAsk(t, database, ask)
			}
			if row.withdrawn != "" {
				settleAsk(t, database, ids[row.withdrawn], withdrawn())
			}
			x := begin(t, database)
			x.wrote(row.how(document)(ctx, x.unsent, x.lock, ids[row.does]))
			found, err := OpenRequest(ctx, x.unsent, x.lock, document)
			if err != nil {
				t.Fatalf("read the open request: %v", err)
			}
			got := none
			for name, id := range ids {
				if found != nil && found.ID == id {
					got = name
				}
			}
			if got != row.finds {
				t.Errorf("the transaction finds %s, want %s", got, row.finds)
			}
			if err := x.tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAnOlderRequestThatCannotBeReadLeavesTheNewestToBeFound(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	var older, newer string
	for index, id := range []*string{&older, &newer} {
		ask := request(model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1})
		ask.At = followLockAt.Add(time.Duration(index) * time.Hour)
		*id = seedAsk(t, database, ask)
	}
	if _, err := database.Pool.Exec(ctx, `update asks set options = '[1]' where id = $1`, older); err != nil {
		t.Fatalf("give the older request options that no build can read: %v", err)
	}
	if found, err := OpenRequestUnchecked(ctx, database.Pool, document); err != nil || found == nil || found.ID != newer {
		t.Errorf("the open request of the document is %+v, %v, want the newer one, %s", found, err, newer)
	}
	x := begin(t, database)
	if found, err := OpenRequest(ctx, x.unsent, x.lock, document); err != nil || found == nil || found.ID != newer {
		t.Errorf("the open request of the document for a write is %+v, %v, want the newer one, %s", found, err, newer)
	}
	ask := request(model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1})
	ask.At = followLockAt.Add(2 * time.Hour)
	queued := x.wrote(Open(ctx, x.unsent, x.lock, ask))
	if found, err := OpenRequest(ctx, x.unsent, x.lock, document); err != nil || found == nil || found.ID != queued.ID {
		t.Errorf("the open request of the document is %+v, %v, want the newest one, which waits in the queue, %s", found, err, queued.ID)
	}
}

func TestWithoutAQueueNothingIsWrittenOrKept(t *testing.T) {
	var unsent *Unsent
	if _, _, err := rewordTo("Who leads?")(context.Background(), unsent, store.OwnerLock{}, "ask"); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("reword without a queue: %v, want ErrNoQueue", err)
	}
	if kept := unsent.Anchors("document"); len(kept) != 0 {
		t.Fatalf("anchors kept without a queue: %v", kept)
	}
}
