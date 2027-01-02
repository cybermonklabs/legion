//go:build natslive && testhooks

package catchup_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (h *mailHub) movedHere(change, start uint64, topics ...string) native.Transfer {
	id, log, now := newRequestID(), h.ids[bus.Stream], testwait.Now().Add(time.Hour).UTC()
	return native.Transfer{
		State: native.TransferClosed, TransferID: id, To: native.SideNative, OpenedAt: now, Run: newRequestID(), Log: log,
		Change: &native.TransferChange{
			TransferID: id, Place: change, Link: strings.Repeat("a", 64), At: now, Side: native.SideNative,
			Start: &native.TransferStart{Seq: start, Source: native.StartSourceServer, Log: log, Topics: append([]string{}, topics...)},
		},
	}
}

func (h *mailHub) moveKey(session string) string {
	h.t.Helper()
	subject, err := native.TransferKeySubject(session)
	require.NoError(h.t, err)
	return subject
}

func (h *mailHub) moved(session string, move native.Transfer) {
	h.t.Helper()
	move.SessionID = session
	body, err := native.EncodeTransfer(move)
	require.NoError(h.t, err)
	h.put(h.t, h.moveKey(session), body)
}

func (h *mailHub) word(change uint64) string {
	return strconv.FormatUint(change, 10) + "." + h.logName()
}

func (h *mailHub) placeOf(session string) uint64 { return h.recordOf(session).Place.Seq }

func (h *mailHub) expires(session string) {
	h.t.Helper()
	require.NoError(h.t, h.stored.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: native.SessionListPrefix + session}))
	for _, kind := range []string{"list.", "session."} {
		require.NoError(h.t, h.stored.PurgeStream(recordsStream, &natsgo.StreamPurgeRequest{Subject: recordsKey + kind + session}))
	}
}

func (h *mailHub) requireStart(session string, start uint64) {
	h.t.Helper()
	from := h.lastEntry(session).List.From
	require.NotNil(h.t, from, "each list of the stay names the start of the move")
	require.Equal(h.t, start, from.LogSeq)
}

