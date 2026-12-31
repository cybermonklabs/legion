package sessionpath

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

const beforeItsCommit, afterItsTime, afterItsFirstRead = "commit", "select clock_timestamp()", "the first statement"

type gate struct {
	sql              string
	connected        atomic.Bool
	entered, release chan struct{}
	enter, leave     sync.Once
}

func (g *gate) stop() {
	g.enter.Do(func() { close(g.entered) })
	<-g.release
}

func (g *gate) open() { g.leave.Do(func() { close(g.release) }) }

func (g *gate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == g.sql && g.sql == beforeItsCommit {
		g.stop()
	}
	return context.WithValue(ctx, g, data.SQL)
}

func (g *gate) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(g).(string); g.sql == afterItsFirstRead && g.connected.Load() || sql == g.sql && g.sql == afterItsTime {
		g.stop()
	}
}

func oneConnection(t *testing.T, s Store, stopAt string) (Store, *gate, uint32) {
	t.Helper()
	g := &gate{sql: stopAt, entered: make(chan struct{}), release: make(chan struct{})}
	config := s.Pool.Config()
	config.MaxConns = 1
	config.ConnConfig.Tracer = g
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	t.Cleanup(g.open)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	g.connected.Store(true)
	return Store{Pool: pool, Schema: s.Schema}, g, conn.Conn().PgConn().PID()
}

type outcome struct {
	admitted Admission
	login    *Refused
	changed  Changed
	change   *ChangeRefused
	page     []SessionChange
	state    State
	err      error
}

func startLogin(t *testing.T, s Store, session string, told Path, stopAt string) (<-chan outcome, *gate, uint32) {
	t.Helper()
	mine, g, pid := oneConnection(t, s, stopAt)
	done := make(chan outcome, 1)
	go func() {
		admitted, refused, err := mine.Admit(t.Context(), offered, Login{Session: session, Holder: owner, Told: Told{Path: told}, Programs: both})
		done <- outcome{admitted: admitted, login: refused, err: err}
	}()
	return done, g, pid
}

func startChange(t *testing.T, s Store, rules Rules, r ChangeRequest, stopAt string) (<-chan outcome, *gate, uint32) {
	t.Helper()
	r = asRead(t, s, r)
	mine, g, pid := oneConnection(t, s, stopAt)
	done := make(chan outcome, 1)
	go func() {
		changed, refused, err := mine.Change(t.Context(), rules, r)
		done <- outcome{changed: changed, change: refused, err: err}
	}()
	return done, g, pid
}

func answersAfterAPathIsUsed(t *testing.T, s Store, session, call string, ask func(Store) outcome) outcome {
	t.Helper()
	using, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = using.Rollback(context.Background()) }()
	if _, err := using.Exec(t.Context(), `update session_paths set used_at = clock_timestamp() where session = $1`, session); err != nil {
		t.Fatal(err)
	}
	mine, _, pid := oneConnection(t, s, "")
	answered := make(chan outcome, 1)
	go func() { answered <- ask(mine) }()
	waitsBehind(t, s, call, answered, pid, using.Conn().PgConn().PID())
	if err := using.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, call, answered)
}

func waitsBehind(t *testing.T, s Store, call string, done <-chan outcome, waiter, holder uint32) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, call+" to wait on a lock behind the other one", call, done, func() (bool, bool) {
		var waits bool
		scan(t, s, &waits, `select $1::int = any(pg_blocking_pids($2::int))`, int32(holder), int32(waiter))
		return waits, waits
	})
}

