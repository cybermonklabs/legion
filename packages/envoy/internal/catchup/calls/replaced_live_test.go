//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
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
	var strides testnats.Strides
	relay.ShiftTimes(strides.At)
	p := s.equips(s.startReplica(relay.URL()))
	passes := func(d time.Duration) {
		s.advance(d)
		strides.Take(testwait.Now(), s.ahead)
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

func TestAHandoverIsFoundBehindABrokenHeaderOfSomebodyElse(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	others := s.holds(replaced, nil).Seq
	foreign := s.putBrokenHeader("notifications.github.acme.web.push", "{}")
	renewed := s.handover(replaced, session, 0)
	renewed.FirstSeq, renewed.FirstWrite = &foreign, ownWrite
	s.plant(replaced, renewed)
	require.Equal(t, map[string]uint64{replaced: others}, reached(s.mail(session, nil)))
}

func TestASessionComesToItsOwnMailThroughManyMailboxesAtASlowStore(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, count = "ses_a", 96
	const calls = count/readsAtOnce + 2
	s.signIn(session, ownTopic)
	names, known := make([]string, count), make([]map[string]any, count)
	for i := range names {
		names[i] = fmt.Sprintf("ses_old_%02d", i)
		known[i] = map[string]any{"session": names[i], "since": 1}
	}
	s.replaces(session, names...)
	body, err := json.Marshal(map[string]any{"v": 1, "sessions": known, "left_out": 0})
	require.NoError(t, err)
	s.put(recordsBucket+"replaced."+session, body)
	oldest := names[count-1]
	s.holds(oldest, nil)
	s.holds(session, nil)
	s.fanoutPasses(s.lastNumber())
	slow := s.equips(s.startReplica(testnats.StartProxy(t, s.cluster.URLs()[0], testnats.ProxyLatency(60*time.Millisecond)).URL()))

	var came []string
	for call := 1; !slices.Contains(came, session); call++ {
		require.LessOrEqual(t, call, calls, "no call comes to the last mailbox")
		ctx, cancel := context.WithTimeout(s.context(), 4500*time.Millisecond)
		began := testwait.Now()
		page, err := s.mailOf(ctx, slow, session, nil)
		cancel()
		require.NoError(t, err)
		t.Logf("call %d: %s, %d names left, copies of %q", call, testwait.Now().Sub(began), page.MoreMailboxes, sessionsOf(page))
		came = append(came, slices.Compact(sessionsOf(page))...)
		if !Gives(page) {
			require.NotZero(t, page.MoreMailboxes)
			require.NotContains(t, page.Through, session)
			wait := time.Duration(page.RetryAfterMs) * time.Millisecond
			require.True(t, wait >= shortRetryMin && wait <= shortRetryMax, "it waits %s", wait)
			continue
		}
		s.saves(session, page)
	}
	require.Equal(t, []string{oldest, session}, came)
}

func TestAMailboxThatIsOnlyAskedForLeavesItsRoomToUnreadMail(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for _, count := range []int{65, 1000} {
		session := fmt.Sprintf("ses_reader_%d", count)
		s.signIn(session, ownTopic)
		names, known := make([]string, count), make([]map[string]any, count)
		for i := range names {
			names[i] = fmt.Sprintf("ses_old_%d_%03d", count, i)
			known[i] = map[string]any{"session": names[i], "since": 1}
			s.plant(names[i], s.handover(names[i], session, 0))
			s.changeRecord(names[i], func(record *stores.Session) {
				record.Place, record.NotedLost = stores.CopyPosition{Seq: 1, LogSeq: 1}, [][2]uint64{{1, 1}}
				record.MustAsk = json.RawMessage(fmt.Sprintf(`[{"seq":1,"since":%d}]`, r.clock.Now().UnixMilli()))
			})
		}
		newer, last := names[1], names[count-1]
		unread := map[string][]uint64{}
		for _, name := range []string{last, newer} {
			s.changeRecord(name, func(record *stores.Session) {
				record.Place, record.NotedLost, record.MustAsk = stores.CopyPosition{}, nil, nil
			})
			unread[name] = []uint64{s.holds(name, nil).Seq}
		}
		body, err := json.Marshal(map[string]any{"v": 1, "sessions": known, "left_out": 0})
		require.NoError(t, err)
		s.put(recordsBucket+"replaced."+session, body)
		s.changeRecord(session, func(record *stores.Session) { record.Unfinished = names })
		s.fanoutPasses(s.lastNumber())

		began := testwait.Now()
		page := s.mail(session, nil)
		took := testwait.Now().Sub(began)
		t.Logf("a page of %d names took %s", count, took)
		require.Less(t, took, readsFor)
		require.Equal(t, unread, seqsOf(page))
		require.Equal(t, newer, page.Copies[0].Session, "the order stays")
		require.Equal(t, append(append([]string{}, names[:replacedMax-1]...), last, session), keysOf(page.Through), "the newest questions take what room is left")
		require.EqualValues(t, count-replacedMax, page.MoreMailboxes)
	}
}

func TestAMailboxIsReadOnlyWhileItsChainLeadsHere(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	own := s.holds(session, nil).Seq
	stay := uint64(7)
	holds := func(name string) uint64 {
		return s.holds(name, func(message *nats.Msg) { message.Header.Set(native.HeaderChange, "7") }).Seq
	}
	leads := func(name, to string) uint64 {
		s.plant(name, s.handover(name, to, stay))
		return holds(name)
	}
	firstFar, firstNear := leads("ses_far", "ses_near"), leads("ses_near", session)
	leads("ses_gone", "ses_x")
	far, near := holds("ses_far"), holds("ses_near")
	s.fanoutPasses(s.lastNumber())
	s.keepsNames(session, nil, "ses_near", "ses_gone", "ses_far")
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{"ses_far", "ses_near", "ses_gone"} })
	page := s.mail(session, nil)
	require.Equal(t, map[string]uint64{session: own, "ses_far": far, "ses_near": near}, reached(page))
	require.Equal(t, []string{"ses_near", "ses_near", "ses_far", "ses_far", session}, sessionsOf(page), "the session that was replaced last comes first")
	require.Equal(t, map[string][]uint64{"ses_near": {firstNear, near}, "ses_far": {firstFar, far}, session: {own}}, seqsOf(page))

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
		record.Place = stores.CopyPosition{Seq: places[itself][1].Seq, LogSeq: places[itself][1].LogSeq}
		record.PassedUnseen = json.RawMessage(fmt.Sprintf(`{"seq":%d}`, places[itself][0].Seq))
	})
	for _, name := range []string{another, hidden} {
		s.changeRecord(name, func(record *stores.Session) {
			record.OthersPlace = at(places[name][1])
			record.OthersPassedUnseen = json.RawMessage(fmt.Sprintf(`{"seq":%d,"by":"ses_before"}`, places[name][1].Seq))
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
	require.Equal(t, map[string]uint64{itself: places[itself][0].Seq, another: places[another][1].Seq, hidden: places[hidden][1].Seq}, lost(page), "also of a copy that this one may not see either")
	require.Equal(t, map[string][]uint64{itself: {places[itself][2].Seq}, another: {places[another][2].Seq}, hidden: {places[hidden][2].Seq}}, seqsOf(page))
	require.Empty(t, s.gaps(session), "a lost gap stands in the record of the mailbox's session")
	require.Equal(t, slices.Concat(s.gapIDs(itself), s.gapIDs(another), s.gapIDs(hidden)), toldIn(page))
	require.Equal(t, toldIn(page), toldIn(s.mail(session, nil)))
	for _, name := range []string{itself, another, hidden} {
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
	looks(2)
	require.Equal(t, []string{finished, waiting}, s.led(session), "beside the look it notes whose handovers lead here")
	s.namesStand(session, []int{0, 2}, finished, waiting, elsewhere)
	looks(2)
	s.advance(time.Minute / 2)
	looks(2)
	s.namesStand(session, []int{0, 2}, finished, waiting, elsewhere)
	s.advance(time.Minute / 2)
	looks(3)
	s.namesStand(session, nil, waiting)
	looks(3)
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

const namingTopic = "notifications.dispatch.issue.ALPHA-1.comment.created"

func eventNaming(session string) string {
	return `{"event_id":"event-1","source":"dispatch","source_event_id":"s-1","topic":"` + namingTopic + `","dedupe_key":"key-1","issued_at":1798387100000,"payload_summary":"one","payload":"{\"type\":\"comment.created\",\"issue_key\":\"ALPHA-1\",\"actor\":{\"kind\":\"user\",\"id\":\"alice\"},\"payload\":{\"id\":\"c1\",\"body\":\"one\",\"deliveries\":[{\"target\":\"role:reviewer\",\"session_id\":\"` + session + `\",\"title\":\"title of ` + session + `\"}]}}","trace_id":"trace-1"}`
}

func (s *stocked) led(session string) (names []string) {
	s.t.Helper()
	message, err := s.js.GetLastMsg(recordsStream, recordsBucket+"replaced."+session)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	require.NoError(s.t, err)
	var stored struct {
		Sessions []struct {
			Session string `json:"session"`
			Led     bool   `json:"led"`
		} `json:"sessions"`
	}
	require.NoError(s.t, json.Unmarshal(message.Data, &stored))
	for _, name := range stored.Sessions {
		if name.Led {
			names = append(names, name.Session)
		}
	}
	return names
}

func (s *stocked) sentTo(session, name string) native.SessionPlace {
	s.t.Helper()
	subject := contracts.LegacyAgentSubject(name)
	return s.holdsOf(session, subject, "", envelopeOn(subject, sentFrom), nil)
}

func (s *stocked) loseValue(key string) {
	s.t.Helper()
	require.NoError(s.t, s.js.PurgeStream(recordsStream, &nats.StreamPurgeRequest{Subject: recordsBucket + key}))
}

func TestWhatAnEventSaysOfASessionNeedsItsWay(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, stranger, predecessor = "ses_a", "ses_stranger", "ses_before"
	s.listsPrivate()
	list := s.signIn(session, ownTopic)
	s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Replaces: []string{stranger, predecessor}})
	require.Len(t, s.replaced(session).Sessions, 2)
	require.Empty(t, s.led(session), "the host alone states a name")
	s.plant(predecessor, s.handover(predecessor, session, 0))
	s.fanoutPasses(s.lastNumber())
	s.mail(session, nil)
	require.Equal(t, []string{predecessor}, s.led(session))

	s.loseValue("list." + predecessor)
	s.loseValue("session." + predecessor)
	ofStranger := s.holdsOf(session, namingTopic, "ALPHA", eventNaming(stranger), nil)
	ofPredecessor := s.holdsOf(session, namingTopic, "ALPHA", eventNaming(predecessor), nil)
	toStranger, toPredecessor := s.sentTo(session, stranger), s.sentTo(session, predecessor)
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {ofStranger.Seq, ofPredecessor.Seq, toStranger.Seq, toPredecessor.Seq}}, seqsOf(page), "no copy waits for a proof")
	require.NotContains(t, page.Copies[0].Body, stranger, "neither its id nor the title of its delivery")
	require.Contains(t, page.Copies[1].Body, "title of "+predecessor, "its list has ended, and its way led here all the same")
	require.Equal(t, []string{predecessor}, s.led(session))

	for _, copied := range []native.SessionPlace{toStranger, toPredecessor} {
		status, err := s.refusalOf(s.replica, session, fullScope, session, copied.Seq)
		require.NoError(t, err)
		require.Equal(t, native.SessionRefuseStatusRefused, status, "what a page shows can be refused")
	}
}

