//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// unknownMarker is an Envoy-Marker kind that no build's frame builder knows, so it refuses the
// item.
const unknownMarker = "never-a-marker-kind"

// refusalLog keeps the attributes of each record a replica logs, so a test reads what a line names
// rather than its words.
type refusalLog struct {
	mu      sync.Mutex
	records []map[string]any
}

func (l *refusalLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *refusalLog) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, attrs)
	return nil
}
func (l *refusalLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *refusalLog) WithGroup(string) slog.Handler      { return l }

// names reports whether a record names ENVOY_MAILBOXES as its stream, seq as its sequence and, as its
// error, the builder's refusal for the item's header.
func (l *refusalLog) names(seq uint64, header, reason string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.records, func(attrs map[string]any) bool {
		err, _ := attrs["error"].(error)
		var refusal *native.FrameError
		return attrs["stream"] == native.MailboxStream && attrs["seq"] == seq && errors.As(err, &refusal) && refusal.Header == header && refusal.Reason == reason
	})
}

// headerValues is the values of header name in the headers of the record that names seq as its
// sequence, each value its own, and nil where no record names seq or its headers are no header
// map.
func (l *refusalLog) headerValues(seq uint64, name string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, attrs := range l.records {
		if attrs["seq"] != seq {
			continue
		}
		if headers, ok := attrs["headers"].(map[string][]string); ok {
			return headers[name]
		}
	}
	return nil
}

// An item of the context's own mailbox that the frame builder refuses, a marker of a kind it does
// not know at 7 between copies 1 to 6 and a copy at 8, ends the read before it: copies 1 to 6 go
// out as frames, the read answers unavailable with its retry interval, no frame or answer passes
// the item, envoy_catchup_read_misses_total{reader="mailbox",outcome="persisting"} counts it, so
// the alert on the first persisting miss fires, and the replica logs the stream, the item's
// sequence, the builder's refusal and the item's Envoy-Marker, the header that the refusal names.
// The next read answers the same, so no read passes the item before a build that frames it.
func TestAnOwnMailboxItemTheBuilderRefusesEndsTheReadBeforeIt(t *testing.T) {
	log := &refusalLog{}
	lr := newLinkRig(t, replicaConfig{logger: slog.New(log)})
	lc := lr.context(rigSession)
	var copies []uint64
	for range 6 {
		copies = append(copies, lc.copy(nil))
	}
	refused := lr.r.writer.Marker(lc.sid, lc.n, unknownMarker, "", "")
	lc.copy(nil)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the read of copies %v, the unknown marker at %d and a copy after it", copies, refused)
	lc.own(0).refused(t, what, copies)
	requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
	if !log.names(refused, native.HeaderMarker, native.RefusalInvalidHeader) {
		t.Errorf("%s logged no line naming %s, the sequence %d and the builder's %s refusal for %s", what, native.MailboxStream, refused, native.RefusalInvalidHeader, native.HeaderMarker)
	}
	if got, want := log.headerValues(refused, native.HeaderMarker), []string{unknownMarker}; !slices.Equal(got, want) {
		t.Errorf("%s logged %s as %q, want %q", what, native.HeaderMarker, got, want)
	}
	next := "the read after " + what
	lc.own(0).refused(t, next, copies)
	requireMisses(t, next, lr.a.service, before, linkMisses{persisting: 2})
}