func TestTheServicesPartOfAMove(t *testing.T) {
	t.Parallel()
	const change, start, oldCopy = 7, 3, 5

	t.Run("a session signs in while the move is open and once it is closed", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		r := h.run(runsAs{duties: true})
		program := h.session(session)
		h.grows(start)
		h.copies(session, oldCopy, 3)
		open := h.movedHere(change, start, ownTopic, otherTopic)
		open.State, open.Step, open.StepSince, open.PathLink, open.Delete = native.TransferOpen, native.TransferStepDelete, open.OpenedAt, open.Change.Link, true
		h.moved(session, open)
		program.waits(startOn(nil))
		require.Nil(t, h.value("session."+session))
		require.Empty(t, h.entries(session))

		h.moved(session, h.movedHere(change, start, ownTopic, otherTopic))
		none := program.ask(native.SessionListStatusNoList, startOn(nil))
		require.EqualValues(t, change, none.CameBy)
		first := program.ask(native.SessionListStatusStored, wholeAfter(none, nil, thirdTopic))
		require.Equal(t, []string{ownTopic, otherTopic}, first.Added, "both topics of the old path are named")
		require.Equal(t, h.word(change), first.PathChangeSaved)
		require.EqualValues(t, change, first.List.CameBy)
		require.EqualValues(t, oldCopy, h.placeOf(session), "the mail of the old path went out there")
		h.requireStart(session, start)
		require.Empty(t, h.gaps(session))

		second := program.ask(native.SessionListStatusStored, leaves(baseOf(first.List), otherTopic))
		h.requireStart(session, start)
		program.ask(native.SessionListStatusStored, startOn(baseOf(second.List)))
		h.requireStart(session, start)
		h.fanoutReads(session)
		program.beats(native.HeartbeatMailRequest{})
		r.clock.Advance(6 * time.Hour)
		h.comes("the list to be renewed", r, func() bool { return h.lastEntry(session).List.FirstSeq != nil })
		h.requireStart(session, start)
	})

	t.Run("two programs send the first list", func(t *testing.T) {
		const together, between = "ses_a", "ses_b"
		h := startMailHub(t, together, between)
		h.grows(start)
		for _, session := range []string{together, between} {
			h.moved(session, h.movedHere(change, start, otherTopic))
			h.copies(session, oldCopy, 3)
		}
		network := testnats.StartProxy(t, h.store.URLs()[0])
		first := h.run(runsAs{url: network.URL()})
		a, b := h.session(together), h.session(together)
		whole := wholeAfter(a.ask(native.SessionListStatusNoList, startOn(nil)), nil, ownTopic)
		answers := []func() listed{a.send(whole, fullScope), b.send(whole, fullScope)}
		var stored int
		for _, answer := range answers {
			if got := answer(); got.Result != nil && got.Result.Status == native.SessionListStatusStored {
				stored++
			}
		}
		require.Equal(t, 1, stored)
		for _, entry := range h.entries(together) {
			require.NotNil(t, entry.List.From)
		}
		h.requireStart(together, start)
		require.EqualValues(t, oldCopy, h.placeOf(together))

		c, d := h.session(between), h.session(between)
		whole = wholeAfter(c.ask(native.SessionListStatusNoList, startOn(nil)), nil, ownTopic)
		held := network.Withhold(recordsKey+"list."+between, "")
		late := c.send(whole, fullScope)
		testwait.Receive(t, "the first program's replica to stand still between the record and the list", held.Held())
		require.True(t, h.recordOf(between).FirstListOpen)
		require.NoError(t, first.service.LeaveQueues())
		r := h.run(runsAs{})
		got := d.insists(native.SessionListStatusStored, whole, r)
		require.Equal(t, []string{otherTopic}, got.Added)
		held.Release()
		late()
		h.requireStart(between, start)
		require.EqualValues(t, oldCopy, h.placeOf(between))
		require.Empty(t, h.gaps(between))
	})

	t.Run("the service stops between the record and the list, and mail comes meanwhile", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		h.grows(start)
		h.moved(session, h.movedHere(change, start, otherTopic))
		owed := h.keeps(session, posted{change: 3})
		network := testnats.StartProxy(t, h.store.URLs()[0])
		stops := h.run(runsAs{url: network.URL()})
		program := h.session(session)
		whole := wholeAfter(program.ask(native.SessionListStatusNoList, startOn(nil)), nil, ownTopic)
		held := network.Withhold(recordsKey+"list."+session, "")
		answer := program.send(whole, fullScope)
		testwait.Receive(t, "the replica to stand still between the record and the list", held.Held())
		h.stopsBefore(held, stops, answer)
		require.Equal(t, owed.Seq, h.placeOf(session))
		meanwhile := h.keeps(session, posted{change: change})
		r := h.run(runsAs{})
		got := program.insists(native.SessionListStatusStored, whole, r)
		require.Equal(t, []string{otherTopic}, got.Added)
		require.Equal(t, owed.Seq, h.placeOf(session), "the mail that came meanwhile is not passed over")
		require.Empty(t, h.gaps(session))
		h.requireStart(session, start)
		p := program.program(r)
		p.reads()
		require.Equal(t, []uint64{meanwhile.Seq}, p.got[session])
	})

	t.Run("mail after the move, and what comes late from before it", func(t *testing.T) {
		const session, before = "ses_a", 3
		h := startMailHub(t, session)
		h.grows(start)
		h.moved(session, h.movedHere(change, start))
		r := h.run(runsAs{})
		program := h.session(session)
		none := program.ask(native.SessionListStatusNoList, startOn(nil))
		program.ask(native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
		h.fanoutReads(session)
		first := h.keeps(session, posted{change: change})
		late := h.keeps(session, posted{change: before})
		last := h.keeps(session, posted{change: change})
		p := program.program(r)
		p.hides(late.Seq)
		page := p.reads()
		require.Equal(t, []uint64{first.Seq, last.Seq}, p.got[session], "the old path has given out the late copy")
		again := h.session(session).program(r)
		again.hides(late.Seq)
		require.Equal(t, page.Copies, again.reads().Copies, "a repeat brings the same messages")
		require.Empty(t, h.gaps(session))
		require.Equal(t, last, p.handles()[session])

		gap := native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: 2, Since: uint64(time.Now().Add(-time.Hour).UnixMilli())}
		seq := h.fanoutTellsAGap(session, gap, before)
		p.connects()
		page = p.reads()
		require.Len(t, page.Gaps, 1, "the agent is told")
		require.Equal(t, page.Gaps[0].GapID, h.gaps(session)[0].ID)
		stays := native.SessionPlace{Seq: seq, LogID: last.LogID, LogSeq: last.LogSeq}
		require.Equal(t, stays, page.Through[session], "a gap from before the move says nothing of the log")
		require.Equal(t, stays, p.handles()[session])
		require.Empty(t, h.gaps(session))
	})

	t.Run("the records come back from before the move, with mail unread", func(t *testing.T) {
		const stands, ended = "ses_a", "ses_b"
		h := startMailHub(t, stands, ended)
		h.grows(start)
		before := h.backup(recordsStream)
		r := h.run(runsAs{})
		bases, reached, unread := map[string]*native.SessionListBase{}, map[string]uint64{}, map[string]uint64{}
		for _, session := range []string{stands, ended} {
			h.moved(session, h.movedHere(change, start))
			reached[session] = h.keeps(session, posted{change: 3}).Seq
			program := h.session(session)
			none := program.ask(native.SessionListStatusNoList, startOn(nil))
			bases[session] = baseOf(program.ask(native.SessionListStatusStored, wholeAfter(none, nil, ownTopic)).List)
		}
		h.session(ended).ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(ended).List.ListID})
		for _, session := range []string{stands, ended} {
			h.fanoutReads(session)
			unread[session] = h.keeps(session, posted{change: change}).Seq
		}
		h.restores(before, "records-b")
		h.compared()
		h.fanoutReads(stands, ended)
		h.session(stands).insists(native.SessionListStatusStored, startOn(bases[stands]), r)
		b := h.session(ended)
		none := b.insists(native.SessionListStatusNoList, startOn(bases[ended]), r)
		b.insists(native.SessionListStatusStored, wholeAfter(none, bases[ended], ownTopic), r)
		for _, session := range []string{stands, ended} {
			require.Less(t, h.placeOf(session), unread[session], "the place does not pass unread mail of %s", session)
			h.fanoutReads(session)
			p := h.session(session).program(r)
			p.hides(reached[session])
			p.reads()
			require.Equal(t, []uint64{unread[session]}, p.got[session])
		}
	})
}