func TestAMessageToAReplacedSessionIsReadInTheOwnMailbox(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate()
	const replaced = "ses_p"
	for _, row := range []struct {
		name    string
		happens func(session, before string, states func(names ...string)) *replica
		led     bool
		later   bool
	}{
		{"finished_and_its_way_not_noted", func(session, before string, states func(names ...string)) *replica {
			states(before)
			s.plant(before, s.handover(before, session, 0))
			return s.losing(recordsBucket + "replaced." + session)
		}, false, true},
		{"the_value_is_gone", func(session, before string, states func(names ...string)) *replica {
			states(before)
			s.plant(before, s.handover(before, session, 0))
			s.loseValue("replaced." + session)
			return s.replica
		}, true, true},
		{"stopped_before_unfinished_was_written", func(session, before string, states func(names ...string)) *replica {
			states(before)
			s.plant(before, s.handover(before, session, 0))
			s.changeRecord(session, func(record *stores.Session) { record.Unfinished = nil })
			return s.replica
		}, false, false},
		{"behind_one_that_woke_before", func(session, before string, states func(names ...string)) *replica {
			woken := "ses_k_" + session
			s.starts(woken)
			states(before, woken)
			s.plant(before, s.handover(before, session, 0))
			return s.replica
		}, true, true},
	} {
		session, before := "ses_n_"+row.name, replaced+"_"+row.name
		base := &s.signIn(session, ownTopic).SessionListBase
		reads := row.happens(session, before, func(names ...string) {
			s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: base, Replaces: names})
		})
		sent := s.sentTo(session, before)
		named := s.holdsOf(session, namingTopic, "ALPHA", eventNaming(before), nil)
		s.fanoutPasses(s.lastNumber())
		shows := func(p *replica) {
			t.Helper()
			page, err := s.mailOf(s.context(), p, session, nil)
			require.NoError(t, err, row.name)
			require.Equal(t, map[string][]uint64{session: {sent.Seq, named.Seq}}, seqsOf(page), row.name)
			require.Equal(t, row.led || row.later, strings.Contains(page.Copies[1].Body, "title of "+before), row.name)
		}
		shows(reads)
		require.Equal(t, row.led, slices.Contains(s.led(session), before), row.name)
		shows(s.replica)
		require.Equal(t, row.later, slices.Contains(s.led(session), before), row.name)
		require.NotContains(t, s.led(session), "ses_k_"+session)
	}
}

