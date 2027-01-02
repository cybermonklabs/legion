//go:build natslive

package duties

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type seenLists struct {
	mu       sync.Mutex
	compared []string
	named    []string
	during   func(session string) error
}

func (k *seenLists) Compare(_ context.Context, _ *stores.Store, session string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.compared = append(k.compared, session)
	if k.during != nil {
		return k.during(session)
	}
	return nil
}

func (k *seenLists) NameAgain(_ context.Context, _ *stores.Store, session string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.named = append(k.named, session)
	return nil
}

func (k *seenLists) take() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	compared := k.compared
	k.compared = nil
	return compared
}

func (k *seenLists) each(during func(session string) error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.during = during
}

func serves(context.Context) error { return nil }

type gate struct{ reached, opens chan struct{} }

func newGate() gate { return gate{make(chan struct{}, 1), make(chan struct{})} }

type gatedLists struct {
	*lists.Keeper
	gates map[string]gate
}

func (k gatedLists) Compare(ctx context.Context, store *stores.Store, session string) error {
	if gate, held := k.gates[session]; held {
		gate.reached <- struct{}{}
		select {
		case <-gate.opens:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return k.Keeper.Compare(ctx, store, session)
}

func (r *replica) compares(t *testing.T, open func() (*stores.Store, error), held *Held, work Work) {
	t.Helper()
	r.start(t, "the comparison", func(ctx context.Context) {
		if err := work(ctx, open, held); err != nil && ctx.Err() == nil {
			t.Errorf("the comparison ended: %v", err)
		}
	})
	r.rests(t, 5*time.Second)
}

func (r *replica) compareLooks(t *testing.T) {
	t.Helper()
	r.clock.Advance(5 * time.Second)
	r.rests(t, 5*time.Second)
}

func (h *hub) ask(t *testing.T, session string) {
	t.Helper()
	body, err := stores.EncodeComparison(stores.Comparison{Session: session, ListSeq: 1, Since: 1})
	require.NoError(t, err)
	h.put(t, recordsPrefix+compareRequest, body)
}

func (h *hub) asked(t *testing.T) bool {
	t.Helper()
	at, _, err := h.store.ReadComparison(testnats.Context(t))
	require.NoError(t, err)
	return at.Value.Data != nil
}

func (h *hub) requireStores(t *testing.T, what, log, records string, raw []byte) {
	t.Helper()
	got, err := stores.DecodeCompared(raw)
	require.NoError(t, err)
	require.NotNil(t, got, what)
	require.Equal(t, [2]string{log, records}, [2]string{got.LogID, got.RecordsID}, what)
}

func TestAllListsAreComparedAtOnceForANewStore(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	logOnly, inCopy, inRow := hub.list(t, "ses_log"), hub.list(t, "ses_copy"), hub.list(t, "ses_row")
	hub.list(t, "ses_all")
	hub.copyList(t, "ses_copy", inCopy, nil)
	hub.row(t, "ses_row", inRow)
	hub.row(t, "ses_all", inRow+7)
	hub.copyList(t, "ses_all", logOnly, nil)
	require.NoError(t, hub.js.PurgeStream("KV_"+native.FanoutBucket, &nats.StreamPurgeRequest{Subject: placeSubject(t, native.FanoutSlices-1)}))

	only, keeper := hub.replica(t, "a"), &seenLists{}
	held := only.take(t, "lists")
	only.compares(t, hub.open, held, comparison(only.clock, keeper, serves))
	require.Empty(t, keeper.take(), "a slice of fan-out has no place yet")
	_, duty := hub.duty(t, "lists")
	hub.requireStores(t, "first_seen", logName("1"), "records-a", duty.FirstSeen)
	first, err := stores.DecodeCompared(duty.FirstSeen)
	require.NoError(t, err)
	require.Equal(t, inRow+1, first.LogLast)
	require.Nil(t, duty.DoneFor)

	hub.list(t, "ses_later")
	hub.place(t, native.FanoutSlices-1, "9")
	only.compareLooks(t)
	require.Empty(t, keeper.take(), "the place of a slice in an older log says nothing about this one")
	hub.place(t, native.FanoutSlices-1, "1")
	only.compareLooks(t)
	compared := keeper.take()
	require.Len(t, compared, 5, "each session once")
	require.ElementsMatch(t, []string{"ses_row", "ses_later", "ses_log"}, compared[:3], "those without a copy go first")
	require.ElementsMatch(t, []string{"ses_all", "ses_copy"}, compared[3:])
	order := &run{clock: only.clock}
	uncopied, others, err := order.every(testnats.Context(t), hub.store)
	require.NoError(t, err)
	require.Equal(t, []string{"ses_row", "ses_later", "ses_log"}, uncopied, "by the number of the row, and then those without one")
	require.ElementsMatch(t, []string{"ses_all", "ses_copy"}, others)
	require.Equal(t, []string{"ses_all", "ses_copy"}, order.byCopy(testnats.Context(t), hub.store, []string{"ses_copy", "ses_all"}), "by the number of the copy")
	_, duty = hub.duty(t, "lists")
	hub.requireStores(t, "uncopied_for", logName("1"), "records-a", duty.UncopiedFor)
	hub.requireStores(t, "done_for", logName("1"), "records-a", duty.DoneFor)
	require.Equal(t, only.clock.Now().UnixMilli(), *duty.LastRun)
	seen, err := stores.DecodeCompared(duty.FirstSeen)
	require.NoError(t, err)
	require.Equal(t, first, seen, "the first number of the log has moved")
	testwait.Next(t, "the run to be told", &only.ran, func(name string) bool { return name == "lists" })

	hub.ask(t, "ses_copy")
	only.compareLooks(t)
	only.step(time.Hour - 20*time.Second)
	only.compareLooks(t)
	require.Empty(t, keeper.take(), "a request was followed within the hour")
	require.True(t, hub.asked(t))

	hub.lose(t, native.FanoutLossStoreLog, "2")
	hub.places(t, "2")
	only.compareLooks(t)
	require.Len(t, keeper.take(), 5, "a new log has to wait for the hour")
	_, duty = hub.duty(t, "lists")
	hub.requireStores(t, "done_for", logName("2"), "records-a", duty.DoneFor)
	hub.requireStores(t, "first_seen", logName("2"), "records-a", duty.FirstSeen)
	require.False(t, hub.asked(t), "the request was not answered by the run")

	info, err := hub.js.StreamInfo(recordsStream)
	require.NoError(t, err)
	info.Config.Metadata = map[string]string{"envoy_stream_id": "records-b"}
	testnats.UpdateStream(t, hub.js, info.Config)
	only.compareLooks(t)
	only.compareLooks(t)
	require.Len(t, keeper.take(), 5, "new records have to wait for the hour")
	_, duty = hub.duty(t, "lists")
	hub.requireStores(t, "done_for", logName("2"), "records-b", duty.DoneFor)
	only.step(3 * time.Hour)
	only.compareLooks(t)
	require.Empty(t, keeper.take(), "nobody asked for this run")
}

func TestEachListNamesTheNewLogAfterTheComparison(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	for _, session := range []string{"ses_a", "ses_b"} {
		hub.follow(t, session, nil)
		record, err := stores.EncodeSession(stores.Session{MailboxID: "mail-a." + strings.Repeat("1", 32), LogID: logName("1"), RecordsID: "records-a", FanoutID: "fanout-a"})
		require.NoError(t, err)
		hub.put(t, recordsPrefix+"session."+session, record)
	}
	hub.places(t, "1")
	only := hub.replica(t, "a")
	held := only.take(t, "lists")
	hub.lose(t, native.FanoutLossStoreLog, "2")
	hub.places(t, "2")
	only.compares(t, hub.open, held, Comparison(only.clock, only.keeper(), serves))
	require.Empty(t, only.logs.Lines("level=WARN"))
	for n, session := range []string{"ses_a", "ses_b"} {
		_, list, err := hub.store.ReadListCopy(testnats.Context(t), session)
		require.NoError(t, err)
		require.Equal(t, logName("2"), list.LogID, "the copy of a session that sends nothing still names the old log")
		require.Equal(t, uint64(n+1), list.Newest.Seq)
	}
	_, duty := hub.duty(t, "lists")
	hub.requireStores(t, "done_for", logName("2"), "records-a", duty.DoneFor)
}

func TestARequestIsFollowedOnceAnHour(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	both, listed := []string{"ses_a", "ses_b"}, map[string]uint64{}
	for _, session := range both {
		listed[session] = hub.list(t, session)
		hub.row(t, session, listed[session])
		hub.copyList(t, session, listed[session], nil)
	}
	hub.places(t, "1")
	loses := func(session string) error {
		key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
		if err != nil {
			return err
		}
		return errors.Join(hub.js.DeleteMsg(bus.Stream, listed[session]),
			hub.js.PurgeStream("KV_"+native.FanoutBucket, &nats.StreamPurgeRequest{Subject: fanoutPrefix + key}))
	}
	only, asks := hub.replica(t, "a"), hub.replica(t, "b").keeper()
	ctx, own := testnats.Context(t), only.keeper()
	compares := func(session string) error { return own.Compare(ctx, hub.store, session) }
	keeper := &seenLists{during: compares}
	held := only.take(t, "lists")
	only.compares(t, hub.open, held, comparison(only.clock, keeper, serves))
	require.ElementsMatch(t, both, keeper.take())
	waitsForTheHour := func() {
		t.Helper()
		only.step(time.Hour - 5*time.Second - time.Millisecond)
		only.compareLooks(t)
		require.Empty(t, keeper.take())
	}

	require.NoError(t, loses("ses_a"))
	_, err := asks.Settle(ctx, hub.store, "ses_a", lists.Ask{AllSlices: true})
	require.NoError(t, err)
	require.True(t, hub.asked(t))
	waitsForTheHour()
	keeper.each(func(session string) error {
		if session == "ses_b" {
			if err := loses(session); err != nil {
				return err
			}
		}
		return compares(session)
	})
	only.compareLooks(t)
	require.ElementsMatch(t, both, keeper.take())
	require.True(t, hub.asked(t), "a loss that came to light during the run was forgotten with the request that began it")

	keeper.each(compares)
	waitsForTheHour()
	only.compareLooks(t)
	require.ElementsMatch(t, both, keeper.take())
	require.False(t, hub.asked(t))
	only.step(3 * time.Hour)
	only.compareLooks(t)
	require.Empty(t, keeper.take(), "a run that finds nothing asks for the next one")
}

func TestARunSaysThatItHasBegunBeforeItListsTheSessions(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	hub.list(t, "ses_a")
	hub.ask(t, "ses_a")
	network := testnats.StartProxy(t, hub.cluster.URLs()[0])
	store, err := stores.New(oneSet(hub.connect(t, network.URL())), stores.NewPlaces(), stores.Duties, new(bus.LeaderAsks))
	require.NoError(t, err)
	index := network.Withhold("", `"subjects_filter":"`+recordsPrefix+`list.*"`)
	only, keeper := hub.replica(t, "a"), &seenLists{}
	held := only.take(t, "lists")
	only.start(t, "the comparison", func(ctx context.Context) {
		if err := comparison(only.clock, keeper, serves)(ctx, func() (*stores.Store, error) { return store, nil }, held); err != nil && ctx.Err() == nil {
			t.Errorf("the comparison ended: %v", err)
		}
	})
	testwait.Receive(t, "the run to list the sessions", index.Held())
	_, request, err := hub.store.ReadComparison(testnats.Context(t))
	require.NoError(t, err)
	require.NotNil(t, request.Begun, "whoever finds a loss after this list takes it for one that the run will find")
	require.Equal(t, only.clock.Now().UnixMilli(), *request.Begun)
	index.Release()
	only.rests(t, 5*time.Second)
	require.Equal(t, []string{"ses_a"}, keeper.take())
	require.False(t, hub.asked(t))
}

func TestARequestInANewerFormIsFollowedAndStays(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	hub.list(t, "ses_a")
	only, keeper := hub.replica(t, "a"), &seenLists{}
	held := only.take(t, "lists")
	hub.put(t, recordsPrefix+compareRequest, []byte(`{"v":2}`))
	require.ErrorIs(t, comparison(only.clock, keeper, serves)(testnats.Context(t), hub.open, held), stores.ErrRecordVersion)
	require.Equal(t, []string{"ses_a"}, keeper.take())
	_, duty := hub.duty(t, "lists")
	hub.requireStores(t, "done_for", logName("1"), "records-a", duty.DoneFor)
	at, err := hub.store.ReadRecord(testnats.Context(t), compareRequest)
	require.NoError(t, err)
	require.JSONEq(t, `{"v":2}`, string(at.Value.Data))
}

func TestAComparisonIsDoneOnlyWhenNoSessionIsLeft(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	hub.follow(t, "ses_a", nil)
	hub.put(t, native.SessionListPrefix+"ses_b", []byte("no list"))
	hub.places(t, "1")
	only := hub.replica(t, "a")
	keeper := only.keeper()
	settle := func(session string) (lists.State, error) {
		return keeper.Settle(testnats.Context(t), hub.store, session, lists.Ask{AllSlices: true})
	}
	only.compares(t, hub.open, only.take(t, "lists"), Comparison(only.clock, keeper, serves))

	t.Run("a new session signs in beside one that cannot be read", func(t *testing.T) {
		_, duty := hub.duty(t, "lists")
		hub.requireStores(t, "done_for", logName("1"), "records-a", duty.DoneFor)
		require.Equal(t, only.clock.Now().UnixMilli(), *duty.LastRun)
		at, err := settle("ses_new")
		require.NoError(t, err)
		require.Nil(t, at.Newest)
	})

	t.Run("the one that is left hears try again until it is repaired", func(t *testing.T) {
		_, err := settle("ses_b")
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again, "a session whose list nobody could read was told that it has none")
		require.Equal(t, 1, only.lastOpen(t))
		require.NoError(t, hub.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Subject: native.SessionListPrefix + "ses_b"}))
		seq := hub.list(t, "ses_b")
		hub.row(t, "ses_b", seq)
		hub.places(t, "1")
		only.compareLooks(t)
		require.Zero(t, only.lastOpen(t))
		_, duty := hub.duty(t, "lists")
		require.Empty(t, duty.Open)
		at, err := settle("ses_b")
		require.NoError(t, err)
		require.Equal(t, seq, at.Newest.Number)
	})

	t.Run("nothing is written with more than a hundred left", func(t *testing.T) {
		hub := startHub(t)
		hub.createLists(t)
		for n := range 101 {
			hub.list(t, fmt.Sprintf("ses_%03d", n))
		}
		only := hub.replica(t, "a")
		unread := errors.New("the list cannot be read")
		keeper := &seenLists{during: func(string) error { return unread }}
		only.compares(t, hub.open, only.take(t, "lists"), comparison(only.clock, keeper, serves))
		require.Len(t, keeper.take(), 101)
		require.Equal(t, 101, only.lastOpen(t))
		_, duty := hub.duty(t, "lists")
		require.Nil(t, duty.UncopiedFor, "the sessions without a copy count as compared although a store is at fault")
		require.Nil(t, duty.DoneFor, "the lists count as compared although a store is at fault")
		require.Nil(t, duty.LastRun)
		require.Empty(t, duty.Open)

		keeper.each(func(session string) error {
			if session == "ses_007" {
				return nil
			}
			return unread
		})
		only.compareLooks(t)
		_, duty = hub.duty(t, "lists")
		hub.requireStores(t, "uncopied_for", logName("1"), "records-a", duty.UncopiedFor)
		hub.requireStores(t, "done_for", logName("1"), "records-a", duty.DoneFor)
		require.Len(t, duty.Open, 100)
		require.NotContains(t, duty.Open, "ses_007")
		require.Equal(t, 100, only.lastOpen(t))
	})
}

