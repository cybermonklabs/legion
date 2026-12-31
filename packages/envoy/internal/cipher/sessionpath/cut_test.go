package sessionpath

import (
	"testing"
	"time"
)

func cutRows(t *testing.T, s Store) string {
	t.Helper()
	var rows string
	scan(t, s, &rows, `select coalesce(string_agg(concat_ws(' ', number, kind, record), ', ' order by number), '') from nats_cuts`)
	return rows
}

func TestAChangedPathLeavesTheOldOneToTheCut(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	s := fixture(t)
	first := connect(t, s, session, Legacy)
	if rows := cutRows(t, s); rows != "" {
		t.Fatalf("a first path left the rows %q, want none", rows)
	}
	there := move(t, s, offered, change(session, 1, Legacy, Native))
	want := "1 path " + first.Link
	if rows := cutRows(t, s); rows != want {
		t.Fatalf("the change left the rows %q, want %q", rows, want)
	}
	move(t, s, offered, change(session, 1, Legacy, Native))
	refuseChange(t, s, offered, change(session, 2, Native, Legacy), RefusedChangeOpen)
	if rows := cutRows(t, s); rows != want {
		t.Fatalf("after a repeat and a refusal the rows are %q, want %q", rows, want)
	}
	move(t, s, offered, change(session, 1, Native, Legacy))
	want += ", 2 path " + there.Change.Link
	if rows := cutRows(t, s); rows != want {
		t.Fatalf("after the way back the rows are %q, want %q", rows, want)
	}
	var numbers string
	scan(t, s, &numbers, `select string_agg(place || ':' || cut_number, ' ' order by place) from session_path_changes`)
	if numbers != "1:1 2:2" {
		t.Fatalf("the changes name the rows %q, want each its own", numbers)
	}
}

func TestAPathByWhichNobodyIsConnectedLeavesNoRow(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	step := ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true}
	lapsed := func(t *testing.T, s Store) {
		connect(t, s, session, Legacy)
		away(t, s, session, "34 days")
	}
	for name, row := range map[string]struct {
		before func(*testing.T, Store)
		act    func(*testing.T, Store)
	}{
		"a-restore-without-a-stored-path":         {nil, func(t *testing.T, s Store) { move(t, s, restoring, restore(session, 1, 1, Native)) }},
		"a-restore-over-a-path-that-lapsed":       {lapsed, func(t *testing.T, s Store) { move(t, s, restoring, restore(session, 1, 1, Native)) }},
		"the-operators-step-over-one-that-lapsed": {lapsed, func(t *testing.T, s Store) { move(t, s, offered, step) }},
		"a-first-connection-over-one-that-lapsed": {lapsed, func(t *testing.T, s Store) { connect(t, s, session, Native) }},
		"a-restore-to-the-path-that-stands":       {func(t *testing.T, s Store) { connect(t, s, session, Native) }, func(t *testing.T, s Store) { move(t, s, restoring, restore(session, 0, 0, Native)) }},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			if row.before != nil {
				row.before(t, s)
			}
			row.act(t, s)
			if rows := cutRows(t, s); rows != "" {
				t.Fatalf("the rows are %q, want none", rows)
			}
		})
	}
}

func TestEachWayToReplaceAPathLeavesItsRow(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, act := range map[string]func(t *testing.T, s Store){
		"a-restore-as-a-moves-change": func(t *testing.T, s Store) { move(t, s, restoring, restore(session, 1, 1, Native)) },
		"a-restore-without-a-move":    func(t *testing.T, s Store) { move(t, s, restoring, restore(session, 0, 0, Native)) },
		"a-restore-over-an-unknown-word": func(t *testing.T, s Store) {
			exec(t, s, `update session_paths set path = 'example-later'`)
			move(t, s, restoring, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			old := connect(t, s, session, Legacy)
			act(t, s)
			if rows, want := cutRows(t, s), "1 path "+old.Link; rows != want {
				t.Fatalf("the rows are %q, want %q", rows, want)
			}
		})
	}
}

