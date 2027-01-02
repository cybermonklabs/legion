//go:build natslive

package duties

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type counted struct {
	renewer
	mu    sync.Mutex
	times map[string]int
}

func (k *counted) Renew(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error) {
	renewed, err := k.renewer.Renew(ctx, store, session, seen, replaced)
	k.mu.Lock()
	defer k.mu.Unlock()
	if renewed.Did != "" {
		k.times[session]++
	}
	return renewed, err
}

func (k *counted) renewed() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	times := make(map[string]int, len(k.times))
	for session, n := range k.times {
		times[session] = n
	}
	return times
}

func (r *replica) pass(t *testing.T) {
	t.Helper()
	r.clock.Advance(5 * time.Minute)
	r.passed(t)
}

func (r *replica) passed(t *testing.T) {
	t.Helper()
	testwait.Next(t, "a pass of the renewal to end", &r.ran, func(name string) bool { return name == "renewal" })
	r.rests(t, 5*time.Minute)
}

func TestALeftSessionsListIsWrittenOnceMore(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	only := hub.replica(t, "a")
	keeper := &counted{renewer: only.keeper(), times: map[string]int{}}
	left := map[string]lists.Attendance{}
	unread := errors.New("the presence cannot be read")
	for _, session := range []string{"ses_ended", "ses_silent", "ses_away", "ses_presence_unread"} {
		written := hub.follow(t, session, nil)
		left[session] = lists.Attendance{Last: written.Add(time.Millisecond)}
	}
	hub.places(t, "1")
	left["ses_away"] = lists.Attendance{Present: true}
	var gone atomic.Bool
	seen := func(_ context.Context, session string) (lists.Attendance, error) {
		switch {
		case !gone.Load():
			return lists.Attendance{Present: true}, nil
		case session == "ses_presence_unread":
			return lists.Attendance{}, unread
		default:
			return left[session], nil
		}
	}
	held := only.take(t, "renewal")
	only.start(t, "the renewal", func(ctx context.Context) {
		if err := renewal(only.clock, keeper, seen)(ctx, hub.open, held); err != nil {
			t.Errorf("the renewal ended: %v", err)
		}
	})
	only.passed(t)
	only.pass(t)
	require.Empty(t, keeper.renewed(), "a present session's list was written before it was 6 hours old")

	gone.Store(true)
	only.pass(t)
	once := map[string]int{"ses_ended": 1, "ses_silent": 1}
	require.Equal(t, once, keeper.renewed(), "the list of a session that has left is written once more")
	only.pass(t)
	require.Equal(t, once, keeper.renewed(), "the last writing came twice")

	only.step(6 * time.Hour)
	only.pass(t)
	require.Equal(t, map[string]int{"ses_ended": 1, "ses_silent": 1, "ses_away": 1, "ses_presence_unread": 1}, keeper.renewed(),
		"a list lives on while its session is present, or while nobody can tell that it has left")
}

