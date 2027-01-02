//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topology"
)

const fanoutTurn = 20 * time.Millisecond

type realFanout struct {
	t        *testing.T
	h        *mailHub
	log      *look.StreamLeader
	mail     *look.StreamLeader
	network  *testnats.Proxy
	readsLog jetstream.JetStream
	states   *state.State
	lists    *records.Reader
	records  string
	held     *heldCopies
	stops    func()
}

func mailHubForFanout(t *testing.T, started *hub) *mailHub {
	t.Helper()
	h := newMailHub(t, started, started)
	h.fanoutDraws = true
	emptyStores(t, started, started)
	h.changes(bus.Stream, func(config *jetstream.StreamConfig) {
		config.DenyDelete, config.DenyPurge, config.Discard = true, true, jetstream.DiscardNew
	})
	h.changes(fanoutStream, func(config *jetstream.StreamConfig) { config.AllowMsgTTL = true })
	return h
}

func (h *mailHub) startsFanout(holds string) *realFanout {
	h.t.Helper()
	f := h.runsFanout(holds)
	f.drawsItsLosses()
	return f
}

func (h *mailHub) runsFanout(holds string) *realFanout {
	t := h.t
	t.Helper()
	ctx := testnats.Context(t)
	raw := h.makesFanoutsReaders()
	kv, err := bus.OpenKeyValue(ctx, h.admin, raw, native.FanoutBucket)
	require.NoError(t, err)
	storesConn, err := natsgo.Connect(h.url, natsgo.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(storesConn.Close)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	logConn, err := natsgo.Connect(network.URL(), natsgo.ReconnectBufSize(-1), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(20*time.Millisecond), natsgo.ReconnectJitter(0, 0))
	require.NoError(t, err)
	t.Cleanup(logConn.Close)
	readsLog, err := jetstream.New(logConn, jetstream.WithDefaultTimeout(2*time.Second))
	require.NoError(t, err)
	leads, err := jetstream.New(h.admin, jetstream.WithDefaultTimeout(2*time.Second))
	require.NoError(t, err)
	f := &realFanout{
		t: t, h: h, log: look.NewStreamLeader(leads, bus.Stream), mail: look.NewStreamLeader(leads, native.MailboxStream),
		network: network, readsLog: readsLog,
		states: state.New(kv), records: h.ids[recordsStream], held: &heldCopies{session: holds},
	}
	places := stores.NewPlaces()
	store := func() (*stores.Store, error) {
		return stores.New(stores.Conns{Log: storesConn, Native: storesConn}, places, stores.SignIn, new(bus.LeaderAsks))
	}
	f.lists = records.New(records.Config{Records: store, LogLists: store, Log: f.log, State: f.states})

	running, end := context.WithCancel(context.Background())
	var slices sync.WaitGroup
	for number := range native.FanoutSlices {
		slices.Go(func() {
			err := f.runs(running, number)
			for errors.Is(err, slice.ErrStoreChanged) {
				err = f.runs(running, number)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("slice %d of fan-out ended: %v", number, err)
			}
		})
	}
	f.stops = func() {
		end()
		slices.Wait()
	}
	t.Cleanup(f.stops)
	return f
}

func (f *realFanout) drawsItsLosses() {
	f.h.t.Helper()
	lastDrawnFirst := []string{native.FanoutLossStoreMailboxes, native.FanoutLossStoreLog}
	for _, store := range lastDrawnFirst {
		f.h.losses[store] = testwait.Until(f.h.t, "fan-out to draw the loss value of the "+store, func() (native.FanoutLoss, bool) {
			loss, _, err := f.states.ReadLoss(testnats.Context(f.h.t), store)
			return loss, err == nil && loss.StreamID == f.h.ids[lossStores[store]]
		})
	}
}

func (h *mailHub) makesFanoutsReaders() natsgo.JetStreamContext {
	h.t.Helper()
	raw, err := bus.JetStreamOn(h.admin, natsgo.MaxWait(writerHas))
	require.NoError(h.t, err)
	for _, reader := range topology.FanoutReaders() {
		_, err := raw.AddConsumer(reader.Stream, &reader.Consumer.Config)
		require.NoError(h.t, err, reader.Consumer.Config.Durable)
	}
	return raw
}

func (h *mailHub) attends() {
	h.t.Helper()
	h.putRecord(h.t, native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
}

func (h *mailHub) leaves(session string) {
	h.t.Helper()
	require.NoError(h.t, presence.End(testnats.Context(h.t), h.admin, session, "instance-"+session))
	h.attends()
}

func (h *mailHub) losesTheOldestOfTheLog() {
	h.t.Helper()
	kept := int64(h.lastNumber() - 1)
	h.changes(bus.Stream, func(config *jetstream.StreamConfig) { config.Discard, config.MaxMsgs = jetstream.DiscardOld, kept })
	testwait.Until(h.t, "the log to end its oldest message", func() (uint64, bool) {
		info, err := h.log.stored.StreamInfo(bus.Stream)
		require.NoError(h.t, err)
		return info.State.FirstSeq, info.State.FirstSeq == 2
	})
	h.changes(bus.Stream, func(config *jetstream.StreamConfig) { config.Discard, config.MaxMsgs = jetstream.DiscardNew, -1 })
}

func (f *realFanout) readsNothing() { f.network.Cut() }

func (f *realFanout) readsOn() { f.network.Restore() }

func (f *realFanout) notesALoss() native.FanoutSign {
	f.h.t.Helper()
	return testwait.Until(f.h.t, "fan-out to note a loss", func() (native.FanoutSign, bool) {
		for of := range native.FanoutSlices {
			if sign, _, err := f.states.ReadSign(testnats.Context(f.h.t), of); err == nil {
				return sign, true
			}
		}
		return native.FanoutSign{}, false
	})
}

func (f *realFanout) passes(number uint64, sessions ...string) {
	f.h.t.Helper()
	f.stands(number)
	for _, session := range sessions {
		testwait.Until(f.h.t, "fan-out to copy what it still owes "+session, func() (native.FanoutBehind, bool) {
			mark, _, err := f.states.ReadBehind(testnats.Context(f.h.t), topology.FanoutSliceOf(session), session)
			return mark, errors.Is(err, natsgo.ErrKeyNotFound)
		})
	}
}

func (f *realFanout) stands(number uint64) {
	f.h.t.Helper()
	for of := range native.FanoutSlices {
		testwait.Until(f.h.t, fmt.Sprintf("slice %d of fan-out to pass message %d", of, number), func() (native.FanoutPlace, bool) {
			place, _, err := f.states.ReadPlace(testnats.Context(f.h.t), of)
			return place, err == nil && place.LogID == f.h.logName() && place.LogSeq >= number
		})
	}
}

func (f *realFanout) runs(ctx context.Context, number int) error {
	cfg := slice.Config{Slice: number, RecordsID: f.records, PlaceEvery: fanoutTurn, RetryEvery: fanoutTurn, LossMargin: f.h.lossMargin}
	history := oldlog.NewWalker(f.lists)
	start, err := slice.Take(ctx, cfg, slice.Takeover{
		Claim: f.claims, Kept: f.states, Look: f.looks, History: history, AnyEntry: f.log,
		Entries: f.lists, Lists: records.Decoder{}, Log: f.h.js, Mailboxes: f.h.js,
	})
	if err != nil {
		return err
	}
	writer := copywrite.New(f.h.js, copywrite.Config{MailboxID: start.Stores.Mailboxes.ID(), QuietOpen: 4})
	defer func() { _ = writer.Close(ctx) }()
	sees := route.NewVisibility(func() visible.PrivateList { return visible.PrivateList{State: visible.ListWhole} }, records.ReaderOf)
	var pass *oldlog.Pass
	run := slice.New(cfg, slice.Dependencies{
		Log: f.readsLog, Mailboxes: f.h.js, State: f.states, Writer: holdingWriter{writer, f.held}, Lists: records.Decoder{}, Visible: sees, History: history,
		OwnCopies: look.NewMailboxes(f.mail, f.mail, look.Config{Loss: start.Stores.Mailboxes.Now.Loss, LeadSettles: time.Nanosecond}), Look: f.looks(start.Stores), Renew: f.renews,
		Marked: func(session string, mark native.FanoutBehind, turn uint64) {
			if err := pass.Join(session, mark, turn); err != nil {
				f.t.Errorf("the old log is not read for %s: %v", session, err)
			}
		},
	})
	pass = oldlog.New(oldlog.Config{Slice: number, LogID: start.Stores.Log.ID(), HubBlocks: 1e6, RetryEvery: fanoutTurn}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.OpenDurable(ctx, f.readsLog, bus.Stream, topology.FanoutOldLogReaderName(number), from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, f.readsLog, bus.Stream, seq)
		},
		Lists: records.Decoder{}, Visible: sees, History: history, Slice: run, RightsReadable: func() bool { return true }, Lost: run.Lost,
	})
	both, ctx := errgroup.WithContext(ctx)
	both.Go(func() error { return run.Run(ctx, start) })
	both.Go(func() error { return pass.Run(ctx) })
	return both.Wait()
}