func TestTheWordOfAGoneProjectIsOnlyForItsOwnSession(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	const since = 1798387100000
	s.listsPrivate("ALPHA")
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	body, err := native.RemovalBody{FirstAt: since, OriginProject: "ALPHA"}.Encode()
	require.NoError(t, err)
	word := s.appends(replaced, native.CopyHeader{LogSeq: s.lastNumber(), ListSeq: 1, Kind: native.SessionMailCopyKindProjectRemoved, LogTime: testwait.Now().UnixNano()}, body, nil)
	behind := s.holds(replaced, nil).Seq
	s.fanoutPasses(s.lastNumber())

	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{replaced: {behind}}, seqsOf(page))
	require.Equal(t, s.gapIDs(replaced), toldIn(page))
	require.Len(t, page.Gaps, 1)
	require.Equal(t, native.SessionMailPageGap{
		GapID: page.Gaps[0].GapID, Kind: native.SessionMailGapKindLost, Session: replaced, MailboxID: mailIdentity, LastLost: word, Since: since,
	}, page.Gaps[0])
	require.Empty(t, s.numbersIn(replaced).Withheld)
	status, err := s.refusalOf(s.replica, session, fullScope, replaced, word)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusNotHere, status)
	require.Empty(t, s.letters())

	s.wakes(replaced)
	page = s.mail(replaced, nil)
	require.Equal(t, map[string][]uint64{replaced: {word, behind}}, seqsOf(page))
	require.Equal(t, native.SessionMailCopyKindProjectRemoved, page.Copies[0].Kind)
	require.Equal(t, "ALPHA", page.Copies[0].OriginProject)
}