func TestANewSessionWaitsOnlyForTheSessionsWithoutACopy(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	for _, session := range []string{"ses_a", "ses_b"} {
		hub.follow(t, session, nil)
	}
	lost := hub.list(t, "ses_lost")
	hub.row(t, "ses_lost", lost)
	hub.put(t, native.SessionListPrefix+"ses_bad", []byte("no list"))
	hub.places(t, "1")
	questions := hub.questions(t)
	asks := hub.replica(t, "c").keeper()
	settle := func(session string) (lists.State, error) {
		return asks.Settle(testnats.Context(t), hub.store, session, lists.Ask{AllSlices: true})
	}
	waits := func(session string) {
		t.Helper()
		_, err := settle(session)
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again)
	}
	isNew := func(session string) {
		t.Helper()
		at, err := settle(session)
		require.NoError(t, err)
		require.Nil(t, at.Newest)
	}
	follows := func(session string, seq uint64) {
		t.Helper()
		at, err := settle(session)
		require.NoError(t, err)
		require.NotNil(t, at.Newest)
		require.Equal(t, seq, at.Newest.Number)
	}

	first, gates := hub.replica(t, "a"), map[string]gate{"ses_lost": newGate(), "ses_bad": newGate(), "ses_a": newGate()}
	login, leave := context.WithCancel(t.Context())
	defer leave()
	held, ended := first.take(t, "lists"), make(chan error, 1)
	go func() {
		ended <- comparison(first.clock, gatedLists{first.keeper(), gates}, serves)(login, hub.open, held)
	}()
	testwait.Receive(t, "a session without a copy to have its turn", gates["ses_lost"].reached)
	testwait.Receive(t, "another one to have its turn beside it", gates["ses_bad"].reached)
	_, duty := hub.duty(t, "lists")
	require.Nil(t, duty.UncopiedFor, "a session without a copy has not had its turn yet")
	require.NotContains(t, questions(), "MSG.GET list.ses_a", "the copies are read before those without one are through")
	waits("ses_new")
	waits("ses_lost")

	close(gates["ses_lost"].opens)
	close(gates["ses_bad"].opens)
	testwait.Receive(t, "a session with a copy to have its turn", gates["ses_a"].reached)
	_, duty = hub.duty(t, "lists")
	hub.requireStores(t, "uncopied_for", logName("1"), "records-a", duty.UncopiedFor)
	require.Nil(t, duty.DoneFor)
	require.Equal(t, []string{"ses_bad"}, duty.Open)
	isNew("ses_new")
	waits("ses_bad")
	follows("ses_lost", lost)
	leave()
	require.Error(t, testwait.Receive(t, "the holder to stop between the mark and the end", ended))

	next := hub.replica(t, "b")
	duty.Holder = next.settings.Holder
	body, err := stores.EncodeDuty(duty)
	require.NoError(t, err)
	hub.put(t, recordsPrefix+"duty.lists", body)
	taken, gates := next.take(t, "lists"), map[string]gate{"ses_bad": newGate(), "ses_b": newGate()}
	next.start(t, "the comparison of the next holder", func(ctx context.Context) {
		if err := comparison(next.clock, gatedLists{next.keeper(), gates}, serves)(ctx, hub.open, taken); err != nil && ctx.Err() == nil {
			t.Errorf("the comparison ended: %v", err)
		}
	})
	testwait.Receive(t, "the open session to have its turn again", gates["ses_bad"].reached)
	isNew("ses_newer")
	waits("ses_bad")
	require.NoError(t, hub.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Subject: native.SessionListPrefix + "ses_bad"}))
	repaired := hub.list(t, "ses_bad")
	hub.row(t, "ses_bad", repaired)
	hub.places(t, "1")
	close(gates["ses_bad"].opens)
	testwait.Receive(t, "a session with a copy to have its turn at the next holder", gates["ses_b"].reached)
	_, duty = hub.duty(t, "lists")
	require.Nil(t, duty.DoneFor)
	follows("ses_bad", repaired)
	close(gates["ses_b"].opens)
	next.rests(t, 5*time.Second)
	_, duty = hub.duty(t, "lists")
	hub.requireStores(t, "done_for", logName("1"), "records-a", duty.DoneFor)
	require.Empty(t, duty.Open)
}

