package sessionpath

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func asRead(t *testing.T, s Store, r ChangeRequest) ChangeRequest {
	t.Helper()
	if !Path(r.From).Known() || r.After != "" {
		return r
	}
	if r.After = read(t, s, r.Session).Link; r.After == "" {
		r.After = logindb.NewID()
	}
	return r
}

func forANewLink(session string, path Path, after string) ChangeRequest {
	return ChangeRequest{Session: session, From: FromAny, To: string(path), After: after, By: "example-operator", Operator: true}
}

func byTheTool(r ChangeRequest) ChangeRequest {
	r.By, r.Operator = "example-tool", false
	return r
}

func giveNewLink(t *testing.T, s Store, session string) string {
	t.Helper()
	before := read(t, s, session)
	got := move(t, s, offered, forANewLink(session, Path(before.Path), before.Link))
	checkLink(t, got.Link)
	if want := (Changed{Path: before.Path, Link: got.Link}); !reflect.DeepEqual(got, want) || got.Link == before.Link {
		t.Fatalf("the request for a new link = %+v, want the path %s with another link than %s alone", got, before.Path, before.Link)
	}
	if now := read(t, s, session).Link; now != got.Link {
		t.Fatalf("Read answers the link %s after the answer %s", now, got.Link)
	}
	return got.Link
}

func keptRefusals(t *testing.T, s Store) int {
	t.Helper()
	var kept int
	scan(t, s, &kept, `select count(*) from session_path_refusals`)
	return kept
}

func requireOtherLink(t *testing.T, refused ChangeRefused) {
	t.Helper()
	if refused.Before || !strings.Contains(refused.Why, `"after"`) {
		t.Fatalf("the refusal = %+v, want a first one that says that the link differs", refused)
	}
}

func TestALateRequestAfterANewLinkMovesNoSession(t *testing.T) {
	const session = "example-session"
	there, back := change(session, 1, Legacy, Native), change(session, 1, Native, Legacy)
	for _, row := range []struct {
		name    string
		made    []ChangeRequest
		late    ChangeRequest
		pathNow string
	}{
		{"a-move-there", nil, there, "legacy"},
		{"the-way-back-of-a-move-that-was-made", []ChangeRequest{there}, back, "native"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			for _, made := range row.made {
				move(t, s, offered, made)
			}
			late := asRead(t, s, row.late)
			present := giveNewLink(t, s, session)

			requireOtherLink(t, refuseChange(t, s, offered, late, RefusedOtherPath))
			late.After = present
			if again := refuseChange(t, otherProcess(t, s), offered, late, RefusedOtherPath); !again.Before {
				t.Fatalf("the same move with the present link = %+v, want it refused as before", again)
			}
			stored(t, s, session, row.pathNow)

			endTheWindow(t, s, session)
			another := late
			another.Transfer = transfer(2)
			if got := move(t, s, offered, another); got.Path != late.To {
				t.Fatalf("another move with the present link = %+v, want %s", got, late.To)
			}
		})
	}
}

func TestAMoveAndANewLinkAtOnceMeetAtTheSessionsRow(t *testing.T) {
	const session = "example-session"
	for _, row := range []struct {
		name      string
		moveFirst bool
		pathThen  string
		changes   int
	}{
		{"the-move-first", true, "native", 1},
		{"the-new-link-first", false, "legacy", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			link := connect(t, s, session, Legacy).Link
			first, second := asRead(t, s, change(session, 1, Legacy, Native)), forANewLink(session, Legacy, link)
			if !row.moveFirst {
				first, second = second, first
			}
			making, g, makingPID := startChange(t, s, offered, first, beforeItsCommit)
			testwait.Receive(t, "the first request to come to its commit", g.entered)
			late, _, latePID := startChange(t, s, offered, second, "")
			waitsBehind(t, s, "the second request", late, latePID, makingPID)
			g.open()
			made, refused := testwait.Receive(t, "the first request", making), testwait.Receive(t, "the second request", late)
			if made.err != nil || made.change != nil || made.changed.Path != row.pathThen {
				t.Fatalf("the first request = %+v, refused %+v, %v; want it made", made.changed, made.change, made.err)
			}
			if refused.err != nil || refused.change == nil || refused.change.Code != RefusedOtherPath {
				t.Fatalf("the second request = %+v, refused %+v, %v; want other_path", refused.changed, refused.change, refused.err)
			}
			want := made.changed.Link
			if row.moveFirst {
				want = made.changed.Change.Link
			}
			if got := read(t, s, session); got.Path != row.pathThen || got.Link != want || len(got.Changes) != row.changes {
				t.Fatalf("Read = %+v; want %s with the first request's link %s and %d changes", got, row.pathThen, want, row.changes)
			}
		})
	}
}