func TestASessionStartsAgainWithTheTopicsThatItFollowed(t *testing.T) {
	t.Parallel()
	const (
		kept    = 72 * time.Hour
		renewed = 6 * time.Hour
		away    = 71 * time.Hour
	)
	hub := startHub(t)
	hub.createLists(t)
	first := make(map[string]uint64)
	for _, session := range []string{"ses_present", "ses_presence_unread", "ses_away"} {
		hub.follow(t, session, nil)
		first[session] = hub.logLast(t)
	}
	hub.places(t, "1")
	only := hub.replica(t, "a")
	keeper := &counted{renewer: only.keeper(), times: map[string]int{}}
	began := only.clock.Now()
	var left atomic.Pointer[time.Time]
	seen := func(_ context.Context, session string) (lists.Attendance, error) {
		now, last := only.clock.Now(), left.Load()
		switch {
		case session == "ses_presence_unread":
			return lists.Attendance{}, errors.New("the presence cannot be read")
		case session == "ses_present" || last == nil:
			return lists.Attendance{Present: true, Last: now}, nil
		case now.Sub(*last) < time.Hour:
			return lists.Attendance{Last: *last}, nil
		default:
			return lists.Attendance{}, nil
		}
	}
	held := only.take(t, "renewal")
	only.start(t, "the renewal", func(ctx context.Context) {
		if err := renewal(only.clock, keeper, seen)(ctx, hub.open, held); err != nil {
			t.Errorf("the renewal ended: %v", err)
		}
	})
	only.passed(t)

	type written struct {
		at      time.Time
		through map[string]uint64
	}
	stands := []written{{began, hub.lasts(t)}}
	through := hub.logLast(t)
	passAfter := func(d time.Duration) {
		t.Helper()
		only.step(d - passEvery)
		only.pass(t)
		through = hub.fansOut(t, through)
		now := only.clock.Now()
		stands = append(stands, written{now, hub.lasts(t)})
		for now.Sub(stands[0].at) >= kept {
			hub.drops(t, stands[0].through)
			stands = stands[1:]
		}
	}
	for range 28 {
		passAfter(renewed)
	}
	passAfter(renewed - passEvery)
	last, times := only.clock.Now(), keeper.renewed()["ses_away"]
	left.Store(&last)
	passAfter(passEvery)
	back := last.Add(away)
	for only.clock.Now().Before(back) {
		passAfter(min(renewed, back.Sub(only.clock.Now())))
	}
	require.Equal(t, times+1, keeper.renewed()["ses_away"], "the list of a session that has left is written once more")
	require.GreaterOrEqual(t, only.clock.Now().Sub(began), 10*24*time.Hour)

	for session, seq := range first {
		_, err := hub.js.GetMsg(bus.Stream, seq)
		require.ErrorIs(t, err, nats.ErrMsgNotFound, "the log still holds the entry with which %s began", session)
		at, err := only.keeper().Settle(testnats.Context(t), hub.store, session, lists.Ask{
			Base: &mailrules.LogPosition{LogID: logName("1"), LogSeq: seq}, BaseWrite: writeID(seq), Start: true, AllSlices: true,
		})
		require.NoError(t, err, session)
		require.Equal(t, []string{"notifications.github.>"}, at.NewestList.Topics, session)
		require.False(t, at.BaseLost, session)
		gaps, err := stores.DecodeGaps(at.Record.Gaps)
		require.NoError(t, err)
		require.Empty(t, gaps, session)
	}
}

type renews struct {
	mu   sync.Mutex
	does map[string]lists.Outcome
}

func (k *renews) Renew(_ context.Context, _ *stores.Store, session string, _ lists.Seen, _ bool) (lists.Outcome, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if session == "ses_fails" {
		return lists.Outcome{LogTook: true}, errors.New("the list was not renewed")
	}
	return k.does[session], nil
}

func (k *renews) rests() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.does = nil
}

func TestARenewalLooksAtTheNames(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	keeper := &renews{does: map[string]lists.Outcome{
		"ses_00":       {Did: lists.Renewed, LogTook: true},
		"ses_list":     {Did: lists.Renewed, LogTook: true},
		"ses_handover": {Did: lists.HandedOver, LogTook: true},
		"ses_finished": {LogTook: true},
		"ses_plain":    {Did: lists.Renewed, LogTook: true},
		"ses_names":    {Did: lists.NamesKept},
	}}
	for n, session := range []string{"ses_00", "ses_list", "ses_handover", "ses_finished", "ses_plain", "ses_names", "ses_rests", "ses_fails"} {
		hub.copyList(t, session, uint64(n+1), nil)
	}
	for _, session := range []string{"ses_00", "ses_list", "ses_names", "ses_rests", "ses_fails"} {
		hub.put(t, recordsPrefix+"replaced."+session, []byte(`{}`))
	}
	only := hub.replica(t, "a")
	held := only.take(t, "renewal")
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	var names passes
	only.start(t, "the renewal", func(ctx context.Context) {
		_ = renewal(only.clock, withNames{keeper, names.goesThrough}, here)(ctx, hub.open, held)
	})
	only.passed(t)
	once := map[string]int{"ses_00": 1, "ses_list": 1, "ses_names": 1, "ses_handover": 1, "ses_finished": 1}
	require.Equal(t, once, names.gone(), "the names of each renewed list that has some, those that were written alone, each renewed handover, and an entry that another replica had begun")
	failed := only.logs.Lines("level=WARN")
	require.Equal(t, 1, strings.Count(failed, "\n"), failed)
	require.Contains(t, failed, "failed=2")
	keeper.rests()
	only.pass(t)
	require.Equal(t, once, names.gone(), "the names were looked at although nothing was renewed")
}

