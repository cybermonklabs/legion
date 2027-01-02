//go:build natslive

package calls

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestAListIsReadOnlyOnceFanoutNamesIt(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	before := r.stands(session)
	require.Equal(t, native.HeartbeatMailStateKnown, before.State)
	require.Equal(t, mailIdentity, before.MailboxID)
	require.Equal(t, logIdentity, before.LogID)
	require.Nil(t, before.ListSeq)
	require.Empty(t, before.ListWrite)
	require.False(t, before.ListRead)
	require.Equal(t, map[string]uint64{session: 0}, before.Newest)
	require.False(t, r.hasEntry(session), "a heartbeat writes no list")

	list := r.signIn(session, ownTopic)
	taken := r.stands(session)
	require.Equal(t, list.ListSeq, *taken.ListSeq)
	require.Equal(t, list.Write, taken.ListWrite)
	require.False(t, taken.ListRead, "the list is finished, and fan-out has not read it")

	r.fanoutReads(session, copied(5, 0))
	read := r.stands(session)
	require.True(t, read.ListRead)
	require.Equal(t, map[string]uint64{session: 5}, read.Newest)

	newer := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Add: []string{otherTopic}}).List
	changed := r.stands(session)
	require.Equal(t, newer.ListSeq, *changed.ListSeq)
	require.False(t, changed.ListRead)

	r.fanoutReads(session, copied(5, 0))
	r.advance(7 * time.Hour)
	require.Greater(t, r.renews(session), newer.ListSeq)
	renewed := r.stands(session)
	require.Equal(t, newer.ListSeq, *renewed.ListSeq, "a renewal keeps the number of the list")
	require.Equal(t, newer.Write, renewed.ListWrite)
	require.False(t, renewed.ListRead)
	r.fanoutReads(session, copied(5, 0))
	require.True(t, r.stands(session).ListRead)
}

func TestARowOfAnEarlierLogLeavesTheListUnread(t *testing.T) {
	r := startRig(t)
	const session, logBefore = "ses_a", "log-before." + lossValue
	list := r.signIn(session, ownTopic)
	r.fanoutReads(session, copied(5, 0))
	_, row, err := r.store.ReadFanoutRow(r.context(), session)
	require.NoError(t, err)
	named := *row.List
	named.LogID = logBefore
	for _, log := range []string{logBefore, logIdentity} {
		row.LogID, row.List = log, &named
		r.putRow(session, row)
		mail := r.stands(session)
		require.Equal(t, list.ListSeq, *mail.ListSeq)
		require.False(t, mail.ListRead, "fan-out has not stored a row with this list under the present log: %s", log)
		require.False(t, mail.Gaps)
	}
	r.fanoutReads(session, copied(5, 0))
	require.True(t, r.stands(session).ListRead)
}

