//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const recordsStream = "KV_" + topology.SessionRecordsBucket

type stocked struct {
	*rig
	numbers map[string][]uint64

	mu    sync.Mutex
	fates map[Fate]int
	old   map[string]chains.OldRun
	away  map[uint64]chains.Single
	asked [][]chains.Wanted

	elsewhere bool
	until     time.Time
	beforeRun func()
}

func stock(r *rig) *stocked {
	r.t.Helper()
	log := streamOf(bus.Stream, "", "log-a")
	log.Subjects = []string{"notifications.agent.>", "notifications.dispatch.>", "notifications.github.>", "notifications.slack.>", native.SessionListPrefix + ">", native.NoticePrefix + ">", native.DeadLetterPrefix + ">"}
	for _, config := range []nats.StreamConfig{log, streamOf(native.MailboxStream, native.SessionMailboxPrefix+">", "mail-a")} {
		_, err := r.js.UpdateStream(&config)
		require.NoError(r.t, err)
		r.cluster.AwaitStream(r.t, config.Name, strings.TrimSuffix(config.Subjects[0], ">")+"settled")
	}
	s := &stocked{rig: r, numbers: map[string][]uint64{}, fates: map[Fate]int{}, old: map[string]chains.OldRun{}, away: map[uint64]chains.Single{}}
	s.equips(r.replica)
	return s
}

func (s *stocked) equips(p *replica) *replica {
	ahead := func() time.Time {
		s.moving.Lock()
		defer s.moving.Unlock()
		return testwait.Now().Add(s.ahead)
	}
	p.calls.settings.Walker = &chains.Walker{Clock: clocktest.WithNow(clock.Real(), ahead), Old: s}
	p.calls.settings.Copies = func(what Fate, n int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.fates[what] += n
	}
	return p
}

func (s *stocked) Run(ctx context.Context, q chains.Question) (chains.OldRun, error) {
	if s.beforeRun != nil {
		s.beforeRun()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.until, _ = ctx.Deadline()
	if s.elsewhere {
		return chains.OldRun{}, chains.ErrElsewhere
	}
	run, known := s.old[q.Session]
	run.Waits = !known
	return run, nil
}

func (s *stocked) Entry(_ context.Context, _ stores.Identity, _ string, seq uint64) (copies.Entry, chains.Found, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, known := s.away[seq]
	switch {
	case s.elsewhere:
		return copies.Entry{}, chains.NoAnswer, chains.ErrElsewhere
	case !known:
		return copies.Entry{}, chains.NoAnswer, nil
	}
	return got.Entry, got.Found, nil
}

func (s *stocked) Entries(ctx context.Context, mailbox stores.Identity, wanted []chains.Wanted) ([]chains.Reading, error) {
	read := make([]chains.Reading, len(wanted))
	for i, each := range wanted {
		var err error
		if read[i].Entry, read[i].Found, err = s.Entry(ctx, mailbox, each.Session, each.Seq); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, wanted)
	return read, nil
}

func (s *stocked) serversSay(seq uint64, got chains.Single) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away[seq] = got
}

func (s *stocked) entryAt(seq uint64) copies.Entry {
	s.t.Helper()
	at, err := s.store.ReadMailboxIdentity(s.context())
	require.NoError(s.t, err)
	value, err := s.store.OpenMailboxPage(at).Read(s.context(), seq)
	require.NoError(s.t, err)
	entry, err := copies.Read(value)
	require.NoError(s.t, err)
	return entry
}

func (s *stocked) oldSays(session string, lost chains.Lost, standing ...uint64) {
	s.t.Helper()
	run := chains.OldRun{Lost: lost}
	for _, seq := range standing {
		run.Entries = append(run.Entries, s.entryAt(seq))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.old[session] = run
}

func (s *stocked) fate(what Fate) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fates[what]
}

func (s *stocked) holds(session string, change func(*nats.Msg)) native.SessionPlace {
	s.t.Helper()
	subject := contracts.LegacyAgentSubject(session)
	return s.holdsOf(session, subject, "", envelopeOn(subject, sentFrom), change)
}

func (s *stocked) holdsOf(session, subject, project, envelope string, change func(*nats.Msg)) native.SessionPlace {
	s.t.Helper()
	logSeq := s.put(subject, []byte(envelope))
	body, err := native.CopyBody{
		FirstAt: uint64(testwait.Now().UnixMilli()), PublicationDigest: strings.Repeat("b", 64), Publisher: native.CopyPublisherAgent,
		MentionDedupeKeys: map[string]string{}, OriginSubject: subject, OriginProject: project, Body: envelope,
	}.Encode(native.SessionMailCopyKindMessage)
	require.NoError(s.t, err)
	seq := s.appends(session, native.CopyHeader{LogSeq: logSeq, ListSeq: 1, Kind: native.SessionMailCopyKindMessage, LogTime: testwait.Now().UnixNano()}, body, change)
	return native.SessionPlace{Seq: seq, LogID: logIdentity, LogSeq: logSeq}
}

func (s *stocked) holdsEvent(session, project string) native.SessionPlace {
	s.t.Helper()
	subject := contracts.DispatchIssueSubject(project, project+"-1", "issue.updated")
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: "event-1", Source: "dispatch", SourceEventID: "s-1", Topic: subject, DedupeKey: "key-1", IssuedAt: 1, PayloadSummary: "an issue", TraceID: "trace-1",
		Payload: `{"type":"issue.updated","issue_key":"` + project + `-1","actor":{"kind":"user","id":"alice"},"payload":{}}`,
		Sender:  &contracts.EnvelopeSender{SessionID: sentFrom},
	})
	require.NoError(s.t, err)
	return s.holdsOf(session, subject, project, string(envelope), nil)
}

