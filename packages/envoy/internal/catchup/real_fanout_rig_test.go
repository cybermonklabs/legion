//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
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
	"github.com/sjawhar/envoy/topology"
)

const fanoutTurn = 20 * time.Millisecond

type realFanout struct {
	t       *testing.T
	h       *mailHub
	log     *look.StreamLeader
	mail    *look.StreamLeader
	network *testnats.Proxy
	reads   jetstream.JetStream
	states  *state.State
	lists   *records.Reader
	records string
	held    *heldCopies
	stops   func()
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
	t := h.t
	t.Helper()
	ctx := testnats.Context(t)
	raw := h.makesFanoutsReaders()
	kv, err := bus.OpenKeyValue(ctx, h.admin, raw, native.FanoutBucket)
	require.NoError(t, err)
	reads, err := natsgo.Connect(h.url, natsgo.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(reads.Close)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	readsLog, err := natsgo.Connect(network.URL(), natsgo.ReconnectBufSize(-1), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(20*time.Millisecond), natsgo.ReconnectJitter(0, 0))
	require.NoError(t, err)
	t.Cleanup(readsLog.Close)
	throughIt, err := jetstream.New(readsLog, jetstream.WithDefaultTimeout(2*time.Second))
	require.NoError(t, err)
	leads, err := jetstream.New(h.admin, jetstream.WithDefaultTimeout(2*time.Second))
	require.NoError(t, err)
	f := &realFanout{
		t: t, h: h, log: look.NewStreamLeader(leads, bus.Stream), mail: look.NewStreamLeader(leads, native.MailboxStream),
		network: network, reads: throughIt,
		states: state.New(kv), records: h.ids[recordsStream], held: &heldCopies{session: holds},
	}
	places := stores.NewPlaces()
	store := func() (*stores.Store, error) {
		return stores.New(stores.Conns{Log: reads, Native: reads}, places, stores.SignIn, new(bus.LeaderAsks))
	}
	f.lists = records.New(records.Config{Records: store, LogLists: store, Log: f.log, State: f.states})

	running, end := context.WithCancel(context.Background())
	var slices sync.WaitGroup
	for number := range native.FanoutSlices {
		slices.Go(func() {
			if err := f.runs(running, number); !errors.Is(err, context.Canceled) {
				t.Errorf("slice %d of fan-out ended: %v", number, err)
			}
		})
	}
	f.stops = func() {
		end()
		slices.Wait()
	}
	t.Cleanup(f.stops)
	for store, stream := range lossStores {
		h.losses[store] = testwait.Until(t, "fan-out to draw the loss value of the "+store, func() (native.FanoutLoss, bool) {
			loss, _, err := f.states.ReadLoss(ctx, store)
			return loss, err == nil && loss.StreamID == h.ids[stream]
		})
	}
	return f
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
	cfg := slice.Config{Slice: number, RecordsID: f.records, PlaceEvery: fanoutTurn, RetryEvery: fanoutTurn}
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
		Log: f.reads, Mailboxes: f.h.js, State: f.states, Writer: holdingWriter{writer, f.held}, Lists: records.Decoder{}, Visible: sees, History: history,
		OwnCopies: look.NewMailboxes(f.mail, f.mail, look.Config{Loss: start.Stores.Mailboxes.Now.Loss, LeadSettles: time.Nanosecond}), Look: f.looks(start.Stores), Renew: f.renews,
		Marked: func(session string, mark native.FanoutBehind, turn uint64) {
			if err := pass.Join(session, mark, turn); err != nil {
				f.t.Errorf("the old log is not read for %s: %v", session, err)
			}
		},
	})
	pass = oldlog.New(oldlog.Config{Slice: number, LogID: start.Stores.Log.ID(), HubBlocks: 1e6, RetryEvery: fanoutTurn}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.OpenDurable(ctx, f.reads, bus.Stream, topology.FanoutOldLogReaderName(number), from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, f.reads, bus.Stream, seq)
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
