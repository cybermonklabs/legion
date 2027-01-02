//go:build natslive

package calls

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	thirdTopic = "notifications.dispatch.issue.ALPHA-8.>"
	otherName  = "notifications.agent.ses_other"
)

func TestOldTopicsAreNamedUntilTheHostHasTheWord(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.moved(session, movedHere(7, 0, ownTopic, otherTopic, publicTopic, otherName, thirdTopic))
	word := savedWord(7, logIdentity)
	otherSession := native.SessionTopicRefusal{Topic: otherName, Reason: native.SessionTopicReasonNameOfAnotherSession}

	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	require.Equal(t, uint64(7), none.CameBy)
	first := r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	require.Equal(t, []string{ownTopic, otherTopic, thirdTopic}, first.List.Topics)
	require.Equal(t, []string{otherTopic, thirdTopic}, first.Added, "a topic that the call names itself is not added")
	require.Equal(t, []string{publicTopic}, first.Later.Topics)
	require.Equal(t, []native.SessionTopicRefusal{otherSession}, first.Refused)
	require.Equal(t, word, first.PathChangeSaved)
	require.Equal(t, uint64(7), first.List.CameBy)

	changed := r.ask(session, native.SessionListStatusChanged, startOn(nil))
	require.Empty(t, changed.Added)
	require.Empty(t, changed.PathChangeSaved)
	again := r.ask(session, native.SessionListStatusStored, startOn(&changed.List.SessionListBase))
	require.Equal(t, first.List.Topics, again.Added, "the host does not have the answer to the first list")
	require.Equal(t, []string{publicTopic}, again.Later.Topics)
	require.Equal(t, []native.SessionTopicRefusal{otherSession}, again.Refused)
	require.Equal(t, first.List.Topics, again.List.Topics)
	require.Equal(t, word, again.PathChangeSaved)

	less := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &again.List.SessionListBase, Remove: []string{thirdTopic}})
	require.Empty(t, less.Added)
	require.Empty(t, less.Refused)
	require.Empty(t, less.PathChangeSaved)
	earlier := startOn(&less.List.SessionListBase)
	earlier.PathChangeSaved = savedWord(6, logIdentity)
	ended := r.ask(session, native.SessionListStatusStored, earlier)
	require.Equal(t, []string{ownTopic, otherTopic}, ended.Added)
	require.Equal(t, []native.SessionTopicRefusal{otherSession, {Topic: thirdTopic, Reason: native.SessionTopicReasonNotTakenOver}}, ended.Refused)
	require.NotContains(t, ended.List.Topics, thirdTopic, "a topic that the agent ended does not come back")

	known := startOn(&ended.List.SessionListBase)
	known.PathChangeSaved = word
	told := r.ask(session, native.SessionListStatusStored, known)
	require.Empty(t, told.Added)
	require.Empty(t, told.Refused)
	require.Nil(t, told.Later)
	require.Equal(t, word, told.PathChangeSaved)
}

func TestAnOldTopicThatIsTakenOffIsNamedThereAlone(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.listsPrivate()
	r.moved(session, movedHere(7, 0, publicTopic))
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	require.Equal(t, []string{publicTopic}, r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic)).Added)
	r.listsPrivate("BETA")
	closed := r.stands(session)
	again := r.ask(session, native.SessionListStatusStored, startOn(&native.SessionListBase{LogID: closed.LogID, ListSeq: *closed.ListSeq, Write: closed.ListWrite}))
	require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {publicTopic}}, again.List.TakenOff)
	require.Empty(t, again.Added)
	require.Empty(t, again.Refused)
}

func TestAnOldTopicWithoutRoomIsRefused(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	wide := wideTopics(401)
	old := wide[400]
	r.moved(session, movedHere(7, 0, old))
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	first := r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, wide[:400]...))
	require.Empty(t, first.Added)
	require.Contains(t, first.Refused, native.SessionTopicRefusal{Topic: old, Reason: native.SessionTopicReasonListFull})
	again := r.ask(session, native.SessionListStatusStored, startOn(&first.List.SessionListBase))
	require.Empty(t, again.Added)
	require.Equal(t, []native.SessionTopicRefusal{{Topic: old, Reason: native.SessionTopicReasonNotTakenOver}}, again.Refused)
	require.Equal(t, first.List.Topics, again.List.Topics)
}

