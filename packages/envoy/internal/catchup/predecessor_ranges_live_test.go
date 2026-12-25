//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	mergedRanges = "merged two unsent ranges"
	untoldGap    = "passed a retention gap untold"
)

// agedOut is a server clock 80 hours ahead, by which a copy a test deleted has aged out.
func agedOut(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
	status.ServerTime = time.Now().Add(80 * time.Hour)
	return status, nil
}

// read has N's inherited read, reporting progress through seq, none for 0, send want.
func (c *unsentCase) read(seq uint64, want ...uint64) []delivery {
	c.t.Helper()
	var report native.ProgressReport
	if seq != 0 {
		report = native.ProgressReport{{Session: c.pred, LastSeq: seq}}
	}
	answer, frames := c.n.inherit("", report)
	requireInherited(c.t, answer, frames, want...)
	return frames
}

// copies stores count pairs of copies in P's mailbox, one of project between and then one of project
// after, and returns those of each.
func (c *unsentCase) copies(count int, between, after string) (skipped, sent []uint64) {
	c.t.Helper()
	for range count {
		skipped = append(skipped, c.copyOf(between))
		sent = append(sent, c.copyOf(after))
	}
	return skipped, sent
}

// goneCopy stores a copy that is gone when the read comes to it, in a mailbox of P's of its own, and
// returns its sequence and the store of the copy that names it, whose frame tells its gap.
func (c *unsentCase) goneCopy() (missing uint64, teller func() uint64) {
	c.t.Helper()
	mailbox, origin := newContext(), contracts.AgentSubject(closingListed, c.pred)
	missing = c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: mailbox, OriginSubject: origin})
	named := c.r.named(missing)
	claimDelete(c.r, native.MailboxStream, missing)
	return missing, func() uint64 {
		return c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: mailbox, OriginSubject: origin, Predecessor: named})
	}
}

func (c *unsentCase) requireLogged(text string, want int) {
	c.t.Helper()
	if got := c.logs.count(text); got != want {
		c.t.Errorf("the replica logged %q %d times, want %d", text, got, want)
	}
}

func ones(seqs []uint64) []listenerwire.CatchupUnsentRange {
	ranges := make([]listenerwire.CatchupUnsentRange, len(seqs))
	for i, seq := range seqs {
		ranges[i] = one(seq)
	}
	return ranges
}

// fullRecord stores the mail that fills P's progress with one read while closingP is private: a copy
// of closingP between two of closingQ, then UnsentMax copies of closingListed with one of closingQ
// between each two. It returns the closingP copy, the closingQ copies and the closingListed copies.
func (c *unsentCase) fullRecord() (inside uint64, skipped, sent []uint64) {
	c.t.Helper()
	first := c.copyOf(closingQ)
	inside = c.copyOf(closingP)
	skipped, sent = c.copies(listenerwire.CatchupPredecessorProgressUnsentMax, closingQ, closingListed)
	return inside, append([]uint64{first}, skipped...), sent
}

// firstRange is the range of fullRecord's first two closingQ copies with the closingP copy between.
func firstRange(skipped []uint64) listenerwire.CatchupUnsentRange {
	return listenerwire.CatchupUnsentRange{First: skipped[0], Last: skipped[1]}
}

// N's progress through P holds every range it can, and the read's first copy is one that turned
// eligible inside the lowest of them: the read merges the two lowest neighbours, sends the copy and
// ends its page, N's refusal of it is recorded, and N's progress past it lets the next read send the
// rest.
func TestAFirstCopyInsideAFullRecordsRangeGoesOut(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_first", catchup.Hooks{})
	inside, skipped, sent := c.fullRecord()
	last := sent[len(sent)-1]
	c.read(0, sent...)
	c.requireProgress(0, last, append([]listenerwire.CatchupUnsentRange{firstRange(skipped)}, ones(skipped[2:])...)...)
	c.visibility(native.ProjectVisibilityPublic)
	c.read(0, inside)
	c.requireProgress(0, last, append([]listenerwire.CatchupUnsentRange{one(skipped[0]), {First: skipped[1], Last: skipped[2]}}, ones(skipped[3:])...)...)
	c.requireLogged(mergedRanges, 1)
	c.requireRefused(inside, "")
	c.read(inside, sent...)
	c.requireProgress(inside, last, ones(skipped[1:])...)
	c.requireLogged(mergedRanges, 1)
}

