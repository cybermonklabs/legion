package sessionpath

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var restoring = Rules{Offer: Restoring}

func transfer(id int) string { return fmt.Sprintf("%032x", id) }

func change(session string, id int, from, to Path) ChangeRequest {
	return ChangeRequest{Session: session, Transfer: transfer(id), From: string(from), To: string(to), By: "example-operator", Operator: true}
}

func restore(session string, id int, place int64, to Path) ChangeRequest {
	r := ChangeRequest{Session: session, From: FromAny, To: string(to), Place: place, By: "example-operator", Operator: true}
	if id != 0 {
		r.Transfer = transfer(id)
	}
	return r
}

func move(t *testing.T, s Store, rules Rules, r ChangeRequest) Changed {
	t.Helper()
	r = asRead(t, s, r)
	changed, refused, err := s.Change(t.Context(), rules, r)
	if err != nil || refused != nil {
		t.Fatalf("Change(%+v) = refused %+v, %v; want it made", r, refused, err)
	}
	if changed.Change != nil {
		checkLink(t, changed.Change.Link)
	}
	return changed
}

func refuseChange(t *testing.T, s Store, rules Rules, r ChangeRequest, want string) ChangeRefused {
	t.Helper()
	return refuseExactly(t, s, rules, asRead(t, s, r), want)
}

func refuseExactly(t *testing.T, s Store, rules Rules, r ChangeRequest, want string) ChangeRefused {
	t.Helper()
	before, rows := read(t, s, r.Session), everyRow(t, s)
	changed, refused, err := s.Change(t.Context(), rules, r)
	if err != nil || refused == nil || refused.Code != want {
		t.Fatalf("Change(%+v) = %+v, refused %+v, %v; want it refused with %s", r, changed, refused, err, want)
	}
	if after := read(t, s, r.Session); !reflect.DeepEqual(after, before) || everyRow(t, s) != rows {
		t.Fatalf("a refusal changed the store from %+v, %s to %+v, %s", before, rows, after, everyRow(t, s))
	}
	return *refused
}

func everyRow(t *testing.T, s Store) string {
	t.Helper()
	var rows string
	scan(t, s, &rows, `select concat_ws(' ', (select string_agg(p::text, ' ' order by session) from session_paths p),
		(select string_agg(c::text, ' ' order by session, place) from session_path_changes c))`)
	return rows
}

func endTheWindow(t *testing.T, s Store, session string) {
	t.Helper()
	exec(t, s, `update session_path_changes set at = at - interval '1 hour', from_path_ends = from_path_ends - interval '1 hour' where session = $1`, session)
}

func TestAChangeNamesWhenThePathBeforeItEnds(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	first := connect(t, s, "example-session", Legacy)
	var before, after time.Time
	scan(t, s, &before, `select clock_timestamp()`)
	got := move(t, s, offered, change("example-session", 1, Legacy, Native))
	scan(t, s, &after, `select clock_timestamp()`)
	c := got.Change
	if got.Path != "native" || got.FromPathEnded || c == nil || c.Place != 1 || c.Transfer != transfer(1) || c.From != Legacy || c.To != Native {
		t.Fatalf("Change = %+v, %+v; want the session's first change, from legacy to native", got, c)
	}
	if c.At.Before(before) || c.At.After(after) {
		t.Fatalf("the change is at %s, want a time from %s to %s", c.At, before, after)
	}
	if span := c.FromPathEnds.Sub(c.At); span != 12*time.Minute {
		t.Fatalf("the path before the change ends %s after it, want 12 minutes", span)
	}
	if now := connect(t, s, "example-session", Native); now.Link != c.Link || now.Link == first.Link {
		t.Fatalf("the path's id is %s, want the change's %s and not the one before, %s", now.Link, c.Link, first.Link)
	}
	var by string
	scan(t, s, &by, `select changed_by from session_path_changes`)
	if by != "example-operator" {
		t.Fatalf("the change names the account %q", by)
	}
	if got := read(t, s, "example-session"); !reflect.DeepEqual(got, State{Path: "native", Link: c.Link, Programs: both, Changes: []RecordedChange{{Change: *c}}}) {
		t.Fatalf("Read = %+v", got)
	}
	if got := read(t, s, "example-unknown"); !reflect.DeepEqual(got, State{Path: StoredNone}) {
		t.Fatalf("Read of an unknown session = %+v", got)
	}
	endTheWindow(t, s, "example-session")
	if got := move(t, s, offered, change("example-session", 1, Legacy, Native)); !got.FromPathEnded {
		t.Fatalf("an hour later the same request = %+v, want the path before ended", got)
	}
}

func TestTheDatabasesClockSaysWhetherThePathBeforeHasEnded(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, year := range map[string]int{"behind": 2000, "ahead": 2200} {
		t.Run("a-process-far-"+name, func(t *testing.T) {
			database := fixture(t)
			connect(t, database, session, Legacy)
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(time.Date(year, time.February, 1, 0, 0, 0, 0, time.UTC)))
				s := otherProcess(t, database)
				request := change(session, 1, Legacy, Native)
				for _, ended := range []bool{false, true} {
					if ended {
						endTheWindow(t, s, session)
					}
					made := move(t, s, offered, request)
					page, _, err := s.ChangedSince(t.Context(), time.Time{}, "", 1)
					if err != nil || len(page) != 1 {
						t.Fatalf("ChangedSince = %+v, %v; want the one session", page, err)
					}
					for asked, got := range map[string]bool{
						"the change": made.FromPathEnded, "the same change again": move(t, s, offered, request).FromPathEnded,
						"the session": read(t, s, session).Changes[0].FromPathEnded, "the changed sessions": page[0].FromPathEnded,
					} {
						if got != ended {
							t.Errorf("%s: the path before has ended = %t, want %t as by the database's clock", asked, got, ended)
						}
					}
				}
			})
		})
	}
}