func (f *realFanout) looks(at slice.Stores) slice.Look {
	return look.NewLog(f.log, f.log, look.Config{Loss: at.Log.Now.Loss, SignPause: 50 * time.Millisecond, LeadSettles: time.Nanosecond})
}

func (f *realFanout) claims(ctx context.Context, number int) (state.Owner, error) {
	standing, err := f.states.ReadOwner(ctx, number)
	if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
		return state.Owner{}, err
	}
	owner, answer, err := f.states.TakeOwner(ctx, number, newRequestID(), standing.Revision)
	if err == nil && answer.Outcome != state.Stored {
		err = fmt.Errorf("the claim has the answer %+v", answer)
	}
	return owner, err
}

func (f *realFanout) renews(ctx context.Context, number int) (state.Owner, error) {
	standing, err := f.states.ReadOwner(ctx, number)
	if err != nil {
		return state.Owner{}, err
	}
	owner, _, err := f.states.RenewOwner(ctx, number, standing)
	return owner, err
}

type heldCopies struct {
	mu      sync.Mutex
	session string
	waiting []func()
}

type holdingWriter struct {
	slice.Writer
	held *heldCopies
}

func (w holdingWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	w.held.mu.Lock()
	defer w.held.mu.Unlock()
	if c.Session != w.held.session || c.Kind == route.KindGap && len(w.held.waiting) == 0 {
		w.Writer.Send(c, m, done)
		return
	}
	w.held.waiting = append(w.held.waiting, func() { w.Writer.Send(c, m, done) })
}