func TestAnOpenSessionHoldsUpNoRequest(t *testing.T) {
	t.Parallel()
	t.Run("this build has marked those without a copy", func(t *testing.T) { anOpenSessionHoldsUpNoRequest(t, true) })
	t.Run("an older build has compared all lists", func(t *testing.T) { anOpenSessionHoldsUpNoRequest(t, false) })
}

func anOpenSessionHoldsUpNoRequest(t *testing.T, marked bool) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	for _, session := range []string{"ses_a", "ses_b"} {
		hub.follow(t, session, nil)
	}
	only := hub.replica(t, "a")
	done, err := stores.EncodeCompared(stores.Compared{LogID: logName("1"), RecordsID: "records-a"})
	require.NoError(t, err)
	last := only.clock.Now().UnixMilli()
	word := stores.Duty{Holder: only.settings.Holder, DoneFor: done, LastRun: &last, Open: []string{"ses_b"}}
	if marked {
		word.UncopiedFor = done
	}
	body, err := stores.EncodeDuty(word)
	require.NoError(t, err)
	hub.put(t, recordsPrefix+"duty.lists", body)
	hub.ask(t, "ses_a")
	var told []int
	var during []string
	names := func() error {
		_, duty, err := hub.store.ReadDuty(testnats.Context(t), "lists")
		during = duty.Open
		return err
	}
	keeper := &seenLists{during: func(string) error {
		told = only.opened()
		return cmp.Or(names(), errors.New("the list cannot be read"))
	}}
	only.compares(t, hub.open, only.take(t, "lists"), comparison(only.clock, keeper, serves))
	require.Equal(t, []string{"ses_b"}, keeper.take(), "a new holder takes only what the one before it left open")
	require.Equal(t, []int{1}, told, "the number of open sessions comes only after their next try")
	require.Equal(t, []string{"ses_b"}, during, "an open session counts as compared while it has its turn")

	during = nil
	keeper.each(func(session string) error {
		if session == "ses_b" {
			return errors.New("the list cannot be read")
		}
		return names()
	})
	only.step(time.Hour)
	only.compareLooks(t)
	require.ElementsMatch(t, []string{"ses_a", "ses_b"}, keeper.take(), "a request waits for a list that nobody can read")
	require.Equal(t, []string{"ses_b"}, during, "a session that is open from before counts as compared until its turn comes")
	require.True(t, hub.asked(t), "the request was deleted with a session left")
	hub.entry(t, "ses_b", listBody, hub.logLast(t))
	keeper.each(nil)
	only.compareLooks(t)
	require.Equal(t, []string{"ses_b"}, keeper.take())
	require.Equal(t, []string{"ses_b"}, keeper.named, "a request between two tries of a list leaves its session's name with nobody")
	_, duty := hub.duty(t, "lists")
	require.Empty(t, duty.Open)
	ended, err := stores.DecodeCompared(duty.DoneFor)
	require.NoError(t, err)
	require.Equal(t, hub.logLast(t), ended.LogLast, "a reader below this number takes the names for complete")
	require.True(t, hub.asked(t), "what the log has lost since the last run over all lists is not compared")
	only.step(time.Hour)
	only.compareLooks(t)
	require.ElementsMatch(t, []string{"ses_a", "ses_b"}, keeper.take())
	require.False(t, hub.asked(t))
}