func TestTheLargestListOfAMoveIsTakenWhole(t *testing.T) {
	r := startRig(t)
	const session, last = "ses_a", "notifications.dispatch.issue.BETA-7."
	topics := []string{ownTopic}
	for _, topic := range wideTopics(400) {
		if native.ListedTopicsSize(append(topics, topic, last+"x")) > native.ListedTopicsMaxBytes {
			break
		}
		topics = append(topics, topic)
	}
	topics = append(topics, last+"x")
	topics[len(topics)-1] += strings.Repeat("x", native.ListedTopicsMaxBytes-native.ListedTopicsSize(topics))
	require.Equal(t, native.ListedTopicsMaxBytes, native.ListedTopicsSize(topics))
	r.moved(session, movedHere(7, 0, topics...))
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	first := r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	require.Empty(t, first.Refused)
	require.Equal(t, topics, append(first.List.Topics, first.Later.Topics...))
}

func TestAStartWithoutTheWordOfItsMoveNeedsTheRecord(t *testing.T) {
	r := startRig(t)
	const session, never = "ses_a", "ses_b"
	readable := movedHere(7, 0, otherTopic, publicTopic)
	arrives := func(base *native.SessionListBase) native.SessionListRequest {
		request := startOn(base)
		request.PathChange = new(uint64(7))
		return request
	}

	r.spoilsTheMove(session)
	r.refuses(session, arrives(nil))
	r.moved(session, readable)
	none := r.ask(session, native.SessionListStatusNoList, arrives(nil))
	whole := wholeAfter(none, nil, ownTopic)
	whole.PathChange = new(uint64(7))
	r.spoilsTheMove(session)
	r.refuses(session, whole)
	require.False(t, r.hasEntry(session))
	require.Zero(t, r.record(session))

	r.moved(session, readable)
	first := r.ask(session, native.SessionListStatusStored, whole)
	require.Equal(t, []string{otherTopic}, first.Added)
	r.spoilsTheMove(session)
	r.refuses(session, arrives(&first.List.SessionListBase))
	known := arrives(&first.List.SessionListBase)
	known.PathChangeSaved = savedWord(7, logIdentity)
	later := r.ask(session, native.SessionListStatusStored, known)
	require.Empty(t, later.Added)
	require.Empty(t, later.PathChangeSaved)
	require.Equal(t, uint64(7), later.List.CameBy)
	require.Equal(t, first.List.Topics, later.List.Topics)
	changed := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &later.List.SessionListBase, Add: []string{thirdTopic}})

	r.moved(session, readable)
	told := r.ask(session, native.SessionListStatusStored, arrives(&changed.List.SessionListBase))
	require.Equal(t, []string{otherTopic}, told.Added)
	require.Equal(t, []string{publicTopic}, told.Later.Topics)
	require.Equal(t, savedWord(7, logIdentity), told.PathChangeSaved)

	r.spoilsTheMove(never)
	stands := r.signIn(never, ownTopic)
	r.ask(never, native.SessionListStatusStored, startOn(&stands.SessionListBase))
	require.Empty(t, r.found, "a record that could not be read is not one that is lost")
}

func sinceTheDraw(move native.Transfer) native.Transfer {
	move.OpenedAt = testwait.Now().Add(time.Hour).UTC()
	move.Change.At = move.OpenedAt.Add(time.Minute)
	return move
}