func TestAClosedTopicIsTakenOffBeforeTheAnswer(t *testing.T) {
	r := startRig(t)
	const session, stopped = "ses_a", "ses_b"
	r.listsPrivate()
	list := r.signIn(session, ownTopic, publicTopic)
	r.signIn(stopped, ownTopic, publicTopic)
	require.Equal(t, []string{ownTopic, publicTopic}, list.Topics)
	marks := func(name string) stores.WholeWanted {
		mark := stores.WholeWanted{Every: true, Since: r.clock.Now().UnixMilli()}
		r.changeCopy(name, func(copied *stores.ListCopy) { copied.WholeWanted = &mark })
		return mark
	}
	mark := marks(session)

	r.unfinishesList()
	unread := r.stands(session)
	require.Equal(t, list.ListSeq, *unread.ListSeq, "what cannot be read closes nothing")
	require.Empty(t, unread.TakenOff)

	r.listsPrivate("BETA")
	takenOff := map[string][]string{native.SessionTopicReasonPrivateProject: {publicTopic}}
	closed := r.stands(session)
	require.Equal(t, takenOff, closed.TakenOff)
	require.Greater(t, *closed.ListSeq, list.ListSeq)
	seq, entry := r.entry(session)
	require.Equal(t, *closed.ListSeq, seq)
	require.Equal(t, entry.Write, closed.ListWrite)
	require.Equal(t, []string{ownTopic}, entry.List.Topics)
	require.Equal(t, takenOff, entry.List.TakenOff)
	require.False(t, entry.List.SignIn)
	require.Equal(t, list.ListID, entry.List.ListID)
	require.Equal(t, mark.Since, r.copy(session).WholeWanted.Since, "a list that no program sent is no whole one")
	require.Equal(t, closed, r.stands(session), "it stays until the host has it, and is written once")

	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], native.SessionListPrefix+stopped)
	relay.Arm(100)
	marks(stopped)
	stops := r.startReplica(relay.URL())
	_, _, err := stops.calls.MailStands(r.context(), stops.conn, stopped)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	writing := r.copy(stopped).Writing
	require.NotNil(t, writing)
	require.Equal(t, string(lists.Closed), writing.Why)
	r.advance(6 * time.Second)
	require.Equal(t, takenOff, r.stands(stopped).TakenOff)
	finished := r.copy(stopped)
	require.Nil(t, finished.Writing)
	require.Equal(t, writing.Write, finished.Newest.Write)
	require.NotNil(t, finished.WholeWanted, "whoever finishes it leaves the mark")

	saved := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{
		Base: &native.SessionListBase{LogID: closed.LogID, ListSeq: *closed.ListSeq, Write: closed.ListWrite}, Saved: []string{publicTopic},
	})
	require.Empty(t, saved.List.TakenOff)
	require.Empty(t, r.stands(session).TakenOff)
}

func TestTakeOffSaysWhetherTheLogTookAnEntry(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.listsPrivate()
	r.signIn(session, ownTopic, publicTopic)
	takes := func() bool {
		t.Helper()
		took, err := r.calls.TakeOff(r.context(), r.conn, session)
		require.NoError(t, err)
		return took
	}
	require.False(t, takes(), "no topic is closed")
	r.listsPrivate("BETA")
	require.True(t, takes(), "the log takes the list without the closed topic")
	_, entry := r.entry(session)
	require.Equal(t, []string{ownTopic}, entry.List.Topics)
	require.False(t, takes(), "the closed topic is off already")
}

func TestARestoreWantsTheNamesAgain(t *testing.T) {
	r := startRig(t)
	const session, replaced = "ses_a", "ses_b"
	list := r.signIn(session, ownTopic)
	require.False(t, r.stands(session).ReplacesWanted)
	r.changeRecord(session, func(record *stores.Session) { record.StatedRecordsID = "records-before" })
	require.True(t, r.stands(session).ReplacesWanted)
	same := r.ask(session, native.SessionListStatusStored, startOn(&list.SessionListBase)).List
	require.True(t, r.stands(session).ReplacesWanted, "this sign-in names nobody")
	named := startOn(&same.SessionListBase)
	named.Replaces = []string{}
	r.ask(session, native.SessionListStatusStored, named)
	require.False(t, r.stands(session).ReplacesWanted)

	r.changeRecord(replaced, func(record *stores.Session) { record.StatedRecordsID = recordsID })
	r.plant(replaced, r.handover(replaced, session, 0))
	stands := r.stands(replaced)
	require.True(t, stands.ReplacesWanted, "the session runs, though another one has its mail")
	require.NotNil(t, stands.ListSeq)
}

