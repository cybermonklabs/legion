//go:build natslive

package catchup_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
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

type fullHub struct {
	*mailHub
	fanout  *realFanout
	service *replica
	issues  map[string]string
	bases   map[string]*native.SessionListBase
	sent    map[string][]uint64
}

func startFullHub(t *testing.T, sessions ...string) *fullHub {
	t.Helper()
	return startFullHubWith(t, nil, sessions...)
}

func startFullHubWith(t *testing.T, users []string, sessions ...string) *fullHub {
	t.Helper()
	t.Parallel()
	h := &fullHub{
		mailHub: mailHubForFanout(t, startHubFor(t, mailUsers(natsgrant.CatchupStore(), users, sessions...))),
		issues:  map[string]string{}, bases: map[string]*native.SessionListBase{}, sent: map[string][]uint64{},
	}
	for i, session := range sessions {
		h.issues[session] = fmt.Sprintf("ALPHA-%d", i+1)
	}
	h.startsBoth("", runsAs{duties: true})
	h.passesAll()
	return h
}

func (h *fullHub) startsBoth(holds string, service runsAs) {
	h.t.Helper()
	h.fanout = h.startsFanout(holds)
	h.attends()
	h.service = h.run(service)
}

func (h *fullHub) stopsBoth() {
	h.t.Helper()
	require.NoError(h.t, h.service.stop(h.t))
	h.fanout.stops()
}

func (h *fullHub) losesAllThree(holds string, service runsAs) {
	h.t.Helper()
	h.stopsBoth()
	h.losesTheOldestOfTheLog()
	h.anew(native.MailboxStream, "mail-b")
	h.anew(recordsStream, "records-b")
	h.anew(fanoutStream, "fanout-b")
	h.startsBoth(holds, service)
}

func (h *fullHub) play(name string, plays func(t *testing.T)) {
	all := h.t
	all.Run(name, func(t *testing.T) {
		h.t = t
		plays(t)
	})
	h.t = all
}

func (h *fullHub) topicOf(session string) string {
	return contracts.DispatchIssueSubject("ALPHA", h.issues[session], ">")
}

func (h *fullHub) follows(sessions ...string) {
	h.t.Helper()
	for _, session := range sessions {
		h.startsAnew(session)
	}
}

func (h *fullHub) startsAnew(session string) (none, stored native.SessionListResult) {
	h.t.Helper()
	program := h.session(session)
	none = program.insists(native.SessionListStatusNoList, startsNew(), h.service)
	request := wholeAfter(none, nil, h.topicOf(session))
	request.NewSession = true
	stored = program.insists(native.SessionListStatusStored, request, h.service)
	h.bases[session] = baseOf(stored.List)
	return none, stored
}

func (h *fullHub) sends(sessions ...string) {
	h.t.Helper()
	for _, session := range sessions {
		h.sent[session] = append(h.sent[session], h.logs(eventOf("ALPHA", h.issues[session], "{}")), h.logs(directTo(session)))
	}
}

func (h *fullHub) logs(p posted) uint64 {
	h.t.Helper()
	ack, err := h.log.stored.Publish(p.subject, []byte(envelopeOf(p.subject, p.source, p.payload)), natsgo.MsgId(newRequestID()))
	require.NoError(h.t, err)
	return ack.Sequence
}

func (h *fullHub) passesAll() {
	h.t.Helper()
	h.fanout.passes(h.lastNumber(), slices.Collect(maps.Keys(h.issues))...)
}

func (h *fullHub) comesBack(session string) {
	h.t.Helper()
	h.bases[session] = baseOf(h.session(session).comesBack(h.bases[session], h.service).List)
}

func (h *fullHub) givesItsList(session string) {
	h.t.Helper()
	program, base := h.session(session), h.bases[session]
	none := program.insists(native.SessionListStatusNoList, startOn(base), h.service)
	h.bases[session] = baseOf(program.insists(native.SessionListStatusStored, wholeAfter(none, base, h.topicOf(session)), h.service).List)
}

func (h *fullHub) statesReplaced(session, replaced string) native.SessionReplaced {
	h.t.Helper()
	request := startOn(h.bases[session])
	request.Replaces = []string{replaced}
	stored := h.session(session).insists(native.SessionListStatusStored, request, h.service)
	h.bases[session] = baseOf(stored.List)
	return stored.Replaced[replaced]
}