func TestTwoFirstConnectionsToldDifferentPathsStoreOne(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"new", "lapsed"} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			if name == "lapsed" {
				connect(t, s, "example-session", Legacy)
				away(t, s, "example-session", "34 days")
			}
			holder, err := s.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(t.Context(), `lock table session_paths in share mode`); err != nil {
				t.Fatal(err)
			}
			logins := map[Path]<-chan outcome{}
			for _, told := range both {
				done, _, pid := startLogin(t, s, "example-session", told, "")
				waitsBehind(t, s, "the first connection told "+string(told), done, pid, holder.Conn().PgConn().PID())
				logins[told] = done
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var admitted []Path
			for told, done := range logins {
				got := testwait.Receive(t, "the connection told "+string(told), done)
				switch {
				case got.err != nil:
					t.Fatal(got.err)
				case got.login == nil && got.admitted.Path == told:
					admitted = append(admitted, told)
				case got.login == nil || got.login.Code != RefusedGetNewToken:
					t.Fatalf("the connection told %s = %+v, refused %+v", told, got.admitted, got.login)
				}
			}
			if len(admitted) != 1 {
				t.Fatalf("admitted on %v, want one path", admitted)
			}
			stored(t, s, "example-session", string(admitted[0]))
		})
	}
}

func TestTheSameRequestTwoTimesAtOnceMakesOneChange(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	request := asRead(t, s, change("example-session", 1, Legacy, Native))
	first, g, firstPID := startChange(t, s, offered, request, beforeItsCommit)
	testwait.Receive(t, "the first request to come to its commit", g.entered)
	second, _, secondPID := startChange(t, s, offered, request, "")
	waitsBehind(t, s, "the second request", second, secondPID, firstPID)
	g.open()
	one, two := testwait.Receive(t, "the first request", first), testwait.Receive(t, "the second request", second)
	if one.err != nil || one.change != nil || one.changed.Path != "native" || !reflect.DeepEqual(one, two) {
		t.Fatalf("the answers are %+v, refused %+v, %v and %+v, refused %+v, %v; want two equal ones", one.changed, one.change, one.err, two.changed, two.change, two.err)
	}
	if got := read(t, s, "example-session").Changes; len(got) != 1 {
		t.Fatalf("the changes are %+v, want one", got)
	}
}

func TestTwoSessionsAtOnceDoNotShareATransfer(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-first", Legacy)
	connect(t, s, "example-second", Native)
	first, g, firstPID := startChange(t, s, offered, change("example-first", 1, Legacy, Native), beforeItsCommit)
	testwait.Receive(t, "the first session's change to come to its commit", g.entered)
	second, _, secondPID := startChange(t, s, offered, change("example-second", 1, Native, Legacy), "")
	waitsBehind(t, s, "the second session's change", second, secondPID, firstPID)
	g.open()
	if got := testwait.Receive(t, "the first session's change", first); got.err != nil || got.change != nil {
		t.Fatalf("the first session's change = refused %+v, %v", got.change, got.err)
	}
	if got := testwait.Receive(t, "the second session's change", second); got.err != nil || got.change == nil || got.change.Code != RefusedTransferUsed {
		t.Fatalf("the second session's change = %+v, refused %+v, %v; want transfer_used", got.changed, got.change, got.err)
	}
}

func TestTwoChangesOfASessionWithoutARowDoNotPassEachOther(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	first, g, firstPID := startChange(t, s, restoring, restore("example-session", 1, 2, Native), beforeItsCommit)
	testwait.Receive(t, "the first change to come to its commit", g.entered)
	second, _, secondPID := startChange(t, s, restoring, restore("example-session", 2, 1, Legacy), "")
	waitsBehind(t, s, "the second change", second, secondPID, firstPID)
	g.open()
	one, two := testwait.Receive(t, "the first change", first), testwait.Receive(t, "the second change", second)
	if one.err != nil || one.change != nil || one.changed.Path != "native" || !reflect.DeepEqual(one, two) {
		t.Fatalf("the answers are %+v, refused %+v, %v and %+v, refused %+v, %v; want the change with the higher place in both", one.changed, one.change, one.err, two.changed, two.change, two.err)
	}
}

