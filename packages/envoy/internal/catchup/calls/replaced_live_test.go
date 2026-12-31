//go:build natslive

package calls

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheOwnMailWaitsAMinuteForReplacedSessions(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	own, others := s.holds(session, nil).Seq, s.holds(replaced, nil).Seq
	s.fanoutPasses(s.lastNumber())

	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], "unused")
	var moves []struct {
		at    time.Time
		ahead time.Duration
	}
	relay.ShiftTimes(func(at time.Time) time.Time {
		s.moving.Lock()
		defer s.moving.Unlock()
		ahead := time.Duration(0)
		for _, move := range moves {
			if !at.Before(move.at) {
				ahead = move.ahead
			}
		}
		return at.Add(ahead)
	})
	p := s.equips(s.startReplica(relay.URL()))
	passes := func(d time.Duration) {
		s.advance(d)
		s.moving.Lock()
		defer s.moving.Unlock()
		moves = append(moves, struct {
			at    time.Time
			ahead time.Duration
		}{testwait.Now(), s.ahead})
	}
	page := func() native.SessionMailPage {
		t.Helper()
		page, err := s.mailOf(s.context(), p, session, nil)
		require.NoError(t, err)
		return page
	}
	waits := func(why string) {
		t.Helper()
		got := page()
		require.Equal(t, map[string]uint64{replaced: others}, reached(got), why)
		require.Equal(t, map[string][]uint64{replaced: {others}}, seqsOf(got), why)
		require.NotZero(t, got.RetryAfterMs)
	}
	comes := func(why string) {
		t.Helper()
		got := page()
		require.Equal(t, map[string]uint64{replaced: others, session: own}, reached(got), why)
		require.Equal(t, []string{replaced, session}, sessionsOf(got), why)
	}

	first := s.plant(replaced, s.handover(replaced, session, 0))
	waits("fan-out has not passed the handover")
	passes(59 * time.Second)
	waits("a minute has not passed")
	passes(2 * time.Second)
	comes("a minute has passed")

	renewed := s.handover(replaced, session, 0)
	renewed.FirstSeq, renewed.FirstWrite = &first, s.copy(replaced).Newest.Write
	s.plant(replaced, renewed)
	comes("a renewal is no new handover")

	require.NoError(t, s.js.DeleteMsg(bus.Stream, first))
	s.plant(replaced, renewed)
	waits("the log had lost the handover, so mail could go into the old mailbox again")
	passes(61 * time.Second)
	comes("a minute after it stood again")
	s.fanoutPasses(s.lastNumber())
	s.plant(replaced, s.handover(replaced, session, 0))
	s.fanoutPasses(s.lastNumber())
	s.changeRecord(replaced, func(record *stores.Session) {
		record.OthersPlace = json.RawMessage(fmt.Sprintf(`{"seq":%d,"log_seq":1}`, others))
	})
	require.Equal(t, map[string]uint64{session: own}, reached(page()), "a finished mailbox holds up nothing")

	const crowded = "ses_c"
	s.signIn(crowded, ownTopic)
	var names []string
	var known []map[string]any
	for i := range 65 {
		name := fmt.Sprintf("ses_old_%02d", i)
		s.plant(name, s.handover(name, crowded, 0))
		names = append(names, name)
		known = append(known, map[string]any{"session": name, "since": 1})
	}
	body, err := json.Marshal(map[string]any{"v": 1, "sessions": known, "left_out": 0})
	require.NoError(t, err)
	s.put(recordsBucket+"replaced."+crowded, body)
	s.changeRecord(crowded, func(record *stores.Session) {
		record.Unfinished = nil
		for i := range names {
			record.Unfinished = append(record.Unfinished, names[len(names)-1-i])
		}
	})
	got := s.mail(crowded, nil)
	require.Equal(t, append([]string{crowded}, names[:replacedMax]...), keysOf(got.Through), "the newest ones, whose minute has passed")
	require.Equal(t, uint64(65-replacedMax), got.MoreMailboxes)
}