// heldRun starts N's inherited read, holds its run once it has framed seq, runs meanwhile, and then
// makes a second run of the same request beside it, as the queue's durable offers a request again
// whose in-progress acknowledgement it missed, before it releases the first and returns its answer.
func (c *unsentCase) heldRun(hold *runHold, seq uint64, meanwhile func()) closingResult {
	c.t.Helper()
	hold.at <- seq
	result := make(chan closingResult, 1)
	go func() {
		answer, frames := c.n.inherit("", nil)
		result <- closingResult{inherited: &answer, frames: frames}
	}()
	queued := testwait.Receive(c.t, "the first run's frame", hold.held)
	meanwhile()
	if err := catchup.InheritedRunForTest(testnats.Context(c.t), c.a.service, queued); err != nil {
		c.t.Fatalf("the second run of the request: %v", err)
	}
	close(hold.release)
	return testwait.Receive(c.t, "the first run's answer", result)
}

// runHold holds the run that frames the sequence at names, once.
type runHold struct {
	at      chan uint64
	held    chan listenerwire.CatchupQueuedRequest
	release chan struct{}
}

func newRunHold() *runHold {
	return &runHold{at: make(chan uint64, 1), held: make(chan listenerwire.CatchupQueuedRequest, 1), release: make(chan struct{})}
}

func (h *runHold) framed(ctx context.Context, queued listenerwire.CatchupQueuedRequest, seq uint64) {
	select {
	case at := <-h.at:
		if at != seq {
			h.at <- at
			return
		}
	default:
		return
	}
	h.held <- queued
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

// Two runs of one request overlap: the first sends a copy of closingP that the second passes over,
// closingP private by then, inside a range of the full record it stores. The first run's sends have
// no room in that record, so N's request is answered unavailable and the record stays as it is, and
// the next read sends the copy, whose refusal is recorded.
func TestARunWhoseSendsDoNotFitTheRecordAnswersUnavailable(t *testing.T) {
	hold := newRunHold()
	c := newUnsentCase(t, "ses_ranges_overlap", catchup.Hooks{Framed: hold.framed})
	inside, skipped, sent := c.fullRecord()
	last := sent[len(sent)-1]
	c.visibility(native.ProjectVisibilityPublic)
	got := c.heldRun(hold, sent[len(sent)-2], func() { c.visibility(native.ProjectVisibilityPrivate) })
	if refusal := got.inherited.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("the run whose sends the record has no room for answered %s, want unavailable", encoded(*got.inherited))
	}
	c.requireProgress(0, last, append([]listenerwire.CatchupUnsentRange{firstRange(skipped)}, ones(skipped[2:])...)...)
	c.visibility(native.ProjectVisibilityPublic)
	c.read(0, inside)
	c.requireRefused(inside, "")
	c.read(inside, sent...)
}

// Two runs of one request overlap: the first finds nothing it may send at or below sent_through,
// closingP private, and the second sends the closingP copy there again. N's refusal of that copy is
// recorded, however the first run's raise lands after the second's.
func TestARunLeavesACopyAnotherRunSentOutOfTheRanges(t *testing.T) {
	hold := newRunHold()
	c := newUnsentCase(t, "ses_ranges_two_runs", catchup.Hooks{Framed: hold.framed})
	c.visibility(native.ProjectVisibilityPublic)
	skipped, resent := c.copyOf(closingQ), c.copyOf(closingP)
	c.read(0, resent)
	c.visibility(native.ProjectVisibilityPrivate)
	last := c.copyOf(closingListed)
	got := c.heldRun(hold, last, func() { c.visibility(native.ProjectVisibilityPublic) })
	if got.inherited.Result == nil {
		t.Fatalf("the first run was refused %+v", got.inherited.Refusal)
	}
	c.requireRefused(resent, "")
	c.requireProgress(0, last, one(skipped))
}

// Topic copies in P's mailbox, which N never inherits, open no range between the direct copies N
// inherits, so more direct copies than a progress holds ranges go out in one page.
func TestTopicCopiesBetweenDirectCopiesOpenNoRange(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_topics", catchup.Hooks{})
	var sent []uint64
	for range listenerwire.CatchupPredecessorProgressUnsentMax + 2 {
		sent = append(sent, c.copyOf(closingListed))
		c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: c.x, OriginSubject: alphaTopic})
	}
	c.read(0, sent...)
	c.requireProgress(0, sent[len(sent)-1])
}