func TestThePathBeforeHasEndedOnceItsConnectionsAreCut(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for _, row := range []struct {
		name, finish string
		ended        bool
	}{
		{"open", `select`, false},
		{"found", `update nats_cuts set found_at = clock_timestamp()`, false},
		{"another-row-is-cut", `insert into nats_cuts (kind, record, cause, finished_at) values ('path', 'other', 'a test', clock_timestamp())`, false},
		{"cut", `update nats_cuts set finished_at = clock_timestamp()`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			request := change(session, 1, Legacy, Native)
			made := move(t, s, offered, request)
			exec(t, s, row.finish)
			page, _, err := s.ChangedSince(t.Context(), time.Time{}, "", 1)
			if err != nil || len(page) != 1 {
				t.Fatalf("ChangedSince = %+v, %v; want the one session", page, err)
			}
			again := move(t, s, offered, request)
			for asked, got := range map[string]bool{
				"the same change again": again.FromPathEnded, "the session": read(t, s, session).Changes[0].FromPathEnded, "the changed sessions": page[0].FromPathEnded,
			} {
				if got != row.ended {
					t.Errorf("%s: the path before has ended = %t, want %t", asked, got, row.ended)
				}
			}
			if !again.Change.FromPathEnds.Equal(made.Change.FromPathEnds) {
				t.Errorf("from_path_ends moved from %s to %s", made.Change.FromPathEnds, again.Change.FromPathEnds)
			}
			next := change(session, 2, Native, Legacy)
			if !row.ended {
				refuseChange(t, s, offered, next, RefusedChangeOpen)
				return
			}
			move(t, s, offered, next)
			exec(t, s, `delete from nats_cuts`)
			endTheWindow(t, s, session)
			if got := move(t, s, offered, request); !got.FromPathEnded {
				t.Error("once the swept row is gone, the end by its time counts no more")
			}
		})
	}
}

// A connection from before a new link carries the old one. So each link that is replaced has its connections
// cut, and a move has ended the path before only once those by every link of the session are gone.
func TestANewLinkLeavesTheOldOneToTheCutAndAMoveWaitsForBoth(t *testing.T) {
	t.Parallel()
	const session, other = "example-session", "another-session"
	s := fixture(t)
	others := connect(t, s, other, Legacy).Link
	giveNewLink(t, s, other)
	first := connect(t, s, session, Legacy).Link
	second := giveNewLink(t, s, session)
	want := "1 path " + others + ", 2 path " + first
	if rows := cutRows(t, s); rows != want {
		t.Fatalf("the new links left the rows %q, want %q", rows, want)
	}
	request := asRead(t, s, change(session, 1, Legacy, Native))
	if made := move(t, s, offered, request); made.FromPathEnded {
		t.Fatal("the path before has ended right after the change")
	}
	want += ", 3 path " + second
	if rows := cutRows(t, s); rows != want {
		t.Fatalf("the change left the rows %q, want %q", rows, want)
	}
	for _, step := range []struct {
		finished int
		ended    bool
	}{{3, false}, {2, true}} {
		exec(t, s, `update nats_cuts set finished_at = clock_timestamp() where number = $1`, step.finished)
		if got := move(t, s, offered, request); got.FromPathEnded != step.ended {
			t.Errorf("once row %d is finished too, the path before has ended = %t, want %t", step.finished, got.FromPathEnded, step.ended)
		}
	}
}

func TestARowThatStaysOpenHoldsNoSignInAndNoMoveLongerThanTheLoginsLast(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	request := change(session, 1, Legacy, Native)
	if made := move(t, s, offered, request); made.FromPathEnded {
		t.Fatal("the path before has ended right after the change")
	}
	exec(t, s, `update nats_cuts set found_at = clock_timestamp()`)
	connect(t, s, session, Native)
	endTheWindow(t, s, session)
	if again := move(t, s, offered, request); !again.FromPathEnded {
		t.Error("the path before has not ended though each login by it is over, since its row is open")
	}
	move(t, s, offered, change(session, 2, Native, Legacy))
	var open int
	scan(t, s, &open, `select count(*) from nats_cuts where finished_at is null`)
	if open != 2 {
		t.Errorf("%d rows are open, want the first one still and the second one", open)
	}
}