func TestANameStaysOpenWhileTheListsAreComparedForANewLog(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	hub.places(t, "1")
	for _, session := range []string{"ses_a", "ses_b"} {
		hub.follow(t, session, nil)
	}
	only := hub.replica(t, "a")
	done, err := stores.EncodeCompared(stores.Compared{LogID: logName("2"), RecordsID: "records-a"})
	require.NoError(t, err)
	last := only.clock.Now().UnixMilli()
	word := stores.Duty{Holder: only.settings.Holder, DoneFor: done, LastRun: &last, Open: []string{"ses_b"}}
	body, err := stores.EncodeDuty(word)
	require.NoError(t, err)
	hub.put(t, recordsPrefix+"duty.lists", body)
	var during []string
	var from json.RawMessage
	keeper := &seenLists{during: func(string) error {
		_, duty, err := hub.store.ReadDuty(testnats.Context(t), "lists")
		during, from = duty.Open, duty.OpenFrom
		return err
	}}
	only.compares(t, hub.open, only.take(t, "lists"), comparison(only.clock, keeper, serves))
	require.ElementsMatch(t, []string{"ses_a", "ses_b"}, keeper.take())
	require.Equal(t, []string{"ses_b"}, during, "the name that is still to be given back is open no more, and it is not given back yet")
	require.Nil(t, from, "the key of an older build does not tell in which stores the session was last compared")
	require.Equal(t, []string{"ses_b"}, keeper.named)
	_, duty := hub.duty(t, "lists")
	require.Empty(t, duty.Open)
}