func TestAPassReadsTheReplacedNamesOfThoseThatHaveSome(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		hub.follow(t, session, nil)
	}
	hub.places(t, "1")
	hub.put(t, recordsPrefix+"replaced.ses_b", []byte(`{"v":1,"sessions":[{"session":"ses_x","since":1}],"left_out":0}`))
	questions := hub.questions(t)
	only := hub.replica(t, "a")
	held := only.take(t, "renewal")
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	only.start(t, "the renewal", func(ctx context.Context) { _ = renewal(only.clock, only.keeper(), here)(ctx, hub.open, held) })
	only.passed(t)
	var asked []string
	for _, question := range questions() {
		if strings.Contains(question, " replaced.") {
			asked = append(asked, question)
		}
	}
	require.ElementsMatch(t, []string{"INFO replaced.*", "MSG.GET replaced.ses_b"}, asked, "a pass asks once whose names stand, and reads those")
}

func (h *hub) questions(t *testing.T) func() []string {
	t.Helper()
	watcher := testnats.Connect(t, h.conn.ConnectedUrl())
	t.Cleanup(watcher.Close)
	wire := make(chan *nats.Msg, 1024)
	for _, call := range []string{"INFO", "MSG.GET"} {
		_, err := watcher.ChanSubscribe("$JS.API.STREAM."+call+"."+recordsStream, wire)
		require.NoError(t, err)
	}
	flush := func(conn *nats.Conn) { require.NoError(t, conn.FlushWithContext(testnats.Context(t))) }
	flush(watcher)
	return func() (asked []string) {
		t.Helper()
		flush(h.conn)
		flush(watcher)
		for len(wire) != 0 {
			message := <-wire
			call := strings.TrimSuffix(strings.TrimPrefix(message.Subject, "$JS.API.STREAM."), "."+recordsStream)
			_, key, _ := strings.Cut(string(message.Data), recordsPrefix)
			key, _, _ = strings.Cut(key, `"`)
			asked = append(asked, call+" "+key)
		}
		return asked
	}
}

func TestAWantedListIsRenewedAfterAMinute(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	only := hub.replica(t, "a")
	since := only.clock.Now()
	wanted := &stores.WholeWanted{Every: true, Since: since.UnixMilli()}
	hub.follow(t, "ses_asked", wanted)
	hub.follow(t, "ses_answered", nil)
	hub.places(t, "1")
	seen := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }

	t.Run("by the replica that asked", func(t *testing.T) {
		keeper := &counted{renewer: only.keeper(), times: map[string]int{}}
		waiting := NewWanted(only.clock)
		only.start(t, "the renewal of wanted lists", func(ctx context.Context) { waiting.renew(ctx, only.settings, keeper, seen) })
		waiting.Ask("ses_answered")
		waiting.Ask("ses_asked")
		only.rests(t, time.Minute)
		only.clock.Advance(time.Minute - time.Millisecond)
		require.Empty(t, keeper.renewed(), "the older list was written while the whole one could still come")
		only.clock.Advance(time.Millisecond)
		testwait.Until(t, "the older list to be written after a minute", func() (map[string]int, bool) {
			times := keeper.renewed()
			return times, len(times) > 0
		})
		require.Equal(t, map[string]int{"ses_asked": 1}, keeper.renewed())
	})

	t.Run("by the next pass once that replica has stopped", func(t *testing.T) {
		hub.follow(t, "ses_left_over", wanted)
		hub.places(t, "1")
		other := hub.replica(t, "b")
		other.clock.Set(since)
		keeper := &counted{renewer: other.keeper(), times: map[string]int{}}
		held := other.take(t, "renewal")
		other.start(t, "the renewal", func(ctx context.Context) { _ = renewal(other.clock, keeper, seen)(ctx, hub.open, held) })
		other.passed(t)
		require.Empty(t, keeper.renewed())
		other.pass(t)
		require.Equal(t, map[string]int{"ses_left_over": 1}, keeper.renewed())
	})
}

