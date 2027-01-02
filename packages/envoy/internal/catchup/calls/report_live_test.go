//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	atTheReport = int64(-1)
	anyLag      = int64(-2)
)

type reported struct {
	*stocked
	heardOf map[string]Heard
	deaf    error
	silent  bool
}

func startReports(t *testing.T) *reported {
	t.Helper()
	s := &reported{stocked: stock(startRig(t)), heardOf: map[string]Heard{}}
	s.listens(s.replica)
	return s
}

func (s *reported) listens(p *replica) *replica {
	p.calls.settings.Heard = func(_ context.Context, session string) (Heard, error) {
		s.moving.Lock()
		defer s.moving.Unlock()
		heard := s.heardOf[session]
		if len(heard.Programs) != 0 {
			heard.Last = s.clock.Now()
		}
		heard.AbsenceKnown = s.deaf == nil
		return heard, s.deaf
	}
	p.calls.settings.OldSilent = func(context.Context) (silent, known bool) { return s.silent, s.silent }
	return p
}

func (s *reported) hears(session string, heard Heard) {
	s.moving.Lock()
	defer s.moving.Unlock()
	s.heardOf[session] = heard
}

func reads(atHost map[string]uint64) Program {
	return Program{ReadsMail: true, MailboxID: mailIdentity, AtHost: atHost}
}

func (s *reported) works(session string) *native.SessionList {
	s.t.Helper()
	s.saysCompared()
	s.hears(session, Heard{Programs: []Program{reads(nil)}})
	return s.signIn(session, ownTopic)
}

func (s *reported) isRead(session string) {
	s.t.Helper()
	s.fanoutReads(session, s.rowOf(session))
	s.fanoutPasses(s.lastNumber())
}

func (s *reported) report(session string, stopped lists.Case) Report {
	s.t.Helper()
	got, err := s.calls.Report(s.context(), s.conn, session, stopped)
	require.NoError(s.t, err)
	return got
}

func (s *reported) storedAt(stream, subject string) *int64 {
	s.t.Helper()
	message, err := s.js.GetLastMsg(stream, subject)
	require.NoError(s.t, err)
	return new(message.Time.UnixMilli())
}

func (s *reported) givesHandled(session string, next, to uint64) {
	s.t.Helper()
	s.changeRecord(session, func(record *stores.Session) {
		record.Place = stores.CopyPosition{Seq: to, LogSeq: 1}
		record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":%d,"to":%d,"since":1,"given_at":%d}`, mailIdentity, next, to, s.clock.Now().UnixMilli()))
	})
}

func fullOfGaps(session string) []stores.StoredGap {
	gaps := make([]stores.StoredGap, native.SessionMailPageMaxGaps)
	for i := range gaps {
		gaps[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true}
	}
	return gaps
}

type state struct {
	name    string
	stopped lists.Case
	// ofMailbox says that the same can stand in the mailbox of a replaced session.
	ofMailbox bool
	holdsBack bool
	unread    string
	stands    func(session string) []ReportReason
}