func (s *stocked) holdsGap(session string, since uint64) uint64 {
	s.t.Helper()
	return s.holdsGapOf(session, native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: since})
}

func (s *stocked) holdsGapOf(session string, gap native.FanoutGap) uint64 {
	s.t.Helper()
	body, err := gap.Encode()
	require.NoError(s.t, err)
	return s.appends(session, native.CopyHeader{Kind: native.SessionLiveGap}, body, nil)
}

func (s *stocked) appends(session string, header native.CopyHeader, body []byte, change func(*nats.Msg)) uint64 {
	s.t.Helper()
	header.MailboxID, header.MailboxBefore, header.LogID, header.MessageID = mailIdentity, s.rowOf(session).Copy, logIdentity, strings.Repeat("a", 64)
	lines, err := header.Encode()
	require.NoError(s.t, err)
	box, err := native.SessionMailboxSubject(session, callerOf(s.t, session, fullScope).ContextID)
	require.NoError(s.t, err)
	message := &nats.Msg{Subject: box, Header: lines, Data: body}
	if change != nil {
		change(message)
	}
	stored, err := s.js.PublishMsg(message)
	require.NoError(s.t, err)
	require.Equal(s.t, native.MailboxStream, stored.Stream)
	s.numbers[session] = append(s.numbers[session], stored.Sequence)
	s.putRow(session, s.rowOf(session))
	return stored.Sequence
}

func (s *stocked) rowOf(session string) native.FanoutRow {
	numbers := s.numbers[session]
	if len(numbers) == 0 {
		return native.FanoutRow{}
	}
	last := len(numbers) - 1
	row := copied(numbers[last], 0)
	row.Steps = append([]uint64{0}, numbers[:last]...)
	slices.Reverse(row.Steps)
	row.Steps = row.Steps[:min(len(row.Steps), native.FanoutStepsMax)]
	return row
}

func naming(before uint64) func(*nats.Msg) {
	return func(message *nats.Msg) { message.Header.Set(native.HeaderMailboxBefore, fmt.Sprint(before)) }
}

func damaged(message *nats.Msg) { message.Header.Del(native.HeaderMessageID) }

func (s *stocked) replaces(session string, replaced ...string) {
	s.t.Helper()
	for _, name := range replaced {
		s.plant(name, s.handover(name, session, 0))
	}
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = append(record.Unfinished, replaced...) })
	s.fanoutPasses(s.lastNumber())
}

func (s *stocked) notes(session string, gaps ...stores.StoredGap) {
	s.t.Helper()
	body, err := stores.EncodeGaps(gaps)
	require.NoError(s.t, err)
	s.changeRecord(session, func(record *stores.Session) { record.Gaps = body })
}

func (s *stocked) gapIDs(session string) (ids []string) {
	s.t.Helper()
	for _, gap := range s.gaps(session) {
		ids = append(ids, gap.ID)
	}
	return ids
}

func (s *stocked) numbersIn(session string) mailrules.MailboxNumbers {
	s.t.Helper()
	numbers, err := forms.Numbers(session, s.record(session))
	require.NoError(s.t, err)
	return numbers
}

func (s *stocked) last(stream string) uint64 {
	s.t.Helper()
	info, err := s.js.StreamInfo(stream)
	require.NoError(s.t, err)
	return info.State.LastSeq
}

func (s *stocked) losing(subject string) *replica {
	s.t.Helper()
	relay := testnats.StartUnansweredRelayOn(s.t, s.cluster.URLs()[0], subject)
	p := s.equips(s.startReplica(relay.URL()))
	relay.Arm(1000)
	return p
}

func (s *stocked) mailOf(ctx context.Context, p *replica, session string, after map[string]uint64) (native.SessionMailPage, error) {
	s.t.Helper()
	request := native.SessionMailRequest{RequestID: gapID, After: after}
	if len(after) != 0 {
		request.MailboxID = mailIdentity
	}
	return p.calls.Mail(ctx, p.conn, callerOf(s.t, session, fullScope), request)
}

func (s *stocked) mail(session string, after map[string]uint64) native.SessionMailPage {
	s.t.Helper()
	page, err := s.mailOf(s.context(), s.replica, session, after)
	require.NoError(s.t, err)
	require.False(s.t, page.More && page.RetryAfterMs != 0)
	return page
}

func (s *stocked) givesNone(p *replica, session string, after map[string]uint64) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.context(), 4*time.Second)
	defer cancel()
	page, err := s.mailOf(ctx, p, session, after)
	var again *lists.TryAgain
	require.ErrorAs(s.t, err, &again)
	require.Zero(s.t, page)
}

func seqsOf(page native.SessionMailPage) map[string][]uint64 {
	seqs := map[string][]uint64{}
	for _, copied := range page.Copies {
		seqs[copied.Session] = append(seqs[copied.Session], copied.Seq)
	}
	return seqs
}

func toldIn(page native.SessionMailPage) (ids []string) {
	for _, gap := range page.Gaps {
		ids = append(ids, gap.GapID)
	}
	return ids
}

func reached(page native.SessionMailPage) map[string]uint64 {
	seqs := map[string]uint64{}
	for session, place := range page.Through {
		seqs[session] = place.Seq
	}
	return seqs
}