func TestTheFirstListAfterAMoveSetsThePlaceFirst(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.fill(3)
	start := r.lastNumber()
	r.moved(session, sinceTheDraw(movedHere(7, start, otherTopic)))
	r.putRow(session, copied(5, 3))
	r.changeRecord(session, func(record *stores.Session) {
		record.Place, record.PlaceSetFor = stores.CopyPosition{Seq: 2, LogSeq: 1}, 3
	})
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	require.Equal(t, uint64(2), r.record(session).Place.Seq, "no_list sets no place")
	whole := wholeAfter(none, nil, ownTopic)

	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], recordsBucket+"list."+session)
	relay.Arm(100)
	stops := r.startReplica(relay.URL())
	stops.refuses(session, whole)
	require.False(t, r.hasEntry(session))
	placed := r.record(session)
	require.Equal(t, uint64(5), placed.Place.Seq, "the mail of the earlier stay went out on the old path")
	require.Equal(t, start, placed.Place.LogSeq)
	require.Equal(t, uint64(7), placed.PlaceSetFor)
	require.Zero(t, placed.MoveLost, "the record of the move names no loss")
	require.True(t, placed.FirstListOpen)

	r.putRow(session, copied(9, 7))
	first := r.ask(session, native.SessionListStatusStored, whole)
	require.Equal(t, []string{otherTopic}, first.Added)
	require.Equal(t, uint64(5), r.record(session).Place.Seq, "the mail that came since the move is not passed over")
	_, entry := r.entry(session)
	require.NotNil(t, entry.List.From)
	require.Equal(t, start, entry.List.From.LogSeq)
	require.Equal(t, logIdentity, entry.List.From.LogID)
	require.Empty(t, r.gaps(session))

	less := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &first.List.SessionListBase, Remove: []string{otherTopic}})
	next := r.ask(session, native.SessionListStatusStored, startOn(&less.List.SessionListBase))
	require.Equal(t, []string{ownTopic}, next.List.Topics, "a later sign-in is no first list")
	last := r.record(session)
	require.False(t, last.FirstListOpen)
	require.Equal(t, uint64(5), last.Place.Seq)
	require.Empty(t, r.gaps(session))
}

func TestASessionWithoutTheListOfItsStayHearsOfTheGap(t *testing.T) {
	r := startRig(t)
	const byRecord, byWord, byCopy = "ses_a", "ses_b", "ses_c"
	r.changeRecord(byRecord, func(record *stores.Session) {
		record.Place, record.PlaceSetFor = stores.CopyPosition{Seq: 2, LogSeq: 1}, 7
	})
	r.putRow(byRecord, copied(5, 3))
	r.putRow(byCopy, copied(5, 7))
	for _, session := range []string{byRecord, byWord, byCopy} {
		r.moved(session, movedHere(7, 0))
		request := startOn(nil)
		if session == byWord {
			request.PathChangeSaved = savedWord(7, logIdentity)
		}
		whole := wholeAfter(r.ask(session, native.SessionListStatusNoList, request), nil, ownTopic)
		whole.PathChangeSaved = request.PathChangeSaved
		stored := r.ask(session, native.SessionListStatusStored, whole)
		require.Nil(t, stored.Gap, "the page tells it")
		require.Equal(t, uint64(7), stored.List.CameBy)
		gaps := r.gaps(session)
		require.Len(t, gaps, 1, session)
		require.True(t, gaps[0].OpenStart)
		require.False(t, r.record(session).FirstListOpen)
	}
	require.Equal(t, uint64(2), r.record(byRecord).Place.Seq, "the place that the session has reached stays")
}

func (r *rig) firstListAfter(session string, move native.Transfer) mailrules.LogPosition {
	r.t.Helper()
	r.moved(session, move)
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	_, entry := r.entry(session)
	require.NotNil(r.t, entry.List.From, session)
	return mailrules.LogPosition{LogID: entry.List.From.LogID, LogSeq: entry.List.From.LogSeq}
}

func TestAMoveOfAnUnknownStartBringsItsGap(t *testing.T) {
	r := startRig(t)
	elsewhere := movedHere(7, 3)
	elsewhere.Change.Start.Log = "log-b"
	require.Equal(t, mailrules.LogPosition{LogID: logIdentity, LogSeq: 3}, r.firstListAfter("ses_a", sinceTheDraw(atUnknownPlace(movedHere(7, 3)))))
	require.Equal(t, mailrules.LogPosition{LogID: "log-b." + lossValue, LogSeq: 3}, r.firstListAfter("ses_b", elsewhere))
	require.Len(t, r.gaps("ses_a"), 1)
	require.Len(t, r.gaps("ses_b"), 1)
	require.Nil(t, r.record("ses_a").MaybeUpTo, "nobody else has read this mailbox")
}