func (s *reported) states() []state {
	const fanoutStream = "KV_" + native.FanoutBucket
	is := func(code string) []ReportReason { return []ReportReason{{Code: code}} }
	at := func(code string, seq uint64) []ReportReason { return []ReportReason{{Code: code, Seq: &seq}} }
	foreign := s.holds("ses_foreign", nil).Seq
	return []state{
		{name: "it works", stands: func(session string) []ReportReason {
			s.holds(session, nil)
			s.isRead(session)
			return []ReportReason{}
		}},
		{name: "a copy to give again needs a right", ofMailbox: true, unread: "private_projects", stands: func(session string) []ReportReason {
			seq := s.needsTheList(session)
			s.givesHandled(session, seq, seq)
			s.isRead(session)
			return at("right_unread", seq)
		}},
		{name: "a server has to be asked for a copy to give again", ofMailbox: true, unread: "mailboxes", stands: func(session string) []ReportReason {
			seq := s.holds(session, damaged).Seq
			s.givesHandled(session, seq, seq)
			s.isRead(session)
			return []ReportReason{{Code: "copy_unread", Seq: &seq, Since: new(atTheReport)}}
		}},
		{name: "the reader of old copies has to bring those to give again", ofMailbox: true, unread: "old_copy", stands: func(session string) []ReportReason {
			first, last := s.holds(session, nil).Seq, s.holds(session, nil).Seq
			s.givesHandled(session, first, last)
			row := s.rowOf(session)
			row.Steps = nil
			s.fanoutReads(session, row)
			s.fanoutPasses(s.lastNumber())
			return at("old_mail", last)
		}},
		{name: "the next copy needs a right", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			seq := s.needsTheList(session)
			s.isRead(session)
			return at("right_unread", seq)
		}},
		{name: "a server has to be asked for the next copy", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			lost, behind := s.holds(session, damaged).Seq, s.holds(session, nil).Seq
			s.oldSays(session, chains.Lost{Gone: lost, First: 1}, behind)
			s.isRead(session)
			return []ReportReason{{Code: "copy_unread", Seq: &lost, Since: new(atTheReport)}}
		}},
		{name: "a young copy is gone", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			lost, behind := s.holds(session, damaged).Seq, s.holds(session, nil).Seq
			s.oldSays(session, chains.Lost{Gone: lost, First: behind}, behind)
			s.isRead(session)
			return at("copy_too_young", lost)
		}},
		{name: "the reader of old copies has to bring the next one", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			seq := s.holds(session, damaged).Seq
			s.isRead(session)
			return at("old_mail", seq)
		}},
		{name: "fan-out's row names another session's copy", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			s.fanoutReads(session, copied(foreign, 0))
			return at("newest_not_there", foreign)
		}},
		{name: "fan-out's row names a copy above the last one", holdsBack: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			s.fanoutReads(session, copied(900, 0))
			return at("newest_not_there", 900)
		}},
		{name: "fan-out has put it aside", ofMailbox: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			s.marks(session, 0)
			key, err := native.FanoutBehindKey(topology.FanoutSliceOf(session), session)
			require.NoError(s.t, err)
			return []ReportReason{{Code: "session_behind", Since: s.storedAt(fanoutStream, "$KV."+native.FanoutBucket+"."+key), LogSeq: new(uint64(1)), LagMS: new(anyLag)}}
		}},
		{name: "fan-out does not write its place", ofMailbox: true, stands: func(session string) []ReportReason {
			s.holds(session, nil)
			s.isRead(session)
			s.fill(1)
			key, err := native.FanoutPlaceKey(topology.FanoutSliceOf(session))
			require.NoError(s.t, err)
			return []ReportReason{{Code: "fanout_still", Since: s.storedAt(fanoutStream, "$KV."+native.FanoutBucket+"."+key)}, {Code: "fanout_behind"}}
		}},
		{name: "fan-out says that it has stopped", ofMailbox: true, stands: func(session string) []ReportReason {
			s.holds(session, nil)
			s.isRead(session)
			place := native.FanoutPlace{
				LogID: logIdentity, LogSeq: s.lastNumber(), LogAt: 1, Began: &native.FanoutBegan{LogID: logIdentity}, MailboxID: mailIdentity,
				Stopped: &native.FanoutStop{Cause: "hub_refused", Since: 7 * int64(time.Millisecond)},
			}
			key, err := native.FanoutPlaceKey(topology.FanoutSliceOf(session))
			s.putFanout(key, err, place.Encode)
			return []ReportReason{{Code: "fanout_still", Since: new(int64(7)), Why: "hub_refused"}}
		}},
		{name: "its place lies above each copy", ofMailbox: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: foreign, LogSeq: 1} })
			return []ReportReason{{Code: "place_wrong", Session: session}}
		}},
		{name: "its record has no room for a gap", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			first, passed := s.holds(session, nil).Seq, s.holds(session, nil).Seq
			third := s.holds(session, naming(first)).Seq
			s.oldSays(session, chains.Lost{First: 1, Beside: []uint64{passed}}, third)
			s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: first, LogSeq: 1} })
			s.notes(session, fullOfGaps(session)...)
			s.isRead(session)
			return is("gap_not_written")
		}},
		{name: "its record has a newer form", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			s.put(recordsBucket+"session."+session, []byte(`{"v":2}`))
			return []ReportReason{{Code: "newer_record", Session: session}}
		}},
		{name: "the record of its names has a newer form", holdsBack: true, stands: func(session string) []ReportReason {
			for _, name := range []string{session + "_b", session + "_c"} {
				s.replaces(session, name)
				s.isRead(name)
			}
			s.isRead(session)
			s.put(recordsBucket+"replaced."+session, []byte(`{"v":2}`))
			return []ReportReason{{Code: "newer_record", Session: session}}
		}},
		{name: "the record of its names has a newer form, and one copy alone needs it", holdsBack: true, stands: func(session string) []ReportReason {
			s.namesAreNewer(session)
			return []ReportReason{{Code: "newer_record", Session: session}}
		}},
		{name: "its list was not compared", ofMailbox: true, holdsBack: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			require.NoError(s.t, s.js.PurgeStream(recordsStream, &nats.StreamPurgeRequest{Subject: recordsBucket + "list." + session}))
			s.changeDuty(func(duty *stores.Duty) { duty.DoneFor, duty.UncopiedFor, duty.Open = nil, nil, nil })
			return is("list_unchecked")
		}},
		{name: "nobody has heard it", stands: func(session string) []ReportReason {
			s.isRead(session)
			last := s.clock.Now().Add(-5 * time.Minute)
			s.hears(session, Heard{Last: last})
			return []ReportReason{{Code: "away", Since: new(last.UnixMilli())}}
		}},
		{name: "another session has replaced it", holdsBack: true, stands: func(session string) []ReportReason {
			next := session + "_next"
			s.works(next)
			s.plant(session, s.handover(session, next, 0))
			s.isRead(session)
			return []ReportReason{{Code: "replaced", Since: new(int64(1)), By: next}}
		}},
		{name: "it has moved back", stands: func(session string) []ReportReason {
			s.isRead(session)
			s.moved(session, movedAway(7))
			return []ReportReason{{Code: "old_path", Change: new(uint64(7))}}
		}},
		{name: "a move has ended it", holdsBack: true, stands: func(session string) []ReportReason {
			ended := s.handover(session, "", 0)
			ended.Handover, ended.Ended, ended.CameBy, ended.LeftBy = nil, "move", new(uint64(8)), new(uint64(9))
			s.plant(session, ended)
			s.isRead(session)
			s.spoilsTheMove(session)
			return []ReportReason{{Code: "old_path", Change: new(uint64(9))}}
		}},
		{name: "it is moving", stands: func(session string) []ReportReason {
			s.isRead(session)
			s.moved(session, openMove(8))
			return []ReportReason{{Code: "moving", Since: new(moveBegan.UnixMilli()), Change: new(uint64(8))}}
		}},
		{name: "nobody knows its move", stands: func(session string) []ReportReason {
			s.isRead(session)
			s.moved(session, native.Transfer{State: native.TransferUnknown})
			return is("move_unknown")
		}},
		{name: "it has ended by itself", holdsBack: true, stands: func(session string) []ReportReason {
			s.ask(session, native.SessionListStatusEnded, native.SessionListRequest{End: s.copyList(session).ListID})
			s.isRead(session)
			return []ReportReason{{Code: "no_list", DirectMail: new(true)}}
		}},
		{name: "its list is being written", holdsBack: true, stands: func(session string) []ReportReason {
			s.isRead(session)
			seq, entry := s.entry(session)
			s.beginsToWrite(session, &native.SessionList{SessionListBase: native.SessionListBase{ListSeq: seq, Write: entry.Write}}, lists.Change)
			return []ReportReason{{Code: "list_writing", Since: new(s.clock.Now().UnixMilli())}}
		}},
		{name: "the list of a session that it replaced is being turned", holdsBack: true, stands: func(session string) []ReportReason {
			replaced := session + "_old"
			s.replaces(session, replaced)
			s.isRead(replaced)
			s.isRead(session)
			s.beginsToLead(replaced, s.leadsNowhere(replaced), false)
			return []ReportReason{{Code: "list_writing", Session: replaced, Since: &s.copy(replaced).Writing.Since}}
		}},
		{name: "its newest list is lost", holdsBack: true, stands: func(session string) []ReportReason {
			since := s.clock.Now().Add(-time.Hour).UnixMilli()
			s.changeCopy(session, func(copied *stores.ListCopy) { copied.WholeWanted = &stores.WholeWanted{Every: true, Since: since} })
			s.isRead(session)
			return []ReportReason{{Code: "whole_list_wanted", Since: &since}}
		}},
		{name: "fan-out has no row for it", stands: func(string) []ReportReason {
			s.fanoutPasses(s.lastNumber())
			return is("no_row")
		}},
		{name: "none of its programs reads mail", stands: func(session string) []ReportReason {
			s.isRead(session)
			s.hears(session, Heard{Programs: []Program{{}}})
			return is("no_mail_program")
		}},
		{name: "its host has all that waits", stands: func(session string) []ReportReason {
			s.hears(session, Heard{Programs: []Program{{}, reads(map[string]uint64{session: s.holds(session, nil).Seq})}})
			s.isRead(session)
			return is("host_busy")
		}},
		{name: "its host has 16 copies and more wait", stands: func(session string) []ReportReason {
			for range hostHolds + 1 {
				s.holds(session, nil)
			}
			s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: s.numbers[session][hostHolds-1]})}})
			s.isRead(session)
			return is("host_busy")
		}},
		{name: "it waits for the mail of another", stands: func(session string) []ReportReason {
			other := session + "_other"
			s.works(other)
			s.runs(other)
			s.hearsLater(session, other)
			s.isRead(session)
			_, look := s.look(other)
			return []ReportReason{{Code: "look_open", Session: other, Since: &look.Since}}
		}},
		{name: "the end of the connection is not known", stopped: NoConnectionEnd, stands: func(session string) []ReportReason {
			s.isRead(session)
			return is("no_connection_end")
		}},
		{name: "the build is refused", stopped: BuildRefused, stands: func(session string) []ReportReason {
			s.isRead(session)
			return is("build_refused")
		}},
		{name: "the records have other settings", stopped: lists.StoreSettings, stands: func(session string) []ReportReason {
			s.isRead(session)
			return is("store_settings")
		}},
		{name: "its rights hide all that waits", stands: func(session string) []ReportReason {
			s.listsPrivate("SECRET")
			s.hides(session, secretTopic)
			s.isRead(session)
			return is("hidden_by_rights")
		}},
		{name: "its rights hide 15 copies, its host has one, and one waits", stands: func(session string) []ReportReason {
			s.listsPrivate("SECRET")
			for range hostHolds - 1 {
				s.hides(session, secretTopic)
			}
			s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: s.holds(session, nil).Seq})}})
			s.holds(session, nil)
			s.isRead(session)
			return []ReportReason{}
		}},
		{name: "its host has all that its rights do not hide", stands: func(session string) []ReportReason {
			s.listsPrivate("SECRET")
			s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: s.holds(session, nil).Seq})}})
			s.hides(session, secretTopic)
			s.isRead(session)
			return is("host_busy")
		}},
	}
}