func (h *heldCopies) holds(session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.session = session
}

func (h *heldCopies) goOn() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, send := range h.waiting {
		send()
	}
	h.session, h.waiting = "", nil
}

type fullHub struct {
	*mailHub
	fanout  *realFanout
	service *replica
	issues  map[string]string
	bases   map[string]*native.SessionListBase
	sent    map[string][]uint64
}

func startFullHub(t *testing.T, sessions ...string) *fullHub {
	t.Helper()
	return startFullHubWith(t, nil, sessions...)
}

func startFullHubWith(t *testing.T, users []string, sessions ...string) *fullHub {
	t.Helper()
	t.Parallel()
	h := &fullHub{
		mailHub: mailHubForFanout(t, startHubFor(t, mailUsers(natsgrant.CatchupStore(), users, sessions...))),
		issues:  map[string]string{}, bases: map[string]*native.SessionListBase{}, sent: map[string][]uint64{},
	}
	for i, session := range sessions {
		h.issues[session] = fmt.Sprintf("ALPHA-%d", i+1)
	}
	h.startsBoth("", runsAs{duties: true})
	h.passesAll()
	return h
}

func (h *fullHub) startsBoth(holds string, service runsAs) {
	h.t.Helper()
	h.fanout = h.startsFanout(holds)
	h.attends()
	h.service = h.run(service)
}

func (h *fullHub) stopsBoth() {
	h.t.Helper()
	require.NoError(h.t, h.service.stop(h.t))
	h.fanout.stops()
}

func (h *fullHub) losesAllThree(holds string, service runsAs) {
	h.t.Helper()
	h.stopsBoth()
	h.losesTheOldestOfTheLog()
	h.anew(native.MailboxStream, "mail-b")
	h.anew(recordsStream, "records-b")
	h.anew(fanoutStream, "fanout-b")
	h.startsBoth(holds, service)
}

func besideInItsSlice(session string) (name string) {
	for i := 0; name == "" || topology.FanoutSliceOf(name) != topology.FanoutSliceOf(session); i++ {
		name = fmt.Sprintf("ses_beside%d", i)
	}
	return name
}

func (h *fullHub) play(name string, plays func(t *testing.T)) {
	all := h.t
	all.Run(name, func(t *testing.T) {
		h.t = t
		plays(t)
	})
	h.t = all
}

func (h *fullHub) topicOf(session string) string {
	return contracts.DispatchIssueSubject("ALPHA", h.issues[session], ">")
}

func (h *fullHub) follows(sessions ...string) {
	h.t.Helper()
	for _, session := range sessions {
		program := h.session(session)
		request := wholeAfter(program.insists(native.SessionListStatusNoList, startsNew(), h.service), nil, h.topicOf(session))
		request.NewSession = true
		h.bases[session] = baseOf(program.insists(native.SessionListStatusStored, request, h.service).List)
	}
}