func TestNewestNamesOnlyUnfinishedMailboxesThatLeadHere(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.signIn(session, ownTopic)
	r.fanoutReads(session, copied(5, 0))
	newest := func() map[string]uint64 { return r.stands(session).Newest }
	replaced := func(name, to string, cameBy, place uint64) {
		r.plant(name, r.handover(name, to, cameBy))
		r.putRow(name, copied(5, cameBy))
		r.changeRecord(name, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: place, LogSeq: 1} })
	}
	marks := func(name string, change uint64) {
		key, err := native.FanoutBehindKey(topology.FanoutSliceOf(name), name)
		r.putFanout(key, err, native.FanoutBehind{
			LogID: logIdentity, LogSeq: 1, List: json.RawMessage("{}"), ListLogSeq: 1, ListLogID: logIdentity, ListWriteID: ownWrite, ListCountFrom: 1,
			Change: change, Reason: native.FanoutBehindCopiesInLine,
		}.Encode)
	}
	replaced("ses_through", "ses_waits", 0, 3)
	replaced("ses_waits", session, 0, 3)
	replaced("ses_read", session, 0, 5)
	replaced("ses_elsewhere", "ses_x", 0, 3)
	replaced("ses_behind", session, 7, 5)
	marks("ses_behind", 7)
	replaced("ses_was_behind", session, 7, 5)
	marks("ses_was_behind", 3)
	replaced("ses_slept", session, 0, 5)
	r.changeRecord("ses_slept", func(record *stores.Session) { record.MailboxID = "mail-before." + lossValue })
	r.signIn("ses_back", ownTopic)
	r.putRow("ses_back", copied(5, 0))
	r.changeRecord(session, func(record *stores.Session) {
		record.Unfinished = []string{"ses_through", "ses_waits", "ses_read", "ses_elsewhere", "ses_behind", "ses_was_behind", "ses_slept", "ses_back"}
	})
	require.Equal(t, map[string]uint64{
		session: 5, "ses_through": 5, "ses_waits": 5, "ses_read": 5, "ses_behind": 5, "ses_was_behind": 5, "ses_slept": 5,
	}, newest(), "until fan-out has passed a handover, mail still goes into the old mailbox")
	r.fanoutPasses(r.lastNumber())
	require.Equal(t, map[string]uint64{session: 5, "ses_through": 5, "ses_waits": 5, "ses_behind": 5, "ses_slept": 5}, newest())

	const renewed = "ses_renewed"
	r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{renewed} })
	r.fill(int(25 - r.lastNumber()))
	again := r.handover(renewed, session, 0)
	again.FirstSeq, again.FirstWrite = new(uint64(10)), firstWrite
	require.Equal(t, uint64(26), r.plant(renewed, again))
	r.putRow(renewed, copied(5, 0))
	r.changeRecord(renewed, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: 5, LogSeq: 1} })
	r.fanoutPasses(25)
	require.Contains(t, newest(), renewed, "its first number is passed, its own one is not")
	r.fanoutPasses(26)
	require.NotContains(t, newest(), renewed)
	r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{renewed} })
	r.changeCopy(renewed, func(copied *stores.ListCopy) {
		copied.Writing = &stores.WritingList{
			LogID: logIdentity, Write: ownWrite, Count: 2, After: 26, WriteBefore: copied.Newest.Write, Why: string(lists.Lost), Above: 26,
			Since: r.clock.Now().UnixMilli(), List: copied.Newest.List,
		}
	})
	r.fanoutPasses(1000)
	require.Contains(t, newest(), renewed, "nobody knows yet at which number the handover will stand")
}

func TestAnOldCopyOfAReplacedSessionIsPutRightFirst(t *testing.T) {
	r := startRig(t)
	const session, replaced = "ses_a", "ses_b"
	r.signIn(session, ownTopic)
	r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	r.signIn(replaced, ownTopic)
	restored := r.copy(replaced)
	restored.RecordsID = "records-before"
	r.plant(replaced, r.handover(replaced, session, 0))
	r.fanoutReads(replaced, copied(5, 0))
	r.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = restored })
	require.Equal(t, map[string]uint64{session: 0, replaced: 5}, r.stands(session).Newest)
	require.Equal(t, recordsID, r.copy(replaced).RecordsID)
}