func (s *reported) copyList(session string) struct{ ListID string } {
	s.t.Helper()
	_, entry := s.entry(session)
	return struct{ ListID string }{entry.List.ListID}
}

func (s *reported) needsTheList(session string) uint64 {
	s.t.Helper()
	return s.holdsOf(session, namingTopic, "", envelopeOn(namingTopic, sentFrom), nil).Seq
}

func (s *reported) needsNames(session string) {
	s.t.Helper()
	to := contracts.LegacyAgentSubject(session + "_before")
	s.holdsOf(session, to, "", envelopeOn(to, sentFrom), nil)
	s.isRead(session)
}

func (s *reported) namesAreNewer(session string) {
	s.t.Helper()
	s.needsNames(session)
	s.put(recordsBucket+"replaced."+session, []byte(`{"v":2}`))
}

func (s *reported) goesThroughStates(check func(t *testing.T, each state, session string, want []ReportReason)) {
	s.advance(2 * time.Minute)
	for i, each := range s.states() {
		s.t.Run(each.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_%02d", i)
			s.works(session)
			check(t, each, session, each.stands(session))
		})
		if !each.ofMailbox {
			continue
		}
		s.t.Run(each.name+", for a replaced session", func(t *testing.T) {
			session, replaced := fmt.Sprintf("ses_%02d_new", i), fmt.Sprintf("ses_%02d_old", i)
			for topology.FanoutSliceOf(session) == topology.FanoutSliceOf(replaced) {
				replaced += "_"
			}
			s.works(session)
			s.replaces(session, replaced)
			s.isRead(session)
			want := each.stands(replaced)
			s.putPlace(topology.FanoutSliceOf(session), s.lastNumber())
			for i := range want {
				want[i].Session = replaced
			}
			check(t, each, session, want)
		})
	}
}

func TestEachReasonHasItsSession(t *testing.T) {
	s := startReports(t)

	const session, replaced = "ses_early", "ses_early_old"
	s.works(session)
	s.isRead(session)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	taken := s.plant(replaced, s.handover(replaced, session, 0))
	s.putPlace(topology.FanoutSliceOf(replaced), taken-1)
	entry, err := s.js.GetMsg(bus.Stream, taken)
	require.NoError(t, err)
	require.Equal(t, []ReportReason{{Code: "own_mail_waits", Session: replaced, Since: new(entry.Time.UnixMilli())}}, s.report(session, "").Reasons)

	s.goesThroughStates(func(t *testing.T, each state, session string, want []ReportReason) {
		got := s.report(session, each.stopped)
		for i := range got.Reasons {
			if i < len(want) && want[i].Since != nil && *want[i].Since == atTheReport {
				want[i].Since = &got.At
			}
			if lag := got.Reasons[i].LagMS; lag != nil && *lag >= 0 {
				got.Reasons[i].LagMS = new(anyLag)
			}
		}
		require.Equal(t, want, got.Reasons)
		if each.unread != "" {
			require.Equal(t, []string{each.unread}, got.Unread)
		}
		page, err := s.mailOf(s.context(), s.replica, session, nil)
		require.Equal(t, each.holdsBack, err != nil || page.RetryAfterMs != 0 || page.GapsFull, "%v", err)
		if each.holdsBack {
			require.NotEmpty(t, got.Reasons)
		}
	})
}

func factsIn(t *testing.T, got Report) []string {
	t.Helper()
	body, err := json.Marshal(got)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &fields))
	var boxes []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(fields["mailboxes"], &boxes))
	names := slices.Collect(maps.Keys(fields))
	for i, box := range boxes {
		for field := range box {
			names = append(names, []string{"own.", "old."}[i]+field)
		}
	}
	slices.Sort(names)
	return names
}

func (s *reported) reportsWhile(silent func() int, p *replica, session string) Report {
	s.t.Helper()
	type answer struct {
		got Report
		err error
	}
	ctx, cancel := s.clock.WithTimeout(s.context(), reportWithin+500*time.Millisecond)
	defer cancel()
	began, before := s.clock.Now(), p.conn.Native.Stats()
	answers := make(chan answer, 1)
	go func() {
		got, err := p.calls.Report(ctx, p.conn, session, "")
		answers <- answer{got, err}
	}()
	for {
		asked, quiet := uint64(0), 0
		testwait.Until(s.t, "the report, or only reads without an answer", func() (int, bool) {
			now, without := p.conn.Native.Stats(), silent()
			waits := (now.OutMsgs - before.OutMsgs) - (now.InMsgs - before.InMsgs)
			quiet++
			if now.OutMsgs != asked || without == 0 || waits != uint64(without) {
				asked, quiet = now.OutMsgs, 0
			}
			return quiet, len(answers) != 0 || quiet == 5
		})
		if len(answers) != 0 {
			got := <-answers
			require.NoError(s.t, got.err)
			s.advance(s.clock.Now().Sub(began))
			return got.got
		}
		s.clock.Set(slices.MinFunc(s.clock.Armed(), time.Time.Compare))
	}
}