func TestTheLinkerSetsTheSpanOfATestBuild(t *testing.T) {
	t.Parallel()
	if got := spanAfterAChange("3s"); got != 3*time.Second {
		t.Fatalf("a build's 3s is %s", got)
	}
	for _, build := range []string{"0s", "-1s", "example"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("the span %q was taken", build)
				}
			}()
			spanAfterAChange(build)
		}()
	}
}

func TestTheSameRequestAgainGetsTheFirstChange(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	request := asRead(t, s, change("example-session", 1, Legacy, Native))
	first := move(t, s, offered, request)
	again := func(t *testing.T, rules Rules, path string) {
		t.Helper()
		want := first
		want.Path = path
		rows := everyRow(t, s)
		if got := move(t, s, rules, request); !reflect.DeepEqual(got, want) {
			t.Fatalf("the first request again = %+v, %+v; want %+v, %+v", got, got.Change, want, want.Change)
		}
		if everyRow(t, s) != rows {
			t.Fatal("the first request again changed the store")
		}
	}
	t.Run("at-once", func(t *testing.T) { again(t, offered, "native") })
	t.Run("no-longer-offered", func(t *testing.T) { again(t, Rules{}, "native") })
	move(t, s, offered, change("example-session", 1, Native, Legacy))
	t.Run("after-the-way-back", func(t *testing.T) { again(t, offered, "legacy") })
	t.Run("after-the-way-back-and-no-longer-offered", func(t *testing.T) { again(t, Rules{}, "legacy") })
	t.Run("while-another-move-is-open", func(t *testing.T) {
		endTheWindow(t, s, "example-session")
		first.Change.At = first.Change.At.Add(-time.Hour)
		first.Change.FromPathEnds = first.Change.FromPathEnds.Add(-time.Hour)
		first.FromPathEnded = true
		move(t, s, offered, change("example-session", 2, Legacy, Native))
		move(t, s, offered, change("example-session", 2, Native, Legacy))
		again(t, offered, "legacy")
	})
	t.Run("after-the-row-lapsed", func(t *testing.T) {
		away(t, s, "example-session", "34 days")
		again(t, Rules{}, StoredNone)
	})
}

func TestTheWayBackAndItsUndoNeedNoOffer(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	move(t, s, offered, change("example-session", 1, Legacy, Native))
	endTheWindow(t, s, "example-session")
	for i, r := range []ChangeRequest{change("example-session", 2, Native, Legacy), change("example-session", 2, Legacy, Native)} {
		last := read(t, s, "example-session").Changes[i]
		got := move(t, s, Rules{}, r)
		if got.Path != r.To || got.Change.Place != int64(i+2) || got.Change.Link == last.Link {
			t.Fatalf("Change(%+v) = %+v, %+v; want change %d with an id of its own", r, got, got.Change, i+2)
		}
		stored(t, s, "example-session", r.To)
	}
	endTheWindow(t, s, "example-session")
	move(t, s, Rules{}, change("example-session", 3, Native, Legacy))
	endTheWindow(t, s, "example-session")
	refuseChange(t, s, Rules{}, change("example-session", 4, Legacy, Native), RefusedNotOffered)
}

func TestAnUndoIsRefusedForEveryOtherReason(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Native)
	move(t, s, Rules{}, change("example-session", 1, Native, Legacy))
	undo := change("example-session", 1, Legacy, Native)
	exec(t, s, `update session_paths set programs = array['legacy']`)
	refuseChange(t, s, Rules{}, undo, RefusedProgramTooOld)
	connect(t, s, "example-elsewhere", Native)
	exec(t, s, `update session_path_changes set session = 'example-elsewhere'`)
	refuseChange(t, s, Rules{}, undo, RefusedTransferUsed)
	exec(t, s, `update session_path_changes set session = 'example-session'`)
	away(t, s, "example-session", "34 days")
	refuseChange(t, s, Rules{}, undo, RefusedNoPath)
}