func (r *rig) knows(session string, replaced ...string) {
	r.t.Helper()
	ctx := testnats.Context(r.t)
	at, value, err := r.store.ReadReplaced(ctx, session)
	require.NoError(r.t, err)
	for _, name := range replaced {
		value.Sessions = append(value.Sessions, stores.ReplacedName{Session: name, Since: 1})
	}
	written, err := r.store.WriteReplaced(ctx, time.Second, at, value, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, written.Operation)
}

func TestMailToASessionThatWasReplacedLongAgoIsGivenAndCanBeRefused(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, stranger = "ses_a", "ses_b", "ses_x"
	s.signIn(session, ownTopic)
	s.knows(session, replaced)
	require.NotContains(t, s.record(session).Unfinished, replaced)
	given, withheld := s.sentTo(session, replaced).Seq, s.sentTo(session, stranger).Seq

	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {given}}, seqsOf(page))
	require.Equal(t, map[string]uint64{session: withheld}, reached(page))
	require.Equal(t, []mailrules.NumberRange{{From: withheld, To: withheld}}, s.numbersIn(session).Withheld)
	for seq, status := range map[uint64]string{withheld: native.SessionRefuseStatusNotHere, given: native.SessionRefuseStatusRefused} {
		got, err := s.refusalOf(s.replica, session, fullScope, session, seq)
		require.NoError(t, err)
		require.Equal(t, status, got, seq)
	}
}