type failingLists struct {
	*lists.Keeper
	fails atomic.Bool
}

func (k *failingLists) Compare(ctx context.Context, store *stores.Store, session string) error {
	if k.fails.Load() {
		return errors.New("the list cannot be read")
	}
	return k.Keeper.Compare(ctx, store, session)
}

func TestASessionLeftOpenIsComparedFromTheStoresBefore(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	lostAt := time.Now().Add(-5 * time.Hour).UnixMilli()
	for name, kind := range map[string]struct {
		log, records          string
		copied, asked, before bool
		whole                 bool
		since                 func(now int64) int64
	}{
		"the log and the records came back": {log: "2", records: "records-b", whole: true, since: func(now int64) int64 { return now - (72 * time.Hour).Milliseconds() }},
		"the records came back":             {log: "1", records: "records-b", since: func(int64) int64 { return lostAt }},
		"the log lost something":            {log: "2", records: "records-a", copied: true, since: func(now int64) int64 { return now - (72 * time.Hour).Milliseconds() }},
		"a run that somebody asked for":     {log: "1", records: "records-a", asked: true},
		"the first comparison":              {log: "1", records: "records-a", before: true, whole: true, since: func(now int64) int64 { return now - (72 * time.Hour).Milliseconds() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := startHub(t)
			hub.createLists(t)
			seq := hub.list(t, session)
			hub.row(t, session, seq)
			if kind.copied {
				hub.copyList(t, session, seq, nil)
			}
			if kind.copied || kind.asked {
				record, err := stores.EncodeSession(stores.Session{MailboxID: "mail-a." + strings.Repeat("1", 32), LogID: logName("1"), RecordsID: "records-a", FanoutID: "fanout-a"})
				require.NoError(t, err)
				hub.put(t, recordsPrefix+"session."+session, record)
			}
			only := hub.replica(t, "a")
			done, err := stores.EncodeCompared(stores.Compared{LogID: logName("1"), RecordsID: "records-a"})
			require.NoError(t, err)
			seen, err := stores.EncodeCompared(stores.Compared{LogID: logName("1"), RecordsID: "records-a", LogLast: seq})
			require.NoError(t, err)
			word := stores.Duty{Holder: only.settings.Holder, DoneFor: done, UncopiedFor: done, FirstSeen: seen}
			if kind.before {
				word.DoneFor, word.UncopiedFor = nil, nil
			}
			body, err := stores.EncodeDuty(word)
			require.NoError(t, err)
			hub.put(t, recordsPrefix+"duty.lists", body)
			if kind.asked {
				hub.ask(t, session)
			}
			if kind.log != "1" {
				hub.renews(t, kind.log, lostAt)
			}
			if kind.records != "records-a" {
				hub.recovers(t, recordsStream, kind.records, lostAt)
			}
			hub.places(t, kind.log)

			keeper := &failingLists{Keeper: only.keeper()}
			keeper.fails.Store(true)
			only.compares(t, hub.open, only.take(t, "lists"), comparison(only.clock, keeper, serves))
			_, duty := hub.duty(t, "lists")
			hub.requireStores(t, "done_for", logName(kind.log), kind.records, duty.DoneFor)
			require.Equal(t, []string{session}, duty.Open)
			if kind.before {
				require.Nil(t, duty.OpenFrom)
			} else {
				hub.requireStores(t, "open_from", logName("1"), "records-a", duty.OpenFrom)
			}

			keeper.fails.Store(false)
			only.compareLooks(t)
			_, duty = hub.duty(t, "lists")
			require.Empty(t, duty.Open)
			require.Nil(t, duty.OpenFrom, "the stores of before outlive the sessions that were open")
			_, copied, err := hub.store.ReadListCopy(testnats.Context(t), session)
			require.NoError(t, err)
			require.NotNil(t, copied.Newest)
			require.Equal(t, kind.whole, copied.WholeWanted != nil && copied.WholeWanted.Every, "the session is asked for its whole list")
			_, record, err := hub.store.ReadSession(testnats.Context(t), session)
			require.NoError(t, err)
			gaps, err := stores.DecodeGaps(record.Gaps)
			require.NoError(t, err)
			if kind.since == nil {
				require.Empty(t, gaps)
				return
			}
			require.Len(t, gaps, 1)
			require.Equal(t, kind.since(only.clock.Now().UnixMilli()), gaps[0].Since)
		})
	}
}