func TestEachRefusalOfAChangeInTheOrderOfItsTable(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	used := func(t *testing.T, s Store) {
		connect(t, s, "example-elsewhere", Legacy)
		move(t, s, offered, change("example-elsewhere", 1, Legacy, Native))
	}
	noPrograms := func(t *testing.T, s Store) {
		exec(t, s, `update session_paths set programs = null where session = $1`, session)
	}
	there := change(session, 1, Legacy, Native)
	back := change(session, 1, Native, Legacy)
	nobody := there
	nobody.By = ""
	senseless := nobody
	senseless.To = "example-later"
	for _, row := range []struct {
		name    string
		prepare []func(*testing.T, Store)
		rules   Rules
		request ChangeRequest
		want    string
		path    string
		place   int64
	}{
		{"not-operator-over-invalid", nil, offered, senseless, RefusedNotOperator, "", 0},
		{"not-operator-over-no-path", []func(*testing.T, Store){func(t *testing.T, s Store) { exec(t, s, `delete from session_paths`) }}, offered, nobody, RefusedNotOperator, "", 0},
		{"no-path-over-transfer-used", []func(*testing.T, Store){func(t *testing.T, s Store) { exec(t, s, `delete from session_paths`) }, used}, Rules{}, there, RefusedNoPath, StoredNone, 0},
		{"no-path-of-a-lapsed-one", []func(*testing.T, Store){func(t *testing.T, s Store) { away(t, s, session, "34 days") }}, Rules{}, there, RefusedNoPath, StoredNone, 0},
		{"other-path-over-change-open", []func(*testing.T, Store){func(t *testing.T, s Store) { move(t, s, offered, change(session, 2, Legacy, Native)) }, used}, Rules{}, there, RefusedOtherPath, "native", 1},
		{"other-path-without-a-change", nil, offered, back, RefusedOtherPath, "legacy", 0},
		{"change-open-over-transfer-used", []func(*testing.T, Store){func(t *testing.T, s Store) { move(t, s, offered, change(session, 2, Legacy, Native)) }, used, noPrograms}, offered, back, RefusedChangeOpen, "native", 1},
		{"transfer-used-over-program-too-old", []func(*testing.T, Store){used, noPrograms}, Rules{}, there, RefusedTransferUsed, "legacy", 0},
		{"transfer-used-in-the-other-direction", []func(*testing.T, Store){used, func(t *testing.T, s Store) {
			exec(t, s, `delete from session_paths where session = $1`, session)
			connect(t, s, session, Native)
		}}, offered, back, RefusedTransferUsed, "native", 0},
		{"program-too-old-over-not-offered", []func(*testing.T, Store){func(t *testing.T, s Store) {
			tell(t, s, offered, TokenRequest{Session: session, Holder: owner, Programs: []Path{Legacy}})
		}}, Rules{}, there, RefusedProgramTooOld, "legacy", 0},
		{"program-too-old-where-it-said-nothing", []func(*testing.T, Store){noPrograms}, offered, there, RefusedProgramTooOld, "legacy", 0},
		{"not-offered", nil, Rules{}, there, RefusedNotOffered, "legacy", 0},
		{"not-operator-over-a-restore", nil, restoring, nobody, RefusedNotOperator, "", 0},
		{"invalid-over-a-restore", nil, restoring, change(session, 1, Native, Native), RefusedInvalid, "", 0},
		{"a-restore-over-other-path", nil, restoring, back, RefusedTryAgain, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			for _, prepare := range row.prepare {
				prepare(t, s)
			}
			got := refuseChange(t, s, row.rules, row.request, row.want)
			if got.Path != row.path || (got.Change == nil) != (row.place == 0) || got.Change != nil && got.Change.Place != row.place || got.FromPathEnded {
				t.Fatalf("the refusal tells %+v, %+v; want path %q and change %d", got, got.Change, row.path, row.place)
			}
		})
	}
}

func TestAnotherMoveWaitsForTheEndOfThePathBefore(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	move(t, s, offered, change("example-session", 1, Legacy, Native))
	refuseChange(t, s, offered, change("example-session", 2, Native, Legacy), RefusedChangeOpen)
	endTheWindow(t, s, "example-session")
	if got := move(t, s, offered, change("example-session", 2, Native, Legacy)); got.Path != "legacy" || got.Change.Place != 2 {
		t.Fatalf("after the end of the path before = %+v, %+v", got, got.Change)
	}
}

func TestASenselessChangeIsInvalid(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	there, step := asRead(t, s, change("example-session", 1, Legacy, Native)), ChangeRequest{Session: "example-session", From: FromNone, To: "legacy", By: "example-operator", Operator: true}
	renewed := forANewLink("example-session", Legacy, there.After)
	for _, row := range []struct {
		name string
		base ChangeRequest
		edit func(*ChangeRequest)
	}{
		{"no-session", there, func(r *ChangeRequest) { r.Session = "" }},
		{"no-transfer", there, func(r *ChangeRequest) { r.Transfer = "" }},
		{"a-short-transfer", there, func(r *ChangeRequest) { r.Transfer = r.Transfer[1:] }},
		{"a-transfer-in-capitals", there, func(r *ChangeRequest) { r.Transfer = "ABCDEF" + r.Transfer[6:] }},
		{"no-from", there, func(r *ChangeRequest) { r.From = "" }},
		{"an-unknown-from", there, func(r *ChangeRequest) { r.From = "example-later" }},
		{"no-to", there, func(r *ChangeRequest) { r.To = "" }},
		{"to-none", there, func(r *ChangeRequest) { r.To = StoredNone }},
		{"the-same-path", there, func(r *ChangeRequest) { r.To = r.From }},
		{"a-place", there, func(r *ChangeRequest) { r.Place = 1 }},
		{"no-after", there, func(r *ChangeRequest) { r.After = "" }},
		{"a-short-after", there, func(r *ChangeRequest) { r.After = r.After[1:] }},
		{"an-after-in-capitals", there, func(r *ChangeRequest) { r.After = "ABCDEF" + r.After[6:] }},
		{"a-new-link-without-an-after", renewed, func(r *ChangeRequest) { r.After = "" }},
		{"a-new-link-with-a-short-after", renewed, func(r *ChangeRequest) { r.After = r.After[1:] }},
		{"a-new-link-with-a-transfer", renewed, func(r *ChangeRequest) { r.Transfer = transfer(1) }},
		{"a-new-link-with-a-place", renewed, func(r *ChangeRequest) { r.Place = 1 }},
		{"a-new-link-with-a-transfer-and-a-place", renewed, func(r *ChangeRequest) { r.Transfer, r.Place = transfer(1), 1 }},
		{"a-new-link-to-none", renewed, func(r *ChangeRequest) { r.To = StoredNone }},
		{"the-step-with-an-after", step, func(r *ChangeRequest) { r.After = there.After }},
		{"the-step-to-native", step, func(r *ChangeRequest) { r.To = "native" }},
		{"the-step-with-a-transfer", step, func(r *ChangeRequest) { r.Transfer = transfer(1) }},
		{"the-step-with-a-place", step, func(r *ChangeRequest) { r.Place = 1 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := row.base
			row.edit(&r)
			refuseExactly(t, s, offered, r, RefusedInvalid)
		})
	}
}