func TestAReplacedSessionWithoutACopyHasNoListOnlyOnceItWasLookedFor(t *testing.T) {
	r := startRig(t)
	const session, replaced = "ses_a", "ses_b"
	r.signIn(session, ownTopic)
	replaces := func() {
		r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	}
	replaces()
	r.signIn(replaced, ownTopic)
	older := r.copy(replaced)
	older.RecordsID = "records-before"
	r.plant(replaced, r.handover(replaced, session, 0))
	r.fanoutReads(replaced, copied(5, 0))
	stood := r.copy(replaced)
	waits := func(why string) {
		t.Helper()
		_, _, err := r.calls.MailStands(r.context(), r.conn, session)
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again, why)
	}
	without := func(change func(*stores.Duty)) {
		t.Helper()
		require.NoError(t, r.js.PurgeStream(recordsConfig(recordsID).Name, &nats.StreamPurgeRequest{Subject: recordsBucket + "list." + replaced}))
		r.changeDuty(func(duty *stores.Duty) {
			duty.DoneFor, duty.UncopiedFor, duty.Open = nil, nil, nil
			change(duty)
		})
	}

	without(func(*stores.Duty) {})
	waits("nobody has looked for its list yet")
	without(func(duty *stores.Duty) { duty.UncopiedFor, duty.Open = r.presentStores(), []string{replaced} })
	waits("its list could not be compared")
	without(func(duty *stores.Duty) { duty.DoneFor, duty.Open = r.presentStores(), []string{replaced} })
	waits("its list could not be compared, though all others were")
	r.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = stood })
	require.Equal(t, map[string]uint64{session: 0, replaced: 5}, r.stands(session).Newest)
	without(func(duty *stores.Duty) { duty.UncopiedFor = r.presentStores() })
	require.Equal(t, map[string]uint64{session: 0}, r.stands(session).Newest, "the mark says that the log and fan-out were asked for it")
	r.namesStand(session, []int{0}, replaced)
	r.advance(time.Minute)
	r.stands(session)
	r.namesStand(session, nil)

	replaces()
	r.changeCopy(replaced, func(copied *stores.ListCopy) {
		*copied = stores.ListCopy{RecordsID: "records-before", LogID: logIdentity}
	})
	r.changeDuty(func(duty *stores.Duty) { duty.UncopiedFor = nil })
	require.Equal(t, map[string]uint64{session: 0, replaced: 5}, r.stands(session).Newest, "a copy out of a backup says nothing about the present list")
	r.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = older })
	r.changeDuty(func(duty *stores.Duty) { duty.UncopiedFor = r.presentStores() })
	require.Equal(t, map[string]uint64{session: 0, replaced: 5}, r.stands(session).Newest, "the mark says nothing about a session that has a copy")

	without(func(*stores.Duty) {})
	network := testnats.StartProxy(t, r.cluster.URLs()[0])
	reads := r.startReplica(network.URL())
	held := network.Withhold("", "duty.lists")
	answer := make(chan error, 1)
	go func() {
		_, _, err := reads.calls.MailStands(r.context(), reads.conn, session)
		answer <- err
	}()
	testwait.Receive(t, "the replica to stand still after it has found no copy", held.Held())
	r.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = stood })
	r.changeDuty(func(duty *stores.Duty) { duty.UncopiedFor = r.presentStores() })
	held.Release()
	var again *lists.TryAgain
	require.ErrorAs(t, testwait.Receive(t, "the answer", answer), &again, "its list was found after the replica had looked for it")
}

func TestOnlyARenewalLetsAHeartbeatPass(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	list := r.signIn(session, ownTopic)
	for _, why := range []lists.Why{lists.Renewal, lists.Change} {
		r.beginsToWrite(session, list, why)
		r.refuses(session, native.SessionListRequest{Base: &list.SessionListBase, Add: []string{otherTopic}})
		if why == lists.Renewal {
			require.Equal(t, list.ListSeq, *r.stands(session).ListSeq)
			continue
		}
		_, _, err := r.calls.MailStands(r.context(), r.conn, session)
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again)
	}
	seq, _ := r.entry(session)
	require.Equal(t, list.ListSeq, seq)
}

