package oldmail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	reader  = "ses_a"
	other   = "ses_b"
	mailNow = "mail-a.22222222222222222222222222222222"
	mailWas = "mail-a.11111111111111111111111111111111"
)

var all = []string{"a", "b", "c"}

type kept struct {
	delivery
	block []byte
}

type fake struct {
	t       testing.TB
	names   []string
	away    []string
	mute    []string
	slow    time.Duration
	undated bool
	lacks   map[string][]uint64
	spoiled map[string][]uint64
	broken  bool
	jumps   map[uint64]uint64
	before  func(call string)
	fails   func(call string) error
	room    int

	mu        sync.Mutex
	at        stores.Identity
	copies    []kept
	leader    string
	since     time.Time
	next      uint64
	delivered uint64
	calls     []string
	lookups   int
	silent    []error
}

func newFake(t testing.TB, last uint64) *fake {
	return &fake{
		t: t, names: all, lacks: map[string][]uint64{}, spoiled: map[string][]uint64{}, jumps: map[uint64]uint64{}, leader: "a", since: time.Now(), next: 1, delivered: 40,
		at: stores.Identity{Name: mailNow, Info: bus.StreamInfo{ID: "mail-a", State: jetstream.StreamState{Msgs: last, FirstSeq: 1, LastSeq: last}}}, room: 1000 * CopyBytes,
	}
}

func mailCopy(t testing.TB, session string, seq, before uint64) *nats.Msg {
	t.Helper()
	header, err := native.CopyHeader{
		MailboxID: mailNow, MailboxBefore: before, LogSeq: 10 * seq, LogID: "log-a", ListSeq: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage, LogTime: 1, Change: 1,
	}.Encode()
	require.NoError(t, err)
	body, err := native.CopyBody{FirstAt: 1, PublicationDigest: strings.Repeat("d", 64), Publisher: native.CopyPublisherAgent, OriginSubject: "notifications.agent." + session, Body: fmt.Sprintf(`{"payload":%d}`, seq)}.Encode(native.SessionMailCopyKindMessage)
	require.NoError(t, err)
	subject, err := native.SessionMailboxSubject(session, strings.Repeat("c", 64))
	require.NoError(t, err)
	return &nats.Msg{Subject: subject, Header: header, Data: body}
}

func (f *fake) holds(session string, numbers ...uint64) {
	f.t.Helper()
	before := uint64(0)
	for _, seq := range numbers {
		msg := mailCopy(f.t, session, seq, before)
		var headers native.Headers
		for name, values := range msg.Header {
			headers = append(headers, native.HeaderField{Name: name, Value: values[0]})
		}
		block, err := native.EncodeHeaderBlock(headers)
		require.NoError(f.t, err)
		f.copies = append(f.copies, kept{delivery{number: seq, storedAt: time.Now(), msg: msg}, block})
		before = seq
	}
	slices.SortFunc(f.copies, func(a, b kept) int { return int(a.number) - int(b.number) })
}

func (f *fake) starts(call string) error {
	if f.before != nil {
		f.before(call)
	}
	f.calls = append(f.calls, call+" at "+f.leader)
	if f.fails != nil {
		return f.fails(call)
	}
	return nil
}

func (f *fake) moves(to string) { f.leader, f.since, f.next, f.delivered = to, time.Now(), 1, 40 }

func (f *fake) leads(context.Context) (lead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.starts("info"); err != nil {
		return lead{}, err
	}
	at := lead{server: f.leader, since: f.since}
	if f.undated {
		at.since = time.Time{}
	}
	for _, name := range f.names {
		if name != f.leader {
			gone := slices.Contains(f.away, name)
			at.others = append(at.others, &nats.PeerInfo{Name: name, Current: !gone, Offline: gone})
		}
	}
	return at, nil
}

func (f *fake) resets(_ context.Context, from uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.starts(fmt.Sprintf("reset %d", from)); err != nil {
		return err
	}
	f.next, f.delivered = from, 0
	return nil
}

func (f *fake) pulls(ctx context.Context, most int, within time.Duration, take func(delivery)) error {
	came, mute, err := f.gives(most, take)
	if err != nil || came != 0 {
		return err
	}
	if mute {
		within += time.Second
	}
	if err := clock.Real().Sleep(ctx, within); err != nil {
		return err
	}
	if mute {
		return errSilent
	}
	return nil
}

