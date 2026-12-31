package sessionpath

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

func otherProcess(t *testing.T, s Store) Store {
	t.Helper()
	pool, err := testpool.NewPool(t.Context(), s.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return Store{Pool: pool, Schema: s.Schema}
}

func TestARefusalThatEndsAMoveIsKept(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	there := change(session, 1, Legacy, Native)
	onLegacy := func(t *testing.T, s Store) { connect(t, s, session, Legacy) }
	speaks := func(programs ...Path) func(*testing.T, Store) {
		return func(t *testing.T, s Store) {
			tell(t, s, offered, TokenRequest{Session: session, Holder: owner, Programs: programs})
		}
	}
	for _, row := range []struct {
		name    string
		before  []func(*testing.T, Store)
		rules   Rules
		want    string
		cure    func(*testing.T, Store)
		pathNow string
	}{
		{"no-path", nil, offered, RefusedNoPath, onLegacy, "legacy"},
		{"other-path", []func(*testing.T, Store){func(t *testing.T, s Store) { connect(t, s, session, Native) }}, offered, RefusedOtherPath,
			func(t *testing.T, s Store) {
				move(t, s, offered, change(session, 2, Native, Legacy))
				endTheWindow(t, s, session)
			}, "legacy"},
		{"program-too-old", []func(*testing.T, Store){onLegacy, speaks(Legacy)}, offered, RefusedProgramTooOld, speaks(both...), "legacy"},
		{"not-offered", []func(*testing.T, Store){onLegacy}, Rules{}, RefusedNotOffered, func(*testing.T, Store) {}, "legacy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			for _, before := range row.before {
				before(t, s)
			}
			if first := refuseChange(t, s, row.rules, there, row.want); first.Before {
				t.Fatal("the first refusal says that the move was refused before")
			}
			row.cure(t, s)
			again := refuseChange(t, otherProcess(t, s), offered, there, row.want)
			if !again.Before || again.Path != row.pathNow {
				t.Fatalf("the same request again = %+v, want it refused as before with the path %s", again, row.pathNow)
			}
			stored(t, s, session, row.pathNow)
			if got := move(t, s, offered, change(session, 9, Legacy, Native)); got.Path != "native" {
				t.Fatalf("the move with an id of its own = %+v, want native", got)
			}
			refuseChange(t, s, offered, there, row.want)
		})
	}
}

func TestARefusalThatCanEndIsNotKept(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	there, back := change(session, 1, Legacy, Native), change(session, 1, Native, Legacy)
	nobody := there
	nobody.By = ""
	for _, row := range []struct {
		name    string
		before  func(*testing.T, Store)
		request ChangeRequest
		want    string
		cure    func(*testing.T, Store)
		again   ChangeRequest
	}{
		{"change-open", func(t *testing.T, s Store) { move(t, s, offered, change(session, 2, Legacy, Native)) }, back, RefusedChangeOpen,
			func(t *testing.T, s Store) { endTheWindow(t, s, session) }, back},
		{"not-operator", nil, nobody, RefusedNotOperator, nil, there},
		{"program-too-old-on-the-way-back", func(t *testing.T, s Store) {
			move(t, s, offered, there)
			exec(t, s, `update session_paths set programs = array['native']`)
		}, back, RefusedProgramTooOld, func(t *testing.T, s Store) { connect(t, s, session, Native) }, back},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			if row.before != nil {
				row.before(t, s)
			}
			refuseChange(t, s, offered, row.request, row.want)
			if row.cure != nil {
				row.cure(t, s)
			}
			if got := move(t, otherProcess(t, s), offered, row.again); got.Path != row.again.To {
				t.Fatalf("the same request again = %+v, want %s", got, row.again.To)
			}
		})
	}
}

func TestARefusedWayBackOfAMoveThatNeverChangedThePathEndsBothDirections(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	there, back := change(session, 1, Legacy, Native), change(session, 1, Native, Legacy)
	s := fixture(t)
	connect(t, s, session, Native)
	move(t, s, offered, change(session, 2, Native, Legacy))
	refuseChange(t, s, offered, there, RefusedChangeOpen)
	refuseChange(t, s, offered, back, RefusedOtherPath)
	endTheWindow(t, s, session)

	if late := refuseChange(t, otherProcess(t, s), offered, there, RefusedOtherPath); !late.Before {
		t.Fatalf("the late request = %+v, want it refused as before", late)
	}
	stored(t, s, session, "legacy")
}