func TestThePathAndItsPlaceAreOfOneMoment(t *testing.T) {
	t.Parallel()
	const session, older = "example-session", "example-older"
	type pair struct {
		path  string
		place int64
		err   error
	}
	tell := func(ctx context.Context, s Store) (string, *int64, error) {
		told, err := s.Tell(ctx, offered, TokenRequest{Session: session, Holder: owner, Programs: both, Replaces: []string{older}})
		return string(told.Path), told.Place, err
	}
	stored := func(ctx context.Context, s Store) (string, *int64, error) {
		stands, err := s.Stored(ctx, offered, Login{Session: session})
		return stands.Path, stands.Place, err
	}
	movesThere := func(t *testing.T, s Store) { move(t, s, offered, change(session, 1, Legacy, Native)) }
	for _, row := range []struct {
		name, connected string
		ask             func(context.Context, Store) (string, *int64, error)
		meanwhile       func(*testing.T, Store)
	}{
		{"a-token-request", session, tell, movesThere},
		{"an-introspection", session, stored, movesThere},
		{"a-first-token-request-beside-the-session-that-it-replaces", older, tell, func(t *testing.T, s Store) {
			connect(t, s, session, Legacy)
			movesThere(t, s)
			move(t, s, offered, change(older, 2, Legacy, Native))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, row.connected, Legacy)
			mine, g, _ := oneConnection(t, s, afterItsFirstRead)
			asked := make(chan pair, 1)
			go func() {
				path, place, err := row.ask(t.Context(), mine)
				if place == nil {
					place = new(int64(-1))
				}
				asked <- pair{path, *place, err}
			}()
			testwait.Receive(t, "the end of its first read", g.entered)
			row.meanwhile(t, s)
			g.open()
			if got := testwait.Receive(t, "the answer", asked); got != (pair{"legacy", 0, nil}) {
				t.Errorf("a change during the answer gave %+v, want legacy and 0, both from before it", got)
			}
		})
	}
}

func TestAPathThatLapsesWhileItIsReadIsToldWithTheNumberBesideIt(t *testing.T) {
	t.Parallel()
	const session, older = "example-session", "example-older"
	for name, ask := range map[string]func(Store) (string, *int64, error){
		"a-token-request": func(s Store) (string, *int64, error) {
			told, err := s.Tell(t.Context(), offered, TokenRequest{Session: session, Holder: owner, Programs: both, Replaces: []string{older}})
			return string(told.Path), told.Place, err
		},
		"an-introspection": func(s Store) (string, *int64, error) {
			stands, err := s.Stored(t.Context(), offered, Login{Session: session})
			return stands.Path, stands.Place, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, older, Native)
			connect(t, s, session, Legacy)
			config := s.Pool.Config()
			config.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
				if _, err := conn.Exec(ctx, `begin`); err != nil {
					return false, err
				}
				var ends time.Time
				if err := conn.QueryRow(ctx, `select now() + interval '1 millisecond'`).Scan(&ends); err != nil {
					return false, err
				}
				if _, err := s.Pool.Exec(ctx, `update session_paths set used_at = $1::timestamptz - interval '792 hours' where session = $2`, ends, session); err != nil {
					return false, err
				}
				_, err := conn.Exec(ctx, `select pg_sleep(0.002)`)
				return true, err
			}
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			path, place, err := ask(Store{Pool: pool, Schema: s.Schema})
			if err != nil || path != string(Legacy) || place == nil || *place != 0 {
				t.Errorf("a path that lapses after the read began is told as %q with the place %s, %v; want legacy and 0", path, shownPlace(place), err)
			}
		})
	}
}

func TestALoginWaitsForAChangeThatIsNotCommitted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		from, to Path
		rules    Rules
		request  ChangeRequest
		deleted  bool
	}{
		{"a-stored-path", Legacy, Native, offered, change("example-session", 1, Legacy, Native), false},
		{"a-path-that-only-a-change-tells", Native, Legacy, restoring, restore("example-session", 2, 2, Legacy), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, "example-session", Legacy)
			if row.deleted {
				move(t, s, offered, change("example-session", 1, Legacy, Native))
				exec(t, s, `delete from session_paths`)
			}
			changing, g, changePID := startChange(t, s, row.rules, row.request, beforeItsCommit)
			testwait.Receive(t, "the change to come to its commit", g.entered)
			login, _, loginPID := startLogin(t, s, "example-session", row.from, "")
			waitsBehind(t, s, "the login", login, loginPID, changePID)
			g.open()
			if got := testwait.Receive(t, "the change", changing); got.err != nil || got.change != nil {
				t.Fatalf("the change = refused %+v, %v", got.change, got.err)
			}
			if got := testwait.Receive(t, "the login", login); got.err != nil || got.login == nil || got.login.Code != RefusedGetNewToken {
				t.Fatalf("the login on the path before the change = %+v, refused %+v, %v; want get_new_token", got.admitted, got.login, got.err)
			}
			connect(t, s, "example-session", row.to)
		})
	}
}

