//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestEachSessionGoesOnWhereAllThreeStoresAreNew runs the service beside fan-out's own loop, and loses the session
// records, the mailboxes and fan-out's bucket at once while the log stays.
func TestEachSessionGoesOnWhereAllThreeStoresAreNew(t *testing.T) {
	const emptied, whole, replaced, heir, returned, second = "ses_empty", "ses_whole", "ses_old", "ses_new", "ses_fresh", "ses_next"
	h := startFullHub(t, emptied, whole, replaced, heir, returned, second)
	h.follows(emptied, whole, replaced, returned)
	h.sends(emptied, whole, replaced, returned)
	h.passesAll()
	for _, session := range []string{whole, replaced} {
		h.handles(session, map[string]native.SessionMailCopy{session: h.hears(session).copies[session][0]})
	}
	h.leaves(replaced)
	h.follows(heir)
	h.sends(heir)
	h.takesOver(heir, replaced)
	h.sent[heir] = append(h.sent[heir], h.logs(directTo(replaced)), h.logs(directTo(replaced)))
	h.sends(whole)
	h.passesAll()
	waits := h.hears(heir).copies
	require.Equal(t, h.sent[heir], logNumbers(waits[heir]))
	h.handles(heir, map[string]native.SessionMailCopy{replaced: waits[replaced][len(waits[replaced])-1], heir: waits[heir][len(waits[heir])-2]})

	require.Equal(t, uint64(1), h.bases[emptied].ListSeq)
	h.losesAllThree(replaced, runsAs{})
	told := map[string]heard{}

	h.play("a new start waits until the lists are compared", func(*testing.T) {
		h.fanout.stands(0)
		h.session(returned).waits(startsNew())
	})
	require.NoError(t, h.service.stop(t))
	h.service = h.run(runsAs{duties: true})

	h.play("the mail of a replaced session may have been handled", func(t *testing.T) {
		h.comesInSteps(100*time.Millisecond, "the comparison to leave the list of "+replaced+" open", h.service, func() bool {
			return slices.Contains(h.openLists(), replaced)
		})
		h.comesBack(heir)
		require.True(t, h.session(heir).comesToStand(h.service).ReplacesWanted)
		require.Equal(t, native.SessionReplacedStatusTryAgain, h.statesReplaced(heir, replaced).Status)
		require.Nil(t, h.value("session."+replaced), "the service knows no loss before fan-out has passed the mail")
		h.fanout.held.goOn()
		h.passesAll()
		h.attends()
		h.takesOver(heir, replaced)
		told[heir] = h.hears(heir)
		require.Equal(t, h.sent[replaced], logNumbers(told[heir].copies[replaced]))
		require.Equal(t, h.sent[heir], logNumbers(told[heir].copies[heir]), "what was sent to %s after the handover is the own mail of %s", replaced, heir)
		requireHandledElsewhere(t, native.SessionHandledElsewhereMaybe, told[heir].copies[replaced])
		requireHandledElsewhere(t, native.SessionHandledElsewhereNo, told[heir].copies[heir])
	})
	h.fanout.held.goOn()
	h.passesAll()

	h.play("each message that the log holds comes again", func(t *testing.T) {
		h.comesBack(whole)
		told[whole] = h.hears(whole)
		require.Equal(t, h.sent[whole], logNumbers(told[whole].copies[whole]))
	})

	h.play("the own mail was handled by nobody else", func(t *testing.T) {
		require.NotEmpty(t, told[whole].copies[whole])
		requireHandledElsewhere(t, native.SessionHandledElsewhereNo, told[whole].copies[whole])
	})

	h.play("a new start hears of the loss", func(t *testing.T) {
		before := h.bases[returned]
		none, stored := h.startsAnew(returned)
		require.Equal(t, before.Write, none.LastWrite)
		require.Zero(t, none.CameBy)
		require.NotNil(t, stored.Gap)
		require.Equal(t, native.SessionMailGapKindLost, stored.Gap.Kind)
		require.Equal(t, returned, stored.Gap.Session)
		require.Equal(t, h.mailName(), stored.Gap.MailboxID)
		told[returned] = h.hears(returned)
		require.Equal(t, h.sent[returned], logNumbers(told[returned].copies[returned]))
		lost := map[string]bool{}
		for _, gap := range told[returned].gaps {
			if gap.Kind == native.SessionMailGapKindLost && gap.LastLost == 0 {
				lost[gap.GapID] = true
			}
		}
		require.Equal(t, map[string]bool{stored.Gap.GapID: true}, lost, "fan-out's own gap names a number of the mailbox, and no other may stand here: %+v", told[returned].gaps)
		require.Contains(t, told[returned].first, *stored.Gap)
	})

	h.play("a session whose list is nowhere gives it and follows again", func(t *testing.T) {
		h.givesItsList(emptied)
		h.sent[emptied] = h.sent[emptied][1:]
		h.sends(emptied)
		h.passesAll()
		told[emptied] = h.hears(emptied)
		require.Equal(t, h.sent[emptied], logNumbers(told[emptied].copies[emptied]), "direct mail needs no list, so the one of before comes too")
	})

	h.play("what comes after the loss was handled by nobody else", func(t *testing.T) {
		lost := len(h.sent[whole])
		h.sends(whole)
		h.passesAll()
		h.leaves(whole)
		h.follows(second)
		h.takesOver(second, whole)
		told[second] = h.hears(second)
		copies := told[second].copies[whole]
		require.Equal(t, h.sent[whole], logNumbers(copies))
		requireHandledElsewhere(t, native.SessionHandledElsewhereMaybe, copies[:lost])
		requireHandledElsewhere(t, native.SessionHandledElsewhereNo, copies[lost:])
	})

	h.play("each session hears that mail may be missing before its first message", func(t *testing.T) {
		for _, session := range []string{emptied, whole, heir, returned, second} {
			require.NotEmpty(t, told[session].gaps, session)
			require.Empty(t, told[session].untold, session)
		}
	})
}

