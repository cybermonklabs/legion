//go:build natslive

package calls

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *rig) namesStand(session string, leaving []int, names ...string) {
	r.t.Helper()
	record := r.record(session)
	require.Equal(r.t, names, record.Unfinished)
	if leaving == nil {
		require.Nil(r.t, record.Leaving)
		return
	}
	require.NotNil(r.t, record.Leaving)
	require.Equal(r.t, leaving, record.Leaving.At)
}

func (s *stocked) othersHave(session string, place native.SessionPlace) {
	s.t.Helper()
	s.changeRecord(session, func(record *stores.Session) {
		record.OthersPlace = json.RawMessage(fmt.Sprintf(`{"seq":%d,"log_seq":%d}`, place.Seq, place.LogSeq))
	})
}

func TestOneLookAtAnOldRowTakesNoNameOut(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for _, way := range []struct {
		session, replaced string
		looks             func(session string)
	}{
		{"ses_beats", "ses_b", func(session string) { s.stands(session) }},
		{"ses_confirms", "ses_c", func(session string) {
			_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{})
			require.NoError(t, err)
		}},
	} {
		s.signIn(way.session, ownTopic)
		s.replaces(way.session, way.replaced)
		s.othersHave(way.replaced, s.holds(way.replaced, nil))
		old := s.rowOf(way.replaced)
		s.holds(way.replaced, nil)
		s.fanoutPasses(s.lastNumber())

		s.putRow(way.replaced, old)
		way.looks(way.session)
		s.namesStand(way.session, []int{0}, way.replaced)
		s.putRow(way.replaced, s.rowOf(way.replaced))
		s.advance(time.Minute)
		way.looks(way.session)
		s.namesStand(way.session, nil, way.replaced)
	}
}

func TestANameThatIsPutInAgainNeedsTwoNewLooks(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	list := s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	s.keepsNames(session, nil, replaced)
	s.othersHave(replaced, s.holds(replaced, nil))
	s.fanoutPasses(s.lastNumber())
	s.stands(session)
	s.namesStand(session, []int{0}, replaced)

	old := s.rowOf(replaced)
	s.holds(replaced, nil)
	s.fanoutPasses(s.lastNumber())
	s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Replaces: []string{replaced}})
	s.namesStand(session, nil, replaced)
	s.fanoutPasses(s.lastNumber())
	s.putRow(replaced, old)
	s.advance(time.Minute)
	s.stands(session)
	s.namesStand(session, []int{0}, replaced)

	s.putRow(replaced, s.rowOf(replaced))
	s.advance(time.Minute)
	s.stands(session)
	s.namesStand(session, nil, replaced)
}

func TestALookFromBeforeTheNameWasPutInIsNotNoted(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	list := s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	s.keepsNames(session, nil, replaced)
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	looks := s.equips(s.startReplica(network.URL()))
	look := network.Withhold(recordsBucket+"session."+session, "")
	answer := make(chan error, 1)
	go func() {
		_, read, err := looks.calls.MailStands(s.context(), looks.conn, session)
		_ = looks.calls.FollowUp(s.context(), looks.conn, read)
		answer <- err
	}()
	testwait.Receive(t, "the heartbeat to note its look", look.Held())

	between := testnats.StartProxy(t, s.cluster.URLs()[0])
	signsIn := s.startReplica(between.URL())
	entry := between.Withhold(native.SessionListPrefix+session, "")
	listed := make(chan error, 1)
	go func() {
		_, err := signsIn.try(session, native.SessionListRequest{Base: &list.SessionListBase, Replaces: []string{replaced}})
		listed <- err
	}()
	testwait.Receive(t, "the list to be stored after the name was put in", entry.Held())
	look.Release()
	require.NoError(t, testwait.Receive(t, "the heartbeat's answer", answer))
	s.namesStand(session, nil, replaced)
	entry.Release()
	require.NoError(t, testwait.Receive(t, "the answer to the list", listed))
	s.namesStand(session, nil, replaced)
}

func TestAFinishedNameHoldsUpNothingInItsMinute(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	own, confirmed := s.holds(session, nil).Seq, s.holds(replaced, nil)
	s.othersHave(replaced, confirmed)
	s.fanoutPasses(s.lastNumber())
	answers := func(when string) {
		t.Helper()
		page := s.mail(session, nil)
		require.Equal(t, map[string]uint64{session: own}, reached(page), when)
		require.Equal(t, map[string][]uint64{session: {own}}, seqsOf(page), when)
		require.Zero(t, page.RetryAfterMs, when)
		status, err := s.refusalOf(s.replica, session, fullScope, replaced, confirmed.Seq)
		require.NoError(t, err, when)
		require.Equal(t, native.SessionRefuseStatusNotHere, status, when)
		require.Empty(t, s.letters(), when)
	}
	newest := map[string]uint64{session: own}

	answers("before the first look")
	require.Equal(t, newest, s.stands(session).Newest)
	s.namesStand(session, []int{0}, replaced)
	answers("in its minute")
	require.Equal(t, newest, s.stands(session).Newest)
	s.namesStand(session, []int{0}, replaced)
	s.advance(time.Minute)
	require.Equal(t, newest, s.stands(session).Newest)
	s.namesStand(session, nil)
	answers("after it has left")
}

