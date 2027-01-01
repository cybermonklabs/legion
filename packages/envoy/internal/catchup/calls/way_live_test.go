//go:build natslive

package calls

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestAWayCountsOnlyIfItsHandoversStoodTogether(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate()
	opens := func(session string) { s.beginsToLead(session, s.leadsNowhere(session), true) }
	for i, row := range []struct {
		name       string
		both, open bool
		wakes      func(session string)
		led        []int
	}{
		{"nothing changes", false, false, nil, []int{0}},
		{"the first one wakes before the next is read", false, false, s.wakes, nil},
		{"the first one wakes while both are read side by side", true, false, s.wakes, []int{1}},
		{"the log alone has the first one's wake before the next is read", false, true, opens, nil},
	} {
		t.Log(row.name)
		session, names := fmt.Sprintf("ses_reads_%d", i), []string{fmt.Sprintf("ses_first_%d", i), fmt.Sprintf("ses_next_%d", i)}
		first, next, stated := names[0], names[1], names[:1]
		if row.both {
			stated = names
		}
		list := s.signIn(session, ownTopic)
		s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Replaces: stated})
		s.signIn(next, ownTopic)
		s.plant(first, s.handover(first, next, 0))
		left := s.holds(first, nil).Seq
		event := s.holdsOf(session, namingTopic, "ALPHA", eventNaming(first), nil)
		s.fanoutPasses(s.lastNumber())

		network := testnats.StartProxy(t, s.cluster.URLs()[0])
		p := s.equips(s.startReplica(network.URL()))
		behindTheList, err := native.FanoutRowKey(topology.FanoutSliceOf(first), first)
		require.NoError(t, err)
		read, waits := network.Withhold("", behindTheList), network.Withhold("", "list."+next)
		answer := make(chan error, 1)
		go func() {
			_, err := s.mailOf(s.context(), p, session, nil)
			answer <- err
		}()
		testwait.Receive(t, "the list of "+first+" to be read", read.Held())
		read.Release()
		testwait.Receive(t, "the list of "+next+" to be asked for", waits.Held())
		if row.wakes != nil {
			row.wakes(first)
		}
		s.plant(next, s.handover(next, session, 0))
		waits.Release()
		err = testwait.Receive(t, "the page", answer)
		if row.open {
			var again *lists.TryAgain
			require.ErrorAs(t, err, &again, row.name)
		} else {
			require.NoError(t, err, row.name)
		}

		var led []string
		for _, at := range row.led {
			led = append(led, names[at])
		}
		require.Equal(t, led, s.led(session), row.name)
		s.fanoutPasses(s.lastNumber())
		s.advance(time.Minute)
		page := s.mail(session, nil)
		want := map[string][]uint64{session: {event.Seq}}
		if row.wakes == nil {
			want[first] = []uint64{left}
		}
		require.Equal(t, want, seqsOf(page), row.name)
		require.Equal(t, led, s.led(session), row.name)
		own := page.Copies[slices.IndexFunc(page.Copies, func(copied native.SessionMailCopy) bool { return copied.Session == session })]
		require.Equal(t, row.wakes == nil, strings.Contains(own.Body, "title of "+first), row.name)
	}
}

func TestTheLastHandoverOfAWayHasToStandToo(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, first, last = "ses_reads", "ses_first", "ses_last"
	list := s.signIn(session, ownTopic)
	s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Replaces: []string{first, last}})
	s.signIn(first, ownTopic)
	s.plant(last, s.handover(last, session, 0))
	left, own := s.holds(first, nil).Seq, s.holds(session, nil).Seq
	s.fanoutPasses(s.lastNumber())

	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	behindTheList, err := native.FanoutRowKey(topology.FanoutSliceOf(last), last)
	require.NoError(t, err)
	read, waits := network.Withhold("", behindTheList), network.Withhold("", "list."+first)
	type given struct {
		page native.SessionMailPage
		err  error
	}
	answer := make(chan given, 1)
	go func() {
		page, err := s.mailOf(s.context(), p, session, nil)
		answer <- given{page, err}
	}()
	testwait.Receive(t, "the list of "+last+" to be read", read.Held())
	read.Release()
	testwait.Receive(t, "the list of "+first+" to be asked for", waits.Held())
	s.wakes(last)
	s.changeRecord(last, func(record *stores.Session) { record.Unfinished = []string{first} })
	s.plant(first, s.handover(first, last, 0))
	waits.Release()
	got := testwait.Receive(t, "the page", answer)
	require.NoError(t, got.err)
	require.Equal(t, map[string][]uint64{session: {own}}, seqsOf(got.page))
	require.Empty(t, s.led(session))
	s.fanoutPasses(s.lastNumber())
	require.Equal(t, []uint64{left}, seqsOf(s.mail(last, nil))[first])
}