func TestAKeptRefusalHidesNoChangeThatTheMoveMade(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	there, back := change(session, 1, Legacy, Native), change(session, 1, Native, Legacy)
	s := fixture(t)
	connect(t, s, session, Legacy)
	move(t, s, offered, there)
	endTheWindow(t, s, session)
	move(t, s, offered, change(session, 2, Native, Legacy))
	refuseChange(t, s, offered, back, RefusedOtherPath)

	if got := move(t, s, offered, there); got.Change.Place != 1 {
		t.Fatalf("the move's first request again = %+v, want the change that it made", got)
	}

	endTheWindow(t, s, session)
	move(t, s, offered, change(session, 3, Legacy, Native))
	endTheWindow(t, s, session)
	if late := refuseChange(t, otherProcess(t, s), offered, back, RefusedOtherPath); !late.Before {
		t.Fatalf("the refused way back after another move to native = %+v, want it refused as before", late)
	}
	stored(t, s, session, "native")
}

func TestARefusalOfOneSessionEndsNoMoveOfAnother(t *testing.T) {
	t.Parallel()
	const session, other = "example-session", "example-other"
	s := fixture(t)
	connect(t, s, session, Legacy)
	move(t, s, offered, change(session, 1, Legacy, Native))
	refuseChange(t, s, offered, change(other, 1, Native, Legacy), RefusedNoPath)

	if got := move(t, s, offered, change(session, 1, Native, Legacy)); got.Path != "legacy" {
		t.Fatalf("the way back = %+v, want legacy", got)
	}
}

func TestARestoreAsksForNoKeptRefusal(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	refuseChange(t, s, Rules{}, change(session, 1, Legacy, Native), RefusedNotOffered)
	if got := move(t, s, restoring, restore(session, 1, 4, Native)); got.Path != "native" || got.Change.Place != 4 {
		t.Fatalf("the operator's request with the refused id = %+v, want native at the place 4", got)
	}
}

func TestDuringARestoreAMoveIsNeitherMadeNorRefused(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	there, back := change(session, 2, Legacy, Native), change(session, 1, Native, Legacy)
	step := ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true}
	tool := func(r ChangeRequest) ChangeRequest {
		r.By, r.Operator = "example-tool", false
		return r
	}
	for _, row := range []struct {
		name     string
		path     Path
		request  ChangeRequest
		pathThen string
	}{
		{"the-tools-new-move", Legacy, tool(there), "native"},
		{"the-tools-way-back", Native, tool(back), "legacy"},
		{"the-tools-repeat", Native, tool(change(session, 1, Legacy, Native)), "native"},
		{"the-operators-new-move", Legacy, there, "native"},
		{"the-tools-step", "", tool(step), "legacy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			switch row.path {
			case Legacy:
				connect(t, s, session, Legacy)
			case Native:
				connect(t, s, session, Legacy)
				move(t, s, offered, change(session, 1, Legacy, Native))
			}
			held := refuseChange(t, s, restoring, row.request, RefusedTryAgain)
			if held.Path != "" || held.Change != nil {
				t.Fatalf("the refusal tells %+v, want no state", held)
			}
			if got := move(t, s, offered, row.request); got.Path != row.pathThen {
				t.Fatalf("the same request after the restore = %+v, want %s", got, row.pathThen)
			}
		})
	}
	t.Run("the-operators-step", func(t *testing.T) {
		s := fixture(t)
		if got := move(t, s, restoring, step); got.Path != "legacy" {
			t.Fatalf("the operator's step in the restore = %+v, want legacy", got)
		}
	})
	t.Run("the-tools-request-from-any-path", func(t *testing.T) {
		s := fixture(t)
		connect(t, s, session, Legacy)
		refuseChange(t, s, restoring, tool(restore(session, 3, 3, Native)), RefusedTryAgain)
	})
}

func TestTheSameRequestInTwoProcessesAtOnceGetsOneAnswer(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	request := change(session, 1, Legacy, Native)
	for _, row := range []struct {
		name          string
		first, second Rules
		refused       string
		path          string
	}{
		{"the-one-that-offers-first", offered, Rules{}, "", "native"},
		{"the-one-that-does-not-offer-first", Rules{}, offered, RefusedNotOffered, "legacy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			request := asRead(t, s, request)
			first, g, firstPID := startChange(t, s, row.first, request, beforeItsCommit)
			testwait.Receive(t, "the first request to come to its commit", g.entered)
			second, _, secondPID := startChange(t, s, row.second, request, "")
			waitsBehind(t, s, "the second request", second, secondPID, firstPID)
			g.open()
			for name, done := range map[string]<-chan outcome{"first": first, "second": second} {
				got := testwait.Receive(t, "the "+name+" request", done)
				code := ""
				if got.change != nil {
					code = got.change.Code
				}
				if got.err != nil || code != row.refused || code == "" && got.changed.Path != row.path {
					t.Errorf("the %s request = %+v, refused %+v, %v; want refused %q and the path %s", name, got.changed, got.change, got.err, row.refused, row.path)
				}
			}
			stored(t, s, session, row.path)
		})
	}
}