// An item of a predecessor P's mailbox that the frame builder refuses ends the successor's
// inherited read before it: with P's direct copies at 1 to 3 and 5 and the refused item at 4, the
// copies at 1 to 3 go out as frames, the read answers unavailable with its retry interval, the copy
// at 5 goes out as no frame, the successor's progress through P reaches no further than 3,
// envoy_catchup_read_misses_total{reader="mailbox",outcome="persisting"} counts the item, and the
// replica logs the stream, the item's sequence and the builder's refusal.
func TestAnInheritedItemTheBuilderRefusesEndsTheReadBeforeIt(t *testing.T) {
	const (
		successor   = "ses_link_refused_successor"
		predecessor = "ses_link_refused_predecessor"
	)
	chains := catchuptest.NewChains()
	log := &refusalLog{}
	lr := newLinkRig(t, replicaConfig{chain: chains, logger: slog.New(log)}, successor)
	chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
	lc := lr.scopedContext(successor)
	mailbox := newContext()
	var before []uint64
	for range 3 {
		before = append(before, lr.linkCopy(predecessor, mailbox, nil))
	}
	refused := lr.r.writer.Marker(predecessor, mailbox, unknownMarker, "", "")
	after := lr.linkCopy(predecessor, mailbox, nil)
	misses := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the inherited read of %s's copies %v, the unknown marker at %d and the copy at %d", predecessor, before, refused, after)
	answer, frames := lc.c.inherit("", nil)
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("%s was answered %s, want unavailable with retry_after_ms %d", what, encoded(answer), listenerwire.CatchupUnavailableRetryAfterMs)
	}
	var sent []uint64
	for _, d := range frames {
		sent = append(sent, d.frame.Sequence)
	}
	if !slices.Equal(sent, before) {
		t.Errorf("%s sent the frames %v, want %v and none past them", what, sent, before)
	}
	last := before[len(before)-1]
	if progress := lr.r.predecessorProgress(lc.sid, lc.n, predecessor); progress.Progress > last || progress.SentThrough > last {
		t.Errorf("%s left the successor's progress through %s at %d, sent through %d, want neither past %d", what, predecessor, progress.Progress, progress.SentThrough, last)
	}
	requireMisses(t, what, lr.a.service, misses, linkMisses{persisting: 1})
	if !log.names(refused, native.HeaderMarker, native.RefusalInvalidHeader) {
		t.Errorf("%s logged no line naming %s, the sequence %d and the builder's %s refusal for %s", what, native.MailboxStream, refused, native.RefusalInvalidHeader, native.HeaderMarker)
	}
}

// An item of a predecessor P's mailbox that the frame builder refuses ends the successor's
// inherited read before it though the item is not for the successor: with P's direct copies at 1
// to 3 and 5, and at 4 a copy whose origin subject is another session's agent subject, which
// carries Envoy-Origin-Subject twice with two values, the copies at 1 to 3 go out as frames, the
// read answers unavailable with its retry interval, no frame of 5 goes out, the successor's
// progress through P reaches no further than 3, the item counts persisting, and the replica's log
// line names both values of the header, each its own.
func TestAnInheritedItemNotForTheSuccessorWithAHeaderTwiceEndsTheReadBeforeIt(t *testing.T) {
	const (
		successor   = "ses_link_twice_successor"
		predecessor = "ses_link_twice_predecessor"
	)
	chains := catchuptest.NewChains()
	log := &refusalLog{}
	lr := newLinkRig(t, replicaConfig{chain: chains, logger: slog.New(log)}, successor)
	chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
	lc := lr.scopedContext(successor)
	mailbox := newContext()
	var before []uint64
	for range 3 {
		before = append(before, lr.linkCopy(predecessor, mailbox, nil))
	}
	values := []string{
		contracts.AgentSubject(catchuptest.CopyProject, "ses_link_twice_first_other"),
		contracts.AgentSubject(catchuptest.CopyProject, "ses_link_twice_second_other"),
	}
	refused := lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: mailbox, OriginSubject: values[0], SecondOriginSubject: values[1]})
	after := lr.linkCopy(predecessor, mailbox, nil)
	misses := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the inherited read of %s's copies %v, the copy at %d with %s twice and the copy at %d", predecessor, before, refused, native.HeaderOriginSubject, after)
	answer, frames := lc.c.inherit("", nil)
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("%s was answered %s, want unavailable with retry_after_ms %d", what, encoded(answer), listenerwire.CatchupUnavailableRetryAfterMs)
	}
	var sent []uint64
	for _, d := range frames {
		sent = append(sent, d.frame.Sequence)
	}
	if !slices.Equal(sent, before) {
		t.Errorf("%s sent the frames %v, want %v and none past them", what, sent, before)
	}
	last := before[len(before)-1]
	if progress := lr.r.predecessorProgress(lc.sid, lc.n, predecessor); progress.Progress > last || progress.SentThrough > last {
		t.Errorf("%s left the successor's progress through %s at %d, sent through %d, want neither past %d", what, predecessor, progress.Progress, progress.SentThrough, last)
	}
	requireMisses(t, what, lr.a.service, misses, linkMisses{persisting: 1})
	if !log.names(refused, native.HeaderOriginSubject, native.RefusalDuplicateHeader) {
		t.Errorf("%s logged no line naming %s, the sequence %d and the builder's %s refusal for %s", what, native.MailboxStream, refused, native.RefusalDuplicateHeader, native.HeaderOriginSubject)
	}
	if got := log.headerValues(refused, native.HeaderOriginSubject); !slices.Equal(got, values) {
		t.Errorf("%s logged %s as %q, want both its values, %q", what, native.HeaderOriginSubject, got, values)
	}
}