func TestALoginUnderWayBringsNoOlderLinkBack(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, meanwhile := range map[string]func(t *testing.T, s Store, left time.Duration, read *gate, login <-chan outcome, loginPID uint32, newLink ChangeRequest) (shown bool){
		"the-path-lapses-before-its-note": func(t *testing.T, s Store, _ time.Duration, read *gate, _ <-chan outcome, _ uint32, newLink ChangeRequest) bool {
			away(t, s, session, "34 days")
			refuseExactly(t, s, offered, newLink, RefusedNoPath)
			read.open()
			return true
		},
		"the-path-lapses-while-its-note-waits": func(t *testing.T, s Store, left time.Duration, read *gate, login <-chan outcome, loginPID uint32, newLink ChangeRequest) bool {
			away(t, s, session, fmt.Sprintf("792 hours -%d milliseconds", left.Milliseconds()))
			changing, locked, changePID := startChange(t, s, offered, newLink, afterItsTime)
			testwait.Receive(t, "the change to take its time", locked.entered)
			read.open()
			waitsBehind(t, s, "the login's note", login, loginPID, changePID)
			lapsed := func() (is, holds bool) {
				scan(t, s, &is, `select used_at <= clock_timestamp() - interval '792 hours' from session_paths where session = $1`, session)
				return is, is
			}
			tooEarly, _ := lapsed()
			testwait.UntilBeforeAnswer(t, "the path to lapse", "the change", changing, lapsed)
			locked.open()
			if got := testwait.Receive(t, "the change", changing); got.err != nil || got.change == nil || got.change.Code != RefusedNoPath {
				t.Fatalf("the request for a new link = %+v, refused %+v, %v; want no_path", got.changed, got.change, got.err)
			}
			return !tooEarly
		},
		"a-new-link-while-its-note-waits": func(t *testing.T, s Store, _ time.Duration, read *gate, login <-chan outcome, loginPID uint32, newLink ChangeRequest) bool {
			changing, made, changePID := startChange(t, s, offered, newLink, beforeItsCommit)
			testwait.Receive(t, "the change to come to its commit", made.entered)
			read.open()
			waitsBehind(t, s, "the login's note", login, loginPID, changePID)
			made.open()
			if got := testwait.Receive(t, "the change", changing); got.err != nil || got.change != nil {
				t.Fatalf("the request for a new link = refused %+v, %v; want it made", got.change, got.err)
			}
			return true
		},
	} {
		t.Run(name, func(t *testing.T) {
			for left, shown := 500*time.Millisecond, false; !shown; left *= 2 {
				s := fixture(t)
				older := connect(t, s, session, Legacy).Link
				away(t, s, session, "30 days")
				login, read, pid := startLogin(t, s, session, Legacy, afterItsFirstRead)
				testwait.Receive(t, "the login to read its path", read.entered)
				shown = meanwhile(t, s, left, read, login, pid, forANewLink(session, Legacy, older))
				got := testwait.Receive(t, "the login", login)
				if got.err != nil || got.login != nil || got.admitted.Path != Legacy || got.admitted.Link == older {
					t.Fatalf("the login = %+v, refused %+v, %v; want legacy with another link than %s", got.admitted, got.login, got.err, older)
				}
				late := change(session, 1, Legacy, Native)
				late.After = older
				requireOtherLink(t, refuseChange(t, s, offered, late, RefusedOtherPath))
				present := change(session, 2, Legacy, Native)
				present.After = got.admitted.Link
				move(t, s, offered, present)
			}
		})
	}
}