// TestTheServiceGivesNoMailWhileTheOldSideStillServes signs a session in and asks for its mail again and again while
// its move is open. Once the move is closed, each message from its start on comes, in order.
func TestTheServiceGivesNoMailWhileTheOldSideStillServes(t *testing.T) {
	const session, change = "ses_a", 7
	h := startFullHub(t, session)
	program, issue, topic := h.session(session), h.issues[session], h.topicOf(session)
	h.writes(session)
	start := h.lastNumber()
	said := []string{h.writes(session), h.tells(issue)}
	open := h.movedHere(change, start, topic)
	open.State, open.Step, open.StepSince, open.PathLink, open.Delete = native.TransferOpen, native.TransferStepDelete, open.OpenedAt, open.Change.Link, true
	h.moved(session, open)

	signsIn := func(request native.SessionListRequest) *native.SessionListResult {
		for range 20 {
			if got := program.call(request); got.Refusal == nil {
				return got.Result
			}
			h.service.clock.Advance(time.Second)
		}
		return nil
	}
	none := signsIn(startOn(nil))
	if none != nil {
		require.NotNil(t, signsIn(wholeAfter(*none, nil, topic)))
	}
	said = append(said, h.writes(session), h.tells(issue))
	h.passesAll()
	for range 10 {
		if got := program.asksForMail(native.SessionMailRequest{})(); got.Result != nil {
			require.Empty(t, textsOf(got.Result.Copies), "the service gives mail while the old side still serves")
		}
		h.service.clock.Advance(time.Second)
	}
	require.Nil(t, none, "the service signs the session in while the old side still serves")

	h.moved(session, h.movedHere(change, start, topic))
	first := program.insists(native.SessionListStatusNoList, startOn(nil), h.service)
	stored := program.insists(native.SessionListStatusStored, wholeAfter(first, nil), h.service)
	require.Equal(t, []string{topic}, stored.Added)
	said = append(said, h.writes(session), h.tells(issue))
	h.passesAll()
	require.Equal(t, said, textsOf(h.hears(session).copies[session]), "each message from the start of the move on, in order")
}