func (h *fullHub) sends(sessions ...string) {
	h.t.Helper()
	for _, session := range sessions {
		h.sent[session] = append(h.sent[session], h.logs(eventOf("ALPHA", h.issues[session], "{}")), h.logs(directTo(session)))
	}
}

func (h *fullHub) logs(p posted) uint64 {
	h.t.Helper()
	ack, err := h.log.stored.Publish(p.subject, []byte(envelopeOf(p.subject, p.source, p.payload)), natsgo.MsgId(newRequestID()))
	require.NoError(h.t, err)
	return ack.Sequence
}

func (h *fullHub) passesAll() {
	h.t.Helper()
	h.fanout.passes(h.lastNumber(), slices.Collect(maps.Keys(h.issues))...)
}

func (h *fullHub) awaitsCopy(session, text string) {
	h.t.Helper()
	testwait.Until(h.t, "fan-out to copy "+text+" for "+session, func() (int, bool) {
		copies, err := testnats.StoredMessages(h.stored, native.MailboxStream)
		require.NoError(h.t, err)
		return len(copies), slices.ContainsFunc(copies, func(copied *natsgo.RawStreamMsg) bool {
			return strings.HasPrefix(copied.Subject, native.SessionMailboxPrefix+session+".") && textOfMail.FindString(string(copied.Data)) == text
		})
	})
}

func (h *fullHub) comesBack(session string) {
	h.t.Helper()
	h.bases[session] = baseOf(h.session(session).comesBack(h.bases[session], h.service).List)
}

func (h *fullHub) givesItsList(session string) {
	h.t.Helper()
	program, base := h.session(session), h.bases[session]
	none := program.insists(native.SessionListStatusNoList, startOn(base), h.service)
	h.bases[session] = baseOf(program.insists(native.SessionListStatusStored, wholeAfter(none, base, h.topicOf(session)), h.service).List)
}

func (h *fullHub) statesReplaced(session, replaced string) native.SessionReplaced {
	h.t.Helper()
	request := startOn(h.bases[session])
	request.Replaces = []string{replaced}
	stored := h.session(session).insists(native.SessionListStatusStored, request, h.service)
	h.bases[session] = baseOf(stored.List)
	return stored.Replaced[replaced]
}

func (h *fullHub) takesOver(session, replaced string) {
	h.t.Helper()
	testwait.Until(h.t, session+" to take over "+replaced, func() (native.SessionReplaced, bool) {
		got := h.statesReplaced(session, replaced)
		h.service.clock.Advance(time.Duration(got.RetryAfterMs) * time.Millisecond)
		return got, got.Status == native.SessionReplacedStatusTaken
	})
}

func (h *fullHub) handles(session string, last map[string]native.SessionMailCopy) {
	h.t.Helper()
	places := map[string]native.SessionPlace{}
	for mailbox, copied := range last {
		places[mailbox] = native.SessionPlace{Seq: copied.Seq, LogID: copied.LogID, LogSeq: copied.LogSeq}
	}
	confirmed := h.session(session).confirms(native.SessionReceiptRequest{Places: places})
	if own, named := places[session]; named {
		require.Equal(h.t, own, confirmed[session])
	}
}

type heard struct {
	first  []native.SessionMailPageGap
	gaps   []native.SessionMailPageGap
	copies map[string][]native.SessionMailCopy
	untold []native.SessionMailCopy
}

func (told heard) requireLoss(t *testing.T, session string, lost time.Time) {
	t.Helper()
	require.True(t, slices.ContainsFunc(told.gaps, func(gap native.SessionMailPageGap) bool {
		return gap.Kind == native.SessionMailGapKindLost && gap.Session == session && gap.Since <= uint64(lost.UnixMilli())
	}), "%+v", told.gaps)
}

func (told heard) oneLoss(t *testing.T, mailbox string) (loss native.SessionMailPageGap) {
	t.Helper()
	ids := map[string]bool{}
	for _, gap := range told.gaps {
		if gap.Kind == native.SessionMailGapKindLost && gap.Session == mailbox {
			ids[gap.GapID], loss = true, gap
		}
	}
	require.Len(t, ids, 1, "%s: %+v", mailbox, told.gaps)
	return loss
}

func (told heard) requireOneNoticeOfTheService(t *testing.T, mailbox string) {
	t.Helper()
	loss := told.oneLoss(t, mailbox)
	require.True(t, loss.OpenStart, "%+v", loss)
	require.WithinDuration(t, time.Now().Add(-72*time.Hour), time.UnixMilli(int64(loss.Since)), 6*time.Hour, "%+v", loss)
}