type stuck struct {
	mu      sync.Mutex
	renewed map[string]int
	free    bool
	holding chan string
}

func (k *stuck) Renew(ctx context.Context, _ *stores.Store, session string, _ lists.Seen, _ bool) (lists.Outcome, error) {
	k.mu.Lock()
	if k.free || len(k.renewed) < 5 {
		defer k.mu.Unlock()
		k.renewed[session]++
		return lists.Outcome{Did: lists.Renewed, LogTook: true}, nil
	}
	k.mu.Unlock()
	k.holding <- session
	<-ctx.Done()
	return lists.Outcome{}, ctx.Err()
}

func TestAPassGoesOnWithTheNextLogin(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	const sessions = atOnce + 9
	want := map[string]int{}
	for n := range uint64(sessions) {
		session := fmt.Sprintf("ses_%02d", n)
		hub.copyList(t, session, n+1, nil)
		want[session] = 1
	}
	only := hub.replica(t, "a")
	keeper := &stuck{renewed: map[string]int{}, holding: make(chan string, sessions)}
	seen := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	only.start(t, "Keep", func(ctx context.Context) { Keep(ctx, only.settings, "renewal", renewal(only.clock, keeper, seen)) })
	for range atOnce {
		testwait.Receive(t, "a renewal to wait on the first login", keeper.holding)
	}
	keeper.mu.Lock()
	require.Len(t, keeper.renewed, 5)
	keeper.free = true
	keeper.mu.Unlock()
	only.signIn(hub.connect(t, hub.cluster.URL()))
	only.clock.Advance(2 * time.Second)
	testwait.Next(t, "the pass to end", &only.ran, func(string) bool { return true })
	keeper.mu.Lock()
	defer keeper.mu.Unlock()
	require.Equal(t, want, keeper.renewed, "the pass began anew or left a session out")
	require.Equal(t, []bool{true}, only.held())
	require.Empty(t, only.logs.Lines("level=WARN"))
}

func TestAListThatANewLoginCutsIsFinishedInTheSamePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		cuts bool
	}{{"a login that then stands", false}, {"a login that is followed during the wait", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startHub(t)
			hub.createLists(t)
			written := hub.follow(t, "ses_a", nil)
			hub.places(t, "1")
			network := testnats.StartProxy(t, hub.cluster.URLs()[0])
			only := replicaOn(hub.connect(t, network.URL()), "a")
			onItsWay := network.Withhold(native.SessionListPrefix+"ses_a", "")
			left := func(context.Context, string) (lists.Attendance, error) {
				return lists.Attendance{Last: written.Add(time.Millisecond)}, nil
			}
			only.start(t, "Keep", func(ctx context.Context) {
				Keep(ctx, only.settings, "renewal", renewal(only.clock, only.keeper(), left))
			})
			testwait.Receive(t, "the last writing of the list to be on its way to the log", onItsWay.Held())
			last := hub.logLast(t)
			signsIn := func() {
				only.signIn(hub.connect(t, hub.cluster.URL()))
				only.clock.Advance(2 * time.Second)
				only.rests(t, 5*time.Second)
				require.Equal(t, last, hub.logLast(t), "the writer on the first login has 5 seconds")
			}
			signsIn()
			waits := 5 * time.Second
			if row.cuts {
				signsIn()
				only.clock.Advance(time.Second)
				only.rests(t, 8*time.Second)
				waits -= time.Second
			}
			only.clock.Advance(waits)
			testwait.Next(t, "the pass to end", &only.ran, func(string) bool { return true })
			require.Equal(t, last+1, hub.logLast(t))
			_, copied, err := hub.store.ReadListCopy(testnats.Context(t), "ses_a")
			require.NoError(t, err)
			require.Nil(t, copied.Writing)
			require.Equal(t, last+1, copied.Newest.Seq)
			require.Empty(t, only.logs.Lines("level=WARN"))
		})
	}
}