func TestOnlyALossSinceTheMoveBringsAGap(t *testing.T) {
	r := startRig(t)
	r.fill(3)
	start, before := r.lastNumber(), strings.Repeat("9", 32)
	r.loses(native.FanoutLossStoreLog, native.FanoutLoss{Value: lossValue, Before: before, Through: start, At: 1, StreamID: "log-a"})
	require.Equal(t, mailrules.LogPosition{LogID: "log-a." + before, LogSeq: start}, r.firstListAfter("ses_a", movedHere(7, start)))
	require.Equal(t, mailrules.LogPosition{LogID: logIdentity, LogSeq: start}, r.firstListAfter("ses_b", sinceTheDraw(movedHere(7, start))))
	require.Len(t, r.gaps("ses_a"), 1)
	require.Empty(t, r.gaps("ses_b"))
}

func TestAStandingRecordOfAMoveStopsTheSession(t *testing.T) {
	r := startRig(t)
	const session, lost = "ses_a", "ses_b"
	list := r.signIn(session, ownTopic)
	stops := func(why string, move native.Transfer) {
		t.Helper()
		r.moved(session, move)
		for _, request := range []native.SessionListRequest{startOn(&list.SessionListBase), {Base: &list.SessionListBase, Add: []string{otherTopic}}, ending(list)} {
			r.refuses(session, request)
		}
		seq, _ := r.entry(session)
		require.Equal(t, list.ListSeq, seq, why)
	}
	stops("on its way here", openMove(7))
	stops("led back", movedAway(7))
	require.Empty(t, r.found)
	stops("nobody knows", native.Transfer{State: native.TransferUnknown})
	require.Equal(t, []lists.Case{MoveUnknown, MoveUnknown, MoveUnknown}, r.found)

	r.found = nil
	arrives := startOn(nil)
	arrives.PathChange = new(uint64(7))
	r.refuses(lost, arrives)
	require.Equal(t, []lists.Case{MoveUnknown}, r.found)
}

func TestAMoveThatWasGivenUpStopsNoSession(t *testing.T) {
	r := startRig(t)
	const cameHere, beganHere = "ses_a", "ses_b"
	r.moved(cameHere, givenUpOnItsWayBack(movedHere(7, 0)))
	r.moved(beganHere, givenUpOnItsWayBack(closedMove(nil)))
	arrives := startOn(nil)
	arrives.PathChange = new(uint64(7))
	require.Equal(t, uint64(7), r.ask(cameHere, native.SessionListStatusNoList, arrives).CameBy)
	require.Zero(t, r.signIn(beganHere, ownTopic).CameBy)
	require.Empty(t, r.found)

	r.refuses(beganHere, arrives)
	require.Equal(t, []lists.Case{MoveUnknown}, r.found)
}

func TestTheRecordOfAnotherSessionIsNotBelieved(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	other := movedHere(7, 0, otherTopic)
	other.SessionID = "ses_other"
	r.putMove(session, other)
	arrives := startOn(nil)
	arrives.PathChange = new(uint64(7))
	require.ErrorContains(t, r.refuses(session, arrives), "another session")
	list := r.signIn(session, ownTopic)
	require.Zero(t, list.CameBy)
	require.Equal(t, []string{ownTopic}, list.Topics)
	require.Empty(t, r.found)
}

func TestASessionThatComesBackHasItsReplacedSessionsAgain(t *testing.T) {
	s := startHandovers(t)
	const session, first = "ses_s", "ses_a"
	s.starts(session)
	s.startsAndLeaves(first)
	s.takes(session, first)
	left := s.lastEntry(session)
	left.FirstSeq, left.FirstWrite, left.SignIn = nil, "", false
	left.Ended, left.LeftBy = "move", new(uint64(7))
	s.plant(session, left)
	require.Empty(t, s.leadsTo(first))

	s.advance(71 * time.Hour)
	s.moved(session, movedHere(9, 0))
	none := s.ask(session, native.SessionListStatusNoList, startOn(nil))
	s.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	require.Equal(t, session, s.leadsTo(first))
	require.Empty(t, s.lastEntry(session).Ended)
}