func TestAMailboxIsReadOnlyWhileItsChainLeadsHere(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	own := s.holds(session, nil).Seq
	stay := uint64(7)
	leads := func(name, to string) uint64 {
		s.plant(name, s.handover(name, to, stay))
		return s.holds(name, func(message *nats.Msg) { message.Header.Set(native.HeaderChange, "7") }).Seq
	}
	far, near := leads("ses_far", "ses_near"), leads("ses_near", session)
	leads("ses_gone", "ses_x")
	s.fanoutPasses(s.lastNumber())
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{"ses_far", "ses_near", "ses_gone"} })
	page := s.mail(session, nil)
	require.Equal(t, map[string]uint64{session: own, "ses_far": far, "ses_near": near}, reached(page))
	require.NotContains(t, seqsOf(page), "ses_gone")

	s.marks("ses_near", stay-1)
	require.Contains(t, reached(s.mail(session, nil)), session, "that mark is of an earlier stay")
	s.marks("ses_near", stay)
	page = s.mail(session, nil)
	require.Equal(t, map[string]uint64{"ses_far": far, "ses_near": near}, reached(page), "mail from before the handover is still on its way")
	require.NotZero(t, page.RetryAfterMs)

	back := s.handover("ses_near", "", stay)
	back.Handover = nil
	s.plant("ses_near", back)
	require.Equal(t, map[string]uint64{session: own}, reached(s.mail(session, nil)), "the way leads to a session that has its own mail again")
}