func (s *reported) reportsWithout(session, subject, contains string) (got Report, asked int) {
	s.t.Helper()
	network := testnats.StartProxy(s.t, s.cluster.URLs()[0])
	p := s.listens(s.equips(s.startReplica(network.URL())))
	p.calls.settings.Walker = &chains.Walker{Clock: s.clock, Old: s}
	silent := network.Withhold(subject, contains)
	got = s.reportsWhile(silent.Requests, p, session)
	return got, silent.Requests()
}

func TestAnUnreadFactIsAbsent(t *testing.T) {
	s := startReports(t)
	const session, replaced = "ses_a", "ses_b"
	s.works(session)
	s.replaces(session, replaced)
	s.advance(2 * time.Minute)
	own, inherited := s.holds(session, nil).Seq, s.holds(replaced, nil).Seq
	s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: own})}})
	s.isRead(replaced)
	s.isRead(session)
	whole := s.report(session, "")
	require.Empty(t, whole.Unread)
	require.Empty(t, whole.Reasons)
	require.Len(t, whole.AtHost, 1)
	facts := factsIn(t, whole)
	lacks := func(t *testing.T, got Report, words string, absent ...string) {
		t.Helper()
		require.Equal(t, strings.Fields(words), got.Unread)
		left := factsIn(t, got)
		require.ElementsMatch(t, strings.Fields(strings.Join(absent, " ")),
			slices.DeleteFunc(slices.Clone(facts), func(name string) bool { return slices.Contains(left, name) }))
	}

	const (
		atHost   = "at_host at_host_left_out"
		records  = "refused_above_place refused_left_out gaps gaps_left_out given_again late"
		counts   = "own.newest own.waiting own.waiting_is_least own.oldest"
		ofRecord = "own.place own.withheld_newest own.passed_unseen"
		old      = "old.place old.withheld_newest old.passed_unseen old.newest old.waiting old.waiting_is_least old.oldest old.log_may_hold_more"
	)
	for _, row := range []struct {
		name, silent, words string
		absent              []string
	}{
		{"the messages of the log", valueRead + bus.Stream, "mailboxes", []string{"own.oldest old.oldest"}},
		{"the records", valueRead + recordsStream, "record list", []string{
			atHost, records, ofRecord, "mailboxes_left_out own.waiting own.waiting_is_least own.oldest own.log_may_hold_more", old, "old.session",
		}},
		{"fan-out's values", valueRead + "KV_" + native.FanoutBucket, "fanout mailboxes", []string{atHost, records, counts, old, "own.log_may_hold_more fanout log_id mailbox_id"}},
		{"the log", indexRead + bus.Stream, "fanout", []string{atHost, records, counts, old, "own.log_may_hold_more fanout log_id"}},
		{"the mailboxes", indexRead + native.MailboxStream, "mailboxes", []string{atHost, records, counts, old, "mailbox_id"}},
		{"the copies", valueRead + native.MailboxStream, "mailboxes", []string{"own.oldest old.oldest"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], row.silent)
			p := s.listens(s.equips(s.startReplica(relay.URL())))
			p.calls.settings.Walker = &chains.Walker{Clock: s.clock, Old: s}
			relay.Arm(1000)
			got := s.reportsWhile(relay.Sent, p, session)
			lacks(t, got, row.words, row.absent...)
			if row.silent == valueRead+bus.Stream {
				require.Equal(t, whole.AtHost, got.AtHost, "what comes after the silent read has its time")
			} else if got.AtHost != nil {
				require.Equal(t, []ReportCopy{{Session: session, Seq: own}}, got.AtHost, "a copy that cannot be read has its number alone")
				require.Equal(t, []string{"copy_unread", "copy_unread"}, codesOf(got))
				require.Equal(t, []string{"", replaced}, []string{got.Reasons[0].Session, got.Reasons[1].Session})
			}
		})
	}
	s.isRead(session)

	t.Run("the messages of the log and the copies, within the time of one report", func(t *testing.T) {
		s.putPlace(topology.FanoutSliceOf(session), s.lastNumber()-1)
		log := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], valueRead+bus.Stream)
		copied := testnats.StartUnansweredRelayOn(t, log.URL(), valueRead+native.MailboxStream)
		p := s.listens(s.equips(s.startReplica(copied.URL())))
		log.Arm(1000)
		copied.Arm(1000)
		got := s.reportsWhile(func() int { return log.Sent() + copied.Sent() }, p, session)
		require.Equal(t, []string{"fanout", "mailboxes"}, got.Unread)
		require.Equal(t, []ReportCopy{{Session: session, Seq: own}}, got.AtHost)
		s.isRead(session)
	})
	t.Run("the presence", func(t *testing.T) {
		s.deaf = errors.New("no answer")
		defer func() { s.deaf = nil }()
		lacks(t, s.report(session, ""), "presence", atHost)
	})
	t.Run("the move", func(t *testing.T) {
		s.spoilsTheMove(session)
		lacks(t, s.report(session, ""), "moves")
	})
	t.Run("a refused build", func(t *testing.T) {
		got := s.report(session, BuildRefused)
		lacks(t, got, "mailboxes moves", "own.oldest old.oldest")
		require.Equal(t, []ReportCopy{{Session: session, Seq: own}}, got.AtHost)
		require.Equal(t, inherited, *got.Mailboxes[1].Newest)
	})
	t.Run("the private projects", func(t *testing.T) {
		const session = "ses_c"
		s.works(session)
		s.needsTheList(session)
		s.isRead(session)
		got := s.report(session, "")
		require.Equal(t, []string{"private_projects"}, got.Unread)
		require.NotContains(t, factsIn(t, got), "own.oldest")
	})
	t.Run("an old copy", func(t *testing.T) {
		const session = "ses_d"
		s.works(session)
		seq := s.holds(session, damaged).Seq
		s.isRead(session)
		got := s.report(session, "")
		require.Equal(t, []string{"old_copy"}, got.Unread)
		require.Equal(t, &ReportCopy{Seq: seq}, got.Mailboxes[0].Oldest.Value)
	})
	t.Run("a copy that its host has and that the page could read", func(t *testing.T) {
		const session = "ses_e"
		s.works(session)
		seq := s.holds(session, nil).Seq
		s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: seq})}})
		s.isRead(session)
		relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], valueRead+native.MailboxStream)
		p := s.listens(s.equips(s.startReplica(relay.URL())))
		p.calls.settings.Walker = &chains.Walker{Clock: s.clock, Old: s}
		relay.PassThenDrop(1, 1000)
		got := s.reportsWhile(func() int { return max(relay.Sent()-1, 0) }, p, session)
		require.Equal(t, []string{"mailboxes"}, got.Unread)
		require.Equal(t, []ReportCopy{{Session: session, Seq: seq}}, got.AtHost)
		require.Equal(t, seq, got.Mailboxes[0].Oldest.Value.Seq)
		require.Equal(t, []string{"host_busy"}, codesOf(got))
	})
	t.Run("names of a newer form that one copy alone needs", func(t *testing.T) {
		const session = "ses_f"
		s.works(session)
		s.namesAreNewer(session)
		got := s.report(session, "")
		require.Equal(t, []string{"record"}, got.Unread)
		require.NotContains(t, factsIn(t, got), "own.oldest")
	})
	t.Run("names without an answer that one copy alone needs", func(t *testing.T) {
		const session = "ses_g"
		s.works(session)
		s.needsNames(session)
		got, _ := s.reportsWithout(session, valueRead+recordsStream, recordsBucket+"replaced."+session)
		require.Equal(t, []string{"record", "mailboxes"}, got.Unread, "no time is left to see that the mailboxes are still the same")
		require.Empty(t, got.Reasons)
	})
}

