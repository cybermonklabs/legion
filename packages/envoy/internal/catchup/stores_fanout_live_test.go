//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTheOrdersOfTheStoresBesideFanout plays losses of the stores that need both programs, with mail and with fan-out's own loop.
func TestTheOrdersOfTheStoresBesideFanout(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	t.Run("new mailboxes alone bring each lost copy again and one gap that begins at the loss", func(t *testing.T) {
		const mailFirst, listFirst, left, next = "ses_a", "ses_b", "ses_c", "ses_d"
		late := besideInItsSlice(listFirst)
		h := startFullHub(t, mailFirst, listFirst, left, next, late)
		h.lossMargin = time.Nanosecond
		before := []string{mailFirst, listFirst, left}
		h.follows(append(before, late)...)
		h.adds(listFirst, otherTopic)
		h.adds(late, otherTopic)
		for _, session := range before {
			h.writes(session)
		}
		h.passesAll()
		h.fanout.held.holds(late)
		shared, proven := h.tells("ALPHA-7"), h.lastNumber()
		h.awaitsCopy(listFirst, shared)
		unproven := h.writes(left)
		h.awaitsCopy(left, unproven)
		kept := h.backup(native.MailboxStream)
		h.fanout.held.goOn()
		lost := map[string][]string{}
		for _, session := range before {
			lost[session] = []string{h.writes(session), h.writes(session)}
		}
		h.passesAll()
		for _, session := range before {
			copies := h.hears(session).copies[session]
			h.handles(session, map[string]native.SessionMailCopy{session: copies[len(copies)-2]})
		}
		h.leaves(left)

		h.fanout.stops()
		h.restores(kept, "mail-b")
		h.fanout = h.startsFanout(left)
		h.follows(next)
		h.takesOver(next, left)
		h.fanout.held.goOn()
		h.passesAll()
		oneGap := func(of string, told ...heard) {
			gaps := map[string]native.SessionMailPageGap{}
			for _, heard := range told {
				require.Empty(t, heard.untold)
				for _, gap := range heard.gaps {
					gaps[gap.GapID] = gap
				}
			}
			require.Len(t, gaps, 1, "%+v", gaps)
			for _, gap := range gaps {
				require.Equal(t, of, gap.Session)
				require.Equal(t, native.SessionMailGapKindLost, gap.Kind)
				require.GreaterOrEqual(t, gap.Since, uint64(h.storedAt(proven).UnixMilli()))
				require.LessOrEqual(t, gap.Since, uint64(h.storedAt(proven+1).UnixMilli()))
			}
		}

		told := h.hears(mailFirst)
		h.comesBack(mailFirst)
		again := h.hears(mailFirst)
		require.Equal(t, lost[mailFirst], textsOf(told.copies[mailFirst]))
		require.Equal(t, lost[mailFirst], textsOf(again.copies[mailFirst]))
		oneGap(mailFirst, told, again)

		h.comesBack(listFirst)
		told = h.hears(listFirst)
		require.Equal(t, lost[listFirst], textsOf(told.copies[listFirst]))
		oneGap(listFirst, told)

		told = h.hears(late)
		require.Equal(t, []string{shared}, textsOf(told.copies[late]), "the copy for another session of the same slice stands")
		oneGap(late, told)

		told = h.hears(next)
		require.Equal(t, append([]string{unproven}, lost[left]...), textsOf(told.copies[left]), "fan-out cannot prove that the last copy of the backup stands, so it comes again too")
		requireHandledElsewhere(t, native.SessionHandledElsewhereMaybe, told.copies[left][:2])
		requireHandledElsewhere(t, native.SessionHandledElsewhereNo, told.copies[left][2:])
		oneGap(left, told)
	})
	t.Run("a log that loses its end together with the mailboxes waits for its own recovery and hides no later message", func(t *testing.T) {
		h := startFullHub(t, session)
		h.lossMargin = time.Nanosecond
		h.follows(session)
		said := []string{h.writes(session)}
		h.passesAll()
		log, kept := h.backup(bus.Stream), h.lastNumber()
		said = append(said, h.writes(session))
		h.passesAll()
		mail := h.backup(native.MailboxStream)
		h.writes(session)
		lost := h.storedAt(h.lastNumber())
		h.passesAll()
		h.fanout.stops()
		h.restores(log, "")
		h.restores(mail, "mail-b")
		h.declaresTheReader()
		said = append(said, h.writes(session), h.writes(session), h.writes(session))

		h.fanout = h.runsFanout("")
		require.Equal(t, h.logName(), h.fanout.notesALoss().Store)
		requireTryAgain(h.mailHub, h.session(session).asksForMail(native.SessionMailRequest{})())

		h.recovers(bus.Stream, "log-b", kept, h.storedAt(kept))
		h.fanout.drawsItsLosses()
		h.passesAll()
		h.comesBack(session)
		told := h.hears(session)
		require.Equal(t, said, textsOf(told.copies[session]))
		require.LessOrEqual(t, told.oneLoss(t, session).Since, uint64(lost.UnixMilli()))
		require.Empty(t, told.untold)
	})
	t.Run("the log and older records, which lack the session, bring each message once after its whole list", func(t *testing.T) {
		h := startFullHub(t, session)
		records := h.backup(recordsStream)
		h.follows(session)
		said := []string{h.writes(session)}
		log, kept := h.backup(bus.Stream), h.lastNumber()
		h.adds(session, otherTopic)
		said = append(said, h.tells("ALPHA-7"), h.writes(session))
		lost := h.storedAt(kept + 1)
		h.passesAll()
		h.stopsBoth()
		h.restores(log, "log-b")
		h.restores(records, "records-b")
		h.startsBoth("", runsAs{duties: true})
		said = append(said, h.writes(session))
		h.givesItsList(session)
		h.passesAll()
		told := h.hears(session)
		require.Equal(t, said, textsOf(told.copies[session]))
		told.requireLoss(t, session, lost)
		require.Empty(t, told.untold)
	})
	t.Run("a new bucket of fan-out keeps the name of the log where the list of the records counts at the same running number", func(t *testing.T) {
		h := startFullHub(t, session)
		h.follows(session)
		said := []string{h.writes(session)}
		h.passesAll()
		first, named := h.bases[session], h.logName()
		log, before := h.backup(bus.Stream), h.backup(recordsStream)
		h.adds(session, otherTopic)
		count := h.lastEntry(session).Count
		h.passesAll()
		after := h.backup(recordsStream)
		h.stopsBoth()
		h.restores(log, "")
		h.restores(before, "")
		h.anew(fanoutStream, "fanout-b")
		h.startsBoth("", runsAs{duties: true})
		require.Equal(t, named, h.logName())
		h.bases[session] = first
		h.adds(session, thirdTopic)
		require.Equal(t, count, h.lastEntry(session).Count)
		said = append(said, h.tells("ALPHA-8"))
		h.passesAll()
		h.restores(after, "")
		changed := h.session(session).insists(native.SessionListStatusChanged, startOn(h.bases[session]), h.service)
		require.Equal(t, []string{h.topicOf(session), otherTopic}, changed.List.Topics)
		h.comesBack(session)
		said = append(said, h.tells("ALPHA-7"), h.writes(session))
		h.passesAll()
		told := h.hears(session)
		require.Equal(t, said, textsOf(told.copies[session]))
		require.NotEmpty(t, told.first)
	})
	t.Run("a gap of fan-out without a number keeps the number in the old log that the session has handled", func(t *testing.T) {
		h := startFullHub(t, session)
		rows := h.backup(fanoutStream)
		h.follows(session)
		h.writes(session)
		h.passesAll()
		handled := h.hears(session).copies[session][0]
		h.handles(session, map[string]native.SessionMailCopy{session: handled})
		h.stopsBoth()
		h.names(bus.Stream, "log-b", true)
		h.restores(rows, "")
		h.startsBoth("", runsAs{duties: true})
		h.passesAll()
		h.comesBack(session)
		program := h.session(session)
		page := testwait.Until(t, "the page to pass the gap", func() (native.SessionMailPage, bool) {
			page := program.hearsOfGaps(h.service)
			passed := page.Through[session].Seq > handled.Seq
			require.Empty(t, page.Copies)
			require.True(t, passed || moreWaits(page), "a page says that nothing waits: %+v", page)
			h.service.clock.Advance(time.Duration(page.RetryAfterMs) * time.Millisecond)
			return page, passed
		})
		require.Equal(t, native.SessionPlace{Seq: page.Through[session].Seq, LogID: handled.LogID, LogSeq: handled.LogSeq}, page.Through[session])
		later := h.writes(session)
		h.passesAll()
		require.Equal(t, []string{later}, textsOf(h.hears(session).copies[session]))
	})
}

func (h *fullHub) adds(session, topic string) {
	h.t.Helper()
	h.bases[session] = baseOf(h.session(session).insists(native.SessionListStatusStored, follows(h.bases[session], topic), h.service).List)
}