func TestAfterARestoreEachRequestSetsThePathThatItNames(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	legacy := func(t *testing.T, s Store) {
		admit(t, s, offered, Login{Session: session, Holder: owner, Told: Told{Path: Legacy}, Programs: []Path{Legacy}})
	}
	onNative := func(t *testing.T, s Store) { connect(t, s, session, Native) }
	moved := func(t *testing.T, s Store) {
		connect(t, s, session, Legacy)
		move(t, s, offered, change(session, 1, Legacy, Native))
	}
	step := ChangeRequest{Session: session, From: FromNone, To: "legacy", By: "example-operator", Operator: true}
	for _, row := range []struct {
		name    string
		backup  func(*testing.T, Store)
		request ChangeRequest
		want    Path
		place   int64
	}{
		{"updated-and-moved", legacy, restore(session, 1, 1, Native), Native, 1},
		{"began-and-moved", nil, restore(session, 1, 1, Native), Native, 1},
		{"began-on-native", nil, restore(session, 0, 0, Native), Native, 0},
		{"a-move-that-only-its-list-names", legacy, restore(session, 5, 3, Native), Native, 3},
		{"at-the-highest-place", legacy, restore(session, 1, native.JSONSequenceMax, Native), Native, native.JSONSequenceMax},
		{"began-on-native-and-away-for-40-days", func(t *testing.T, s Store) { onNative(t, s); away(t, s, session, "40 days") }, restore(session, 0, 0, Native), Native, 0},
		{"there-and-back-and-there", moved, restore(session, 3, 3, Native), Native, 3},
		{"there-and-back", legacy, restore(session, 1, 2, Legacy), Legacy, 2},
		{"a-move-back-with-its-change-made", moved, restore(session, 2, 2, Legacy), Legacy, 2},
		{"the-stored-change-is-newer-than-the-request", moved, restore(session, 4, 1, Legacy), Native, 1},
		{"sleeps-since-before-the-operators-step", nil, step, Legacy, 0},
		{"the-operators-step-over-a-moved-one", moved, step, Native, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			if row.backup != nil {
				row.backup(t, s)
			}
			kept := row.request.Transfer != "" && row.want != Path(row.request.To)
			got := move(t, s, restoring, row.request)
			if got.Path != string(row.want) || (got.Change == nil) != (row.request.Transfer == "") {
				t.Fatalf("Change = %+v, %+v; want %s", got, got.Change, row.want)
			}
			if c := got.Change; c != nil && !kept {
				from := Legacy
				if row.want == Legacy {
					from = Native
				}
				if c.Place != row.place || c.Transfer != row.request.Transfer || c.From != from || c.To != row.want || !c.FromPathEnds.Equal(c.At) || !got.FromPathEnded {
					t.Fatalf("the change is %+v, ended %v; want place %d from %s, ended at its own time", c, got.FromPathEnded, row.place, from)
				}
			}
			rows := everyRow(t, s)
			if again := move(t, s, restoring, row.request); !reflect.DeepEqual(again, got) || everyRow(t, s) != rows {
				t.Fatalf("the same request again = %+v, %+v; want %+v and nothing changed", again, again.Change, got)
			}
			if got.Change != nil && !kept {
				if again := move(t, s, offered, row.request); !reflect.DeepEqual(again, got) {
					t.Fatalf("the same request after the setting went back = %+v, %+v; want %+v", again, again.Change, got)
				}
			}
			if got.Change != nil && !kept {
				usual := change(session, 0, got.Change.From, got.Change.To)
				usual.Transfer = row.request.Transfer
				if again := move(t, s, offered, usual); !reflect.DeepEqual(again, got) {
					t.Fatalf("the open move's own request = %+v, %+v; want the restored change", again, again.Change)
				}
			}
			told := tell(t, s, offered, TokenRequest{Session: session, Holder: owner, Programs: both})
			if told != (Told{Path: row.want}) {
				t.Fatalf("after the restore Tell = %+v, want %s", told, row.want)
			}
			connect(t, s, session, row.want)
			endTheWindow(t, s, session)
			other := Native
			if row.want == Native {
				other = Legacy
			}
			request := change(session, 9, row.want, other)
			if row.place == native.JSONSequenceMax {
				giveNewLink(t, s, session)
				refuseChange(t, s, offered, request, RefusedInvalid)
				return
			}
			if next := move(t, s, offered, request); next.Change.Place != row.place+1 {
				t.Fatalf("the next change has the place %d, want %d", next.Change.Place, row.place+1)
			}
		})
	}
}