func (f *fake) gives(most int, take func(delivery)) (came int, mute bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.starts("pull"); err != nil {
		return 0, false, err
	}
	if slices.Contains(f.mute, f.leader) {
		return 0, true, nil
	}
	for _, each := range f.copies {
		if came == most {
			break
		}
		if each.number < f.next || slices.Contains(f.lacks[f.leader], each.number) {
			continue
		}
		f.next = each.number + 1
		came++
		f.delivered += 1 + f.jumps[each.number]
		each.delivered = f.delivered
		if slices.Contains(f.spoiled[f.leader], each.number) {
			each.msg = &nats.Msg{Subject: each.msg.Subject, Data: each.msg.Data}
		}
		take(each.delivery)
	}
	return came, false, nil
}

func (f *fake) handsOver(_ context.Context, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.starts("hand over to " + to); err != nil {
		return err
	}
	f.moves(to)
	return nil
}

func (f *fake) ReadMailbox(_ context.Context, seq uint64) (bus.ExactReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	got := bus.ExactReading{Info: f.at.Info}
	at := slices.IndexFunc(f.copies, func(each kept) bool { return each.number == seq })
	if at < 0 || slices.Contains(f.lacks["a"], seq) {
		return got, bus.ErrNoMessage
	}
	each := f.copies[at]
	got.Value = bus.StreamValue{Subject: each.msg.Subject, Seq: seq, Data: each.msg.Data, Header: each.block, StoredAt: each.storedAt}
	if slices.Contains(f.spoiled["a"], seq) {
		got.Value.Header = []byte("NATS/1.0\r\n\r\n")
		if f.broken {
			got.Value.Header = []byte("NATS/1.0\r\nName value\r\n\r\n")
			return got, bus.ErrBrokenHeader
		}
	}
	return got, nil
}

func (f *fake) ReadMailboxIdentity(ctx context.Context) (stores.Identity, error) {
	if err := clock.Real().Sleep(ctx, f.slow); err != nil {
		return stores.Identity{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.at, f.starts("identity")
}

func (f *fake) count(of string) (calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.HasPrefix(call, of) {
			calls++
		}
	}
	return calls
}

func (f *fake) heardSilence() []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.silent)
}

type running struct {
	*Reader
	*fake
	stop func()
}

func newReader(f *fake) *Reader {
	return New(Settings{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler), Bytes: f.room, Silent: func(err error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.silent = append(f.silent, err)
	}})
}

func (f *fake) runs() *running {
	f.t.Helper()
	r := newReader(f)
	ctx, cancel := context.WithCancel(f.t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = r.reads(ctx, f, f)
	}()
	run := &running{Reader: r, fake: f, stop: func() { cancel(); <-ended }}
	f.t.Cleanup(run.stop)
	testwait.Until(f.t, "the reader to stand", func() (*hold, bool) {
		h, err := r.standing()
		return h, err == nil
	})
	return run
}

func (r *running) asks(session string, after uint64, listed ...uint64) (chains.OldRun, error) {
	ctx, cancel := context.WithTimeout(r.t.Context(), 3*time.Second)
	defer cancel()
	slices.Reverse(listed)
	return r.Run(ctx, chains.Question{Session: session, Mailbox: mailNow, After: after, Listed: listed, Whole: true, Old: 50, Last: r.at.Info.State.LastSeq, RowAt: 77})
}

func (r *running) gets(session string, after uint64, listed ...uint64) chains.OldRun {
	r.t.Helper()
	return testwait.Until(r.t, "all that "+session+" lacks", func() (chains.OldRun, bool) {
		run, err := r.asks(session, after, slices.Clone(listed)...)
		if err != nil {
			require.ErrorIs(r.t, err, errNoAnswer)
			return run, false
		}
		return run, !run.Waits
	})
}

func numbersOf(run chains.OldRun) (numbers []uint64) {
	for _, each := range run.Entries {
		numbers = append(numbers, each.Seq)
	}
	return numbers
}

var errDown = errors.New("no server answers")