func TestAGapStandsInTheRecordBeforeAPageNamesIt(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, waiting = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	first := s.holds(session, nil).Seq
	passed := s.holds(session, nil).Seq
	third := s.holds(session, naming(first)).Seq
	s.oldSays(session, chains.Lost{First: 1, Beside: []uint64{passed}}, third)
	after := map[string]uint64{session: first}

	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], recordsBucket+"session."+session)
	stops := s.equips(s.startReplica(relay.URL()))
	release := make(chan struct{})
	relay.HoldNext(release)
	s.givesNone(stops, session, after)
	require.Empty(t, s.gaps(session))
	close(release)
	testwait.Until(t, "the write of the call that had no answer", func() (int, bool) { n := len(s.gaps(session)); return n, n != 0 })
	noted := s.gapIDs(session)
	require.Len(t, noted, 1)

	page := s.mail(session, after)
	require.Equal(t, noted, toldIn(page), "the loss is told, and once")
	require.Equal(t, map[string][]uint64{session: {third}}, seqsOf(page))
	require.Equal(t, passed, page.Gaps[0].LastLost)
	require.Contains(t, s.found, CopyBesideChain)

	fourth, fifth := s.holds(session, nil).Seq, s.holds(session, naming(third)).Seq
	sixth := s.holds(session, naming(third)).Seq
	s.oldSays(session, chains.Lost{First: 1, Beside: []uint64{fourth, fifth}}, sixth)
	page = s.mail(session, map[string]uint64{session: third})
	told := toldIn(page)
	require.Equal(t, s.gapIDs(session), told)
	require.Len(t, told, 2, "two losses of one call are one gap, and an older gap stays one of its own")
	require.Equal(t, noted[0], told[0])
	require.NotEqual(t, noted[0], told[1])
	require.Equal(t, fifth, page.Gaps[1].LastLost)
	require.Equal(t, []mailrules.NumberRange{{From: passed, To: passed}, {From: fourth, To: fifth}}, s.numbersIn(session).NotedLost)

	s.signIn(waiting, ownTopic)
	lost, behind := s.holds(waiting, damaged).Seq, s.holds(waiting, nil).Seq
	s.oldSays(waiting, chains.Lost{Gone: lost, First: 1}, behind)
	s.givesNone(s.losing(recordsBucket+"session."+waiting), waiting, nil)
	require.Empty(t, s.numbersIn(waiting).MustAsk)
	page = s.mail(waiting, nil)
	require.Empty(t, page.Copies, "no copy overtakes one that another server can still have")
	require.Empty(t, page.Gaps)
	require.NotZero(t, page.RetryAfterMs)
	require.Contains(t, s.found, ServerNotAsked)
	asked := s.numbersIn(waiting).MustAsk
	require.Len(t, asked, 1)
	require.Equal(t, lost, asked[0].Seq)
	s.advance(waitsAtMost)
	page = s.mail(waiting, nil)
	require.Equal(t, map[string][]uint64{waiting: {behind}}, seqsOf(page))
	require.Equal(t, s.gapIDs(waiting), toldIn(page))
	require.Len(t, page.Gaps, 1)
	require.Equal(t, asked, s.numbersIn(waiting).MustAsk, "a server can still bring it")
}

func TestEachReasonOfFanoutIsToldSinceItsOwnTime(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for _, row := range []struct {
		session string
		gap     native.FanoutGap
		open    bool
	}{
		{"ses_stood_still", native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: 7}, true},
		{"ses_copy_missing", native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: 1, LogTime: 7_000_001, Since: 7}, true},
		{"ses_before_list", native.FanoutGap{Reason: native.FanoutGapSubagentMailBeforeList, Since: 7}, false},
	} {
		s.signIn(row.session, ownTopic)
		first := s.holds(row.session, nil).Seq
		entry := s.holdsGapOf(row.session, row.gap)
		page := s.mail(row.session, nil)
		require.Equal(t, map[string][]uint64{row.session: {first}}, seqsOf(page))
		require.Equal(t, map[string]uint64{row.session: entry}, reached(page))
		require.Len(t, page.Gaps, 1)
		require.Equal(t, native.SessionMailPageGap{
			GapID: page.Gaps[0].GapID, Kind: native.SessionMailGapKindLost, Session: row.session, MailboxID: mailIdentity, LastLost: entry, Since: 7, OpenStart: row.open,
		}, page.Gaps[0])
		require.Equal(t, row.gap.Reason, s.gaps(row.session)[0].Reason)
	}
}

