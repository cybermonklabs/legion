//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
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

// names reports whether a record names ENVOY_MAILBOXES as its stream, seq as its sequence and an
// error, the builder's refusal.
func (l *refusalLog) names(seq uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.records, func(attrs map[string]any) bool {
		_, refused := attrs["error"].(error)
		return attrs["stream"] == native.MailboxStream && attrs["seq"] == seq && refused
	})
}

// An item of the context's own mailbox that the frame builder refuses, a marker of a kind it does
// not know at 7 between copies 1 to 6 and a copy at 8, ends the read before it: copies 1 to 6 go
// out as frames, the read answers unavailable with its retry interval, no frame or answer passes
// the item, envoy_catchup_read_misses_total{reader="mailbox",outcome="persisting"} counts it, so
// the alert on the first persisting miss fires, and the replica logs the stream, the item's
// sequence and the builder's refusal.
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
	if !log.names(refused) {
		t.Errorf("%s logged no line naming %s, the sequence %d and the builder's refusal", what, native.MailboxStream, refused)
	}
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
	if !log.names(refused) {
		t.Errorf("%s logged no line naming %s, the sequence %d and the builder's refusal", what, native.MailboxStream, refused)
	}
}
