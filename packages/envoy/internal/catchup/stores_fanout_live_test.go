//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestTheOrdersOfTheStoresBesideFanout plays losses of the stores that need both programs, with mail and with fan-out's own loop.
func TestTheOrdersOfTheStoresBesideFanout(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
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