func TestALossIsToldAgainOnlyForACauseOfTheCalls(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	first := s.holds(session, nil).Seq
	second := s.holdsGap(session, 7)
	third := s.holds(session, nil).Seq
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {first, third}}, seqsOf(page))
	require.Equal(t, map[string]uint64{session: third}, reached(page))
	told := toldIn(page)
	require.Len(t, told, 1)
	require.Equal(t, native.SessionMailPageGap{
		GapID: told[0], Kind: native.SessionMailGapKindLost, Session: session, MailboxID: mailIdentity, LastLost: second, Since: 7, OpenStart: true,
	}, page.Gaps[0])
	require.Equal(t, native.FanoutGapStoodStill, s.gaps(session)[0].Reason)
	require.Equal(t, told, toldIn(s.mail(session, nil)), "it is told until a receipt names it")

	confirms := func() { s.changeRecord(session, func(record *stores.Session) { record.Gaps = nil }) }
	confirms()
	written := s.last(recordsStream)
	require.Empty(t, s.mail(session, nil).Gaps, "its number is in a noted range")
	require.Equal(t, written, s.last(recordsStream))

	for _, seq := range []uint64{first, second} {
		require.NoError(t, s.js.DeleteMsg(native.MailboxStream, seq))
	}
	s.oldSays(session, chains.Lost{Gone: second, First: third}, third)
	page = s.mail(session, nil)
	require.Empty(t, page.Gaps)
	require.NotZero(t, page.RetryAfterMs, "nothing shows yet that it has ended")
	s.advance(waitsAtMost)
	page = s.mail(session, nil)
	require.Len(t, page.Gaps, 1, "a gap entry that ended unread hides nothing: the copy below it ended too")
	require.NotEqual(t, told, toldIn(page))
	require.Equal(t, second, page.Gaps[0].LastLost)
	require.Equal(t, 1, s.fate(Expired), "the copy, and not the number that a gap has told")
	confirms()
	require.Empty(t, s.mail(session, nil).Gaps)

	s.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: strings.Repeat("f", 32), Before: lossValue, Through: third, At: 5, StreamID: "mail-a"})
	page = s.mail(session, nil)
	require.Len(t, page.Gaps, 1, "a recovery is a loss of its own")
	require.Equal(t, uint64(5), page.Gaps[0].Since)
	require.Equal(t, toldIn(page), toldIn(s.mail(session, nil)))
	_, err := s.mailOf(s.context(), s.replica, session, map[string]uint64{session: first})
	var refused *Refused
	require.ErrorAs(t, err, &refused)
	require.Equal(t, &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: page.MailboxID}, refused)
	confirms()
	require.Empty(t, s.mail(session, nil).Gaps)
}

func TestWhatOneCallFindsForOneMailboxIsOneGap(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const reader, cut, settled, own, overtaken = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e"
	for _, session := range []string{reader, own, overtaken} {
		s.signIn(session, ownTopic)
	}
	s.replaces(reader, cut, settled)
	mailboxes := []string{cut, settled, own, overtaken}
	for _, session := range mailboxes {
		s.holdsGap(session, 7)
	}
	for _, session := range []string{reader, own, overtaken} {
		s.mail(session, nil)
	}
	earlier, lost := map[string][]string{}, map[string]uint64{}
	for _, session := range mailboxes {
		earlier[session], lost[session] = s.gapIDs(session), s.holdsGap(session, 9)
		require.Len(t, earlier[session], 1)
	}
	s.changeRecord(settled, func(record *stores.Session) { record.RecordsID = "records-before" })
	s.changeCopy(settled, func(copied *stores.ListCopy) { copied.RecordsID = "records-before" })
	s.fanoutReads(settled, s.rowOf(settled))
	now := native.FanoutLoss{Value: strings.Repeat("f", 32), Before: lossValue, Through: s.last(native.MailboxStream), At: 5, StreamID: "mail-a"}
	s.loses(native.FanoutLossStoreMailboxes, now)
	findsOne := func(session string, page native.SessionMailPage) {
		t.Helper()
		gaps := slices.DeleteFunc(slices.Clone(page.Gaps), func(gap native.SessionMailPageGap) bool { return gap.Session != session })
		require.Len(t, gaps, 2, "%s: the gap of an earlier call, and one for the new identity and the gap entry", session)
		require.Equal(t, earlier[session][0], gaps[0].GapID)
		require.Equal(t, native.SessionMailPageGap{
			GapID: gaps[1].GapID, Kind: native.SessionMailGapKindLost, Session: session, MailboxID: now.StreamID + "." + now.Value,
			LastLost: lost[session], Since: 5, OpenStart: true,
		}, gaps[1])
		require.Equal(t, []string{gaps[0].GapID, gaps[1].GapID}, s.gapIDs(session))
	}

	findsOne(own, s.mail(own, nil))
	page := s.mail(reader, nil)
	findsOne(cut, page)
	findsOne(settled, page)

	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	late := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"session."+overtaken, fmt.Sprintf(`"last_lost":%d`, lost[overtaken]))
	type answer struct {
		page native.SessionMailPage
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		page, err := s.mailOf(s.context(), late, overtaken, nil)
		answered <- answer{page, err}
	}()
	testwait.Receive(t, "the write of what the page has found", held.Held())
	require.Len(t, s.gaps(overtaken), 2, "the gap of the new identity stands already")
	s.changeRecord(overtaken, func(record *stores.Session) { record.StatedRecordsID = recordsID })
	held.Release()
	got := testwait.Receive(t, "the page of the call that was overtaken", answered)
	require.NoError(t, got.err)
	findsOne(overtaken, got.page)
}

func (r *rig) readsALostList(session string, row native.FanoutRow) native.SessionListBase {
	r.t.Helper()
	r.fill(3)
	lost := native.SessionListBase{LogID: logIdentity, ListSeq: r.lastNumber() - 1, Write: newID()}
	row.LogID = logIdentity
	row.List = &native.FanoutListEntry{LogSeq: lost.ListSeq, WriteID: lost.Write, FirstSeq: lost.ListSeq, StoredAt: 1, LogID: logIdentity, RecordsID: recordsID}
	r.putRow(session, row)
	r.fanoutPasses(r.lastNumber())
	return lost
}

func (r *rig) listStandsAgain(session string, row native.FanoutRow) native.SessionListBase {
	r.t.Helper()
	was, entry := r.entry(session)
	header, body, err := listentry.Encode(entry)
	require.NoError(r.t, err)
	r.fill(1)
	require.NoError(r.t, r.js.DeleteMsg(bus.Stream, was))
	again, err := r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	require.NoError(r.t, err)
	r.fanoutReads(session, row)
	return native.SessionListBase{LogID: logIdentity, ListSeq: again.Sequence, Write: ownWrite}
}