func TestALoginWaitsForANewLinkThatIsNotCommitted(t *testing.T) {
	const session = "example-session"
	for name, deleted := range map[string]bool{"a-stored-path": false, "a-path-that-only-a-change-tells": true} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			move(t, s, offered, change(session, 1, Legacy, Native))
			if deleted {
				exec(t, s, `delete from session_paths`)
			}
			giving, g, givingPID := startChange(t, s, offered, forANewLink(session, Native, read(t, s, session).Link), beforeItsCommit)
			testwait.Receive(t, "the new link to come to its commit", g.entered)
			login, _, loginPID := startLogin(t, s, session, Native, "")
			waitsBehind(t, s, "the login", login, loginPID, givingPID)
			g.open()
			given, admitted := testwait.Receive(t, "the new link", giving), testwait.Receive(t, "the login", login)
			if given.err != nil || given.change != nil {
				t.Fatalf("the new link = refused %+v, %v", given.change, given.err)
			}
			if want := (Admission{Path: Native, Link: given.changed.Link}); admitted.err != nil || admitted.login != nil || admitted.admitted != want {
				t.Fatalf("the login = %+v, refused %+v, %v; want %+v", admitted.admitted, admitted.login, admitted.err, want)
			}
		})
	}
}

func TestARepeatAfterANewLinkGetsItsChangeWithItsOwnLink(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	request := asRead(t, s, change(session, 1, Legacy, Native))
	first := move(t, s, offered, request)
	present := giveNewLink(t, s, session)

	rows := everyRow(t, s)
	got := move(t, s, offered, request)
	if !reflect.DeepEqual(got, first) || got.Change.Link == present || got.Link != "" {
		t.Fatalf("the change sent again = %+v, %+v; want %+v, %+v and no word of the present link %s", got, got.Change, first, first.Change, present)
	}
	if everyRow(t, s) != rows {
		t.Fatal("the change sent again changed the store")
	}
}

func TestAMoveWhoseRecordWasLostGoesBackByTheNewLink(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	request := asRead(t, s, change(session, 1, Legacy, Native))
	move(t, s, offered, request)
	present := giveNewLink(t, s, session)
	for _, ended := range []bool{false, true} {
		if ended {
			endTheWindow(t, s, session)
		}
		if again := move(t, s, offered, request); again.FromPathEnded != ended {
			t.Fatalf("the change sent again = %+v, want its path before ended = %t", again, ended)
		}
	}
	back := change(session, 1, Native, Legacy)
	back.After = present
	if got := move(t, s, offered, back); got.Path != "legacy" || got.Change.Place != 2 {
		t.Fatalf("the way back with the new link = %+v, %+v; want legacy by the second change", got, got.Change)
	}
}

func TestTheWayBackOfASessionWithoutARowNamesTheLinkOfItsChange(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	made := move(t, s, offered, change(session, 1, Legacy, Native))
	exec(t, s, `delete from session_paths`)
	back := change(session, 1, Native, Legacy)
	back.After = made.Change.Link

	refuseChange(t, s, offered, back, RefusedProgramTooOld)
	if kept := keptRefusals(t, s); kept != 0 {
		t.Fatalf("%d refusals are kept, want none", kept)
	}
	connect(t, s, session, Native)
	if got := move(t, s, offered, back); got.Path != "legacy" {
		t.Fatalf("the same way back once the program said what it can run = %+v, want legacy", got)
	}
}

func TestTheFirstRequestOfAMoveThatARestoreLostIsLate(t *testing.T) {
	const session = "example-session"
	tables := []string{"session_paths", "session_path_changes", "session_path_refusals"}
	s := fixture(t)
	connect(t, s, session, Legacy)
	first := asRead(t, s, change(session, 1, Legacy, Native))
	for _, table := range tables {
		exec(t, s, `create table backup_of_`+table+` as table `+table)
	}
	move(t, s, offered, first)
	move(t, s, offered, change(session, 1, Native, Legacy))
	for _, table := range tables {
		exec(t, s, `truncate `+table)
		exec(t, s, `insert into `+table+` table backup_of_`+table)
	}
	move(t, s, restoring, restore(session, 1, 2, Legacy))

	requireOtherLink(t, refuseChange(t, s, offered, first, RefusedOtherPath))
	stored(t, s, session, "legacy")
}