func (h *fullHub) takesOver(session, replaced string) {
	h.t.Helper()
	testwait.Until(h.t, session+" to take over "+replaced, func() (native.SessionReplaced, bool) {
		got := h.statesReplaced(session, replaced)
		h.service.clock.Advance(time.Duration(got.RetryAfterMs) * time.Millisecond)
		return got, got.Status == native.SessionReplacedStatusTaken
	})
}

func (h *fullHub) handles(session string, last map[string]native.SessionMailCopy) {
	h.t.Helper()
	places := map[string]native.SessionPlace{}
	for mailbox, copied := range last {
		places[mailbox] = native.SessionPlace{Seq: copied.Seq, LogID: copied.LogID, LogSeq: copied.LogSeq}
	}
	confirmed := h.session(session).confirms(native.SessionReceiptRequest{Places: places})
	if own, named := places[session]; named {
		require.Equal(h.t, own, confirmed[session])
	}
}

type heard struct {
	first  []native.SessionMailPageGap
	gaps   []native.SessionMailPageGap
	copies map[string][]native.SessionMailCopy
	untold []native.SessionMailCopy
}

func (h *fullHub) hears(session string) heard {
	h.t.Helper()
	program := h.session(session)
	all, after := heard{copies: map[string][]native.SessionMailCopy{}}, map[string]uint64(nil)
	testwait.Until(h.t, session+" to have all its mail", func() (any, bool) {
		got := program.asksForMail(native.SessionMailRequest{After: after})()
		if got.Refusal != nil {
			h.service.clock.Advance(time.Second)
			return *got.Refusal, false
		}
		page := *got.Result
		if after == nil {
			all.first = page.Gaps
		}
		all.gaps = append(all.gaps, page.Gaps...)
		for _, copied := range page.Copies {
			if !slices.ContainsFunc(all.gaps, func(gap native.SessionMailPageGap) bool { return gap.Session == copied.Session }) {
				all.untold = append(all.untold, copied)
			}
			all.copies[copied.Session] = append(all.copies[copied.Session], copied)
		}
		after = map[string]uint64{}
		for mailbox, place := range page.Through {
			after[mailbox] = place.Seq
		}
		h.service.clock.Advance(time.Duration(page.RetryAfterMs) * time.Millisecond)
		return page, !page.More && page.RetryAfterMs == 0 && page.MoreMailboxes == 0
	})
	return all
}

func (h *mailHub) attends() {
	h.t.Helper()
	h.putRecord(h.t, native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
}

func (h *mailHub) leaves(session string) {
	h.t.Helper()
	require.NoError(h.t, presence.End(testnats.Context(h.t), h.admin, session, "instance-"+session))
	h.attends()
}

func (h *mailHub) losesTheOldestOfTheLog() {
	h.t.Helper()
	kept := int64(h.lastNumber() - 1)
	h.changes(bus.Stream, func(config *jetstream.StreamConfig) { config.Discard, config.MaxMsgs = jetstream.DiscardOld, kept })
	testwait.Until(h.t, "the log to end its oldest message", func() (uint64, bool) {
		info, err := h.log.stored.StreamInfo(bus.Stream)
		require.NoError(h.t, err)
		return info.State.FirstSeq, info.State.FirstSeq == 2
	})
	h.changes(bus.Stream, func(config *jetstream.StreamConfig) { config.Discard, config.MaxMsgs = jetstream.DiscardNew, -1 })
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

func startsNew() native.SessionListRequest {
	request := startOn(nil)
	request.NewSession = true
	return request
}

func directTo(session string) posted {
	return posted{subject: contracts.LegacyAgentSubject(session), source: "agent", payload: "hello"}
}

func logNumbers(copies []native.SessionMailCopy) (numbers []uint64) {
	for _, copied := range copies {
		numbers = append(numbers, copied.LogSeq)
	}
	return numbers
}

func requireHandledElsewhere(t *testing.T, want string, copies []native.SessionMailCopy) {
	t.Helper()
	for _, copied := range copies {
		require.Equal(t, want, copied.HandledElsewhere, "message %d in the mailbox of %s", copied.LogSeq, copied.Session)
	}
}