func (r *rig) listAges(session string, row native.FanoutRow) native.SessionListBase {
	r.t.Helper()
	r.fanoutReads(session, row)
	aged, entry := r.entry(session)
	r.fill(1)
	require.NoError(r.t, r.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: r.lastNumber()}))
	return native.SessionListBase{LogID: logIdentity, ListSeq: aged, Write: entry.Write}
}

func TestALossBehindAStopStaysToldWhenTheComparisonComesSecond(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	copied := s.holds(session, nil)
	seq, _ := s.entry(session)
	s.fill(1)
	require.NoError(t, s.js.DeleteMsg(bus.Stream, seq))
	s.fanoutPasses(s.lastNumber())
	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], recordsBucket+"list."+session)
	stopped := s.startReplica(relay.URL())
	relay.PassThenDrop(1, 1000)
	short, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	require.Error(t, stopped.calls.settings.Keeper.Compare(short, stopped.store, session))
	require.Len(t, s.gapIDs(session), 1)
	s.advance(21 * time.Second)

	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	comparing := s.startReplica(network.URL())
	held, compared := network.Withhold("", "session."+session), make(chan error, 1)
	ctx := s.context()
	go func() { compared <- comparing.calls.settings.Keeper.Compare(ctx, comparing.store, session) }()
	testwait.Receive(t, "the comparison to ask for the record", held.Held())
	page := s.mail(session, nil)
	require.Len(t, page.Gaps, 1)
	require.Equal(t, s.gapIDs(session), toldIn(page))
	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Gaps: []native.SessionGapID{{Session: session, GapID: page.Gaps[0].GapID}}})
	require.NoError(t, err)
	held.Release()
	require.NoError(t, testwait.Receive(t, "the comparison of the session", compared))
	page = s.mail(session, nil)
	require.Empty(t, page.Gaps, "the page names the loss once more")
	require.Len(t, page.Copies, 1)
	require.Equal(t, copied.Seq, page.Copies[0].Seq)
}

func TestAListThatNobodyHasIsToldOnceHoweverOftenItIsCompared(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	copied := s.holds(session, nil)
	seq, entry := s.entry(session)
	s.changeCopy(session, func(copied *stores.ListCopy) { copied.Newest, copied.Before, copied.LastCount = nil, nil, 1 })
	require.NoError(t, s.js.DeleteMsg(bus.Stream, seq))
	row := s.rowOf(session)
	row.List = &native.FanoutListEntry{LogSeq: seq, WriteID: entry.Write, FirstSeq: seq, StoredAt: 1, LogID: "log-before." + lossValue, RecordsID: recordsID}
	s.putRow(session, row)
	s.fanoutPasses(s.lastNumber())
	s.changeRecord(session, func(record *stores.Session) { record.LogID = "log-before." + lossValue })
	compares := func() {
		t.Helper()
		require.NoError(t, s.calls.settings.Keeper.Compare(s.context(), s.store, session))
	}

	compares()
	told := s.gapIDs(session)
	require.Len(t, told, 1)
	compares()
	require.Equal(t, told, s.gapIDs(session), "the comparison tells the loss once more")

	none := s.ask(session, native.SessionListStatusNoList, startOn(nil))
	s.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	told = s.gapIDs(session)
	require.Len(t, told, 1, "the gap of a start without a list is joined with the open one")
	page := s.mail(session, nil)
	require.Equal(t, told, toldIn(page))
	require.Equal(t, map[string][]uint64{session: {copied.Seq}}, seqsOf(page))
	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Gaps: []native.SessionGapID{{Session: session, GapID: told[0]}}})
	require.NoError(t, err)
	for range 2 {
		compares()
		require.Empty(t, s.mail(session, nil).Gaps, "the comparison tells the loss once more")
	}
}

func TestALossThatACallHasToldStaysToldWhenTheComparisonComesSecond(t *testing.T) {
	for _, loss := range []struct {
		name   string
		needs  func(s *stocked, session string)
		noList bool
	}{
		{"the records came back", func(s *stocked, session string) {
			s.fanoutReads(session, s.rowOf(session))
			s.changeRecord(session, func(record *stores.Session) { record.RecordsID = "records-before" })
			s.changeCopy(session, func(copied *stores.ListCopy) { copied.RecordsID = "records-before" })
		}, false},
		{"fan-out has read a list that both stores lost", func(s *stocked, session string) { s.readsALostList(session, s.rowOf(session)) }, false},
		{"the list stands again in the log at a higher number", func(s *stocked, session string) { s.listStandsAgain(session, s.rowOf(session)) }, false},
		{"the list left the log by its age", func(s *stocked, session string) { s.listAges(session, s.rowOf(session)) }, true},
	} {
		t.Run(loss.name, func(t *testing.T) {
			r := startRig(t)
			s := stock(r)
			const session = "ses_a"
			s.signIn(session, ownTopic)
			copied := s.holds(session, nil)
			loss.needs(s, session)

			network, beside := testnats.StartProxy(t, s.cluster.URLs()[0]), testnats.StartProxy(t, s.cluster.URLs()[0])
			asked, comparing := s.equips(s.startReplica(network.URL())), s.startReplica(beside.URL())
			held := network.Withhold(recordsBucket+"list."+session, "")
			type answer struct {
				page native.SessionMailPage
				err  error
			}
			answered, compared := make(chan answer, 1), make(chan error, 1)
			ctx := s.context()
			go func() {
				page, err := s.mailOf(ctx, asked, session, nil)
				answered <- answer{page, err}
			}()
			testwait.Receive(t, "the copy that the call writes behind its gap", held.Held())
			late := []*testnats.Withheld{beside.Withhold(recordsBucket+"session."+session, ""), beside.Withhold(recordsBucket+"list."+session, "")}
			go func() { compared <- comparing.calls.settings.Keeper.Compare(ctx, comparing.store, session) }()
			testwait.Eventually(t, "the comparison to write what it has found", func() bool { return late[0].Count()+late[1].Count() != 0 })
			held.Release()
			got := testwait.Receive(t, "the answer to the session", answered)
			told := s.gapIDs(session)
			require.Len(t, told, 1)
			if loss.noList {
				var refused *Refused
				require.ErrorAs(t, got.err, &refused)
				require.Equal(t, native.SessionCallRefusalNoList, refused.Code)
			} else {
				require.NoError(t, got.err)
				require.Len(t, got.page.Gaps, 1)
				require.Equal(t, told[0], got.page.Gaps[0].GapID)
			}
			for _, write := range late {
				write.Release()
			}
			require.NoError(t, testwait.Receive(t, "the comparison of the session", compared))
			require.Equal(t, told, s.gapIDs(session))
			if loss.noList {
				return
			}

			_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Gaps: []native.SessionGapID{{Session: session, GapID: told[0]}}})
			require.NoError(t, err)
			page := s.mail(session, nil)
			require.Empty(t, page.Gaps, "the page names the loss once more")
			require.Len(t, page.Copies, 1)
			require.Equal(t, copied.Seq, page.Copies[0].Seq)
		})
	}
}