func TestWhichListIsTheFirstAfterAMove(t *testing.T) {
	t.Parallel()
	const change, start = 7, 3

	t.Run("a session that returns after a long time", func(t *testing.T) {
		const quiet, hears = "ses_a", "ses_b"
		h := startMailHub(t, quiet, hears)
		h.grows(start)
		r := h.run(runsAs{})
		for _, session := range []string{quiet, hears} {
			h.moved(session, h.movedHere(change, start, ownTopic, otherTopic))
			program := h.session(session)
			none := program.ask(native.SessionListStatusNoList, startOn(nil))
			first := program.ask(native.SessionListStatusStored, wholeAfter(none, nil, thirdTopic))
			program.ask(native.SessionListStatusStored, leaves(baseOf(first.List), otherTopic))
			if session == hears {
				h.copies(session, 5, change)
			}
			h.expires(session)
			returns := startOn(nil)
			returns.PathChangeSaved = h.word(change)
			whole := wholeAfter(program.insists(native.SessionListStatusNoList, returns, r), nil, ownTopic, thirdTopic)
			whole.PathChangeSaved = returns.PathChangeSaved
			got := program.insists(native.SessionListStatusStored, whole, r)
			require.Empty(t, got.Added, "a topic that the agent has ended stays ended")
			require.Equal(t, []string{ownTopic, thirdTopic}, got.List.Topics)
			require.Len(t, h.gaps(session), 1, session)
			require.Nil(t, h.lastEntry(session).List.From, "it is no first list")
		}
	})

	t.Run("a first list that comes late or whose start says nothing", func(t *testing.T) {
		const late, unknown, elsewhere = "ses_a", "ses_b", "ses_c"
		h := startMailHub(t, late, unknown, elsewhere)
		h.grows(start + 4)
		require.NoError(t, h.stored.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: start + 3}))
		nowhere, away := h.movedHere(change, start, ownTopic), h.movedHere(change, start, ownTopic)
		nowhere.Change.Start.Source, nowhere.Change.Start.Reason = native.StartSourceNone, native.FloorUnknownExpired
		away.Change.Start.Log = "log-z"
		h.run(runsAs{})
		for session, row := range map[string]struct {
			move native.Transfer
			log  string
		}{
			late: {h.movedHere(change, start, ownTopic), h.logName()}, unknown: {nowhere, h.logName()}, elsewhere: {away, "log-z." + lossValue},
		} {
			h.moved(session, row.move)
			program := h.session(session)
			none := program.ask(native.SessionListStatusNoList, startOn(nil))
			got := program.ask(native.SessionListStatusStored, wholeAfter(none, nil, otherTopic))
			require.Equal(t, []string{ownTopic}, got.Added, session)
			require.Len(t, h.gaps(session), 1, session)
			h.requireStart(session, start)
			require.Equal(t, row.log, h.lastEntry(session).List.From.LogID, session)
		}
	})

	t.Run("both stores come back from before the first list", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		h.grows(start)
		h.moved(session, h.movedHere(change, start, ownTopic))
		log, records := h.backup(bus.Stream), h.backup(recordsStream)
		r := h.run(runsAs{})
		program := h.session(session)
		first := program.ask(native.SessionListStatusStored, wholeAfter(program.ask(native.SessionListStatusNoList, startOn(nil)), nil, otherTopic))
		saved := first.PathChangeSaved
		h.restores(log, "log-b")
		h.restores(records, "records-b")
		h.compared()
		h.fanoutPassesAll()
		again := startOn(baseOf(first.List))
		again.PathChangeSaved = saved
		none := program.insists(native.SessionListStatusNoList, again, r)
		whole := wholeAfter(none, baseOf(first.List), ownTopic, otherTopic)
		whole.PathChangeSaved = saved
		got := program.insists(native.SessionListStatusStored, whole, r)
		require.Empty(t, got.Added, "no topic is added a second time")
		h.requireStart(session, start)
		require.Len(t, h.gaps(session), 1)
	})

	t.Run("a session that moved here, back and here again", func(t *testing.T) {
		const session, here, back, again = "ses_a", 3, 4, 5
		h := startMailHub(t, session)
		h.grows(start)
		h.moved(session, h.movedHere(here, start))
		r := h.run(runsAs{})
		program := h.session(session)
		first := program.ask(native.SessionListStatusStored, wholeAfter(program.ask(native.SessionListStatusNoList, startOn(nil)), nil, ownTopic))
		left := h.lastEntry(session).List
		left.Topics, left.Ended, left.LeftBy, left.ListID = []string{}, "move", new(uint64(back)), newRequestID()
		h.plants(session, left)
		h.fanoutReads(session)
		h.moved(session, h.movedHere(again, h.lastNumber(), thirdTopic))

		arrives := startOn(baseOf(first.List))
		arrives.PathChangeSaved = h.word(here)
		none := program.insists(native.SessionListStatusNoList, arrives, r)
		require.EqualValues(t, again, none.CameBy, "the answer names the last move")
		require.Nil(t, none.Lacks, "no project has come back")
		whole := wholeAfter(none, baseOf(first.List), ownTopic)
		whole.PathChangeSaved = arrives.PathChangeSaved
		got := program.insists(native.SessionListStatusStored, whole, r)
		require.EqualValues(t, again, got.List.CameBy)
		require.Equal(t, []string{ownTopic, thirdTopic}, got.List.Topics)
		require.Equal(t, []string{thirdTopic}, got.Added)
		next := program.insists(native.SessionListStatusChanged, arrives, r)
		require.EqualValues(t, again, next.List.CameBy, "the program has stopped before it saved that list")
	})
}