func TestAReportNamesTheCopyThatHasNoAnswer(t *testing.T) {
	s := startReports(t)
	for range 9 {
		s.holds("ses_foreign", nil)
	}
	for _, at := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("%d stand before it", at), func(t *testing.T) {
			session := fmt.Sprintf("ses_%d", at)
			s.works(session)
			for range 5 {
				s.holds(session, nil)
			}
			s.isRead(session)
			unread := s.numbers[session][at]
			got, asked := s.reportsWithout(session, valueRead+native.MailboxStream, fmt.Sprintf(`"seq":%d`, unread))
			require.Equal(t, 1, asked, "no second page waits for it again")
			require.Equal(t, []string{"copy_unread"}, codesOf(got))
			require.Equal(t, unread, *got.Reasons[0].Seq)
			require.Equal(t, got.At, *got.Reasons[0].Since)
			require.Equal(t, []string{"mailboxes"}, got.Unread)
			oldest := got.Mailboxes[0].Oldest
			require.Equal(t, at > 1, oldest.Read)
			if oldest.Read {
				require.Equal(t, s.numbers[session][0], oldest.Value.Seq)
			}
		})
	}
	t.Run("an old one behind one that stands", func(t *testing.T) {
		const session = "ses_old"
		s.works(session)
		first, old := s.holds(session, nil).Seq, s.holds(session, damaged).Seq
		s.isRead(session)
		got := s.report(session, "")
		require.Equal(t, []ReportReason{{Code: "old_mail", Seq: &old}}, got.Reasons)
		require.Equal(t, &ReportCopy{Seq: first}, got.Mailboxes[0].Oldest.Value)
		s.silent = true
		require.Equal(t, []ReportReason{{Code: "old_mail", Seq: &old}, {Code: "reader_silent", Seq: &old}}, s.report(session, "").Reasons)
	})
}

func TestAHostHasWhatStandsBelowTheListedNumbers(t *testing.T) {
	s := startReports(t)
	const session = "ses_a"
	s.works(session)
	first, second, last := s.holds(session, nil).Seq, s.holds(session, nil).Seq, s.holds(session, nil).Seq
	row := s.rowOf(session)
	row.Steps = []uint64{second}
	s.fanoutReads(session, row)
	s.fanoutPasses(s.lastNumber())
	s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: second})}})

	got := s.report(session, "")
	require.Equal(t, []string{"old_copy"}, got.Unread)
	require.False(t, got.Mailboxes[0].Oldest.Read, "the number that the row lists is not the oldest one")

	s.oldSays(session, chains.Lost{}, first, second, last)
	got = s.report(session, "")
	require.Empty(t, got.Unread)
	require.Equal(t, first, got.Mailboxes[0].Oldest.Value.Seq)
	var has []uint64
	for _, copied := range got.AtHost {
		has = append(has, copied.Seq)
	}
	require.Equal(t, []uint64{first, second}, has)
}

func TestAnUnreadPartOfAReplacedSessionHasItsWord(t *testing.T) {
	s := startReports(t)
	const session, replaced = "ses_a", "ses_b"
	s.works(session)
	s.replaces(session, replaced)
	s.advance(2 * time.Minute)
	s.holds(session, nil)
	s.holds(replaced, nil)
	s.isRead(replaced)
	s.isRead(session)
	row, err := native.FanoutRowKey(topology.FanoutSliceOf(replaced), replaced)
	require.NoError(t, err)
	for _, part := range []struct{ words, silent, contains string }{
		{"record list", valueRead + recordsStream, recordsBucket + "session." + replaced},
		{"list", valueRead + recordsStream, recordsBucket + "list." + replaced},
		{"fanout", valueRead + "KV_" + native.FanoutBucket, row},
	} {
		t.Run(part.words, func(t *testing.T) {
			got, _ := s.reportsWithout(session, part.silent, part.contains)
			require.Equal(t, strings.Fields(part.words), got.Unread)
			require.Equal(t, replaced, got.Mailboxes[1].Session)
			require.Nil(t, got.Mailboxes[1].Waiting)
			require.NotNil(t, got.Mailboxes[0].Waiting)
		})
	}
	t.Run("mailboxes", func(t *testing.T) {
		s.changeCopy(replaced, func(copied *stores.ListCopy) { copied.LogID = "log-before." + lossValue })
		relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], indexRead+native.MailboxStream)
		p := s.listens(s.equips(s.startReplica(relay.URL())))
		relay.PassThenDrop(1, 1000)
		got := s.reportsWhile(func() int { return max(relay.Sent()-1, 0) }, p, session)
		require.Equal(t, []string{"mailboxes"}, got.Unread)
	})
}

func TestAReportSaysThatTheMoveOfAReplacedSessionIsUnread(t *testing.T) {
	s := startReports(t)
	const session, replaced = "ses_a", "ses_b"
	s.works(session)
	s.replaces(session, replaced)
	s.changeRecord(replaced, func(record *stores.Session) { record.MoveLost = 7 })
	s.spoilsTheMove(replaced)
	s.isRead(replaced)
	s.isRead(session)
	got := s.report(session, "")
	require.Empty(t, got.Gaps)
	require.Equal(t, []string{"moves"}, got.Unread)
}