type openLists struct {
	mu    sync.Mutex
	looks map[string]int
}

func (k *openLists) Renew(_ context.Context, _ *stores.Store, session string, _ lists.Seen, _ bool) (lists.Outcome, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.looks[session]++
	if k.looks[session] == 1 {
		return lists.Outcome{}, lists.ErrBeingWritten
	}
	return lists.Outcome{Did: lists.Renewed, LogTook: true}, nil
}

func (k *openLists) all() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.looks)
}

func TestAPassWaitsOnceForAllListsThatAreBeingWritten(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	once, twice := map[string]int{}, map[string]int{}
	for n := range uint64(2*atOnce + 1) {
		session := fmt.Sprintf("ses_%02d", n)
		hub.copyList(t, session, n+1, nil)
		once[session], twice[session] = 1, 2
	}
	only := hub.replica(t, "a")
	held := only.take(t, "renewal")
	keeper := &openLists{looks: map[string]int{}}
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	only.start(t, "the renewal", func(ctx context.Context) { _ = renewal(only.clock, keeper, here)(ctx, hub.open, held) })
	only.rests(t, 5*time.Second)
	require.Equal(t, once, keeper.all(), "the pass began to wait before it had looked at each list")
	only.clock.Advance(5 * time.Second)
	testwait.Next(t, "the pass to end", &only.ran, func(string) bool { return true })
	require.Equal(t, twice, keeper.all())
	require.Empty(t, only.logs.Lines("level=WARN"))
}

type answers map[string]error

func (a answers) Renew(_ context.Context, _ *stores.Store, session string, _ lists.Seen, _ bool) (lists.Outcome, error) {
	return lists.Outcome{}, a[session]
}

func TestAPassThatEndsDuringItsWaitTellsItsFailures(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.copyList(t, "ses_open", 1, nil)
	hub.copyList(t, "ses_unread", 2, nil)
	only := hub.replica(t, "a")
	held := only.take(t, "renewal")
	keeper := answers{"ses_open": lists.ErrBeingWritten, "ses_unread": errors.New("the log cannot be read")}
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	only.start(t, "the renewal", func(context.Context) {
		defer close(ended)
		_ = renewal(only.clock, keeper, here)(ctx, hub.open, held)
	})
	defer cancel()
	only.rests(t, 5*time.Second)
	cancel()
	testwait.Receive(t, "the renewal to end", ended)
	warnings := only.logs.Lines("level=WARN")
	require.Equal(t, 1, strings.Count(warnings, "\n"), warnings)
	require.Contains(t, warnings, "failed=1")
	require.Contains(t, warnings, "the log cannot be read")
}

type script func(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error)

func (s script) Renew(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error) {
	return s(ctx, store, session, seen, replaced)
}

func (r *replica) runs() *atomic.Int64 {
	runs := new(atomic.Int64)
	r.settings.Ran = func(name string) {
		runs.Add(1)
		r.ran.Add(name)
	}
	return runs
}

func TestAPassEndsOnceTheLogTakesNothing(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	const sessions = 100
	for n := range sessions {
		hub.follow(t, fmt.Sprintf("ses_%03d", n), nil)
	}
	hub.places(t, "1")
	only := hub.replica(t, "a")
	only.clock.Advance(7 * time.Hour)
	runs, keeper := only.runs(), only.keeper()
	var tries atomic.Int64
	counting := script(func(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error) {
		tries.Add(1)
		return keeper.Renew(ctx, store, session, seen, replaced)
	})
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	last := hub.logLast(t)
	hub.logWith(t, func(config *nats.StreamConfig) { config.MaxMsgs, config.Discard = int64(last), nats.DiscardNew })
	held := only.take(t, "renewal")
	only.start(t, "the renewal", func(ctx context.Context) { _ = renewal(only.clock, counting, here)(ctx, hub.open, held) })
	for pass := range 2 {
		if pass > 0 {
			only.clock.Advance(5 * time.Minute)
		}
		only.rests(t, 5*time.Minute)
		tried := tries.Swap(0)
		require.GreaterOrEqual(t, tried, int64(logTriesAtMost))
		require.Less(t, tried, int64(logTriesAtMost+atOnce))
		require.Zero(t, runs.Load(), "a pass that the log ended counts as a run")
		warnings := only.logs.Lines("level=WARN")
		require.Equal(t, pass+1, strings.Count(warnings, "\n"), warnings)
		require.Contains(t, warnings, fmt.Sprintf("lists=%d failed=%d not_tried=%d ", sessions, tried, sessions-tried))
	}
	require.Equal(t, last, hub.logLast(t))

	hub.logWith(t, func(config *nats.StreamConfig) { config.MaxMsgs = -1 })
	only.pass(t)
	require.Equal(t, last+sessions, hub.logLast(t), "the pass after the log takes entries again leaves a list out")
	require.Equal(t, int64(1), runs.Load())
}