func TestAWayThatChangesBetweenItsReadingsIsReadAnew(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	asksForMail := func(p *replica, session string) error {
		_, err := s.mailOf(s.context(), p, session, nil)
		return err
	}
	beats := func(p *replica, session string) error {
		_, read, err := p.calls.MailStands(s.context(), p.conn, session)
		return errors.Join(err, p.calls.FollowUp(s.context(), p.conn, read))
	}
	for i, row := range []struct {
		name    string
		asks    func(p *replica, session string) error
		changes int
		unread  int
	}{
		{"a page, once", asksForMail, 1, 0},
		{"a page, each time", asksForMail, readingsAtMost, 0},
		{"a heartbeat, once", beats, 1, 0},
		{"a heartbeat, each time", beats, readingsAtMost, 1},
	} {
		t.Log(row.name)
		session, first, next := fmt.Sprintf("ses_reads_%d", i), fmt.Sprintf("ses_first_%d", i), fmt.Sprintf("ses_next_%d", i)
		s.signIn(session, ownTopic)
		s.replaces(session, first)
		s.plant(first, s.handover(first, next, 0))
		s.plant(next, s.handover(next, session, 0))
		s.fanoutPasses(s.lastNumber())
		network := testnats.StartProxy(t, s.cluster.URLs()[0])
		p := s.equips(s.startReplica(network.URL()))
		held := network.Withhold("", "list."+first)
		answer := make(chan error, 1)
		go func() { answer <- row.asks(p, session) }()
		for reading := range 2 * row.changes {
			testwait.Receive(t, fmt.Sprintf("reading %d of the first handover", reading), held.Held())
			following := network.Withhold("", "list."+first)
			s.changeCopy(first, func(*stores.ListCopy) {})
			held.Release()
			held = following
		}
		held.Release()
		err := testwait.Receive(t, "the answer", answer)
		require.Len(t, slices.DeleteFunc(slices.Clone(p.found), func(found lists.Case) bool { return found != ReplacedUnread }), row.unread, row.name)
		if row.changes == 1 {
			require.NoError(t, err, row.name)
			require.Equal(t, []string{first}, s.led(session), row.name)
			continue
		}
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again, row.name)
		require.ErrorIs(t, err, lists.ErrChanged, row.name)
		require.Empty(t, s.led(session), row.name)
	}
}

func TestAnOpenListThatLeadsElsewhereIsFinishedBeforeAWayCounts(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, row := range []struct {
		name          string
		at            int
		wakes, landed bool
	}{
		{"the log has the first one's wake", 0, true, true},
		{"the first one's wake is not in the log yet", 0, true, false},
		{"the log has the middle one's wake", 1, true, true},
		{"the first one's handover is renewed", 0, false, false},
		{"the middle one's handover is renewed", 1, false, false},
	} {
		t.Log(row.name)
		session, names := fmt.Sprintf("ses_reads_%d", i), []string{fmt.Sprintf("ses_first_%d", i), fmt.Sprintf("ses_next_%d", i)}
		s.signIn(session, ownTopic)
		s.replaces(session, names[0])
		leads := []string{names[1], session}
		for at, name := range names {
			s.plant(name, s.handover(name, leads[at], 0))
		}
		own, left := s.holds(session, nil).Seq, s.holds(names[0], nil).Seq
		next := s.handover(names[row.at], leads[row.at], 0)
		if row.wakes {
			next = s.leadsNowhere(names[row.at])
		}
		s.beginsToLead(names[row.at], next, row.landed)
		s.fanoutPasses(s.lastNumber())

		if !row.wakes {
			require.Equal(t, map[string][]uint64{names[0]: {left}, session: {own}}, seqsOf(s.mail(session, nil)), row.name)
			require.Equal(t, names[:1], s.led(session), row.name)
			require.NotNil(t, s.copy(names[row.at]).Writing, "it holds up nobody")
			continue
		}
		var again *lists.TryAgain
		_, err := s.mailOf(s.context(), s.replica, session, nil)
		require.ErrorAs(t, err, &again, row.name)
		_, _, err = s.calls.MailStands(s.context(), s.conn, session)
		require.ErrorAs(t, err, &again, row.name)
		require.Empty(t, s.led(session), row.name)
		s.advance(time.Minute)
		require.Equal(t, map[string][]uint64{session: {own}}, seqsOf(s.mail(session, nil)), row.name)
		require.Nil(t, s.copy(names[row.at]).Writing, row.name)
		require.Empty(t, s.led(session), row.name)
	}
}