func TestAReadWaitsForALoginThatRenewsThePath(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	s := fixture(t)
	link := connect(t, s, session, Legacy).Link
	away(t, s, session, "34 days")
	got := answersAfterAPathIsUsed(t, s, session, "the read", func(mine Store) outcome {
		state, err := mine.Read(t.Context(), session)
		return outcome{state: state, err: err}
	})
	if got.err != nil || got.state.Path != string(Legacy) || got.state.Link != link {
		t.Fatalf("Read beside a login that renews the path = %+v, %v; want legacy with the link %s", got.state, got.err, link)
	}
}

func TestAChangeTakesItsTimeAfterTheLoginThatItWaitsFor(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	login, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = login.Rollback(context.Background()) }()
	if _, err := login.Exec(t.Context(), `select 1 from session_paths where session = 'example-session' for share`); err != nil {
		t.Fatal(err)
	}
	done, _, pid := startChange(t, s, offered, change("example-session", 1, Legacy, Native), "")
	waitsBehind(t, s, "the change", done, pid, login.Conn().PgConn().PID())
	var read time.Time
	if err := login.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&read); err != nil {
		t.Fatal(err)
	}
	if err := login.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	made := <-done
	if made.err != nil || made.change != nil || made.changed.Change == nil {
		t.Fatalf("Change = %+v, refused %+v, %v; want it made", made.changed, made.change, made.err)
	}
	if !made.changed.Change.At.After(read) {
		t.Errorf("the change has the time %s, and the login still read the old path at %s", made.changed.Change.At, read)
	}
}

//nolint:paralleltest // the page waits 2 seconds of wall-clock time at most for the change, which the load of the parallel tests could use up.
func TestTheChangedSessionsWaitForAChangeThatHasItsTime(t *testing.T) {
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	var since time.Time
	scan(t, s, &since, `select clock_timestamp()`)
	changing, g, changePID := startChange(t, s, offered, change("example-session", 1, Legacy, Native), afterItsTime)
	testwait.Receive(t, "the change to have its time", g.entered)
	reader, _, readerPID := oneConnection(t, s, "")
	pages := make(chan outcome, 1)
	go func() {
		page, _, err := reader.ChangedSince(t.Context(), since, "", 2)
		pages <- outcome{page: page, err: err}
	}()
	waitsBehind(t, s, "the page", pages, readerPID, changePID)
	g.open()
	changed := testwait.Receive(t, "the change", changing)
	if changed.err != nil || changed.change != nil {
		t.Fatalf("the change = refused %+v, %v", changed.change, changed.err)
	}
	got := testwait.Receive(t, "the page", pages)
	if want := []SessionChange{{Session: "example-session", Changed: changed.changed}}; got.err != nil || !reflect.DeepEqual(got.page, want) {
		t.Fatalf("the page = %+v, %v; want %+v", got.page, got.err, want)
	}
}

func TestTheChangedSessionsWaitNoLongerThanTheirLimit(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	move(t, s, offered, change("example-session", 1, Legacy, Native))
	holder, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table session_path_changes in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	page, next, err := s.ChangedSince(t.Context(), time.Time{}, "", 2)
	if err == nil || !strings.Contains(err.Error(), "lock timeout") || page != nil || next != "" {
		t.Fatalf("ChangedSince = %+v, %q, %v; want the wait's end as an error alone", page, next, err)
	}
}

func TestTheSweepLeavesAPathThatIsJustBeingUsed(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	for _, session := range []string{"example-session", "example-other"} {
		connect(t, s, session, Legacy)
		away(t, s, session, "34 days")
	}
	using, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = using.Rollback(context.Background()) }()
	if _, err := using.Exec(t.Context(), `update session_paths set used_at = clock_timestamp() where session = 'example-session'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(testwait.Context(t)); err != nil {
		t.Fatalf("a sweep while a connection renews a path: %v, want it to wait for nothing", err)
	}
	if err := using.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireLeft := func(want, when string) {
		t.Helper()
		var left string
		scan(t, s, &left, `select coalesce(string_agg(session, ' ' order by session), '') from session_paths`)
		if left != want {
			t.Fatalf("%s the paths of %q are left, want %q", when, left, want)
		}
	}
	requireLeft("example-session", "after the sweep beside a connection that renewed one of two old paths")

	away(t, s, "example-session", "34 days")
	if err := s.Sweep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requireLeft("", "after the next sweep")
}