func TestAReportNamesWhatTheLossOfAMoveWaitsFor(t *testing.T) {
	const session, replaced = "ses_a", "ses_b"
	for _, row := range []struct {
		name, word string
		move       func(s *reported) native.Transfer
	}{
		{"a list that is not whole", "private_projects", func(s *reported) native.Transfer {
			return s.moveThatLost(7, lossOf(s.t, "ALPHA", time.Hour, false))
		}},
		{"an open move", "moves", func(*reported) native.Transfer { return openMove(7) }},
		{"a move that nobody knows", "moves", func(*reported) native.Transfer { return native.Transfer{State: native.TransferUnknown} }},
	} {
		for _, mover := range []string{session, replaced} {
			t.Run(row.name+", for "+mover, func(t *testing.T) {
				s := startReports(t)
				s.works(session)
				s.replaces(session, replaced)
				s.notes(session, stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: "ses_x", MailboxID: mailIdentity, Since: 6})
				s.changeRecord(mover, func(record *stores.Session) { record.MoveLost = 7 })
				s.moved(mover, row.move(s))
				s.isRead(replaced)
				s.isRead(session)
				got := s.report(session, "")
				require.Equal(t, []string{row.word}, got.Unread)
				require.Len(t, got.Gaps, 1, "the gap that is known stands")
			})
		}
	}
}

func TestALaterLookHidesNoUnreadPart(t *testing.T) {
	s := startReports(t)
	const session = "ses_a"
	s.works(session)
	s.isRead(session)
	silent := s.startReplica(s.cluster.URLs()[0])
	silent.conn.Log.Close()
	r := &reporting{Calls: s.calls, unread: map[string]bool{}, examined: map[string]lists.Examined{}}
	looks := func(store *stores.Store) error {
		_, err := r.foretells(s.context(), store, session, func(context.Context) (lists.Reading, error) {
			return lists.Reading{}, errors.New("no answer")
		})
		return err
	}
	require.ErrorIs(t, looks(silent.store), errPartsNamed)
	require.NoError(t, looks(s.store))
	require.Equal(t, map[string]bool{unreadRecord: true, unreadList: true, unreadMailboxes: true, unreadFanout: true}, r.unread)
}

func TestAnAgeThatWasNotReadIsAbsent(t *testing.T) {
	s := startReports(t)
	for _, row := range []struct {
		name    string
		stands  func(session string, last uint64)
		codes   []string
		mayHold *bool
	}{
		{"of the message behind fan-out's mark for the session", func(session string, last uint64) {
			key, err := native.FanoutBehindKey(topology.FanoutSliceOf(session), session)
			s.putFanout(key, err, native.FanoutBehind{
				LogID: logIdentity, LogSeq: last - 1, List: []byte("{}"), ListLogSeq: 1, ListLogID: logIdentity, ListWriteID: ownWrite, ListCountFrom: 1,
				Change: 1, Reason: native.FanoutBehindCopiesInLine,
			}.Encode)
		}, []string{"session_behind"}, new(true)},
		{"of the message behind fan-out's place", func(session string, last uint64) { s.putPlace(topology.FanoutSliceOf(session), last-1) }, []string{}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_" + newID()
			s.works(session)
			s.holds(session, nil)
			s.fill(10)
			s.isRead(session)
			last := s.lastNumber()
			row.stands(session, last)
			got, _ := s.reportsWithout(session, valueRead+bus.Stream, fmt.Sprintf(`"seq":%d`, last))
			require.Equal(t, row.codes, append([]string{}, codesOf(got)...))
			for _, reason := range got.Reasons {
				require.Nil(t, reason.LagMS)
				require.Equal(t, last-1, *reason.LogSeq)
			}
			require.Equal(t, []string{"fanout"}, got.Unread)
			require.Equal(t, row.mayHold, got.Mailboxes[0].LogMayHoldMore)
			require.Equal(t, row.mayHold == nil, got.Fanout[0].LagMS == nil)
			s.isRead(session)
		})
	}
}

func TestAMessageWithABrokenHeaderHasAnAge(t *testing.T) {
	s := startReports(t)
	const session = "ses_a"
	s.works(session)
	s.isRead(session)
	s.putBrokenHeader(ownTopic, "{}")
	got := s.report(session, "")
	require.Empty(t, got.Unread)
	require.Len(t, got.Fanout, 1)
	require.NotNil(t, got.Fanout[0].LagMS)
}

func TestAMailboxWithoutAnythingToGiveTakesNoPlaceInTheReport(t *testing.T) {
	s := startReports(t)
	for session, newest := range map[string]func(*stores.Session){
		"ses_asks": func(record *stores.Session) {
			record.MustAsk = json.RawMessage(fmt.Sprintf(`[{"seq":1,"since":%d}]`, s.clock.Now().UnixMilli()))
		},
		"ses_wrong": func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: 900, LogSeq: 1} },
	} {
		s.works(session)
		names := make([]string, native.SessionMaxMailboxes)
		for i := range names {
			names[i] = fmt.Sprintf("%s_%02d", session, i)
		}
		s.keepsNames(session, nil, names...)
		s.replaces(session, names...)
		s.changeRecord(names[0], newest)
		for _, name := range names[1:] {
			s.changeRecord(name, func(record *stores.Session) { record.Late = lateAt(1) })
		}
		s.isRead(session)
		got := s.report(session, "")
		var shown []string
		for _, box := range got.Mailboxes {
			shown = append(shown, box.Session)
		}
		require.ElementsMatch(t, append([]string{session}, names[1:]...), shown)
		require.Equal(t, uint64(1), *got.MailboxesLeftOut)
	}
}

func TestAHostHasNoCopyThatNoPageGivesOut(t *testing.T) {
	s := startReports(t)
	s.listsPrivate("SECRET")
	const move = 8
	for _, row := range []struct {
		name   string
		stands func(session string) (shown uint64)
	}{
		{"its rights hide it", func(session string) uint64 {
			s.hides(session, secretTopic)
			return s.holds(session, nil).Seq
		}},
		{"it came before the last move", func(session string) uint64 {
			_, entry := s.entry(session)
			entry.List.CameBy = new(uint64(move))
			s.plant(session, entry.List)
			s.moved(session, movedHere(move, 0))
			s.holds(session, nil)
			return s.holds(session, func(message *nats.Msg) { message.Header.Set(native.HeaderChange, fmt.Sprint(move)) }).Seq
		}},
		{"it stands beside the chain", func(session string) uint64 {
			first, passed := s.holds(session, nil).Seq, s.holds(session, nil).Seq
			third := s.holds(session, naming(first)).Seq
			s.oldSays(session, chains.Lost{First: 1, Beside: []uint64{passed}}, third)
			s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: first, LogSeq: 1} })
			return third
		}},
		{"fan-out has noted a gap there", func(session string) uint64 {
			s.holdsGap(session, 1)
			return s.holds(session, nil).Seq
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_" + newID()
			s.works(session)
			shown := row.stands(session)
			s.isRead(session)
			s.hears(session, Heard{Programs: []Program{reads(map[string]uint64{session: shown})}})
			got := s.report(session, "")
			require.Len(t, got.AtHost, 1)
			require.Equal(t, shown, got.AtHost[0].Seq)
			require.Zero(t, *got.AtHostLeftOut)
			require.Equal(t, map[string][]uint64{session: {shown}}, seqsOf(s.mail(session, nil)))
		})
	}
}

