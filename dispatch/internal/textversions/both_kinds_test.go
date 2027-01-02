package textversions

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/textversions/textversionstest"
)

type versionOfBothKinds struct {
	kind        string
	seq, minute int
}

var textsOfBothKinds = []struct {
	name             string
	stored, inserted []versionOfBothKinds
}{
	{"a message that became a comment",
		[]versionOfBothKinds{{kindMessage, 10, 10}, {kindMessage, 20, 20}},
		[]versionOfBothKinds{{kindComment, 30, 30}, {kindComment, 40, 40}}},
	{"a message again after a rollback",
		[]versionOfBothKinds{{kindMessage, 10, 10}},
		[]versionOfBothKinds{{kindComment, 20, 20}, {kindMessage, 30, 30}, {kindComment, 40, 40}}},
	{"a comment that gets a row of a message",
		[]versionOfBothKinds{{kindComment, 10, 10}, {kindComment, 20, 20}},
		[]versionOfBothKinds{{kindMessage, 30, 30}, {kindComment, 40, 40}}},
	{"starts out of the order of the events",
		[]versionOfBothKinds{{kindMessage, 10, 40}, {kindMessage, 20, 30}, {kindMessage, 30, 50}},
		[]versionOfBothKinds{{kindComment, 40, 20}, {kindMessage, 50, 60}, {kindComment, 60, 10}, {kindComment, 25, 5}}},
	{"an event with a row of each kind",
		[]versionOfBothKinds{{kindMessage, 10, 10}, {kindMessage, 20, 20}},
		[]versionOfBothKinds{{kindComment, 20, 20}, {kindComment, 30, 30}}},
}

func TestTheVersionsOfAMessageAndOfItsCommentEndAsOneItems(t *testing.T) {
	t.Parallel()
	const before, amid, after = ", inserted before the first write of the ends", ", inserted between its kinds", ", inserted after it"
	database := storetest.Open(t)
	var held storedVersions
	for _, post := range textsOfBothKinds {
		for _, when := range []string{before, amid, after} {
			for _, v := range post.stored {
				held.add(v.kind, post.name+when, v.seq, v.minute)
			}
		}
	}
	held.store(t, database)
	leaveEndsUnwritten(t, database)

	insert := func(when string) {
		t.Helper()
		for _, post := range textsOfBothKinds {
			id := post.name + when
			for _, v := range post.inserted {
				stored := endsOf(t, database, id)
				tx, _ := textversionstest.BeginTransaction(t, database)
				_, written := rowsReadAndWritten(t, tx, "search_text_versions", func() {
					if err := insertVersion(t.Context(), tx, v.kind, id, v.seq, v.minute); err != nil {
						t.Fatal(err)
					}
				})
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if wrong := textversionstest.WrongEndsOf(t, database, id); wrong != 0 {
					t.Errorf("%s: %d versions have a wrong end after the insert of %+v", id, wrong, v)
				}
				changed := 0
				for version, end := range endsOf(t, database, id) {
					if was, ok := stored[version]; ok && was != end {
						changed++
					}
				}
				if written != changed {
					t.Errorf("%s: the insert of %+v wrote %d ends and changed %d", id, v, written, changed)
				}
			}
		}
	}
	pass := func(atTheComments func()) {
		t.Helper()
		writeEveryEnd(t, database, atTheComments)
		if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
			t.Errorf("%d versions have a wrong end once the first write is over", wrong)
		}
	}
	insert(before)
	reachedTheComments := false
	pass(func() { reachedTheComments = true; insert(amid) })
	if !reachedTheComments {
		t.Fatal("the first write went from no message to a comment, so nothing was inserted between the two kinds")
	}
	insert(after)
	requireTheNewestStartedVersions(t, database)

	pass(func() {})
	requireTheNewestStartedVersions(t, database)
}