func TestAFullRecordGivesItsGapsAlone(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, ended, handedOver, back = "ses_a", "ses_b", "ses_c", "ses_d"
	full := func(session string) []stores.StoredGap {
		gaps := make([]stores.StoredGap, native.SessionMailPageMaxGaps)
		for i := range gaps {
			gaps[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true}
		}
		s.notes(session, gaps...)
		return gaps
	}
	alone := func(session string, gaps []stores.StoredGap) {
		t.Helper()
		page := s.mail(session, nil)
		require.True(t, page.GapsFull)
		require.Empty(t, page.Through)
		require.Empty(t, page.Copies)
		require.NotZero(t, page.RetryAfterMs)
		require.Len(t, page.Gaps, len(gaps))
		for i, gap := range gaps {
			require.Equal(t, gap.ID, page.Gaps[i].GapID)
		}
	}

	s.signIn(session, ownTopic)
	first, passed := s.holds(session, nil).Seq, s.holds(session, nil).Seq
	third := s.holds(session, naming(first)).Seq
	s.oldSays(session, chains.Lost{First: 1, Beside: []uint64{passed}}, third)
	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: first, LogSeq: 1} })
	gaps := full(session)
	alone(session, gaps)
	require.Empty(t, s.numbersIn(session).NotedLost, "no range goes in without its gap")
	s.notes(session, gaps[1:]...)
	page := s.mail(session, nil)
	require.False(t, page.GapsFull)
	require.Len(t, page.Gaps, 32)
	require.Equal(t, map[string][]uint64{session: {third}}, seqsOf(page))

	noList := func(session string) {
		t.Helper()
		_, err := s.mailOf(s.context(), s.replica, session, nil)
		var refused *Refused
		require.ErrorAs(t, err, &refused)
		require.Equal(t, native.SessionCallRefusalNoList, refused.Code)
	}
	noList("ses_never_seen")
	s.ask(ended, native.SessionListStatusEnded, native.SessionListRequest{End: s.signIn(ended, ownTopic).ListID})
	s.signIn(handedOver, ownTopic)
	s.plant(handedOver, s.handover(handedOver, "ses_x", 0))
	for _, session := range []string{ended, handedOver} {
		noList(session)
		gaps := full(session)
		alone(session, gaps)
		s.notes(session, gaps[1:]...)
		noList(session)
	}

	const reader, slept = "ses_e", "ses_f"
	s.signIn(reader, ownTopic)
	s.replaces(reader, slept)
	waits := s.holds(slept, nil).Seq
	s.changeRecord(slept, func(record *stores.Session) { record.MailboxID = "mail-before." + lossValue })
	gaps = full(slept)
	page = s.mail(reader, nil)
	require.False(t, page.GapsFull)
	require.Empty(t, page.Copies)
	require.Len(t, s.gaps(slept), 33, "the loss of its mailbox finds room")
	require.Equal(t, s.gapIDs(slept)[:32], toldIn(page))
	s.changeRecord(slept, func(record *stores.Session) { record.MailboxID = "mail-before." + lossValue })
	gaps[3].Kind, gaps[3].To = native.SessionMailGapKindWentTo, reader
	s.notes(slept, gaps...)
	page = s.mail(reader, nil)
	require.False(t, page.GapsFull)
	require.Equal(t, map[string][]uint64{slept: {waits}}, seqsOf(page))
	require.NotContains(t, toldIn(page), gaps[3].ID, "its mail comes in this page")
	require.Equal(t, s.gapIDs(slept), toldIn(page))
	require.Len(t, page.Gaps, 32)

	list := s.signIn(back, ownTopic)
	s.fill(1)
	full(back)
	require.NoError(t, s.js.DeleteMsg(bus.Stream, list.ListSeq))
	s.putRow(back, native.FanoutRow{LogID: logIdentity})
	s.fanoutPasses(s.lastNumber())
	s.givesNone(s.losing(native.SessionListPrefix+back), back, nil)
	require.Len(t, s.gaps(back), 33, "its gap stands, and yet there is no page before the list stands")
	require.False(t, s.hasEntry(back))
	s.advance(time.Minute)
	page = s.mail(back, nil)
	require.True(t, s.hasEntry(back))
	require.Equal(t, s.gapIDs(back)[:32], toldIn(page))
}