func TestAnEntryThatTheLogTakesBeginsTheCountAnew(t *testing.T) {
	t.Parallel()
	t.Run("for a renewal", func(t *testing.T) { t.Parallel(); anEntryBeginsTheCountAnew(t, false) })
	t.Run("for a right that has ended", func(t *testing.T) { t.Parallel(); anEntryBeginsTheCountAnew(t, true) })
}

func anEntryBeginsTheCountAnew(t *testing.T, tookOff bool) {
	hub := startHub(t)
	const sessions, taken = 3 * logTriesAtMost, 50
	for n := range uint64(sessions) {
		hub.copyList(t, fmt.Sprintf("ses_%03d", n), n+1, nil)
	}
	only := hub.replica(t, "a")
	runs := only.runs()
	var tries atomic.Int64
	arrived := make(chan struct{})
	keeper := script(func(ctx context.Context, _ *stores.Store, _ string, _ lists.Seen, _ bool) (lists.Outcome, error) {
		switch n := tries.Add(1); {
		case n == 1:
			return lists.Outcome{}, lists.ErrBeingWritten
		case n == taken:
			return lists.Outcome{LogTook: !tookOff}, nil
		case n == taken+atOnce:
			close(arrived)
		case n > taken:
			select {
			case <-arrived:
			case <-ctx.Done():
			}
		}
		return lists.Outcome{}, lists.ErrLogTakesNothing
	})
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	held := only.take(t, "renewal")
	only.start(t, "the renewal", func(ctx context.Context) {
		_ = renewal(only.clock, takingOff{keeper, func(context.Context, string) (bool, error) { return tookOff, nil }}, here)(ctx, hub.open, held)
	})
	only.rests(t, 5*time.Minute)
	tried := tries.Load()
	require.Greater(t, tried, int64(taken+logTriesAtMost-atOnce))
	require.Less(t, tried, int64(taken+logTriesAtMost+atOnce))
	require.Zero(t, runs.Load())
	require.Contains(t, only.logs.Lines("level=WARN"), fmt.Sprintf("failed=%d not_tried=%d ", tried-1, sessions-tried))
}

func TestTheCountOfTheLogsRefusalsOutlivesALogin(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	const sessions, before = 3 * logTriesAtMost, 40
	for n := range uint64(sessions) {
		hub.copyList(t, fmt.Sprintf("ses_%03d", n), n+1, nil)
	}
	only := hub.replica(t, "a")
	runs := only.runs()
	var tries atomic.Int64
	waiting := make(chan struct{}, atOnce)
	keeper := script(func(ctx context.Context, _ *stores.Store, _ string, _ lists.Seen, _ bool) (lists.Outcome, error) {
		if n := tries.Add(1); n > before && n <= before+atOnce {
			waiting <- struct{}{}
			<-ctx.Done()
			return lists.Outcome{}, ctx.Err()
		}
		return lists.Outcome{}, lists.ErrLogTakesNothing
	})
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	only.start(t, "Keep", func(ctx context.Context) { Keep(ctx, only.settings, "renewal", renewal(only.clock, keeper, here)) })
	for range atOnce {
		testwait.Receive(t, "a renewal to wait on the first login", waiting)
	}
	only.signIn(hub.connect(t, hub.cluster.URL()))
	only.clock.Advance(2 * time.Second)
	only.rests(t, 5*time.Minute-2*time.Second)
	more := tries.Load() - before - atOnce
	require.GreaterOrEqual(t, more, int64(logTriesAtMost-before))
	require.Less(t, more, int64(logTriesAtMost-before+atOnce))
	require.Zero(t, runs.Load())
	require.Contains(t, only.logs.Lines("level=WARN"), fmt.Sprintf("failed=%d not_tried=%d ", more, sessions-before-more))
}