func TestAnInstructionToAReplacedSessionIsNotGivenUnderAnotherName(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, between, first = "ses_a", "ses_b", "ses_c"
	s.signIn(session, ownTopic)
	s.replaces(session, between)
	s.knows(session, first)
	instruction, err := native.AgentInputSubject("alpha", first, native.AgentInputInstruction)
	require.NoError(t, err)
	handedOn := s.holds(between, func(copied *nats.Msg) { copied.Header.Set(native.HeaderFirstSubject, instruction) }).Seq

	page := s.mail(session, nil)
	require.Empty(t, page.Copies)
	require.Equal(t, handedOn, page.Through[between].Seq)
	require.Empty(t, s.numbersIn(between).Withheld, "it goes by without a trace")
	status, err := s.refusalOf(s.replica, session, fullScope, between, handedOn)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusNotHere, status)
}

func TestACopyThatLandsWhileAHandoverIsLostComes(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, behind = "ses_c", "ses_b", "ses_a"
	s.signIn(session, ownTopic)
	s.replaces(replaced, behind)
	s.replaces(session, replaced, behind)
	s.plant(behind, s.handover(behind, replaced, 0))
	s.keepsNames(replaced, nil, behind)
	s.keepsNames(session, nil, replaced, behind)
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

func TestAHandoverThatTheLogLacksHoldsUpNoMail(t *testing.T) {
	s := startReports(t)
	const session, replaced = "ses_a", "ses_b"
	s.works(replaced)
	s.works(session)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	own, others := s.holds(session, nil).Seq, s.holds(replaced, nil).Seq
	s.isRead(replaced)
	s.isRead(session)
	gone := s.handsOver(replaced, session)
	since := s.lastEntry(replaced).Handover.Since
	s.fill(1)
	require.NoError(t, s.js.DeleteMsg(bus.Stream, gone))
	s.changeCopy(replaced, func(copied *stores.ListCopy) { copied.Newest.Seq, copied.Newest.FirstSeq = gone+1, gone+1 })

	require.Equal(t, []ReportReason{{Code: "own_mail_waits", Session: replaced, Since: &since}}, s.report(session, "").Reasons)
	require.Equal(t, map[string][]uint64{replaced: {others}}, seqsOf(s.mail(session, nil)))
	s.advance(time.Minute)
	both := map[string][]uint64{replaced: {others}, session: {own}}
	require.Equal(t, both, seqsOf(s.mail(session, nil)))
	require.Nil(t, s.lastEntry(replaced).Handover, "fan-out has not come as far as the handover")

	s.fanoutPasses(s.lastNumber())
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	slow := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(native.SessionListPrefix+replaced, "")
	answered := make(chan map[string][]uint64, 1)
	go func() {
		page, err := s.mailOf(s.context(), slow, session, nil)
		if err != nil {
			t.Errorf("the page waits for the handover: %v", err)
		}
		answered <- seqsOf(page)
	}()
	testwait.Receive(t, "the handover to go back", held.Held())
	s.advance(standsWithin)
	require.Equal(t, both, testwait.Receive(t, "the page of a call that cannot write the handover back", answered))
	held.Drop()

	s.advance(lists.WriterHas)
	require.Equal(t, both, seqsOf(s.mail(session, nil)))
	require.Equal(t, session, s.lastEntry(replaced).Handover.To)
}

func TestAHandoverThatTheLogLostGoesBackOnceTheListBeforeItHasAgedOut(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_b", "ses_a"
	s.signIn(replaced, ownTopic)
	aged := s.copy(replaced).Newest.Seq
	s.signIn(session, ownTopic)
	s.fanoutReads(session, s.rowOf(session))
	s.replaces(session, replaced)
	lost := s.copy(replaced).Newest
	waiting := s.holds(replaced, nil).Seq
	require.NoError(t, s.js.DeleteMsg(bus.Stream, lost.Seq))
	s.fanoutReads(replaced, s.rowOf(replaced))
	require.NoError(t, s.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: aged + 1}))
	s.fanoutPasses(s.lastNumber())

	settle := func() (lists.State, error) {
		return s.calls.settings.Keeper.Settle(s.context(), s.store, replaced, lists.Ask{})
	}
	_, early := settle()
	s.advance(10 * time.Minute)
	at, err := settle()
	require.NoError(t, err)
	require.Equal(t, aged, at.Row.List.LogSeq, "fan-out's row names another list")
	require.NotNil(t, at.Newest, "the handover went with the list before it")
	require.Error(t, early, "the handover goes back before the log has lacked it for ten minutes")
	require.Equal(t, lost.Write, at.Newest.WriteID)
	require.Equal(t, session, at.NewestList.Handover.To)
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{replaced: {waiting}}, seqsOf(page))
	require.Len(t, page.Gaps, 1)
	require.Equal(t, []string{native.SessionMailGapKindLost, replaced}, []string{page.Gaps[0].Kind, page.Gaps[0].Session})
}

