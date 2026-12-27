//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestADaemonSincePageTellsAGapFoundBeforeSince(t *testing.T) {
	waits := &recorder[string]{}
	base := newLinkRig(t, replicaConfig{hooks: catchup.Hooks{ReadWaits: func(_ context.Context, subject string) { waits.add(subject) }}})
	base.linkChain(rigSession, newContext(), 8)
	for _, row := range []struct {
		name             string
		message          bool
		missingFromSince bool
		waitMs           uint64
	}{
		{name: "a_message_and_a_missing_copy_from_before_since", message: true},
		{name: "a_message_and_a_missing_copy_from_since", message: true, missingFromSince: true},
		{name: "no_message_and_no_wait"},
		{name: "no_message_and_a_wait", waitMs: waitedMs},
	} {
		t.Run(row.name, func(t *testing.T) {
			lr := base.on(t)
			lr.a.slotRun.Step(t, time.Second)
			ctx := newContext()
			missing := lr.linkCopy(rigSession, ctx, nil)
			named := native.MailboxPredecessor{Seq: missing, UnixMs: expiredMs()}
			if row.missingFromSince {
				named.UnixMs = 0
			}
			skipped := lr.linkCopy(rigSession, ctx, &named)
			since := lr.r.storedAt(skipped)
			if row.missingFromSince {
				since = lr.r.storedAt(missing)
			}
			var want []uint64
			if row.message {
				want = append(want, lr.linkCopy(rigSession, ctx, lr.r.named(skipped)))
			}
			tail := lr.linkCopy(rigSession, newContext(), nil)
			first, cursor := tail+1, skipped
			if row.message {
				first, cursor = want[0], want[0]
			}
			lr.remove(missing)
			t.Cleanup(catchup.AnswerStoreReadsForTest(lr.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				msg, err := leader()
				if err == nil && read.Stream == native.MailboxStream && msg.Sequence == skipped {
					msg.Time = msg.Time.Add(-contracts.ClockSkewBound)
				}
				return msg, err
			}))

			before := mailboxMisses(t, lr.a.service)
			page := daemonPage(t, "the since page", lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{
				RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, Since: since, Max: 1, WaitMs: row.waitMs,
			}), want)
			if page.Gap == nil || *page.Gap != (native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: first}) {
				t.Errorf("the since page, whose skipped %d names the missing %d, answered the gap %+v, want retention from %d", skipped, missing, page.Gap, first)
			}
			if page.NextSeq != cursor || page.BoundEnded {
				t.Errorf("the since page has cursor %d and bound ended %t, want cursor %d and its bound not ended", page.NextSeq, page.BoundEnded, cursor)
			}
			if slices.Contains(waits.all(), must(native.SessionMailboxSubject(rigSession, ctx))) {
				t.Errorf("the since page waited, want the gap before %d answered at once", first)
			}

			after := page.NextSeq
			next := daemonPage(t, "the page after the since page", lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{
				RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, StreamID: page.StreamID, AfterSeq: &after, Max: 1,
			}), nil)
			if next.Gap != nil {
				t.Errorf("the page after the since page answered the gap %+v, want none", next.Gap)
			}
			requireMisses(t, "the two pages", lr.a.service, before, linkMisses{told: 1})
		})
	}
}