func TestAWithheldCopyIsNotedBeforeThePage(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, slackTopic = "ses_a", "ses_b", "notifications.slack.T1.C0123456789.message"
	s.listsPrivate()
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	fromSlack := func(session string) native.SessionPlace {
		return s.holdsOf(session, slackTopic, "", envelopeOn(slackTopic, sentFrom), nil)
	}
	direct := s.holds(session, nil).Seq
	own, others := fromSlack(session), fromSlack(replaced)
	event := s.holdsEvent(session, "ALPHA").Seq

	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+native.MailboxStream)
	slow := s.equips(s.startReplica(relay.URL()))
	type answer struct {
		page native.SessionMailPage
		err  error
	}
	during := func(change func()) answer {
		t.Helper()
		release, answers, ctx := make(chan struct{}), make(chan answer, 1), s.context()
		relay.HoldNextAndRepeats(release)
		go func() {
			page, err := s.mailOf(ctx, slow, session, nil)
			answers <- answer{page, err}
		}()
		testwait.Until(t, "the first get of a copy", func() (int, bool) { return relay.Sent(), relay.Sent() != 0 })
		change()
		close(release)
		return testwait.Receive(t, "the page", answers)
	}
	read := during(s.unfinishesList)
	require.NoError(t, read.err)
	require.Equal(t, map[string][]uint64{session: {direct}}, seqsOf(read.page), "it goes by the list of the answer, not of the reads")
	require.Equal(t, map[string]uint64{session: own.Seq, replaced: others.Seq}, reached(read.page))
	require.Empty(t, read.page.Gaps)

	require.Equal(t, []mailrules.NumberRange{{From: own.Seq, To: own.Seq}}, s.numbersIn(session).Withheld)
	require.Equal(t, []mailrules.NumberRange{{From: others.Seq, To: others.Seq}}, s.numbersIn(replaced).Withheld)
	written := s.last(recordsStream)
	require.Equal(t, seqsOf(read.page), seqsOf(s.mail(session, nil)))
	require.Equal(t, written, s.last(recordsStream))
	s.listsPrivate()
	require.Equal(t, map[string][]uint64{session: {direct, event}}, seqsOf(s.mail(session, nil)), "a copy from Slack holds up nothing behind it")

	s.changeRecord(session, func(record *stores.Session) { record.Withheld = nil })
	s.givesNone(s.losing(recordsBucket+"session."+session), session, nil)
	require.Empty(t, s.numbersIn(session).Withheld)

	read = during(func() {
		s.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: strings.Repeat("f", 32), Before: lossValue, Through: 1, At: 1, StreamID: "mail-a"})
	})
	var again *lists.TryAgain
	require.ErrorAs(t, read.err, &again, "the mailboxes are not those at which the page began")
	require.Zero(t, read.page)
	require.Empty(t, s.numbersIn(session).Withheld, "what such a page has found proves nothing")
}

func TestACallThatWaitedForASilentStoreComesBackSoon(t *testing.T) {
	for _, row := range []struct {
		name   string
		within time.Duration
		breaks bool
	}{
		{"the_store_stays_silent", 3 * time.Second, false},
		{"the_connection_breaks_meanwhile", time.Minute, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRig(t)
			s := stock(r)
			const session = "ses_a"
			s.signIn(session, ownTopic)
			value := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], valueRead+"KV_"+native.FanoutBucket)
			state := testnats.StartUnansweredRelayOn(t, value.URL(), "$JS.API.STREAM.INFO.KV_"+native.FanoutBucket)
			silent := s.equips(s.startReplica(state.URL()))
			value.Arm(math.MaxInt)
			state.Arm(math.MaxInt)
			ctx, cancel := context.WithTimeout(s.context(), row.within)
			defer cancel()
			failed := make(chan error, 1)
			go func() {
				_, err := s.mailOf(ctx, silent, session, nil)
				failed <- err
			}()
			if row.breaks {
				testwait.Until(t, "the store to be asked a third time", func() (int, bool) { return state.Sent(), state.Sent() >= 3 })
				state.Drop()
			}
			err := testwait.Receive(t, "the end of the call", failed)
			require.NoError(t, ctx.Err(), "the reason comes before the end of the call")
			require.Error(t, err)
			require.Equal(t, row.breaks, !errors.Is(err, context.DeadlineExceeded), "%v", err)
			after, _ := Wait(err)
			require.LessOrEqual(t, after, shortRetryMax)
		})
	}
}

func TestAPageWhoseTimeWentToASilentStoreComesAgainSoon(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	s.holds(session, nil)
	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], "$JS.API.STREAM.INFO.KV_"+native.FanoutBucket)
	silent := s.equips(s.startReplica(relay.URL()))
	relay.Arm(2)
	ctx, answered := s.context(), make(chan error, 1)
	var page native.SessionMailPage
	go func() {
		var err error
		page, err = s.mailOf(ctx, silent, session, nil)
		answered <- err
	}()
	testwait.Until(t, "the store to be asked a second time", func() (int, bool) { return relay.Sent(), relay.Sent() >= 2 })
	s.advance(readsFor)
	require.NoError(t, testwait.Receive(t, "the page", answered))
	require.Empty(t, page.Copies)
	require.NotZero(t, page.RetryAfterMs)
	require.LessOrEqual(t, page.RetryAfterMs, uint64(shortRetryMax.Milliseconds()))
}