func TestASessionReadsAsAbleToRunWhatItsMoveIsJudgedBy(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		says  []Path
		actor bool
		reads []Path
	}{
		"an-actor-that-names-none":    {nil, true, both},
		"an-actor-that-names-legacy":  {[]Path{Legacy}, true, both},
		"a-program-that-names-legacy": {[]Path{Legacy}, false, []Path{Legacy}},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			told := tell(t, s, Rules{}, TokenRequest{Session: "example-session", Holder: owner, Programs: row.says, Actor: row.actor})
			admit(t, s, Rules{}, Login{Session: "example-session", Holder: owner, Told: told, Programs: row.says, Actor: row.actor})
			if got := read(t, s, "example-session"); got.Path != "legacy" || !reflect.DeepEqual(got.Programs, row.reads) {
				t.Fatalf("Read = %+v, want legacy and the programs %v", got, row.reads)
			}
			request := change("example-session", 1, Legacy, Native)
			if !row.actor {
				refuseChange(t, s, offered, request, RefusedProgramTooOld)
				return
			}
			move(t, s, offered, request)
		})
	}
}

func TestAPlaceThatIsNotAboveTheStoredOneChangesNothing(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	stands := move(t, s, restoring, restore("example-session", 1, 5, Native))
	for i, place := range []int64{4, 5} {
		rows := everyRow(t, s)
		if got := move(t, s, restoring, restore("example-session", i+2, place, Legacy)); !reflect.DeepEqual(got, stands) || everyRow(t, s) != rows {
			t.Fatalf("a request with place %d = %+v, %+v; want the stored change and nothing changed", place, got, got.Change)
		}
	}
	if got := move(t, s, restoring, restore("example-session", 4, 6, Native)); got.Path != "native" || got.Change.Place != 6 || got.Change.Link == stands.Change.Link {
		t.Fatalf("a request with place 6 = %+v, %+v; want a change of its own", got, got.Change)
	}
}

func TestARestoreStoresThePathWhateverWasStored(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, row := range map[string]struct {
		newest  Path
		request ChangeRequest
		want    Path
		place   int64
	}{
		"no-change-and-no-id":                {"", restore(session, 0, 0, Native), Native, 0},
		"no-change-and-a-place":              {"", restore(session, 2, 3, Native), Native, 3},
		"no-id-to-native":                    {Native, restore(session, 0, 0, Native), Native, 0},
		"no-id-to-legacy":                    {Legacy, restore(session, 0, 0, Legacy), Legacy, 0},
		"the-newest-place-to-the-same-path":  {Native, restore(session, 2, 5, Native), Native, 5},
		"the-newest-place-to-the-other-path": {Native, restore(session, 2, 5, Legacy), Native, 5},
		"a-lower-place-to-the-other-path":    {Legacy, restore(session, 2, 3, Native), Legacy, 5},
		"a-lower-place-under-its-own-id":     {Legacy, restore(session, 1, 3, Native), Legacy, 5},
		"a-higher-place":                     {Native, restore(session, 2, 6, Legacy), Legacy, 6},
		"the-newest-change-again":            {Native, restore(session, 1, 5, Native), Native, 5},
		"the-operators-step":                 {Native, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true}, Native, 0},
		"the-operators-step-and-no-change":   {"", ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true}, Legacy, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			if row.newest != "" {
				move(t, s, restoring, restore(session, 1, 5, row.newest))
			}
			exec(t, s, `update session_paths set path = 'example-later'`)
			if state := read(t, s, session); state.Path != StoredUnknown || (len(state.Changes) == 1) != (row.newest != "") {
				t.Fatalf("Read = %+v, want the path %q and the session's changes", state, StoredUnknown)
			}
			got := move(t, s, restoring, row.request)
			var path, link string
			scan(t, s, &path, `select path from session_paths`)
			scan(t, s, &link, `select link from session_paths`)
			if got.Path != string(row.want) || path != string(row.want) {
				t.Fatalf("the request is answered with the path %q and %q is stored, want %q", got.Path, path, row.want)
			}
			if row.place == 0 {
				return
			}
			if got.Change == nil || got.Change.Place != row.place || got.Change.To != row.want || got.Change.Link != link {
				t.Errorf("the answer names the change %+v and the link %s is stored, want the change at the place %d to %s under its own link", got.Change, link, row.place, row.want)
			}
		})
	}
	s := fixture(t)
	move(t, s, restoring, restore("example-other", 1, 1, Native))
	connect(t, s, session, Legacy)
	exec(t, s, `update session_paths set path = 'example-later' where session = $1`, session)
	if refused := refuseChange(t, s, restoring, restore(session, 1, 2, Native), RefusedTransferUsed); refused.Path != StoredUnknown {
		t.Errorf("the refusal of another session's id names the path %q, want %q", refused.Path, StoredUnknown)
	}
}