func writeEveryEnd(t *testing.T, database *store.Store, atTheComments func()) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update search_text_versions_fill set ends_written = false`); err != nil {
		t.Fatal(err)
	}
	fill := testFiller(database, nil, io.Discard)
	fill.maxEndsVersions = 1
	for place, done := pastEveryVersion, false; !done; {
		result, err := fill.endsBatch(t.Context(), place, 1)
		if err != nil || result.reset {
			t.Fatalf("a batch before %v did %+v, %v", place, result, err)
		}
		if place.Kind == kindMessage && result.last.Kind == kindComment {
			atTheComments()
		}
		place, done = result.last, result.done
	}
}

// TestTheRepairOfTheEndsHoldsInAnyOrderWithTheFirstWrite: the migration that ends the stored versions of both
// kinds runs while no end is written yet, while those of the messages are, and while all are. The first write
// goes on after it, and starts again with the next release. The control is that write without the trigger that
// keeps an end.
func TestTheRepairOfTheEndsHoldsInAnyOrderWithTheFirstWrite(t *testing.T) {
	t.Parallel()
	repair, err := fs.ReadFile(store.Migrations(), "migrations/20270101113000_search_text_versions_both_kinds_ends.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, order := range []string{"before the first write", "between its messages and its comments", "after it"} {
		t.Run(order, func(t *testing.T) {
			database := storetest.Open(t)
			var held storedVersions
			for _, post := range textsOfBothKinds {
				for _, v := range slices.Concat(post.stored, post.inserted) {
					held.add(v.kind, post.name, v.seq, v.minute)
				}
			}
			held.store(t, database)
			leaveEndsUnwritten(t, database)
			repairs := 0
			migrate := func(at string) {
				t.Helper()
				if at != order {
					return
				}
				repairs++
				if wrong := textversionstest.WrongEnds(t, database); wrong == 0 {
					t.Fatal("every end is right before the repair, so it has nothing to do")
				}
				operator, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				defer operator.Close(context.Background())
				if _, err := operator.Exec(t.Context(), string(repair)); err != nil {
					t.Fatalf("run the repair: %v", err)
				}
			}
			requireEveryEnd := func(when string) {
				t.Helper()
				if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
					t.Errorf("%d versions have a wrong end %s", wrong, when)
				}
			}
			migrate("before the first write")
			writeEveryEnd(t, database, func() { migrate("between its messages and its comments") })
			migrate("after it")
			if repairs != 1 {
				t.Fatalf("the repair ran %d times, want once", repairs)
			}
			requireEveryEnd("once both are over")
			writeEveryEnd(t, database, func() {})
			requireEveryEnd("after the next release's first write")
			requireTheNewestStartedVersions(t, database)

			if _, err := database.Pool.Exec(t.Context(), `alter table search_text_versions disable trigger search_text_versions_end_kept`); err != nil {
				t.Fatal(err)
			}
			writeEveryEnd(t, database, func() {})
			if textversionstest.WrongEnds(t, database) == 0 {
				t.Error("without the trigger that keeps an end, the first write leaves every end right too, so these texts show nothing")
			}
		})
	}
}

func endsOf(t *testing.T, database *store.Store, id string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select kind || '/' || event_seq, ended_at::text from search_text_versions where id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	ends := map[string]string{}
	for rows.Next() {
		var version, end string
		if err := rows.Scan(&version, &end); err != nil {
			t.Fatal(err)
		}
		ends[version] = end
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ends
}

func requireTheNewestStartedVersions(t *testing.T, database *store.Store) {
	t.Helper()
	for minute := 0; minute <= 65; minute += 5 {
		at := time.Date(2026, 11, 1, 10, minute, 0, 0, time.UTC)
		versions, err := database.TextVersionsAt(t.Context(), at, store.RoleStatementTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if versions.EndsMissing {
			t.Fatalf("at %s the relation does not read the ends", at)
		}
		var given, missing string
		if err := database.Pool.QueryRow(t.Context(), `
			with given as (select v.id, v.event_seq from `+versions.SQL()+` v),
			     newest as (select distinct on (s.id) s.id, s.event_seq from search_text_versions s where s.started_at <= $1 order by s.id, s.event_seq desc)
			select coalesce((select string_agg(x.id || ': ' || x.event_seq, '; ') from (table given except table newest) x), ''),
			       coalesce((select string_agg(x.id || ': ' || x.event_seq, '; ') from (table newest except table given) x), '')`, at).Scan(&given, &missing); err != nil {
			t.Fatal(err)
		}
		if given != "" || missing != "" {
			t.Errorf("at minute %d the relation gives versions that a newer one had replaced (%s), and lacks the newest ones (%s)", minute, given, missing)
		}
	}
}