// A copy stored past the link's effective end is not N's now, and the role service can move the end
// later. A gap item in the place of the last copy past the end raises sent_through over the other: both
// are in a range, so the refusal of the unsent one is copy_not_found, wherever the end is, until a read
// sends it.
func TestAGapItemPastTheLinksEndCoversNoUnsentCopy(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_end", catchup.Hooks{EvidenceStatus: agedOut})
	missing, tell := c.goneCopy()
	first := c.copyOf(closingListed)
	unsent := c.copyOf(closingListed)
	item := tell()
	c.chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, c.r.storedAt(unsent), c.pred)...)
	frames := c.read(0, first, item)
	if frames[1].frame.Item.Type == native.ItemTypeCopy {
		t.Fatalf("the frame of %d is %+v, want the gap item of the missing %d", item, frames[1].frame, missing)
	}
	c.requireRefused(unsent, listenerwire.CatchupRefusalCopyNotFound)
	c.chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), c.pred)...)
	c.requireRefused(unsent, listenerwire.CatchupRefusalCopyNotFound)
	c.requireProgress(0, item, listenerwire.CatchupUnsentRange{First: unsent, Last: item})
	c.read(first, unsent, item)
	c.requireRefused(unsent, "")
}

// Two pages each send only a gap item in the place of a copy of private closingP, and between the two
// copies lies a topic copy: the second page's range starts right after sent_through as the first left
// it, so the two are one range.
func TestTheRangesOfTwoPagesWithNoCopySentBetweenThemJoin(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_join", catchup.Hooks{EvidenceStatus: agedOut})
	gapItem := func() uint64 {
		mailbox := newContext()
		missing := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: mailbox, OriginSubject: contracts.AgentSubject(closingListed, c.pred)})
		named := c.r.named(missing)
		claimDelete(c.r, native.MailboxStream, missing)
		return c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: mailbox, OriginSubject: contracts.AgentSubject(closingP, c.pred), Predecessor: named})
	}
	first := gapItem()
	c.read(0, first)
	c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: c.x, OriginSubject: alphaTopic})
	second := gapItem()
	c.read(0, first, second)
	c.requireProgress(0, second, listenerwire.CatchupUnsentRange{First: 1, Last: second})
}

// N holds the copies one page sent it when the next page, some of them private by then, sends only the
// first again and passes over a copy past them. That page's range starts right after sent_through as
// stored, not after the copy the page sent, so N's refusal of a copy between the two is recorded.
func TestARangeStartsAboveTheCopiesAnEarlierPageSent(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_start", catchup.Hooks{})
	c.visibility(native.ProjectVisibilityPublic)
	first, held, last := c.copyOf(closingListed), c.copyOf(closingP), c.copyOf(closingP)
	c.read(0, first, held, last)
	c.visibility(native.ProjectVisibilityPrivate)
	unsent, next := c.copyOf(closingP), c.copyOf(closingListed)
	c.read(0, first, next)
	c.requireRefused(held, "")
	c.requireProgress(0, next, one(unsent))
}

// N's progress through P holds every range it can when a read that sends a copy past a missing one
// comes to the copy that tells the gap, which needs a range more: the read merges two stored ranges
// with none of its own copies between them, and the gap is told.
func TestAGapThatAFullRecordHasNoRoomForIsTold(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_teller", catchup.Hooks{EvidenceStatus: agedOut})
	c.visibility(native.ProjectVisibilityPublic)
	missing, tell := c.goneCopy()
	first := c.copyOf(closingListed)
	skipped, sent := c.copies(listenerwire.CatchupPredecessorProgressUnsentMax, closingQ, closingP)
	c.read(0, append([]uint64{first}, sent...)...)
	c.requireProgress(0, sent[len(sent)-1], ones(skipped)...)
	c.visibility(native.ProjectVisibilityPrivate)
	after := c.copyOf(closingQ)
	teller := tell()
	frames := c.read(0, first, teller)
	if frames[1].frame.GapBefore == nil {
		t.Fatalf("the frame of %d tells no gap before it, want the gap of the missing %d: %+v", teller, missing, frames[1].frame)
	}
	want := append([]listenerwire.CatchupUnsentRange{firstRange(skipped)}, ones(append(skipped[2:], after))...)
	c.requireProgress(0, teller, want...)
	c.requireLogged(mergedRanges, 1)
	c.requireRefused(teller, "")
}