func TestARefusedRestoreStillReplacesAnUnknownWord(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	s := fixture(t)
	move(t, s, restoring, restore("example-other", 1, 1, Native))
	connect(t, s, session, Legacy)
	newest := move(t, s, restoring, restore(session, 2, 5, Native))
	exec(t, s, `update session_paths set path = 'example-later' where session = $1`, session)
	changed, refused, err := s.Change(t.Context(), restoring, restore(session, 1, 6, Legacy))
	if err != nil || refused == nil {
		t.Fatalf("a request with another session's id = %+v, %v; want it refused", changed, err)
	}
	if refused.Code != RefusedTransferUsed || refused.Path != string(Native) {
		t.Errorf("the refusal is %s and names the path %q, want %s and %s", refused.Code, refused.Path, RefusedTransferUsed, Native)
	}
	var path, link string
	scan(t, s, &path, `select path from session_paths where session = $1`, session)
	scan(t, s, &link, `select link from session_paths where session = $1`, session)
	if path != string(Native) || link != newest.Change.Link || len(read(t, s, session).Changes) != 1 {
		t.Errorf("after the refusal %q is stored under the link %s, want the path of the newest change, %s, under its link %s, and no other change", path, link, Native, newest.Change.Link)
	}
}

func TestARestoreTakesNoPathFromAChangeToAnUnknownWord(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	step := ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true}
	for name, row := range map[string]struct {
		request ChangeRequest
		want    Path
		place   int64
	}{
		"an-older-change-again": {restore(session, 1, 4, Native), Native, 4},
		"at-the-newest-place":   {restore(session, 3, 5, Native), Native, 6},
		"at-a-lower-place":      {restore(session, 3, 2, Legacy), Legacy, 6},
		"at-a-higher-place":     {restore(session, 3, 9, Legacy), Legacy, 9},
		"no-id":                 {restore(session, 0, 0, Legacy), Legacy, 0},
		"no-id-to-native":       {restore(session, 0, 0, Native), Native, 0},
		"the-operators-step":    {step, Legacy, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for stands, spoil := range map[string]string{
				"stored": `update session_paths set path = 'example-later'`,
				"lapsed": `update session_paths set path = 'legacy', used_at = clock_timestamp() - interval '34 days'`,
			} {
				s := fixture(t)
				connect(t, s, session, Legacy)
				older := move(t, s, restoring, restore(session, 1, 4, Native))
				move(t, s, restoring, restore(session, 2, 5, Legacy))
				exec(t, s, `update session_path_changes set to_path = 'example-later' where place = 5`)
				exec(t, s, spoil)
				got := move(t, s, restoring, row.request)
				var path, link string
				scan(t, s, &path, `select path from session_paths`)
				scan(t, s, &link, `select link from session_paths`)
				if got.Path != string(row.want) || path != string(row.want) {
					t.Fatalf("%s: the request is answered with the path %q and %q is stored, want %q", stands, got.Path, path, row.want)
				}
				if row.place == 0 {
					if len(read(t, s, session).Changes) != 2 {
						t.Fatalf("%s: a request without an id made a change", stands)
					}
				} else if got.Change == nil || got.Change.Place != row.place || got.Change.To != row.want || got.Change.Link != link {
					t.Fatalf("%s: the answer names the change %+v and the link %s is stored, want the change at the place %d to %s under its own link", stands, got.Change, link, row.place, row.want)
				} else if (link == older.Change.Link) != (row.place == 4) {
					t.Fatalf("%s: the link %s is stored, and the older change's is %s", stands, link, older.Change.Link)
				}
				rows := everyRow(t, s)
				if again := move(t, s, restoring, row.request); !reflect.DeepEqual(again, got) || everyRow(t, s) != rows {
					t.Fatalf("%s: the same request again = %+v, %+v; want %+v and nothing changed", stands, again, again.Change, got)
				}
				endTheWindow(t, s, session)
				tell(t, s, offered, TokenRequest{Session: session, Holder: owner, Programs: both})
				other := Native
				if row.want == Native {
					other = Legacy
				}
				if next := move(t, s, offered, change(session, 8, row.want, other)); next.Change.Place != max(row.place, 5)+1 {
					t.Fatalf("%s: the next move has the place %d, want %d", stands, next.Change.Place, max(row.place, 5)+1)
				}
			}
		})
	}
	t.Run("at-the-highest-place", func(t *testing.T) {
		s := fixture(t)
		move(t, s, restoring, restore(session, 1, native.JSONSequenceMax, Native))
		exec(t, s, `update session_path_changes set to_path = 'example-later'`)
		exec(t, s, `update session_paths set path = 'example-later'`)
		refuseChange(t, s, restoring, restore(session, 2, native.JSONSequenceMax, Native), RefusedInvalid)
	})
}

