//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const sentFrom = "ses_sender"

type (
	paged    = native.SessionCallAnswer[native.SessionMailPage]
	placed   = native.SessionCallAnswer[native.SessionPlaces]
	rejected = native.SessionCallAnswer[native.SessionRefuseResult]
)

type mailboxes struct {
	mu     sync.Mutex
	kept   map[string][]boxed
	first  uint64
	silent bool
	asked  int
}

type boxed struct {
	copies.Entry
	lost bool
}

func (b *mailboxes) Run(_ context.Context, q chains.Question) (chains.OldRun, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked++
	kept := b.kept[q.Session]
	run := chains.OldRun{Waits: b.silent}
	if b.silent || !slices.ContainsFunc(kept, func(each boxed) bool { return each.Seq == q.Listed[0] }) {
		run.WrongRow = !b.silent
		return run, nil
	}
	run.First = max(b.first, 1)
	behind, ended := uint64(0), false
	for _, each := range kept {
		switch {
		case each.lost && each.Seq > q.After && ended:
			return run, nil
		case each.lost && each.Seq > q.After:
			run.Gone, run.Behind = each.Seq, behind
		case !each.lost && each.Seq > q.After:
			run.Entries, ended = append(run.Entries, each.Entry), run.Gone != 0
		}
		if !each.lost {
			behind = each.Seq
		}
	}
	return run, nil
}

func (b *mailboxes) Entry(_ context.Context, _ stores.Identity, session string, seq uint64) (copies.Entry, chains.Found, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked++
	if b.silent {
		return copies.Entry{}, chains.NoAnswer, errors.New("the reader of old copies has no answer")
	}
	for _, each := range b.kept[session] {
		if each.Seq == seq && !each.lost {
			return each.Entry, chains.Here, nil
		}
	}
	return copies.Entry{}, chains.Absent, nil
}

func (b *mailboxes) Entries(ctx context.Context, mailbox stores.Identity, wanted []chains.Wanted) ([]chains.Reading, error) {
	read := make([]chains.Reading, len(wanted))
	for i, each := range wanted {
		var err error
		if read[i].Entry, read[i].Found, err = b.Entry(ctx, mailbox, each.Session, each.Seq); err != nil {
			return nil, err
		}
	}
	return read, nil
}

func (b *mailboxes) saysNothing(silent bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.silent = silent
}

func (b *mailboxes) questions() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asked
}

func (b *mailboxes) endsAt(last uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for session, kept := range b.kept {
		b.kept[session] = slices.DeleteFunc(kept, func(each boxed) bool { return each.Seq > last })
	}
}

func (b *mailboxes) numbers(session string) (numbers []uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, each := range b.kept[session] {
		numbers = append(numbers, each.Seq)
	}
	return numbers
}

func (b *mailboxes) standing(session string) (numbers []uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, each := range b.kept[session] {
		if !each.lost && each.Gap == nil {
			numbers = append(numbers, each.Seq)
		}
	}
	return numbers
}

type posted struct {
	subject   string
	source    string
	publisher string
	project   string
	payload   string
	envelope  string
	change    uint64
	logAt     time.Time
	edit      func(*natsgo.Msg)
}