func TestAWorkingSessionNeverLooksWrong(t *testing.T) {
	s := startReports(t)
	const session = "ses_a"
	s.works(session)
	s.isRead(session)
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.listens(s.equips(s.startReplica(network.URL())))
	slice := topology.FanoutSliceOf(session)
	key := func(key string, err error) string {
		require.NoError(t, err)
		return "$KV." + native.FanoutBucket + "." + key
	}
	type read struct{ subject, contains string }
	for _, stopped := range []lists.Case{"", BuildRefused} {
		for _, each := range []read{
			{"", recordsBucket + "session." + session}, {"", recordsBucket + "list." + session},
			{"", key(native.FanoutPlaceKey(slice))}, {"", key(native.FanoutBehindKey(slice, session))}, {"", key(native.FanoutRowKey(slice, session))},
			{indexRead + bus.Stream, ""}, {indexRead + native.MailboxStream, ""},
		} {
			held := network.Withhold(each.subject, each.contains)
			ctx, answers := s.context(), make(chan Report, 1)
			go func() {
				got, _ := p.calls.Report(ctx, p.conn, session, stopped)
				answers <- got
			}()
			testwait.Receive(t, "the report to stand before a read", held.Held())
			copied := s.holds(session, nil)
			_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Places: only(session, copied)})
			require.NoError(t, err)
			held.Release()
			got := testwait.Receive(t, "the report", answers)
			require.Equal(t, StatusReport, got.Status)
			require.NotContains(t, codesOf(got), "place_wrong", "%s, %+v", stopped, each)
			require.NotNil(t, got.Mailboxes[0].Waiting, "%s, %+v", stopped, each)
		}
	}
}

func codesOf(got Report) (codes []string) {
	for _, reason := range got.Reasons {
		codes = append(codes, reason.Code)
	}
	return codes
}

func TestAReportWritesNothing(t *testing.T) {
	s := startReports(t)
	streams := []string{bus.Stream, native.MailboxStream, recordsStream, "KV_" + native.FanoutBucket}
	written := func() (last []uint64) {
		for _, stream := range streams {
			last = append(last, s.last(stream))
		}
		return last
	}
	for i, row := range []struct {
		name   string
		stands func(session string)
		gaps   int
	}{
		{"the record counts in the mailboxes from before", func(session string) {
			s.holds(session, nil)
			s.changeRecord(session, func(record *stores.Session) { record.MailboxID = "mail-before." + lossValue })
		}, 1},
		{"a copy stands beside the chain", func(session string) {
			first, passed := s.holds(session, nil).Seq, s.holds(session, nil).Seq
			third := s.holds(session, naming(first)).Seq
			s.oldSays(session, chains.Lost{First: 1, Beside: []uint64{passed}}, third)
			s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: first, LogSeq: 1} })
		}, 1},
		{"a server has to be asked", func(session string) {
			lost, behind := s.holds(session, damaged).Seq, s.holds(session, nil).Seq
			s.oldSays(session, chains.Lost{Gone: lost, First: 1}, behind)
		}, 0},
		{"another session waits for it", func(session string) {
			other := session + "_other"
			s.works(other)
			s.runs(session)
			s.hearsLater(other, session)
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_%d", i)
			s.works(session)
			row.stands(session)
			s.isRead(session)
			before := written()
			got := s.report(session, "")
			require.Equal(t, before, written())
			require.Len(t, got.Gaps, row.gaps)
			for _, gap := range got.Gaps {
				require.False(t, gap.Noted)
				require.Empty(t, gap.GapID)
			}
			page := s.mail(session, nil)
			require.Len(t, page.Gaps, row.gaps)
			for i, gap := range s.report(session, "").Gaps {
				require.True(t, gap.Noted)
				require.Equal(t, page.Gaps[i].GapID, gap.GapID)
				gap.GapID, gap.Noted, gap.Since, got.Gaps[i].Since = "", false, 0, 0
				require.Equal(t, got.Gaps[i], gap)
			}
		})
	}
}

func TestAnUnknownSessionIsNotKnownHere(t *testing.T) {
	s := startReports(t)
	unknown := Report{Status: StatusNotKnownHere}
	require.Equal(t, unknown, s.report("ses_never_seen", ""))

	require.Equal(t, StatusReport, s.report("ses_never_seen", BuildRefused).Status)
	s.deaf = errors.New("no answer")
	got := s.report("ses_never_seen", "")
	require.Equal(t, StatusReport, got.Status)
	require.Equal(t, []string{"presence"}, got.Unread)
	s.deaf = nil

	for name, stands := range map[string]func(session string){
		"the presence":     func(session string) { s.hears(session, Heard{Last: s.clock.Now()}) },
		"a record":         func(session string) { s.changeRecord(session, func(*stores.Session) {}) },
		"a row of fan-out": func(session string) { s.putRow(session, copied(1, 0)) },
		"a mark":           func(session string) { s.marks(session, 0) },
		"a move":           func(session string) { s.moved(session, openMove(8)) },
		"an entry":         func(session string) { s.signIn(session, ownTopic) },
	} {
		session := "ses_" + strings.ReplaceAll(name, " ", "_")
		require.Equal(t, unknown, s.report(session, ""), name)
		stands(session)
		require.Equal(t, StatusReport, s.report(session, "").Status, name)
	}
}