func TestAMoveThatCannotBeRead(t *testing.T) {
	const never, stayed, returned, lost, unsure = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e"
	const first, back, last = 3, 4, 5
	const cases = `envoy_catchup_cases_total{case="move_unknown"}`
	h := startMailHub(t, never, stayed, returned, lost, unsure)
	r := h.run(runsAs{})
	arrives := func(change uint64, base *native.SessionListBase) native.SessionListRequest {
		request := startOn(base)
		request.PathChange = new(change)
		return request
	}
	signsIn := func(session string, change uint64) (base *native.SessionListBase, word string) {
		t.Helper()
		h.moved(session, h.movedHere(change, 0))
		program := h.session(session)
		whole := wholeAfter(program.insists(native.SessionListStatusNoList, arrives(change, nil), r), nil, ownTopic)
		whole.PathChange = new(change)
		stored := program.insists(native.SessionListStatusStored, whole, r)
		return baseOf(stored.List), stored.PathChangeSaved
	}
	unread := func(session string) {
		t.Helper()
		h.put(t, h.moveKey(session), []byte("{}"))
	}
	a := h.session(never)
	unread(never)
	stands := a.signIn(ownTopic)
	a.ask(native.SessionListStatusStored, arrives(0, baseOf(stands)))

	base, word := signsIn(stayed, last)
	unread(stayed)
	known := arrives(last, base)
	known.PathChangeSaved = word
	h.session(stayed).ask(native.SessionListStatusStored, known)

	base, _ = signsIn(returned, first)
	left := h.lastEntry(returned).List
	left.Topics, left.Ended, left.LeftBy, left.ListID = []string{}, "move", new(uint64(back)), newRequestID()
	h.plants(returned, left)
	require.Equal(t, listentry.MoveEnd, h.lastEntry(returned).Kind())
	_, word = signsIn(returned, last)
	unread(returned)
	seq := h.lastEntry(returned).seq
	older := arrives(first, base)
	older.PathChangeSaved = word
	h.session(returned).waits(older)
	require.Equal(t, seq, h.lastEntry(returned).seq, "a program that holds its first token changes nothing")

	base, _ = signsIn(lost, last)
	require.NoError(t, h.stored.PurgeStream("KV_"+native.TransfersBucket, &natsgo.StreamPurgeRequest{Subject: h.moveKey(lost)}))
	h.session(lost).waits(arrives(last, base))
	found := r.metric(t, cases)
	require.NotZero(t, found)

	base, _ = signsIn(unsure, last)
	h.moved(unsure, native.Transfer{State: native.TransferUnknown})
	h.session(unsure).waits(arrives(last, base))
	require.Greater(t, r.metric(t, cases), found)
}