func envelopeOf(subject, source, payload string) string {
	body, err := json.Marshal(map[string]any{
		"event_id": "event-" + newRequestID(), "source": source, "source_event_id": "s-1", "topic": subject, "dedupe_key": "key-1", "issued_at": 1798387100000,
		"payload_summary": "a summary", "payload": payload, "trace_id": "trace-1", "sender": map[string]string{"session_id": sentFrom, "title": ""},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func (h *mailHub) stores(session string, p posted) native.SessionPlace {
	h.t.Helper()
	p.subject = cmp.Or(p.subject, contracts.LegacyAgentSubject(session))
	entry, text := h.copyFrom(p)
	if list := h.rows[session].List; list != nil {
		entry.Header.ListSeq = list.LogSeq
	}
	return native.SessionPlace{Seq: h.appends(session, entry, text, p.edit), LogID: h.logName(), LogSeq: entry.Header.LogSeq}
}

func (h *mailHub) copyFrom(p posted) (entry copies.Entry, text []byte) {
	h.t.Helper()
	envelope := cmp.Or(p.envelope, envelopeOf(p.subject, cmp.Or(p.source, "agent"), cmp.Or(p.payload, "text "+newRequestID())))
	ack, err := h.log.stored.Publish(p.subject, []byte(envelope))
	require.NoError(h.t, err)
	if p.logAt.IsZero() {
		p.logAt = time.Now()
	}
	body := native.CopyBody{
		FirstAt: uint64(p.logAt.UnixMilli()), PublicationDigest: strings.Repeat("b", 64), Publisher: cmp.Or(p.publisher, native.CopyPublisherAgent),
		MentionDedupeKeys: map[string]string{}, OriginSubject: p.subject, OriginProject: p.project, Body: envelope,
	}
	text, err = body.Encode(native.SessionMailCopyKindMessage)
	require.NoError(h.t, err)
	header := native.CopyHeader{LogSeq: ack.Sequence, ListSeq: 1, Kind: native.SessionMailCopyKindMessage, LogTime: p.logAt.UnixNano(), Change: p.change}
	return copies.Entry{Header: header, Body: &body}, text
}

func (h *mailHub) appends(session string, entry copies.Entry, text []byte, edit func(*natsgo.Msg)) uint64 {
	h.t.Helper()
	message := h.addresses(session, &entry, text)
	if edit != nil {
		edit(message)
	}
	ack, err := h.stored.PublishMsg(message)
	require.NoError(h.t, err)
	require.Equal(h.t, native.MailboxStream, ack.Stream)
	h.box.adds(entry, ack.Sequence)
	return ack.Sequence
}

func (h *mailHub) addresses(session string, entry *copies.Entry, text []byte) *natsgo.Msg {
	h.t.Helper()
	entry.Header.MailboxID, entry.Header.LogID, entry.Header.MessageID = h.mailName(), h.logName(), strings.Repeat("a", 64)
	if numbers := h.box.numbers(session); len(numbers) != 0 {
		entry.Header.MailboxBefore = numbers[len(numbers)-1]
	}
	lines, err := entry.Header.Encode()
	require.NoError(h.t, err)
	context, err := native.ContextID(session, fullScope.Authority())
	require.NoError(h.t, err)
	entry.Session = session
	entry.Subject, err = native.SessionMailboxSubject(session, context)
	require.NoError(h.t, err)
	return &natsgo.Msg{Subject: entry.Subject, Header: lines, Data: text}
}

func (b *mailboxes) adds(entry copies.Entry, seq uint64) {
	entry.Seq, entry.StoredAt = seq, time.Now().UnixMilli()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kept[entry.Session] = append(b.kept[entry.Session], boxed{Entry: entry})
}

func (h *mailHub) keeps(session string, p posted) native.SessionPlace {
	h.t.Helper()
	place := h.stores(session, p)
	h.rowNamesAll(session)
	h.fanoutPassesAll()
	return place
}

func (h *mailHub) holds(session string) native.SessionPlace {
	h.t.Helper()
	return h.keeps(session, posted{})
}

func (h *mailHub) fills(session string, n int) (places []native.SessionPlace) {
	h.t.Helper()
	for range n {
		places = append(places, h.stores(session, posted{}))
	}
	h.rowNamesAll(session)
	h.fanoutPassesAll()
	return places
}

func (h *mailHub) fanoutTellsAGap(session string, gap native.FanoutGap, change uint64) uint64 {
	h.t.Helper()
	text, err := gap.Encode()
	require.NoError(h.t, err)
	seq := h.appends(session, copies.Entry{Header: native.CopyHeader{Kind: native.SessionLiveGap, Change: change}, Gap: &gap}, text, nil)
	h.rowNamesAll(session)
	h.fanoutPassesAll()
	return seq
}

func (h *mailHub) rowNamesAll(session string) {
	h.t.Helper()
	h.rowNames(session, h.box.numbers(session)...)
}

func (h *mailHub) rowNames(session string, numbers ...uint64) {
	h.t.Helper()
	row := h.rows[session]
	last := len(numbers) - 1
	steps := append([]uint64{0}, numbers[:last]...)
	slices.Reverse(steps)
	row.Steps = steps[:min(len(steps), native.FanoutStepsMax)]
	row.LogID, row.MailboxID, row.MessageID, row.Copy = h.logName(), h.mailName(), strings.Repeat("a", 64), numbers[last]
	row.StoredAt, row.LogSeq, row.LogTime = time.Now().UnixNano(), 1, time.Now().UnixNano()
	h.box.mu.Lock()
	for _, each := range h.box.kept[session] {
		if each.Seq != row.Copy {
			continue
		}
		row.Change = each.Header.Change
		if each.Header.LogSeq != 0 {
			row.LogSeq, row.LogTime = each.Header.LogSeq, each.Header.LogTime
		}
	}
	h.box.mu.Unlock()
	h.putRow(session, row)
}

func (h *mailHub) loses(session string, numbers ...uint64) {
	h.t.Helper()
	for _, seq := range numbers {
		require.NoError(h.t, h.stored.DeleteMsg(native.MailboxStream, seq))
	}
	h.marksLost(session, numbers...)
}

func (h *mailHub) marksLost(session string, numbers ...uint64) {
	h.box.mu.Lock()
	defer h.box.mu.Unlock()
	for i, each := range h.box.kept[session] {
		if slices.Contains(numbers, each.Seq) {
			h.box.kept[session][i].lost = true
		}
	}
}

func (h *mailHub) finds(from backup, session string, seq uint64) {
	h.t.Helper()
	h.restores(from, "")
	h.box.mu.Lock()
	defer h.box.mu.Unlock()
	for i, each := range h.box.kept[session] {
		if each.Seq == seq {
			h.box.kept[session][i].lost = false
		}
	}
}

func (h *mailHub) endsMailUpTo(last uint64) {
	h.t.Helper()
	require.NoError(h.t, h.stored.PurgeStream(native.MailboxStream, &natsgo.StreamPurgeRequest{Sequence: last + 1}))
	h.box.mu.Lock()
	defer h.box.mu.Unlock()
	h.box.first = last + 1
	for _, kept := range h.box.kept {
		for i := range kept {
			kept[i].lost = kept[i].lost || kept[i].Seq <= last
		}
	}
}

type faultyReads struct {
	*testnats.UnansweredRelay
	mu     sync.Mutex
	broken map[uint64]string
}

const (
	mailboxRead   = valueRead + native.MailboxStream
	anErrorAnswer = "{"
	nothingThere  = `{"seq":1000000000}`
)

func (h *mailHub) startFaultyReads(url string) *faultyReads {
	h.t.Helper()
	f := &faultyReads{broken: map[uint64]string{}}
	f.UnansweredRelay = testnats.StartPublishRewriteRelayOn(h.t, url, mailboxRead, func(body []byte) ([]byte, error) {
		var asked struct {
			Seq uint64 `json:"seq"`
		}
		if err := json.Unmarshal(body, &asked); err != nil {
			return nil, err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if answer, is := f.broken[asked.Seq]; is {
			return []byte(answer), nil
		}
		return body, nil
	})
	return f
}

func (f *faultyReads) breaks(answer string, numbers ...uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.broken)
	for _, seq := range numbers {
		f.broken[seq] = answer
	}
}

const otherLeader = "test.other_leader."

func storeWithOtherLeader() natsgrant.Permissions {
	store := natsgrant.CatchupStore()
	store.Publish = append(slices.Clone(store.Publish), otherLeader+"*")
	return store
}

func (h *mailHub) startOtherLeader(stream string, leads *atomic.Bool, says func(read, request string, answer []byte) []byte) (url string) {
	t := h.t
	t.Helper()
	url = h.store.URLs()[0]
	reads := map[string]string{otherLeader + "info": streamRead + stream, otherLeader + "value": valueRead + stream}
	_, err := h.admin.Subscribe(otherLeader+"*", func(msg *natsgo.Msg) {
		read := reads[msg.Subject]
		answer, err := h.admin.Request(read, msg.Data, 5*time.Second)
		if err != nil {
			if t.Context().Err() == nil {
				t.Errorf("ask the leader for %s: %v", read, err)
			}
			return
		}
		body := answer.Data
		if said := says(read, string(msg.Data), body); leads.Load() {
			body = said
		}
		_ = msg.Respond(body)
	})
	require.NoError(t, err)
	h.store.AwaitInterest(t, otherLeader+"any")
	for to, read := range reads {
		relay := testnats.StartUnansweredRelayOn(t, url, read)
		relay.Misdirect(0, math.MaxInt, to)
		url = relay.URL()
	}
	return url
}

func changedAnswer(t *testing.T, answer []byte, change func(said map[string]any)) []byte {
	var said map[string]any
	if err := json.Unmarshal(answer, &said); err != nil {
		t.Errorf("read an answer of the leader: %v", err)
		return nil
	}
	change(said)
	told, err := json.Marshal(said)
	if err != nil {
		t.Errorf("write the answer of another leader: %v", err)
	}
	return told
}

func asks[Result any](s *mailSession, verb, id string, body []byte, stated native.CanonicalScope, decode func([]byte) (native.SessionCallAnswer[Result], error)) (answer func() native.SessionCallAnswer[Result]) {
	t := s.h.t
	t.Helper()
	answered := s.publishes(verb, id, body, stated)
	return func() native.SessionCallAnswer[Result] {
		t.Helper()
		got, err := decode(testwait.Receive(t, "the answer to "+verb+" of "+s.id, answered))
		require.NoError(t, err)
		require.Equal(t, id, got.RequestID)
		return got
	}
}

func (s *mailSession) asksForMail(request native.SessionMailRequest) (answer func() paged) {
	s.h.t.Helper()
	request.RequestID = cmp.Or(request.RequestID, newRequestID())
	if request.After != nil || request.Reach != 0 {
		request.MailboxID = cmp.Or(request.MailboxID, s.h.mailName())
	}
	body, err := native.EncodeSessionMailRequest(request)
	require.NoError(s.h.t, err)
	return asks(s, native.SessionCallVerbMail, request.RequestID, body, s.scope, native.DecodeSessionMailAnswer)
}

func (s *mailSession) mail(after map[string]uint64) native.SessionMailPage {
	s.h.t.Helper()
	got := s.asksForMail(native.SessionMailRequest{After: after})()
	require.Nil(s.h.t, got.Refusal, "%+v", got.Refusal)
	return *got.Result
}

func (s *mailSession) asksToConfirm(request native.SessionReceiptRequest) (answer func() placed) {
	s.h.t.Helper()
	request.RequestID = cmp.Or(request.RequestID, newRequestID())
	request.MailboxID, request.LogID = cmp.Or(request.MailboxID, s.h.mailName()), cmp.Or(request.LogID, s.h.logName())
	body, err := native.EncodeSessionReceiptRequest(request)
	require.NoError(s.h.t, err)
	return asks(s, native.SessionCallVerbReceipt, request.RequestID, body, s.scope, native.DecodeSessionReceiptAnswer)
}

func (s *mailSession) confirms(request native.SessionReceiptRequest) map[string]native.SessionPlace {
	s.h.t.Helper()
	got := s.asksToConfirm(request)()
	require.Nil(s.h.t, got.Refusal, "%+v", got.Refusal)
	return got.Result.Places
}

func (s *mailSession) hearsOfGaps(replicas ...*replica) native.SessionMailPage {
	s.h.t.Helper()
	return testwait.Until(s.h.t, "a page of "+s.id, func() (page native.SessionMailPage, answered bool) {
		got := s.asksForMail(native.SessionMailRequest{})()
		if got.Refusal == nil {
			return *got.Result, true
		}
		for _, r := range replicas {
			r.clock.Advance(time.Second)
		}
		return page, false
	})
}

func (s *mailSession) hasSaved(gaps []native.SessionMailPageGap, replicas ...*replica) {
	s.h.t.Helper()
	request := native.SessionReceiptRequest{}
	for _, gap := range gaps {
		request.Gaps = append(request.Gaps, native.SessionGapID{Session: gap.Session, GapID: gap.GapID})
	}
	testwait.Until(s.h.t, "the receipt for the gaps of "+s.id, func() (*native.SessionCallRefusal, bool) {
		got := s.asksToConfirm(request)()
		if got.Refusal != nil {
			for _, r := range replicas {
				r.clock.Advance(time.Second)
			}
		}
		return got.Refusal, got.Refusal == nil
	})
}

func (s *mailSession) upTo(place native.SessionPlace) native.SessionReceiptRequest {
	return native.SessionReceiptRequest{Places: map[string]native.SessionPlace{s.id: place}}
}

func (s *mailSession) asksToRefuse(mailbox string, seq uint64, reason native.SessionRefuseReason) (answer func() rejected) {
	s.h.t.Helper()
	reason.Kind = cmp.Or(reason.Kind, native.RefuseKindHostRefused)
	request := native.SessionRefuseRequest{RequestID: newRequestID(), MailboxID: s.h.mailName(), Session: mailbox, Seq: seq, Reason: reason}
	body, err := native.EncodeSessionRefuseRequest(request)
	require.NoError(s.h.t, err)
	return asks(s, native.SessionCallVerbRefuse, request.RequestID, body, s.scope, native.DecodeSessionRefuseAnswer)
}

func (s *mailSession) refuses(mailbox string, seq uint64) (status string) {
	s.h.t.Helper()
	got := s.asksToRefuse(mailbox, seq, native.SessionRefuseReason{})()
	require.Nil(s.h.t, got.Refusal, "%+v", got.Refusal)
	return got.Result.Status
}

func requireTryAgain[Result any](h *mailHub, got native.SessionCallAnswer[Result]) {
	h.t.Helper()
	require.NotNil(h.t, got.Refusal, "%+v", got.Result)
	require.Equal(h.t, native.SessionCallRefusalUnavailable, got.Refusal.Code)
	require.NotZero(h.t, got.Refusal.RetryAfterMs)
}

func (r *replica) ticksWhile(t *testing.T, waits func()) {
	t.Helper()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				r.clock.Advance(500 * time.Millisecond)
				testwait.Span(t, 20*time.Millisecond, "what the server refuses has no answer, and only the clock ends its wait")
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	waits()
}

func (h *mailHub) standsStillBefore(subject string, asks func()) (r *replica, held *testnats.Withheld) {
	h.t.Helper()
	network := testnats.StartProxy(h.t, h.store.URLs()[0])
	r = h.run(runsAs{url: network.URL(), old: h.box})
	held = network.Withhold(subject, "")
	asks()
	testwait.Receive(h.t, "the replica to stand still before it writes "+subject, held.Held())
	require.NoError(h.t, r.service.LeaveQueues())
	return r, held
}

func (h *mailHub) handsOver(session, to string) {
	h.t.Helper()
	list, successor := h.lastEntry(session).List, h.lastEntry(to)
	list.ListID, list.Handover = newRequestID(), &listentry.HandoverTo{To: to, Since: 1, OfList: successor.seq, OfWrite: successor.Write}
	h.plants(session, list)
	h.changeRecord(to, func(record *stores.Session) { record.Unfinished = append(record.Unfinished, session) })
	h.fanoutReads(session)
}

type letter struct {
	bus.StoredMessage
	id string
}

func (h *mailHub) letters(prefix string) (found []letter) {
	h.t.Helper()
	messages, err := testnats.StoredMessages(h.log.stored, bus.Stream)
	require.NoError(h.t, err)
	for _, message := range messages {
		if !strings.HasPrefix(message.Subject, prefix) {
			continue
		}
		answer, err := h.log.admin.RequestWithContext(testnats.Context(h.t), valueRead+bus.Stream, fmt.Appendf(nil, `{"seq":%d}`, message.Sequence))
		require.NoError(h.t, err)
		var read struct {
			Message struct {
				Subject string `json:"subject"`
				Header  []byte `json:"hdrs"`
				Data    []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(h.t, json.Unmarshal(answer.Data, &read))
		found = append(found, letter{
			bus.StoredMessage{Sequence: message.Sequence, Subject: read.Message.Subject, HeaderBlock: read.Message.Header, Data: read.Message.Data},
			message.Header.Get(natsgo.MsgIdHdr),
		})
	}
	return found
}

type program struct {
	*mailSession
	replicas []*replica
	after    map[string]uint64
	places   map[string]native.SessionPlace
	got      map[string][]uint64
	told     map[string]native.SessionMailPageGap
	hidden   map[uint64]bool
	pause    time.Duration
}

func (s *mailSession) program(replicas ...*replica) *program {
	p := &program{mailSession: s, replicas: replicas, told: map[string]native.SessionMailPageGap{}, hidden: map[uint64]bool{}}
	p.connects()
	return p
}

func (p *program) connects() {
	p.after, p.got, p.places = nil, map[string][]uint64{}, map[string]native.SessionPlace{}
}

func (p *program) beginsAt(session string) uint64 {
	if seq, named := p.after[session]; named {
		return seq
	}
	record := p.h.recordOf(session)
	if session == p.id {
		return record.Place.Seq
	}
	var others stores.CopyPosition
	if len(record.OthersPlace) != 0 {
		require.NoError(p.h.t, json.Unmarshal(record.OthersPlace, &others))
	}
	return max(record.Place.Seq, others.Seq)
}

func (p *program) takes(reach uint64, page native.SessionMailPage) {
	t := p.h.t
	t.Helper()
	require.LessOrEqual(t, len(page.Copies), native.SessionMailPageMaxCopies)
	require.False(t, page.More && page.RetryAfterMs != 0, "a page reads on at once or later")
	got := map[string][]uint64{}
	for _, copied := range page.Copies {
		got[copied.Session] = append(got[copied.Session], copied.Seq)
	}
	next := map[string]uint64{}
	for session, through := range page.Through {
		begin := p.beginsAt(session)
		var passed []uint64
		for _, seq := range p.h.box.standing(session) {
			if seq > begin && seq <= through.Seq && !p.hidden[seq] {
				passed = append(passed, seq)
			}
		}
		require.Equal(t, passed, got[session], "a page of %s from %d on up to %d holds each copy that it passes, in order", session, begin, through.Seq)
		delete(got, session)
		next[session] = through.Seq
		p.places[session] = through
		p.got[session] = append(p.got[session], passed...)
		if page.More || page.RetryAfterMs != 0 || page.MoreMailboxes != 0 {
			continue
		}
		known := p.h.rows[session].Copy
		if session == p.id {
			known = max(known, reach)
		}
		for _, seq := range p.h.box.standing(session) {
			require.False(t, seq > through.Seq && seq <= known, "a page says that nothing waits while copy %d of %s waits", seq, session)
		}
	}
	require.Empty(t, got, "a page holds copies of the mailboxes that it names alone")
	p.after = next
	for _, gap := range page.Gaps {
		p.told[gap.GapID] = gap
	}
}

func (p *program) asksOnce(reach uint64) (page native.SessionMailPage, answered bool) {
	p.h.t.Helper()
	got := p.asksForMail(native.SessionMailRequest{After: p.after, Reach: reach})()
	if got.Refusal != nil {
		require.Equal(p.h.t, native.SessionCallRefusalUnavailable, got.Refusal.Code)
		p.waitsFor(got.Refusal.RetryAfterMs)
		return page, false
	}
	p.takes(reach, *got.Result)
	return *got.Result, true
}

func (p *program) waitsFor(ms uint64) {
	if ms == 0 {
		return
	}
	for _, r := range p.replicas {
		r.clock.Advance(max(p.pause, time.Duration(ms)*time.Millisecond))
	}
}

func (p *program) reads() native.SessionMailPage { p.h.t.Helper(); return p.reaches(0) }

func (p *program) reaches(reach uint64) native.SessionMailPage {
	p.h.t.Helper()
	return testwait.Until(p.h.t, p.id+" to have all its mail", func() (native.SessionMailPage, bool) {
		page, answered := p.asksOnce(reach)
		p.waitsFor(page.RetryAfterMs)
		return page, answered && !page.More && page.RetryAfterMs == 0
	})
}

func (p *program) handles() map[string]native.SessionPlace {
	p.h.t.Helper()
	request := native.SessionReceiptRequest{Places: p.places}
	for id, gap := range p.told {
		request.Gaps = append(request.Gaps, native.SessionGapID{Session: gap.Session, GapID: id})
	}
	return p.confirms(request)
}

func seqsOf(places []native.SessionPlace) (numbers []uint64) {
	for _, place := range places {
		numbers = append(numbers, place.Seq)
	}
	return numbers
}