func TestANameIsGivenBackWhereAHandoverOfItsReaderNeverCame(t *testing.T) {
	t.Parallel()
	const replaced, reader = "ses_a", "ses_b"
	handed := strings.Replace(listBody, `"sign_in":true`, `"sign_in":false,"handover":{"to":"ses_b","since":1,"of_write":"`+writeID(99)+`","own_end":false}`, 1)
	ended := strings.NewReplacer(`"sign_in":true`, `"sign_in":false,"ended":"session"`, `"topics":["notifications.github.>"]`, `"topics":[]`).Replace(listBody)
	for name, entry := range map[string]string{"its reader has ended": ended, "its reader has no entry": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := startHub(t)
			hub.createLists(t)
			follows := func(session, body string) {
				seq := hub.entry(t, session, body, 0)
				hub.row(t, session, seq)
				hub.copyWith(t, session, seq, body, stores.ListCopy{})
			}
			follows(replaced, handed)
			if entry != "" {
				follows(reader, entry)
			}
			hub.places(t, "1")
			closed, err := stores.EncodeReplaced(stores.Replaced{Sessions: []stores.ReplacedName{}, ClosedAt: new(uint64(1))})
			require.NoError(t, err)
			hub.put(t, recordsPrefix+"replaced."+reader, closed)

			only := hub.replica(t, "a")
			only.compares(t, hub.open, only.take(t, "lists"), Comparison(only.clock, only.keeper(), serves))
			_, duty := hub.duty(t, "lists")
			require.Equal(t, []string{replaced}, duty.Open, "the handover can still come")
			only.step(2 * time.Minute)
			only.compareLooks(t)
			_, duty = hub.duty(t, "lists")
			require.Empty(t, duty.Open, "the name is tried for ever")
			require.Zero(t, only.lastOpen(t))
			_, names, err := hub.store.ReadReplaced(testnats.Context(t), reader)
			require.NoError(t, err)
			require.Nil(t, names.ClosedAt)
			require.Len(t, names.Sessions, 1)
			require.Equal(t, replaced, names.Sessions[0].Session)
		})
	}
}