// TestASessionThatHadNoEntryGetsTheMailOfTheOneThatItReplaced runs the service beside fan-out's own loop. The names of
// the reading session were closed for a handover that never came, and it has no entry while the lists are compared.
func TestASessionThatHadNoEntryGetsTheMailOfTheOneThatItReplaced(t *testing.T) {
	const replaced, reader = "ses_old", "ses_new"
	h := startFullHub(t, replaced, reader)
	h.follows(replaced)
	h.passesAll()
	require.NoError(t, h.service.stop(t))
	handed := h.lastEntry(replaced).List
	handed.ListID, handed.Handover = newRequestID(), &listentry.HandoverTo{To: reader, Since: 1, OfWrite: newRequestID()}
	h.plants(replaced, handed)
	closed, err := stores.EncodeReplaced(stores.Replaced{Sessions: []stores.ReplacedName{}, ClosedAt: new(uint64(1))})
	require.NoError(t, err)
	h.put(t, recordsKey+"replaced."+reader, closed)
	require.NoError(t, kvpublish.Remove(testnats.Context(t), h.admin, recordsKey+"duty.lists"))
	h.passesAll()

	h.service = h.run(runsAs{duties: true, ahead: 2 * time.Minute})
	h.comparesTheLists(h.service)
	h.comes("the comparison to leave no session open", h.service, func() bool { return len(h.openLists()) == 0 })
	h.follows(reader)
	h.passesAll()
	sent := h.logs(directTo(replaced))
	h.passesAll()
	require.Equal(t, []uint64{sent}, logNumbers(h.hears(reader).copies[reader]))
}

func (h *mailHub) openLists() []string {
	h.t.Helper()
	body := h.value("duty." + stores.DutyLists)
	if body == nil {
		return nil
	}
	duty, err := stores.DecodeDuty(body)
	require.NoError(h.t, err)
	return duty.Open
}

func requireHandledElsewhere(t *testing.T, want string, copies []native.SessionMailCopy) {
	t.Helper()
	for _, copied := range copies {
		require.Equal(t, want, copied.HandledElsewhere, "message %d in the mailbox of %s", copied.LogSeq, copied.Session)
	}
}