func (h *fullHub) hears(session string) heard {
	h.t.Helper()
	program := h.session(session)
	all, after := heard{copies: map[string][]native.SessionMailCopy{}}, map[string]uint64(nil)
	testwait.Until(h.t, session+" to have all its mail", func() (any, bool) {
		got := program.asksForMail(native.SessionMailRequest{After: after})()
		if got.Refusal != nil {
			h.service.clock.Advance(time.Second)
			return *got.Refusal, false
		}
		page := *got.Result
		if after == nil {
			all.first = page.Gaps
		}
		all.gaps = append(all.gaps, page.Gaps...)
		for _, copied := range page.Copies {
			if !slices.ContainsFunc(all.gaps, func(gap native.SessionMailPageGap) bool { return gap.Session == copied.Session }) {
				all.untold = append(all.untold, copied)
			}
			all.copies[copied.Session] = append(all.copies[copied.Session], copied)
		}
		after = map[string]uint64{}
		for mailbox, place := range page.Through {
			after[mailbox] = place.Seq
		}
		h.service.clock.Advance(time.Duration(page.RetryAfterMs) * time.Millisecond)
		return page, !moreWaits(page)
	})
	return all
}

func moreWaits(page native.SessionMailPage) bool {
	return page.More || page.RetryAfterMs != 0 || page.MoreMailboxes != 0
}

func (h *fullHub) losesTheHandover(reader, replaced string) (meanwhile []string) {
	h.t.Helper()
	kept := h.backup(bus.Stream)
	h.fanout.readsNothing()
	h.takesOver(reader, replaced)
	last := h.lastNumber()
	h.restores(kept, "")
	h.makesFanoutsReaders()
	for h.lastNumber() < last {
		meanwhile = append(meanwhile, h.writes(replaced))
	}
	return meanwhile
}

func (h *fullHub) requireAPage(s *mailSession, wants map[string][]string) (native.SessionMailPage, map[string][]native.SessionMailCopy) {
	h.t.Helper()
	var copies map[string][]native.SessionMailCopy
	all := testwait.Until(h.t, s.id+" to have its mail on one page", func() (native.SessionMailPage, bool) {
		page, whole := s.hearsOfGaps(h.service), true
		copies = map[string][]native.SessionMailCopy{}
		for _, copied := range page.Copies {
			require.Contains(h.t, wants, copied.Session)
			copies[copied.Session] = append(copies[copied.Session], copied)
		}
		for session, want := range wants {
			if came := textsOf(copies[session]); len(came) != 0 {
				require.Equal(h.t, want[:min(len(came), len(want))], came, session)
			}
			whole = whole && len(copies[session]) == len(want)
		}
		require.True(h.t, whole || moreWaits(page), "a page says that nothing waits: %+v", page)
		h.service.clock.Advance(time.Duration(page.RetryAfterMs) * time.Millisecond)
		return page, whole
	})
	return all, copies
}

func (h *fullHub) handlesAPage(s *mailSession, wants map[string][]string) {
	h.t.Helper()
	page, copies := h.requireAPage(s, wants)
	last := map[string]native.SessionMailCopy{}
	for session, all := range copies {
		last[session] = all[len(all)-1]
	}
	h.handles(s.id, last)
	s.hasSaved(page.Gaps, h.service)
}

func (h *fullHub) writes(session string) (text string) {
	h.t.Helper()
	p := directTo(session)
	p.payload = "text " + newRequestID()
	h.logs(p)
	return p.payload
}

func (h *fullHub) tells(issue string) (text string) {
	h.t.Helper()
	text = "text " + newRequestID()
	h.logs(eventOf("ALPHA", issue, `{"title":"`+text+`"}`))
	return text
}

var textOfMail = regexp.MustCompile("text [0-9a-f]{32}")

func textsOf(copies []native.SessionMailCopy) (texts []string) {
	for _, copied := range copies {
		texts = append(texts, textOfMail.FindString(copied.Body))
	}
	return texts
}

func startsNew() native.SessionListRequest {
	request := startOn(nil)
	request.NewSession = true
	return request
}

func directTo(session string) posted {
	return posted{subject: contracts.LegacyAgentSubject(session), source: "agent", payload: "hello"}
}

func logNumbers(copies []native.SessionMailCopy) (numbers []uint64) {
	for _, copied := range copies {
		numbers = append(numbers, copied.LogSeq)
	}
	return numbers
}