func TestAFinishedMailboxThatGetsMailInItsMinuteIsReadAgain(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	s.stands(session)
	s.namesStand(session, []int{0}, replaced)

	late := s.holds(replaced, nil).Seq
	s.fanoutPasses(s.lastNumber())
	require.Equal(t, map[string][]uint64{replaced: {late}}, seqsOf(s.mail(session, nil)))
	require.Equal(t, map[string]uint64{session: 0, replaced: late}, s.stands(session).Newest)
	s.namesStand(session, nil, replaced)
	status, err := s.refusalOf(s.replica, session, fullScope, replaced, late)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status)
}

func TestAMailboxThatIsUnreadIsNotJudged(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, unread, finished = "ses_a", "ses_b", "ses_c"
	s.signIn(session, ownTopic)
	s.replaces(session, unread, finished)
	s.stands(session)
	s.namesStand(session, []int{0, 1}, unread, finished)

	s.changeRecord(unread, func(record *stores.Session) { record.Gaps = json.RawMessage(`"none"`) })
	s.advance(time.Minute)
	_, _, err := s.calls.MailStands(s.context(), s.conn, session)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	_, err = s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{})
	require.Error(t, err)
	s.namesStand(session, []int{0, 1}, unread, finished)

	s.changeRecord(unread, func(record *stores.Session) { record.Gaps = nil })
	s.stands(session)
	s.namesStand(session, nil)
}

func TestANameLeftOutEndsTheFirstLookOfAll(t *testing.T) {
	r := startRig(t)
	const session, newest = "ses_a", "ses_newest"
	base := &r.signIn(session, ownTopic).SessionListBase
	earlier := make([]string, 1000)
	for i := range earlier {
		earlier[i] = fmt.Sprintf("ses_%d", len(earlier)-i)
	}
	base = &r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: base, Replaces: earlier}).List.SessionListBase
	r.changeRecord(session, func(record *stores.Session) {
		record.Leaving = &stores.Leaving{Since: r.clock.Now().UnixMilli(), At: []int{0, 998, 999}}
	})
	r.advance(time.Minute)
	got := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: base, Replaces: []string{newest}}).List
	require.EqualValues(t, 1, got.LeftOut)
	names := append(slices.Clone(earlier[:999]), newest)
	r.namesStand(session, nil, names...)
	r.stands(session)
	require.Equal(t, names, r.record(session).Unfinished, "the next look goes by no place from before")
}

func TestANameLeavesOnlyOnceItsWayIsNoted(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for _, way := range []struct {
		session, replaced string
		looks             func(p *replica, session string)
	}{
		{"ses_beats", "ses_b", func(p *replica, session string) { p.stands(session) }},
		{"ses_confirms", "ses_c", func(p *replica, session string) {
			_, err := s.receiptOf(p, session, fullScope, native.SessionReceiptRequest{})
			require.NoError(t, err)
		}},
	} {
		list := s.signIn(way.session, ownTopic)
		s.ask(way.session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Replaces: []string{way.replaced}})
		s.plant(way.replaced, s.handover(way.replaced, way.session, 0))
		s.fanoutPasses(s.lastNumber())

		way.looks(s.losing(recordsBucket+"replaced."+way.session), way.session)
		require.Empty(t, s.led(way.session))
		s.namesStand(way.session, nil, way.replaced)
		way.looks(s.replica, way.session)
		require.Equal(t, []string{way.replaced}, s.led(way.session), "no page has come before")
		s.namesStand(way.session, []int{0}, way.replaced)
		s.advance(time.Minute)
		way.looks(s.replica, way.session)
		s.namesStand(way.session, nil)
		require.Equal(t, []string{way.replaced}, s.led(way.session))
	}
}

func TestAHeartbeatAndAReceiptNoteAWayThatTheyAreTheFirstToSee(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate()
	for _, way := range []struct {
		session, replaced string
		looks             func(p *replica, session string)
	}{
		{"ses_beats", "ses_b", func(p *replica, session string) { p.stands(session) }},
		{"ses_confirms", "ses_c", func(p *replica, session string) {
			_, err := s.receiptOf(p, session, fullScope, native.SessionReceiptRequest{})
			require.NoError(t, err)
		}},
	} {
		list := s.signIn(way.session, ownTopic)
		s.ask(way.session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Replaces: []string{way.replaced}})
		s.plant(way.replaced, s.handover(way.replaced, way.session, 0))
		s.holds(way.replaced, nil)
		event := s.holdsOf(way.session, namingTopic, "ALPHA", eventNaming(way.replaced), nil)
		s.fanoutPasses(s.lastNumber())

		s.changeRecord(way.session, func(record *stores.Session) {
			record.Leaving = &stores.Leaving{Since: s.clock.Now().UnixMilli(), At: []int{0}}
		})
		way.looks(s.losing(recordsBucket+"replaced."+way.session), way.session)
		require.Empty(t, s.led(way.session))
		s.namesStand(way.session, nil, way.replaced)

		way.looks(s.replica, way.session)
		require.Equal(t, []string{way.replaced}, s.led(way.session), "its mail is not handled, and no page has come before")
		s.namesStand(way.session, nil, way.replaced)
		s.wakes(way.replaced)
		page := s.mail(way.session, nil)
		require.Equal(t, map[string][]uint64{way.session: {event.Seq}}, seqsOf(page))
		require.Contains(t, page.Copies[0].Body, "title of "+way.replaced)
	}
}