// An item the frame builder refuses outside the range its read serves is passed with no count: the
// read answers its result, sends the copies around the item, and counts no mailbox miss. An
// own-mailbox read serves the context's mailbox above the context's position; an inherited read
// serves each of a predecessor's mailboxes above that context's floor, which it takes from the
// item's stored subject, above the successor's progress through the predecessor and before the
// link's effective end; and neither serves an item past the page it ends before.
func TestARefusedItemOutsideTheRangeAReadServesIsPassedWithNoCount(t *testing.T) {
	runs := []string{"floor", "progress", "effective_end", "page"}
	successors := make([]string, len(runs))
	for i, run := range runs {
		successors[i] = "ses_range_" + run + "_successor"
	}
	chains := catchuptest.NewChains()
	base := newLinkRig(t, replicaConfig{chain: chains}, successors...)
	// link makes run's predecessor gone until end and registers its successor's context, and
	// answers that context, the predecessor and a fresh context of the predecessor.
	link := func(lr *linkRig, run string, end time.Time) (*linkContext, string, string) {
		successor, predecessor := "ses_range_"+run+"_successor", "ses_range_"+run+"_predecessor"
		chains.Set(successor, chainRows(successor, catchup.PredecessorGone, end, predecessor)...)
		return lr.scopedContext(successor), predecessor, newContext()
	}
	t.Run("own_mailbox_at_or_below_the_contexts_position", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.context(rigSession)
		handled := lc.copy(nil)
		refused := lr.r.writer.Marker(lc.sid, lc.n, unknownMarker, "", "")
		lr.r.writer.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: refused, AccountedSeq: lr.r.writer.MailboxTail(), AccountedAt: time.Now()})
		after := lc.copy(nil)
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the own-mailbox read from 0 of a context whose position is the unknown marker at %d", refused)
		lc.own(0).delivered(t, what, []uint64{handled, after})
		requireMisses(t, what, lr.a.service, before, linkMisses{})
	})
	t.Run("inherited_at_or_below_its_contexts_floor", func(t *testing.T) {
		lr := base.on(t)
		lc, predecessor, mailbox := link(lr, "floor", time.Now().Add(time.Hour))
		lr.linkCopy(predecessor, mailbox, nil)
		refused := lr.r.writer.Marker(predecessor, mailbox, unknownMarker, "", "")
		lr.r.writer.Position(predecessor, mailbox, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: refused})
		after := lr.linkCopy(predecessor, mailbox, nil)
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the inherited read of %s's context whose floor is the unknown marker at %d", predecessor, refused)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, after)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
	})
	t.Run("inherited_at_or_below_the_successors_progress", func(t *testing.T) {
		lr := base.on(t)
		lc, predecessor, mailbox := link(lr, "progress", time.Now().Add(time.Hour))
		lr.linkCopy(predecessor, mailbox, nil)
		refused := lr.r.writer.Marker(predecessor, mailbox, unknownMarker, "", "")
		after := lr.linkCopy(predecessor, mailbox, nil)
		lr.r.putPredecessorProgress(lc.sid, lc.n, predecessor, listenerwire.CatchupPredecessorProgress{MailboxStreamID: lr.r.writer.MailboxIdentity(), Progress: refused, SentThrough: refused})
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the inherited read of %s whose progress is the unknown marker at %d", predecessor, refused)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, after)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
	})
	t.Run("inherited_at_the_links_effective_end", func(t *testing.T) {
		lr := base.on(t)
		lc, predecessor, mailbox := link(lr, "effective_end", time.Now().Add(time.Hour))
		first := lr.linkCopy(predecessor, mailbox, nil)
		refused := lr.r.writer.Marker(predecessor, mailbox, unknownMarker, "", "")
		lr.linkCopy(predecessor, mailbox, nil)
		end := lr.r.storedAt(refused)
		chains.Set(lc.sid, chainRows(lc.sid, catchup.PredecessorGone, end, predecessor)...)
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the inherited read of %s whose link ends at %s, the stored time of the unknown marker at %d", predecessor, end.Format(time.RFC3339Nano), refused)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, first)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
	})
	t.Run("inherited_past_the_page", func(t *testing.T) {
		lr := base.on(t)
		lc, predecessor, mailbox := link(lr, "page", time.Now().Add(time.Hour))
		budget, err := native.StoredReadPageBudgetBytes(lr.r.operator.MaxPayload())
		if err != nil {
			t.Fatalf("the page budget of the servers' max_payload: %v", err)
		}
		// Two such bodies and their headers fit the budget, and three do not.
		body := []byte(strings.Repeat("b", int(budget*2/5)))
		var copies []uint64
		for range 3 {
			copies = append(copies, lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: mailbox, Data: body}))
		}
		refused := lr.r.writer.Marker(predecessor, mailbox, unknownMarker, "", "")
		lr.linkCopy(predecessor, mailbox, nil)
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the inherited read whose page of %d bytes ends at %d, before the unknown marker at %d", budget, copies[2], refused)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, copies[:2]...)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
	})
}