// A page sends a copy between each two that it passes over, as many as fill the ranges, and the copy
// after them tells a gap whose missing sequence the page passed. No two ranges stand without a copy
// of the page's own between them, so none merge: the page ends there with the gap untold, and N's
// refusal of a copy it sent between two ranges is recorded.
func TestNoMergeCoversACopyThePageItselfSent(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_own", catchup.Hooks{EvidenceStatus: agedOut})
	_, tell := c.goneCopy()
	first := c.copyOf(closingListed)
	skipped, sent := c.copies(listenerwire.CatchupPredecessorProgressUnsentMax, closingQ, closingListed)
	c.copyOf(closingQ)
	tell()
	answer, frames := c.n.inherit("", nil)
	c.requireRefused(sent[0], "")
	requireInherited(t, answer, frames, append([]uint64{first}, sent...)...)
	c.requireProgress(0, sent[len(sent)-1], ones(skipped)...)
	c.requireLogged(untoldGap, 1)
	c.requireLogged(mergedRanges, 0)
}

// closingP turns private once the read has sent the first copy of a page selected while it was
// public, so the page's other sends fill the ranges, and the copy that turned undeliverable just
// before the one that tells a gap leaves that one no room, after frames past the missing sequence.
// The read cannot answer a page that loses the gap, so it answers unavailable, and the next read,
// closingP public again, tells the gap.
func TestAPageThatEndsAtItsSendsBeforeItsGapsCopyAnswersUnavailable(t *testing.T) {
	var c *unsentCase
	turns := make(chan uint64, 1)
	c = newUnsentCase(t, "ses_ranges_sends", catchup.Hooks{EvidenceStatus: agedOut, Framed: func(_ context.Context, _ listenerwire.CatchupQueuedRequest, seq uint64) {
		select {
		case first := <-turns:
			if seq != first {
				t.Errorf("the page's first frame is %d, want %d", seq, first)
			}
			c.visibility(native.ProjectVisibilityPrivate)
		default:
		}
	}})
	c.visibility(native.ProjectVisibilityPublic)
	_, tell := c.goneCopy()
	first := c.copyOf(closingListed)
	skipped, sent := c.copies(listenerwire.CatchupPredecessorProgressUnsentMax, closingP, closingListed)
	undeliverable := c.copyOf(closingP)
	teller := tell()
	turns <- first
	answer, _ := c.n.inherit("", nil)
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("the page that ended at its sends before the gap's copy answered %s, want unavailable", encoded(answer))
	}
	c.requireProgress(0, sent[len(sent)-1], ones(skipped)...)
	c.requireLogged(untoldGap, 0)
	c.visibility(native.ProjectVisibilityPublic)
	page := append(append([]uint64{first}, skipped...), sent...)
	slices.Sort(page)
	frames := c.read(0, append(page, undeliverable, teller)...)
	if frames[len(frames)-1].frame.GapBefore == nil {
		t.Fatalf("the frame of %d tells no gap before it, want the gap: %+v", teller, frames[len(frames)-1].frame)
	}
}

// Three of P's mailboxes each owe a gap whose missing sequence is below the page's first copy, and
// each copy of theirs takes three fifths of the page, as the first copy does: the read sends the
// first copy and the first of the three, one copy past the page's bytes, and reads no further.
func TestAPageThatSeveralMailboxesTellAGapInGoesOneCopyPastItsBytes(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_bytes", catchup.Hooks{EvidenceStatus: agedOut})
	budget, err := native.StoredReadPageBudgetBytes(c.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	body := []byte(strings.Repeat("b", int(budget*3/5)))
	big := func(mailbox string, named *native.MailboxPredecessor) uint64 {
		return c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: mailbox, OriginSubject: contracts.AgentSubject(closingListed, c.pred), Data: body, Predecessor: named})
	}
	type owing struct {
		mailbox string
		named   *native.MailboxPredecessor
	}
	var owed []owing
	for range 3 {
		mailbox := newContext()
		missing := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: mailbox, OriginSubject: contracts.AgentSubject(closingListed, c.pred)})
		owed = append(owed, owing{mailbox: mailbox, named: c.r.named(missing)})
		claimDelete(c.r, native.MailboxStream, missing)
	}
	want := []uint64{big(c.x, nil)}
	for _, o := range owed {
		want = append(want, big(o.mailbox, o.named))
	}
	frames := c.read(0, want[:2]...)
	if frames[1].frame.GapBefore == nil {
		t.Fatalf("the frame of %d tells no gap before it: %+v", want[1], frames[1].frame)
	}
}