func TestAnUnknownWordOfAChangeReadsAsUnknown(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, row := range map[string]struct {
		spoil          string
		path, from, to Path
	}{
		"as-its-from": {`update session_path_changes set from_path = 'example-later' where session = $1`, Native, StoredUnknown, Native},
		"as-its-to":   {`update session_path_changes set to_path = 'example-later' where session = $1`, Native, Legacy, StoredUnknown},
		"lapsed": {`with lapsed as (update session_paths set path = 'legacy', used_at = clock_timestamp() - interval '34 days' where session = $1)
			update session_path_changes set to_path = 'example-later' where session = $1`, StoredUnknown, Legacy, StoredUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			var want []SessionChange
			for i, name := range []string{"example-a", session, "example-z"} {
				connect(t, s, name, Legacy)
				want = append(want, SessionChange{Session: name, Changed: move(t, s, offered, change(name, i+1, Legacy, Native))})
			}
			exec(t, s, row.spoil, session)
			back := change(session, 9, Native, Legacy)
			if row.path == Native {
				if open := refuseChange(t, s, offered, back, RefusedChangeOpen); open.Change.From != row.from || open.Change.To != row.to {
					t.Fatalf("the open change is %+v, want one from %q to %q", open.Change, row.from, row.to)
				}
			}
			endTheWindow(t, s, session)
			state := read(t, s, session)
			if len(state.Changes) != 1 || state.Path != string(row.path) || state.Changes[0].From != row.from || state.Changes[0].To != row.to {
				t.Fatalf("Read = %+v, want the path %q and one change from %q to %q", state, row.path, row.from, row.to)
			}
			want[1].Changed = state.now()
			if page, next, err := s.ChangedSince(t.Context(), time.Time{}, "", 9); err != nil || next != "" || !reflect.DeepEqual(page, want) {
				t.Fatalf("ChangedSince = %+v, %q, %v; want %+v", page, next, err, want)
			}
			if row.path == Native {
				if made := move(t, s, offered, back); made.Path != string(Legacy) || made.Change.Place != 2 {
					t.Fatalf("the move back = %+v, %+v; want legacy at the place 2", made, made.Change)
				}
				return
			}
			rows := everyRow(t, s)
			if told, err := s.Tell(t.Context(), offered, TokenRequest{Session: session, Holder: owner, Programs: both}); !errors.Is(err, ErrUnknownPath) {
				t.Errorf("Tell = %+v, %v; want %v", told, err, ErrUnknownPath)
			}
			if in, refused, err := s.Admit(t.Context(), offered, Login{Session: session, Holder: owner, Told: Told{Path: Legacy}, Programs: both}); !errors.Is(err, ErrUnknownPath) {
				t.Errorf("Admit = %+v, %+v, %v; want %v", in, refused, err, ErrUnknownPath)
			}
			for _, request := range []ChangeRequest{asRead(t, s, back), forANewLink(session, Legacy, logindb.NewID())} {
				if changed, refused, err := s.Change(t.Context(), offered, request); !errors.Is(err, ErrUnknownPath) {
					t.Errorf("Change(%+v) = %+v, %+v, %v; want %v", request, changed, refused, err, ErrUnknownPath)
				}
			}
			var kept int
			scan(t, s, &kept, `select count(*) from session_path_refusals`)
			if everyRow(t, s) != rows || kept != 0 {
				t.Errorf("a session whose path is an unknown word was stored anew, or %d refusals were kept", kept)
			}
			exec(t, s, `update session_path_changes set to_path = 'native' where session = $1`, session)
			connect(t, s, session, Native)
			if made := move(t, s, offered, back); made.Path != string(Legacy) || made.Change.Place != 2 {
				t.Errorf("the same move once the word is known = %+v, %+v; want legacy at the place 2", made, made.Change)
			}
		})
	}
}

func TestOutsideARestoreAnUnknownWordStays(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	s := fixture(t)
	connect(t, s, session, Legacy)
	move(t, s, offered, change(session, 1, Legacy, Native))
	exec(t, s, `update session_paths set path = 'example-later'`)
	rows := everyRow(t, s)
	for _, request := range []ChangeRequest{
		asRead(t, s, change(session, 1, Legacy, Native)), asRead(t, s, change(session, 2, Native, Legacy)),
		forANewLink(session, Native, read(t, s, session).Link),
		{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true},
	} {
		if changed, refused, err := s.Change(t.Context(), offered, request); err == nil || everyRow(t, s) != rows {
			t.Errorf("Change(%+v) = %+v, refused %+v; want an error and nothing stored", request, changed, refused)
		}
	}
}

func TestAPathStoredOverOneThatLapsedIsANewSessions(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, row := range map[string]struct {
		rules   Rules
		request ChangeRequest
	}{
		"the-operators-step":           {offered, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true}},
		"a-restores-request":           {restoring, restore(session, 0, 0, Legacy)},
		"a-restores-request-of-a-move": {restoring, restore(session, 1, 2, Legacy)},
	} {
		t.Run(name, func(t *testing.T) {
			for away, forgotten := range map[string]bool{"34 days": true, "32 days": false} {
				s := fixture(t)
				connect(t, s, session, Legacy)
				exec(t, s, `update session_paths set actor = true, used_at = clock_timestamp() - $1::text::interval`, away)
				move(t, s, row.rules, row.request)
				var kept int
				scan(t, s, &kept, `select count(holder) + count(programs) + count(nullif(actor, false)) from session_paths`)
				if want := map[bool]int{true: 0, false: 3}[forgotten]; kept != want {
					t.Errorf("after %s without a connection %d of the person, the programs and the actor's mark are kept, want %d", away, kept, want)
				}
			}
		})
	}
	s := fixture(t)
	connect(t, s, session, Legacy)
	away(t, s, session, "34 days")
	move(t, s, offered, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
	refuseChange(t, s, offered, change(session, 1, Legacy, Native), RefusedProgramTooOld)
}