// Each context of a predecessor P is judged by its own floor, with P's contexts C, whose floor is
// above C2's. An item the frame builder refuses at C's floor is passed with no count, and the
// inherited read sends the direct copy after it under C. The same item under C2, above C2's floor
// and below C's, makes the read answer unavailable before it and send no frame of the copy after
// it. A build that judges every context of P by one floor fails one of the two runs: each run reads
// a copy of the other context before the item.
func TestEachContextOfAPredecessorIsJudgedByItsOwnFloor(t *testing.T) {
	chains := catchuptest.NewChains()
	base := newLinkRig(t, replicaConfig{chain: chains}, "ses_floors_at_successor", "ses_floors_above_successor")
	// link makes run's predecessor P gone and registers its successor's context, and answers that
	// context, P and two fresh contexts of P, C and C2.
	link := func(lr *linkRig, run string) (lc *linkContext, p, c, c2 string) {
		successor, predecessor := "ses_floors_"+run+"_successor", "ses_floors_"+run+"_predecessor"
		chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
		return lr.scopedContext(successor), predecessor, newContext(), newContext()
	}
	floorAt := func(lr *linkRig, sid, ctx string, seq uint64) {
		lr.r.writer.Position(sid, ctx, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: seq})
	}
	t.Run("an_item_at_its_contexts_floor", func(t *testing.T) {
		lr := base.on(t)
		lc, p, c, c2 := link(lr, "at")
		lr.linkCopy(p, c2, nil)
		low := lr.linkCopy(p, c2, nil)
		lr.linkCopy(p, c, nil)
		refused := lr.r.writer.Marker(p, c, unknownMarker, "", "")
		after := lr.linkCopy(p, c, nil)
		floorAt(lr, p, c2, low)
		floorAt(lr, p, c, refused)
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the inherited read of the unknown marker at %d under C, whose floor is %d, above C2's floor %d", refused, refused, low)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, after)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
	})
	t.Run("an_item_above_its_contexts_floor_below_another_contexts", func(t *testing.T) {
		lr := base.on(t)
		lc, p, c, c2 := link(lr, "above")
		lr.linkCopy(p, c, nil)
		low := lr.linkCopy(p, c2, nil)
		refused := lr.r.writer.Marker(p, c2, unknownMarker, "", "")
		high := lr.linkCopy(p, c, nil)
		after := lr.linkCopy(p, c, nil)
		floorAt(lr, p, c2, low)
		floorAt(lr, p, c, high)
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the inherited read of the unknown marker at %d under C2, whose floor is %d, below C's floor %d", refused, low, high)
		answer, frames := lc.c.inherit("", nil)
		if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("%s was answered %s, want unavailable with retry_after_ms %d", what, encoded(answer), listenerwire.CatchupUnavailableRetryAfterMs)
		}
		var sent []uint64
		for _, d := range frames {
			sent = append(sent, d.frame.Sequence)
		}
		if len(sent) != 0 {
			t.Errorf("%s sent the frames %v, want none: no frame of the copy at %d after it", what, sent, after)
		}
		requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
	})
}

// putPredecessorProgress stores progress as the progress key of session sid's context cid through
// predecessor pred.
func (r *rig) putPredecessorProgress(sid, cid, pred string, progress listenerwire.CatchupPredecessorProgress) {
	r.t.Helper()
	raw, err := listenerwire.EncodeCatchup(progress)
	if err != nil {
		r.t.Fatal(err)
	}
	r.putProgressBytes(sid, cid, pred, raw)
}

// putProgressBytes stores raw as the value of that key.
func (r *rig) putProgressBytes(sid, cid, pred string, raw []byte) {
	r.t.Helper()
	key, err := native.PredecessorProgressKey(sid, cid, pred)
	if err != nil {
		r.t.Fatal(err)
	}
	positions, err := r.js.KeyValue(testnats.Context(r.t), native.PositionsBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := positions.Put(testnats.Context(r.t), key, raw); err != nil {
		r.t.Fatal(err)
	}
}