func TestWhatTheReplacedSessionCouldNotSeeIsToldOnce(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, itself, another, hidden = "ses_a", "ses_b", "ses_c", "ses_d"
	const topic = "notifications.dispatch.issue.SECRET-1.comment"
	s.listsPrivate("SECRET")
	s.signIn(session, ownTopic)
	s.replaces(session, itself, another, hidden)
	places := map[string][]native.SessionPlace{}
	for _, name := range []string{itself, another} {
		for range 3 {
			places[name] = append(places[name], s.holds(name, nil))
		}
	}
	places[hidden] = []native.SessionPlace{s.holds(hidden, nil), s.holdsOf(hidden, topic, "SECRET", envelopeOn(topic, sentFrom), nil), s.holds(hidden, nil)}
	at := func(place native.SessionPlace) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"seq":%d,"log_seq":%d}`, place.Seq, place.LogSeq))
	}
	s.changeRecord(itself, func(record *stores.Session) {
		record.Place, record.PassedUnseen = stores.CopyPosition{Seq: places[itself][1].Seq, LogSeq: places[itself][1].LogSeq}, at(places[itself][0])
	})
	for _, name := range []string{another, hidden} {
		s.changeRecord(name, func(record *stores.Session) {
			record.OthersPlace, record.OthersPassedUnseen = at(places[name][1]), at(places[name][1])
		})
	}
	lost := func(page native.SessionMailPage) map[string]uint64 {
		out := map[string]uint64{}
		for _, gap := range page.Gaps {
			require.Equal(t, native.SessionMailGapKindLost, gap.Kind)
			require.True(t, gap.OpenStart)
			out[gap.Session] = gap.LastLost
		}
		return out
	}
	page := s.mail(session, nil)
	require.Equal(t, map[string]uint64{itself: places[itself][0].Seq, another: places[another][1].Seq}, lost(page), "this one may not see the hidden copy either")
	require.Equal(t, map[string][]uint64{itself: {places[itself][2].Seq}, another: {places[another][2].Seq}, hidden: {places[hidden][2].Seq}}, seqsOf(page))
	require.Empty(t, s.gaps(session), "a lost gap stands in the record of the mailbox's session")
	require.Equal(t, append(s.gapIDs(itself), s.gapIDs(another)...), toldIn(page))
	require.Equal(t, toldIn(page), toldIn(s.mail(session, nil)))
	for _, name := range []string{itself, another} {
		s.changeRecord(name, func(record *stores.Session) { record.Gaps = nil })
	}
	require.Empty(t, s.mail(session, nil).Gaps)
}

func TestAHeartbeatTakesAFinishedNameOut(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, finished, waiting, elsewhere = "ses_a", "ses_b", "ses_c", "ses_d"
	s.signIn(session, ownTopic)
	s.replaces(session, finished, waiting)
	s.plant(elsewhere, s.handover(elsewhere, "ses_x", 0))
	s.fanoutPasses(s.lastNumber())
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = append(record.Unfinished, elsewhere) })
	left := s.holds(waiting, nil).Seq
	written := s.last(recordsStream)
	looks := func(writes uint64) {
		t.Helper()
		require.Equal(t, map[string]uint64{session: 0, waiting: left}, s.stands(session).Newest)
		require.Equal(t, written+writes, s.last(recordsStream))
	}
	looks(1)
	s.namesStand(session, []int{0, 2}, finished, waiting, elsewhere)
	looks(1)
	s.advance(time.Minute / 2)
	looks(1)
	s.namesStand(session, []int{0, 2}, finished, waiting, elsewhere)
	s.advance(time.Minute / 2)
	looks(2)
	s.namesStand(session, nil, waiting)
	looks(2)
}

func TestAHeartbeatNamesACopyThatStillStands(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	for range 4 {
		s.holds(session, nil)
	}
	numbers := s.numbers[session]
	values := 0
	for _, each := range []struct {
		through uint64
		stands  []uint64
	}{{numbers[3] + 5, numbers}, {numbers[1], numbers[:2]}} {
		values++
		s.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: strings.Repeat(fmt.Sprint(values), 32), Before: lossValue, Through: each.through, At: 5, StreamID: "mail-a"})
		s.changeRecord(session, func(record *stores.Session) { record.MailboxID, record.Gaps = mailIdentity, nil })
		newest := each.stands[len(each.stands)-1]
		page := s.mail(session, nil)
		require.Equal(t, map[string]uint64{session: newest}, reached(page))
		require.Equal(t, map[string][]uint64{session: each.stands}, seqsOf(page))
		require.Zero(t, page.RetryAfterMs)
		require.Equal(t, map[string]uint64{session: newest}, s.stands(session).Newest)
	}
}

func TestMailReceiptAndRefuseWaitForAListThatNobodyHasLookedFor(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	own, inherited := s.holds(session, nil), s.holds(replaced, nil)
	stood := map[string]stores.ListCopy{session: s.copy(session), replaced: s.copy(replaced)}
	comes := func(name string) {
		t.Helper()
		s.changeCopy(name, func(copied *stores.ListCopy) { *copied = stood[name] })
	}
	without := func(name string, change func(*stores.Duty)) {
		t.Helper()
		require.NoError(t, s.js.PurgeStream(recordsStream, &nats.StreamPurgeRequest{Subject: recordsBucket + "list." + name}))
		s.changeDuty(func(duty *stores.Duty) {
			duty.DoneFor, duty.UncopiedFor, duty.Open = nil, nil, nil
			change(duty)
		})
	}
	marked := func(duty *stores.Duty) { duty.UncopiedFor = s.presentStores() }
	asks := map[string]func(*replica) error{
		"mail": func(p *replica) error {
			_, err := s.mailOf(s.context(), p, session, nil)
			return err
		},
		"receipt": func(p *replica) error {
			_, err := s.receiptOf(p, session, fullScope, native.SessionReceiptRequest{Places: beside(only(session, own), replaced, inherited)})
			return err
		},
		"refuse": func(p *replica) error {
			_, err := s.refusalOf(p, session, fullScope, replaced, inherited.Seq)
			return err
		},
	}
	hearsTryAgain := func(call, name string, err error, why string) {
		t.Helper()
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again, "%s without the list of %s: %s", call, name, why)
		require.Equal(t, []string{replaced}, s.record(session).Unfinished)
		require.Empty(t, s.letters())
	}

	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	reads := s.equips(s.startReplica(network.URL()))
	for _, name := range []string{replaced, session} {
		for call, ask := range asks {
			without(name, func(*stores.Duty) {})
			hearsTryAgain(call, name, ask(s.replica), "nobody has looked for it yet")
			without(name, func(duty *stores.Duty) {
				marked(duty)
				duty.Open = []string{name}
			})
			hearsTryAgain(call, name, ask(s.replica), "it could not be compared")

			without(name, func(*stores.Duty) {})
			held := network.Withhold("", "duty.lists")
			answer := make(chan error, 1)
			go func() { answer <- ask(reads) }()
			testwait.Receive(t, "the replica to stand still after it has found no copy", held.Held())
			comes(name)
			s.changeDuty(marked)
			held.Release()
			err := testwait.Receive(t, "the answer", answer)
			if call == "mail" && name == session {
				require.NoError(t, err, "a call that settles its own list reads it again once it has come")
				continue
			}
			hearsTryAgain(call, name, err, "it was found after the replica had looked for it")
		}
	}

	without(replaced, marked)
	page := s.mail(session, nil)
	require.Equal(t, map[string]uint64{session: own.Seq}, reached(page), "the mark says that the log and fan-out were asked for it")
	s.confirms(session, native.SessionReceiptRequest{Places: only(session, own)}, only(session, own))
	s.namesStand(session, nil, replaced)
	s.stands(session)
	s.namesStand(session, []int{0}, replaced)
	s.advance(time.Minute)
	s.stands(session)
	require.Empty(t, s.record(session).Unfinished)
	without(session, marked)
	_, err := s.mailOf(s.context(), s.replica, session, nil)
	var refused *Refused
	require.ErrorAs(t, err, &refused)
	require.Equal(t, native.SessionCallRefusalNoList, refused.Code)
}

func TestACopyThatLandsWhileAHandoverIsLostComes(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, behind = "ses_c", "ses_b", "ses_a"
	s.signIn(session, ownTopic)
	s.replaces(replaced, behind)
	s.replaces(session, replaced, behind)
	s.plant(behind, s.handover(behind, replaced, 0))
	names := func(session string, replaced ...string) {
		value := stores.Replaced{Sessions: []stores.ReplacedName{}}
		for _, name := range replaced {
			value.Sessions = append(value.Sessions, stores.ReplacedName{Session: name, Since: 1})
		}
		body, err := stores.EncodeReplaced(value)
		require.NoError(t, err)
		s.put(recordsBucket+"replaced."+session, body)
	}
	names(replaced, behind)
	names(session, replaced, behind)
	lost := s.plant(replaced, s.handover(replaced, session, 0))
	s.fanoutReads(replaced, s.rowOf(replaced))
	s.fanoutPasses(s.lastNumber())
	leave := func() {
		t.Helper()
		s.stands(session)
		s.advance(time.Minute)
		s.stands(session)
		require.Empty(t, s.record(session).Unfinished)
	}
	leave()

	s.fill(1)
	require.NoError(t, s.js.DeleteMsg(bus.Stream, lost))
	arrived := s.holds(replaced, nil).Seq
	s.fanoutPasses(s.lastNumber())
	settle := func() (lists.State, error) {
		return s.calls.settings.Keeper.Settle(s.context(), s.store, replaced, lists.Ask{})
	}
	_, err := settle()
	require.Error(t, err)
	s.advance(10 * time.Minute)
	at, err := settle()
	require.NoError(t, err)
	require.Equal(t, lost, at.Newest.FirstNumber)
	require.Greater(t, at.Newest.Number, lost)
	require.ElementsMatch(t, []string{replaced, behind}, s.record(session).Unfinished)
	comes := func() {
		t.Helper()
		require.Equal(t, map[string][]uint64{replaced: {arrived}}, seqsOf(s.mail(session, nil)))
		require.Equal(t, arrived, s.stands(session).Newest[replaced])
		require.Contains(t, s.record(session).Unfinished, replaced)
	}
	comes()
	s.fanoutPasses(s.lastNumber())
	comes()
	s.advance(time.Minute)
	s.stands(session)
	s.namesStand(session, nil, replaced)
	s.changeRecord(replaced, func(record *stores.Session) {
		record.OthersPlace, record.Gaps = json.RawMessage(fmt.Sprintf(`{"seq":%d,"log_seq":1}`, arrived)), nil
	})
	leave()
}