func TestATopicThatClosesDuringARenewalIsNotToldAsFollowed(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.listsPrivate()
	list := r.signIn(session, ownTopic, publicTopic)
	r.listsPrivate("BETA")
	r.beginsToWrite(session, list, lists.Renewal)
	_, _, err := r.calls.MailStands(r.context(), r.conn, session)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)

	r.changeCopy(session, func(copied *stores.ListCopy) { copied.Writing = nil })
	require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {publicTopic}}, r.stands(session).TakenOff)
}

func TestTheMailPartTellsOfWhatIsNotConfirmed(t *testing.T) {
	r := startRig(t)
	const session, replaced = "ses_a", "ses_b"
	r.signIn(session, ownTopic)
	r.fanoutReads(session, copied(5, 0))
	quiet := r.stands(session)
	require.False(t, quiet.Gaps)
	require.False(t, quiet.GivenAgain)
	r.plant(replaced, r.handover(replaced, session, 0))
	r.fanoutPasses(r.lastNumber())
	r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	require.NotContains(t, r.stands(session).Newest, replaced)

	gaps, err := stores.EncodeGaps([]stores.StoredGap{{
		ID: gapID, Kind: native.SessionMailGapKindLost, Session: replaced, MailboxID: mailIdentity, Since: 1, OpenStart: true, Noted: true,
	}})
	require.NoError(t, err)
	gives := map[string]func(*stores.Session){
		"a stretch": func(record *stores.Session) {
			record.GivenAgain = json.RawMessage(`{"mailbox_id":"` + mailIdentity + `","next":1,"to":2,"since":1,"given_at":1}`)
		},
		"a late copy": func(record *stores.Session) { record.Late = json.RawMessage(`[{"seq":1,"log_seq":1,"given_at":1}]`) },
	}
	for _, name := range []string{replaced, session} {
		r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
		r.changeRecord(name, func(record *stores.Session) { record.Gaps = gaps })
		stands := r.stands(session)
		require.True(t, stands.Gaps, name)
		require.False(t, stands.GivenAgain, name)
		r.changeRecord(name, func(record *stores.Session) { record.Gaps = nil })
		for what, gives := range gives {
			r.changeRecord(name, gives)
			stands = r.stands(session)
			require.False(t, stands.Gaps, name)
			require.True(t, stands.GivenAgain, "%s of %s", what, name)
			r.changeRecord(name, func(record *stores.Session) { record.GivenAgain, record.Late = nil, nil })
		}
	}
	require.Equal(t, map[string]uint64{session: 5}, r.stands(session).Newest)
}

func TestARowFromBeforeALossOfTheMailboxesNamesNoCopyThatIsGone(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.signIn(session, ownTopic)
	row := copied(5, 0)
	row.MailboxID = "mail-before." + lossValue
	r.fanoutReads(session, row)
	require.Equal(t, map[string]uint64{session: 0}, r.stands(session).Newest, "the mailboxes hold nothing")

	r.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: strings.Repeat("f", 32), Before: lossValue, Through: 3, At: 1, StreamID: "mail-a"})
	row = copied(5, 0)
	row.Steps = []uint64{3, 0}
	r.fanoutReads(session, row)
	after := r.stands(session)
	require.Equal(t, map[string]uint64{session: 3}, after.Newest)
	require.True(t, after.Gaps, "the first answer after a loss tells of it")
}

func TestAHeartbeatThatCannotReadAReplacedSessionHasNoAnswer(t *testing.T) {
	r := startRig(t)
	const session, replaced = "ses_a", "ses_b"
	r.signIn(session, ownTopic)
	waits := func() {
		r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	}
	waits()
	require.Equal(t, map[string]uint64{session: 0}, r.stands(session).Newest)
	require.Empty(t, r.found)
	waits()
	r.put(recordsBucket+"list."+replaced, []byte("{}"))
	_, _, err := r.calls.MailStands(r.context(), r.conn, session)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Equal(t, []lists.Case{ReplacedUnread}, r.found, "it lasts until somebody puts the value right, so an operator has to hear of it")
}