func TestAPageThatWaitedForThePrivateProjectsComesAgainSoon(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	s.holdsEvent(session, "ALPHA")
	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], "$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket)
	p := s.equips(s.startReplica(relay.URL()))
	waits := func() time.Duration {
		t.Helper()
		ctx, cancel := context.WithTimeout(s.context(), 6*time.Second)
		defer cancel()
		page, err := s.mailOf(ctx, p, session, nil)
		require.NoError(t, err)
		require.Empty(t, page.Copies)
		return time.Duration(page.RetryAfterMs) * time.Millisecond
	}
	waits()
	answers := make(chan struct{})
	t.Cleanup(func() { close(answers) })
	relay.HoldNextAndRepeats(answers)
	require.NoError(t, p.conn.Log.ForceReconnect())
	testwait.Until(t, "the projects to be asked for on the new connection", func() (int, bool) {
		r.listClock.Advance(time.Second)
		return relay.Sent(), relay.Sent() != 0
	})
	after := waits()
	require.NotZero(t, after)
	require.LessOrEqual(t, after, shortRetryMax)
}

func TestACallThatACrowdKeepsBackComesAgainSoon(t *testing.T) {
	const session = "ses_a"
	withheld := func(subject, carrying string) func(*stocked) *replica {
		return func(s *stocked) *replica {
			relay := testnats.StartUnansweredRelayOn(s.t, s.cluster.URLs()[0], subject)
			relay.DropCarrying(carrying, math.MaxInt)
			return s.equips(s.startReplica(relay.URL()))
		}
	}
	full := func(kind stores.Kind) func(*stocked) *replica {
		return func(s *stocked) *replica {
			s.takesEachRead(kind)
			return s.replica
		}
	}
	const noTimeForCopies, longer = 900 * time.Millisecond, 2 * time.Second
	for _, row := range []struct {
		name    string
		crowd   func(*stocked) *replica
		within  time.Duration
		receipt bool
	}{
		{name: "no_time_for_the_list", crowd: withheld(valueRead+recordsStream, "list."+session), within: noTimeForCopies},
		{name: "no_time_for_the_record", crowd: withheld(valueRead+recordsStream, "session."+session), within: noTimeForCopies},
		{name: "no_time_for_the_names", crowd: func(s *stocked) *replica {
			s.replaces(session, "ses_b", "ses_c")
			return withheld(valueRead+recordsStream, "replaced."+session)(s)
		}, within: noTimeForCopies},
		{name: "no_time_for_the_copies", crowd: func(s *stocked) *replica { return s.replica }, within: noTimeForCopies},
		{name: "no_time_for_the_private_projects", crowd: withheld(indexRead+"KV_"+bus.PrivateProjectsBucket, ""), within: longer},
		{name: "no_place_for_a_mail", crowd: full(stores.Mail), within: noTimeForCopies},
		{name: "no_place_for_a_receipt", crowd: full(stores.Receipt), receipt: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRig(t)
			s := stock(r)
			s.signIn(session, ownTopic)
			s.holdsEvent(session, "ALPHA")
			p := row.crowd(s)
			var page native.SessionMailPage
			var err error
			if row.receipt {
				_, err = s.receiptOf(p, session, fullScope, native.SessionReceiptRequest{})
			} else {
				ctx, cancel := context.WithTimeout(s.context(), row.within)
				defer cancel()
				page, err = s.mailOf(ctx, p, session, nil)
			}
			wait := time.Duration(page.RetryAfterMs) * time.Millisecond
			if err != nil {
				wait, _ = Wait(err)
			}
			require.Empty(t, page.Copies)
			require.GreaterOrEqual(t, wait, shortRetryMin, "%v", err)
			require.LessOrEqual(t, wait, shortRetryMax, "%v", err)
		})
	}
}

func TestARefusedCopyIsPassedOnlyOnceItsSenderIsTold(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	want := map[string][]uint64{}
	for _, name := range []string{session, replaced} {
		told, open, plain := s.holds(name, nil).Seq, s.holds(name, nil).Seq, s.holds(name, nil).Seq
		s.changeRecord(name, func(record *stores.Session) {
			numbers, err := forms.Numbers(name, *record)
			require.NoError(t, err)
			numbers.Refused = []mailrules.RefusalReservation{{Seq: told, Notice: newID(), Told: true}, {Seq: open, Notice: newID()}}
			require.NoError(t, forms.PutNumbers(record, numbers))
		})
		want[name] = []uint64{open, plain}
	}
	page := s.mail(session, nil)
	require.Equal(t, want, seqsOf(page))
	require.Equal(t, map[string]uint64{session: want[session][1], replaced: want[replaced][1]}, reached(page))
	require.Empty(t, s.numbersIn(session).Withheld, "nothing was held back")
	require.Equal(t, []string{replaced, session}, slices.Compact(sessionsOf(page)))
}

func sessionsOf(page native.SessionMailPage) (sessions []string) {
	for _, copied := range page.Copies {
		sessions = append(sessions, copied.Session)
	}
	return sessions
}

func (s *stocked) marks(session string, change uint64) {
	s.t.Helper()
	key, err := native.FanoutBehindKey(topology.FanoutSliceOf(session), session)
	s.putFanout(key, err, native.FanoutBehind{
		LogID: logIdentity, LogSeq: 1, List: []byte("{}"), ListLogSeq: 1, ListLogID: logIdentity, ListWriteID: ownWrite, ListCountFrom: 1,
		Change: change, Reason: native.FanoutBehindCopiesInLine,
	}.Encode)
}

func keysOf(places map[string]native.SessionPlace) []string { return slices.Sorted(maps.Keys(places)) }