func TestAComparisonGoesOnWithTheNextLoginAndRestsOnARefusedBuild(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	const sessions = 40
	for n := range sessions {
		hub.follow(t, fmt.Sprintf("ses_%02d", n), nil)
	}
	only := hub.replica(t, "a")
	var mu sync.Mutex
	refused := errors.New("the hub runs another build")
	serving := func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		return refused
	}
	login, leave := context.WithCancel(t.Context())
	var done []string
	keeper := &seenLists{during: func(session string) error {
		if len(done) == sessions/2 {
			leave()
			return context.Canceled
		}
		done = append(done, session)
		return nil
	}}
	work, held := comparison(only.clock, keeper, serving), only.take(t, "lists")
	first := make(chan error, 1)
	go func() { first <- work(login, hub.open, held) }()
	only.rests(t, 5*time.Second)
	only.compareLooks(t)
	require.Empty(t, keeper.take(), "a list was compared on a build that the service refuses")
	require.Equal(t, 1, strings.Count(only.logs.String(), refused.Error()), "each look tells the same again")

	mu.Lock()
	refused = nil
	mu.Unlock()
	only.clock.Advance(5 * time.Second)
	require.Error(t, testwait.Receive(t, "the work to end with its login", first))
	keeper.take()
	keeper.each(nil)
	only.compares(t, hub.open, held, work)
	rest := keeper.take()
	require.Less(t, len(rest), sessions, "the next login begins with what is left")
	for n := range sessions {
		require.Contains(t, append(done, rest...), fmt.Sprintf("ses_%02d", n))
	}
	_, duty := hub.duty(t, "lists")
	hub.requireStores(t, "done_for", logName("1"), "records-a", duty.DoneFor)
}