func TestASessionThatWakesHearsWhatItsReaderCanHaveHandled(t *testing.T) {
	s := startHandovers(t)
	const session, waking, other = "ses_e", "ses_s", "ses_a"
	s.listsPrivate()
	s.starts(session)
	s.isReplaced(waking, session)
	s.isReplaced(other, session)
	comesToBoth := func(mentions map[string]string) native.SessionPlace {
		t.Helper()
		at := s.holdsEvent(other, "ALPHA")
		event := s.entryAt(at.Seq)
		event.Body.MentionDedupeKeys = mentions
		body, err := event.Body.Encode(event.Header.Kind)
		require.NoError(t, err)
		s.appends(waking, event.Header, body, nil)
		return at
	}
	comesToBoth(map[string]string{})
	s.holds(waking, nil)
	comesToBoth(map[string]string{waking: "mention-1"})
	last := comesToBoth(map[string]string{})
	comesToBoth(map[string]string{})
	s.fanoutPasses(s.lastNumber())
	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Places: only(other, last), Handled: handledAt(last)})
	require.NoError(t, err)

	request := startOn(s.base(waking))
	s.runs(waking)
	s.ask(waking, native.SessionListStatusStored, request)
	s.fanoutPasses(s.lastNumber())
	page := s.mail(waking, nil)
	var words []string
	for _, copied := range page.Copies {
		words = append(words, copied.HandledElsewhere)
	}
	require.Equal(t, []string{"maybe", "no", "no", "maybe", "no"}, words, "an event, mail to it, an event that mentions it, the last event that its reader has handled, and a later one")
	s.saves(waking, page)
	require.Nil(t, s.record(waking).FormerHandled)
}