func TestAListThatFailsByItselfEndsNoPass(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.createLists(t)
	const enough = logTriesAtMost + atOnce
	large := strings.Replace(listBody, `"scope":{}`, `"scope":{"filler":"`+strings.Repeat("x", 8<<10)+`"}`, 1)
	want, first := map[string]int{}, map[string]uint64{}
	follow := func(session, list string) uint64 {
		t.Helper()
		seq := hub.entry(t, session, list, 0)
		hub.row(t, session, seq)
		hub.copyWith(t, session, seq, list, stores.ListCopy{})
		return seq
	}
	for n := range enough {
		follow(fmt.Sprintf("ses_large_%02d", n), large)
	}
	for n := range enough {
		session := fmt.Sprintf("ses_overtaken_%02d", n)
		first[session] = follow(session, listBody)
	}
	for n := range 5 {
		session := fmt.Sprintf("ses_good_%02d", n)
		follow(session, listBody)
		want[session] = 1
	}
	for n := range enough {
		hub.put(t, fmt.Sprintf("%slist.ses_unread_%02d", recordsPrefix, n), []byte(`{"v":2}`))
	}
	hub.places(t, "1")
	for session, seq := range first {
		hub.entry(t, session, listBody, seq)
	}
	hub.logWith(t, func(config *nats.StreamConfig) { config.MaxMsgSize = 4 << 10 })

	only := hub.replica(t, "a")
	only.clock.Advance(7 * time.Hour)
	keeper := &counted{renewer: only.keeper(), times: map[string]int{}}
	here := func(context.Context, string) (lists.Attendance, error) { return lists.Attendance{Present: true}, nil }
	held := only.take(t, "renewal")
	only.start(t, "the renewal", func(ctx context.Context) { _ = renewal(only.clock, keeper, here)(ctx, hub.open, held) })
	only.passed(t)
	require.Equal(t, want, keeper.renewed())
	warnings := only.logs.Lines("level=WARN")
	require.Equal(t, 1, strings.Count(warnings, "\n"), warnings)
	require.Contains(t, warnings, fmt.Sprintf("failed=%d not_tried=0 ", 3*enough))
}

type asking chan error

func (k asking) Renew(ctx context.Context, store *stores.Store, session string, seen lists.Seen, _ bool) (lists.Outcome, error) {
	_, _ = seen(ctx, session)
	_, _, err := store.ReadDuty(ctx, stores.DutyLists)
	k <- err
	return lists.Outcome{}, nil
}

func TestThePassAfterABadSecondAsksForTheLeaderAgain(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.copyList(t, "ses_1", 1, nil)
	member := testnats.StartLeaderlessMember(t, hub.cluster.Servers[0].URL(), recordsStream)
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	conn := testnats.Connect(t, member.URL(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	only, reads := replicaOn(conn, "a"), make(asking, 1)
	passes := 0
	seen := func(context.Context, string) (lists.Attendance, error) {
		if passes++; passes == 1 {
			member.Answers(testnats.AnswersNever, testnats.AnswersAlone)
		}
		return lists.Attendance{Present: true}, nil
	}
	held := only.take(t, "renewal")
	only.start(t, "the renewal on its login", func(ctx context.Context) {
		if err := only.settings.workOnLogin(ctx, held, renewal(only.clock, reads, seen)); err != nil {
			t.Errorf("the renewal ended: %v", err)
		}
	})
	require.ErrorIs(t, testwait.Receive(t, "the read in the second without a leader", reads), bus.ErrNoLeaderAnswered)
	only.rests(t, 5*time.Minute)
	member.Answers(testnats.AnswersNever, testnats.AnswersFirst)
	only.clock.Advance(5 * time.Minute)
	require.NoError(t, testwait.Receive(t, "the read of the next pass", reads))
}