func TestAReportNamesWhatWaitsAndWhatAHostHas(t *testing.T) {
	s := startReports(t)
	const session, older, newer = "ses_a", "ses_b", "ses_c"
	s.works(session)
	s.replaces(session, older, newer)
	s.keepsNames(session, nil, newer, older)
	own := []native.SessionPlace{s.holds(session, nil), s.holds(session, nil), s.holds(session, nil)}
	handled, waits := s.holds(older, nil), s.holds(older, nil)
	others := []native.SessionPlace{s.holds(newer, nil), s.holds(newer, nil), s.holds(newer, nil)}
	givenAt := s.clock.Now().UnixMilli()
	changes := func(session string, change func(*mailrules.MailboxNumbers)) {
		t.Helper()
		s.changeRecord(session, func(record *stores.Session) { require.NoError(t, changeNumbers(session, record, change)) })
	}
	notice, noted := newID(), mailrules.Gap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: "ses_x", MailboxID: mailIdentity, Since: 6}
	changes(session, func(numbers *mailrules.MailboxNumbers) {
		numbers.Place = mailrules.Position(own[0])
		numbers.Refused = []mailrules.RefusalReservation{{Seq: own[2].Seq, Notice: notice, Told: true}}
		numbers.Late = []mailrules.LateCopy{{Position: mailrules.Position(own[0]), GivenAt: s.clock.Now().UnixMilli()}}
		numbers.Gaps = []mailrules.Gap{noted}
	})
	changes(older, func(numbers *mailrules.MailboxNumbers) {
		numbers.Place = mailrules.Position(handled)
		numbers.GivenAgain = &mailrules.ReplayStretch{MailboxID: mailIdentity, Next: handled.Seq, To: handled.Seq, Since: 3, GivenAt: givenAt}
	})
	changes(newer, func(numbers *mailrules.MailboxNumbers) { numbers.OthersPlace = mailrules.Position(others[0]) })
	s.hears(session, Heard{Programs: []Program{
		reads(map[string]uint64{session: own[1].Seq, newer: others[1].Seq}),
		{ReadsMail: true, MailboxID: "mail-before." + lossValue, AtHost: map[string]uint64{older: 900}},
	}})
	for _, session := range []string{older, newer, session} {
		s.isRead(session)
	}

	got := s.report(session, "")
	require.Equal(t, []string{session, mailIdentity, logIdentity}, []string{got.Session, got.MailboxID, got.LogID})
	require.Equal(t, []ReportReason{}, got.Reasons)
	require.Equal(t, []string{}, got.Unread)
	since := func(copied *ReportCopy) *ReportCopy {
		require.WithinDuration(t, testwait.Now(), time.UnixMilli(copied.FirstAt), time.Minute)
		copied.FirstAt = 0
		return copied
	}
	box := func(session string, place, newest, oldest native.SessionPlace, waiting uint64) ReportMailbox {
		return ReportMailbox{
			Session: session, Place: &ReportPlace{Seq: place.Seq, LogSeq: place.LogSeq}, Newest: &newest.Seq, Waiting: &waiting,
			WaitingIsLeast: new(bool), LogMayHoldMore: new(bool), Oldest: Known[ReportCopy]{Read: true, Value: &ReportCopy{Seq: oldest.Seq, LogSeq: oldest.LogSeq}},
			WithheldNewest: Known[uint64]{Read: true}, PassedUnseen: Known[uint64]{Read: true},
		}
	}
	for i := range got.Mailboxes {
		since(got.Mailboxes[i].Oldest.Value)
	}
	require.Equal(t, []ReportMailbox{
		box(session, own[0], own[2], own[1], 1), box(newer, others[0], others[2], others[1], 2), box(older, handled, waits, waits, 1),
	}, got.Mailboxes, "its own first, then the newest")
	require.Zero(t, *got.MailboxesLeftOut)
	for i := range got.AtHost {
		since(&got.AtHost[i])
	}
	id := strings.Repeat("a", 64)
	require.Equal(t, []ReportCopy{
		{Session: session, Seq: own[1].Seq, LogSeq: own[1].LogSeq, MessageID: id}, {Session: newer, Seq: others[1].Seq, LogSeq: others[1].LogSeq, MessageID: id},
	}, got.AtHost)
	require.Zero(t, *got.AtHostLeftOut)
	require.Equal(t, []ReportRefused{{Seq: own[2].Seq, Notice: notice}}, got.RefusedAbovePlace)
	require.Zero(t, *got.RefusedLeftOut)
	require.Equal(t, []ReportGap{{GapID: noted.ID, Kind: noted.Kind, Session: noted.Session, MailboxID: mailIdentity, Since: 6, Noted: true}}, got.Gaps)
	require.Equal(t, []ReportStretch{{Session: older, Since: 3, GivenAt: givenAt, Next: handled.Seq, To: handled.Seq}}, got.GivenAgain)
	require.Equal(t, uint64(1), *got.Late)
	var named []string
	for _, at := range got.Fanout {
		require.Equal(t, []uint64{s.lastNumber(), s.lastNumber()}, []uint64{at.Passed, at.LogLast})
		require.Equal(t, new(int64), at.LagMS)
		require.WithinDuration(t, testwait.Now(), time.UnixMilli(at.WrittenAt), time.Minute)
		named = append(named, at.Sessions...)
	}
	require.ElementsMatch(t, []string{session, older, newer}, named)

	passed := s.lastNumber()
	s.fill(2)
	require.NoError(t, s.js.DeleteMsg(bus.Stream, passed+1))
	place, _, err := s.store.ReadFanoutPlace(s.context(), topology.FanoutSliceOf(session))
	require.NoError(t, err)
	require.NotNil(t, place.Value.Data)
	got = s.report(session, "")
	stands := native.FanoutPlace{}
	stands, err = native.DecodeFanoutPlace(place.Value.Data)
	require.NoError(t, err)
	require.Equal(t, got.At-stands.LogAt/int64(time.Millisecond), *got.Fanout[0].LagMS, "the message above the place is gone, so the time in the place serves")

	const crowded = "ses_d"
	s.works(crowded)
	var names []string
	for i := range native.SessionMaxMailboxes {
		name := fmt.Sprintf("ses_old_%02d", i)
		s.plant(name, s.handover(name, crowded, 0))
		names = append(names, name)
	}
	s.keepsNames(crowded, nil, names...)
	s.changeRecord(crowded, func(record *stores.Session) { record.Unfinished = names })
	for i, session := range []string{crowded, names[0]} {
		changes(session, func(numbers *mailrules.MailboxNumbers) {
			for n := range 200 {
				numbers.Refused = append(numbers.Refused, mailrules.RefusalReservation{Seq: uint64(1000 + 2*n + i), Notice: newID(), Told: true})
			}
		})
	}
	got = s.report(crowded, "")
	require.Len(t, got.Mailboxes, native.SessionMaxMailboxes, "its own one, and 64 of replaced sessions")
	require.Equal(t, names[0], got.Mailboxes[1].Session)
	require.Equal(t, uint64(1), *got.MailboxesLeftOut)
	require.Len(t, got.RefusedAbovePlace, 256)
	require.Equal(t, []uint64{1144, 1399}, []uint64{got.RefusedAbovePlace[0].Seq, got.RefusedAbovePlace[255].Seq}, "the newest of both mailboxes")
	require.Equal(t, uint64(144), *got.RefusedLeftOut)
}