func TestASettledListThatBeginsToLeadElsewhereCountsForNothing(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, another = "ses_a", "ses_b", "ses_c"
	s.signIn(session, ownTopic)
	s.signIn(replaced, ownTopic)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	own := s.holds(session, nil).Seq
	s.holds(replaced, nil)
	s.fanoutPasses(s.lastNumber())
	s.beginsToLead(replaced, s.handover(replaced, session, 0), true)
	s.advance(time.Minute)

	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold("", "list."+replaced)
	answer := make(chan error, 1)
	go func() {
		_, err := s.mailOf(s.context(), p, session, nil)
		answer <- err
	}()
	for settled := false; ; {
		testwait.Receive(t, "the next step at the list of "+replaced, held.Held())
		if settled {
			break
		}
		settled = s.copy(replaced).Writing == nil
		following := network.Withhold("", "list."+replaced)
		held.Release()
		held = following
	}
	s.beginsToLead(replaced, s.handover(replaced, another, 0), true)
	held.Release()
	err := testwait.Receive(t, "the page", answer)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Empty(t, s.led(session))
	s.advance(time.Minute)
	s.plant(another, s.leadsNowhere(another))
	require.Equal(t, map[string][]uint64{session: {own}}, seqsOf(s.mail(session, nil)))
	require.Empty(t, s.led(session))
}

func TestAReceiptLeavesANameWhoseWayIsBeingWritten(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, row := range []struct {
		name          string
		leads, landed bool
	}{
		{"a handover to the session that the log has", true, true},
		{"a handover to the session that the log lacks", true, false},
		{"a wake", false, true},
	} {
		t.Log(row.name)
		session, replaced := fmt.Sprintf("ses_reads_%d", i), fmt.Sprintf("ses_left_%d", i)
		s.signIn(session, ownTopic)
		want := map[string][]uint64{}
		var led []string
		if row.leads {
			s.signIn(replaced, ownTopic)
			s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
			want[replaced], led = []uint64{s.holds(replaced, nil).Seq}, []string{replaced}
			s.beginsToLead(replaced, s.handover(replaced, session, 0), row.landed)
		} else {
			s.replaces(session, replaced)
			s.holds(replaced, nil)
			s.beginsToLead(replaced, s.leadsNowhere(replaced), row.landed)
		}
		s.fanoutPasses(s.lastNumber())
		for range 2 {
			_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{})
			require.NoError(t, err, row.name)
			s.namesStand(session, nil, replaced)
			require.Empty(t, s.led(session), row.name)
			s.advance(time.Minute)
		}
		require.Equal(t, want, seqsOf(s.mail(session, nil)), row.name)
		require.Equal(t, led, s.led(session), row.name)
	}
}

func TestARefusalWaitsForAListOnTheWayOfItsCopy(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for at, name := range []string{"the first one wakes", "the middle one wakes"} {
		t.Log(name)
		session, names := fmt.Sprintf("ses_reads_%d", at), []string{fmt.Sprintf("ses_first_%d", at), fmt.Sprintf("ses_next_%d", at)}
		s.signIn(session, ownTopic)
		s.replaces(session, names[0])
		s.plant(names[0], s.handover(names[0], names[1], 0))
		s.plant(names[1], s.handover(names[1], session, 0))
		left := s.holds(names[0], nil).Seq
		s.beginsToLead(names[at], s.leadsNowhere(names[at]), true)
		s.fanoutPasses(s.lastNumber())

		var again *lists.TryAgain
		_, err := s.refusalOf(s.replica, session, fullScope, names[0], left)
		require.ErrorAs(t, err, &again, name)
		require.Empty(t, s.refused(names[0]), name)
		require.Empty(t, s.letters(), name)
		s.advance(time.Minute)
		s.stands(session)
		status, err := s.refusalOf(s.replica, session, fullScope, names[0], left)
		require.NoError(t, err, name)
		require.Equal(t, native.SessionRefuseStatusNotHere, status, name)
		require.Empty(t, s.refused(names[0]), name)
		require.Empty(t, s.letters(), name)
		if at == 0 {
			require.Equal(t, map[string][]uint64{names[0]: {left}}, seqsOf(s.mail(names[0], nil)), "it reads its own mail again")
		}
	}
}

func TestAHandoverThatTheLogRefusesIsCountedByEachHeartbeat(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.signIn(replaced, ownTopic)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	left := s.holds(replaced, nil).Seq
	s.fanoutPasses(s.lastNumber())
	s.beginsToLead(replaced, s.handover(replaced, session, 0), false)
	info, err := s.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	full := info.Config
	full.MaxMsgs, full.Discard = int64(info.State.Msgs), nats.DiscardNew
	_, err = s.js.UpdateStream(&full)
	require.NoError(t, err)

	s.advance(time.Minute)
	var again *lists.TryAgain
	for range 12 {
		_, err := s.mailOf(s.context(), s.replica, session, nil)
		require.ErrorAs(t, err, &again)
		before := len(s.found)
		_, _, err = s.calls.MailStands(s.context(), s.conn, session)
		require.ErrorAs(t, err, &again)
		unread := slices.DeleteFunc(slices.Clone(s.found[before:]), func(each lists.Case) bool { return each != ReplacedUnread })
		require.Equal(t, []lists.Case{ReplacedUnread}, unread)
		s.advance(5 * time.Second)
	}
	_, err = s.js.UpdateStream(&info.Config)
	require.NoError(t, err)
	require.Equal(t, map[string][]uint64{replaced: {left}}, seqsOf(s.mail(session, nil)))
}