func TestTheCleanUpKeepsTheNewLinkOfASessionThatIsLongAway(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	move(t, s, offered, change(session, 1, Legacy, Native))
	late := asRead(t, s, change(session, 1, Native, Legacy))
	giveNewLink(t, s, session)
	away(t, s, session, "40 days")
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	requireOtherLink(t, refuseChange(t, s, offered, late, RefusedOtherPath))
}

func TestANewLinkWhoseAnswerWasLostIsAskedForWithTheLinkThatStandsNow(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	request := forANewLink(session, Legacy, connect(t, s, session, Legacy).Link)
	move(t, s, offered, request)

	requireOtherLink(t, refuseChange(t, s, offered, request, RefusedOtherPath))
	giveNewLink(t, s, session)
	requireOtherLink(t, refuseChange(t, s, offered, request, RefusedOtherPath))
	if kept := keptRefusals(t, s); kept != 0 {
		t.Fatalf("%d refusals are kept of requests that name no move, want none", kept)
	}
}

func TestALateRequestForANewLinkLeavesTheLink(t *testing.T) {
	const session = "example-session"
	there, back := change(session, 1, Legacy, Native), change(session, 1, Native, Legacy)
	for _, row := range []struct {
		name  string
		since func(*testing.T, Store)
		why   string
	}{
		{"after-another-new-link", func(t *testing.T, s Store) { giveNewLink(t, s, session) }, `"after"`},
		{"after-a-move", func(t *testing.T, s Store) { move(t, s, offered, there) }, `"to"`},
		{"after-a-move-there-and-back", func(t *testing.T, s Store) {
			move(t, s, offered, there)
			move(t, s, offered, back)
		}, `"after"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			late := forANewLink(session, Legacy, connect(t, s, session, Legacy).Link)
			row.since(t, s)
			if got := refuseChange(t, s, offered, late, RefusedOtherPath); !strings.Contains(got.Why, row.why) {
				t.Fatalf("the refusal says %q, want a word of %s", got.Why, row.why)
			}
			if kept := keptRefusals(t, s); kept != 0 {
				t.Fatalf("%d refusals are kept of a request that names no move, want none", kept)
			}
		})
	}
	t.Run("with-the-present-link-and-another-path", func(t *testing.T) {
		s := fixture(t)
		wrong := forANewLink(session, Native, connect(t, s, session, Legacy).Link)
		if got := refuseChange(t, s, offered, wrong, RefusedOtherPath); !strings.Contains(got.Why, `"to"`) {
			t.Fatalf("the refusal says %q, want that the path differs", got.Why)
		}
	})
}

func TestANewLinkChangesNothingButTheLink(t *testing.T) {
	const session = "example-session"
	rowWithoutItsLink := func(t *testing.T, s Store) string {
		t.Helper()
		var row string
		scan(t, s, &row, `select coalesce((select (to_jsonb(p) - 'link')::text from session_paths p), '')`)
		return row
	}
	moved := func(t *testing.T, s Store) { move(t, s, offered, change(session, 1, Legacy, Native)) }
	for _, row := range []struct {
		name    string
		since   func(*testing.T, Store)
		path    Path
		deleted bool
	}{
		{"never-moved", func(*testing.T, Store) {}, Legacy, false},
		{"on-native-after-a-move", moved, Native, false},
		{"on-native-without-a-row", moved, Native, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			row.since(t, s)
			exec(t, s, `update session_paths set actor = true, used_at = used_at - interval '3 days', set_at = set_at - interval '4 days'`)
			want := rowWithoutItsLink(t, s)
			if row.deleted {
				scan(t, s, &want, `select jsonb_build_object('session', c.session, 'path', c.to_path, 'set_at', c.at, 'used_at', c.at,
					'holder', null, 'programs', null, 'actor', false)::text from session_path_changes c`)
				exec(t, s, `delete from session_paths`)
			}
			before := read(t, s, session)
			present := giveNewLink(t, s, session)
			if got := rowWithoutItsLink(t, s); got != want {
				t.Errorf("the row is %s beside its link, want %s", got, want)
			}
			before.Link = present
			if got := read(t, s, session); !reflect.DeepEqual(got, before) {
				t.Errorf("Read = %+v, want %+v", got, before)
			}
			if got := connect(t, s, session, row.path); got != (Admission{Path: row.path, Link: present}) {
				t.Errorf("the token from before the new link is admitted with %+v, want %s and the new link", got, row.path)
			}
		})
	}
}

func TestARequestThatMayNotBeMadeLeavesTheLink(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	link := connect(t, s, session, Legacy).Link
	for _, row := range []struct {
		name    string
		rules   Rules
		request ChangeRequest
		want    string
	}{
		{"a-new-link-by-the-tool-for-the-other-path", offered, byTheTool(forANewLink(session, Native, link)), RefusedOtherPath},
		{"a-new-link-by-the-tool-after-another-link", offered, byTheTool(forANewLink(session, Legacy, logindb.NewID())), RefusedOtherPath},
		{"the-other-path-by-the-tool-without-an-after", offered, byTheTool(forANewLink(session, Native, "")), RefusedNotOperator},
		{"a-move-without-an-after", offered, change(session, 1, Legacy, Native), RefusedInvalid},
		{"a-move-of-a-session-without-a-path", offered, asRead(t, s, change("example-unknown", 2, Legacy, Native)), RefusedNoPath},
		{"a-new-link-for-a-session-without-a-path", offered, forANewLink("example-unknown", Legacy, link), RefusedNoPath},
		{"a-new-link-during-a-restore", restoring, forANewLink(session, Legacy, link), RefusedInvalid},
		{"a-new-link-by-the-tool-during-a-restore", restoring, byTheTool(forANewLink(session, Legacy, link)), RefusedInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			refuseExactly(t, s, row.rules, row.request, row.want)
			if got := read(t, s, session); got.Path != "legacy" || got.Link != link {
				t.Fatalf("Read = %+v, want legacy with the link %s", got, link)
			}
		})
	}
}

func TestTheMoveToolGivesThePresentPathANewLinkAndNothingElse(t *testing.T) {
	const session = "example-session"
	for _, path := range both {
		t.Run(string(path), func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			if path == Native {
				move(t, s, offered, byTheTool(change(session, 1, Legacy, Native)))
			}
			want := read(t, s, session)
			got := move(t, s, offered, byTheTool(forANewLink(session, path, want.Link)))
			checkLink(t, got.Link)
			if !reflect.DeepEqual(got, Changed{Path: string(path), Link: got.Link}) || got.Link == want.Link {
				t.Fatalf("the tool's request for a new link = %+v, want the path %s with another link than %s alone", got, path, want.Link)
			}
			want.Link = got.Link
			if now := read(t, s, session); !reflect.DeepEqual(now, want) {
				t.Fatalf("Read = %+v, want %+v", now, want)
			}
		})
	}
}

func TestAPathThatThisReleaseDoesNotKnowGetsNoNewLink(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	link := connect(t, s, session, Legacy).Link
	exec(t, s, `update session_paths set path = 'example-later'`)
	rows := everyRow(t, s)
	for _, path := range both {
		changed, refused, err := s.Change(t.Context(), offered, forANewLink(session, path, link))
		if !errors.Is(err, ErrUnknownPath) || everyRow(t, s) != rows {
			t.Errorf("a new link for the path %s = %+v, refused %+v, %v; want %v and nothing stored", path, changed, refused, err, ErrUnknownPath)
		}
	}
}

func TestTheLinkOfALapsedRowMovesNoSession(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	lapsed := connect(t, s, session, Legacy).Link
	away(t, s, session, "34 days")
	refuseExactly(t, s, offered, forANewLink(session, Legacy, lapsed), RefusedNoPath)
	present := connect(t, s, session, Legacy).Link
	late := change(session, 1, Legacy, Native)
	late.After = lapsed
	requireOtherLink(t, refuseChange(t, s, offered, late, RefusedOtherPath))
	if got := read(t, s, session); got.Path != "legacy" || got.Link != present {
		t.Fatalf("Read = %+v, want legacy with the link %s", got, present)
	}
}

func TestAnotherLinkIsJudgedBeforeAnOpenMove(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	move(t, s, offered, change(session, 1, Legacy, Native))
	late := change(session, 2, Native, Legacy)
	late.After = logindb.NewID()
	requireOtherLink(t, refuseChange(t, s, offered, late, RefusedOtherPath))
}