func TestWhatRefusesARestoresRequest(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	connect(t, s, "example-elsewhere", Legacy)
	connect(t, s, "example-moved", Legacy)
	move(t, s, offered, change("example-elsewhere", 1, Legacy, Native))
	move(t, s, offered, change("example-moved", 2, Legacy, Native))
	tool := restore("example-session", 3, 1, Native)
	tool.Operator = false
	for _, row := range []struct {
		name    string
		rules   Rules
		request ChangeRequest
		want    string
	}{
		{"offered", offered, restore("example-session", 3, 1, Native), RefusedInvalid},
		{"not-offered", Rules{}, restore("example-session", 3, 1, Native), RefusedInvalid},
		{"the-tool-outside-a-restore", offered, tool, RefusedNotOperator},
		{"the-tool", restoring, tool, RefusedTryAgain},
		{"a-transfer-without-a-place", restoring, restore("example-session", 3, 0, Native), RefusedInvalid},
		{"a-place-without-a-transfer", restoring, restore("example-session", 0, 1, Native), RefusedInvalid},
		{"a-place-below-one", restoring, restore("example-session", 3, -1, Native), RefusedInvalid},
		{"a-place-that-the-tools-record-cannot-hold", restoring, restore("example-session", 3, native.JSONSequenceMax+1, Native), RefusedInvalid},
		{"to-none", restoring, restore("example-session", 3, 1, StoredNone), RefusedInvalid},
		{"another-sessions-transfer", restoring, restore("example-session", 1, 1, Native), RefusedTransferUsed},
		{"legacy-without-a-change-over-a-change-to-native", restoring, restore("example-moved", 0, 0, Legacy), RefusedInvalid},
	} {
		t.Run(row.name, func(t *testing.T) { refuseChange(t, s, row.rules, row.request, row.want) })
	}
}

func TestTheChangedSessionsComeInPagesWithTheirNewestChange(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-before", Legacy)
	move(t, s, offered, change("example-before", 10, Legacy, Native))
	connect(t, s, "example-c-there-before-and-back-after", Legacy)
	move(t, s, offered, change("example-c-there-before-and-back-after", 11, Legacy, Native))
	var since time.Time
	scan(t, s, &since, `select clock_timestamp()`)
	connect(t, s, "example-began-on-native", Native)
	want := []SessionChange{}
	for i, session := range []string{"Example-there-and-back", "example-b", "example-c-there-before-and-back-after", "example-d-lapsed", "example-e"} {
		var newest Changed
		switch session {
		case "Example-there-and-back", "example-d-lapsed":
			connect(t, s, session, Legacy)
			move(t, s, offered, change(session, i+1, Legacy, Native))
			newest = move(t, s, offered, change(session, i+1, Native, Legacy))
		case "example-c-there-before-and-back-after":
			newest = move(t, s, offered, change(session, 11, Native, Legacy))
		default:
			connect(t, s, session, Legacy)
			newest = move(t, s, offered, change(session, i+1, Legacy, Native))
		}
		want = append(want, SessionChange{Session: session, Changed: newest})
	}
	away(t, s, "example-d-lapsed", "34 days")
	want[3].Path = StoredNone
	exec(t, s, `update session_paths set path = 'example-later' where session = 'example-b'`)
	want[1].Path = StoredUnknown
	inPages := func(when string) {
		t.Helper()
		for limit, pages := range map[int]int{1: 5, 2: 3, 4: 2, 5: 1, 9: 1} {
			var got []SessionChange
			after, turns := "", 0
			for {
				page, next, err := s.ChangedSince(t.Context(), since, after, limit)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, page...)
				turns++
				if len(page) > limit || next != "" && next != page[len(page)-1].Session {
					t.Fatalf("%s a page of %d has %d sessions and goes on after %q", when, limit, len(page), next)
				}
				if next == "" {
					break
				}
				after = next
			}
			if turns != pages || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s %d pages of %d = %+v; want %d pages of %+v", when, turns, limit, got, pages, want)
			}
		}
	}
	inPages("each change at its own time:")
	page, next, err := s.ChangedSince(t.Context(), want[4].Change.At, "", 9)
	if err != nil || next != "" || len(page) != 1 || page[0].Session != "example-e" {
		t.Fatalf("since the last change's own time = %+v, %q, %v; want that session", page, next, err)
	}

	exec(t, s, `update session_path_changes set at = $1 where at >= $1`, since)
	for _, changed := range want {
		changed.Change.At = since
	}
	inPages("all changes at one time:")
}

func TestChangedSessionsThatCannotBeReadAreAnError(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]string{
		"no-table":      `alter table session_path_changes rename to session_path_changes_away`,
		"no-path-table": `alter table session_paths rename to session_paths_away`,
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, "example-session", Legacy)
			move(t, s, offered, change("example-session", 1, Legacy, Native))
			exec(t, s, spoil)
			if page, next, err := s.ChangedSince(t.Context(), time.Time{}, "", 2); err == nil || page != nil || next != "" {
				t.Fatalf("ChangedSince = %+v, %q, %v; want an error alone", page, next, err)
			}
		})
	}
}
