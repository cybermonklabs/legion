package store

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const closeEntryVersion = 20261221213719
const closeEntryRelease = "the release that counts a read of an issue's checks only in the generation its entry was stamped in"
const unmergedHeadVersion = 20261221213720
const unmergedHeadRelease = "the release that records unmerged task commits"

func TestTheUpgradeStampsTheEntryOfEachWaitingIssueWithNoneOfItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.migrate(ctx, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return m.Version == closeEntryVersion
	})); err != nil {
		t.Fatalf("migrate to the release without the close entry stamp: %v", err)
	}
	put := func(key, phase string, generation int64, nextChange any, wait any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, next_change, close_wait)
			values ($1, $1, 'LEGION', $1, $2, $3, 'testing', 'A', 1, $4, $5::jsonb)`, key, phase, generation, nextChange, wait); err != nil {
			t.Fatal(err)
		}
	}
	const earlier = `"2026-12-01T00:00:00Z"`
	put("LEGION-1", "verifying", 2, nil, nil)
	put("LEGION-2", "verifying", 3, nil, `{"entered": `+earlier+`, "checks": [{"id": "c1"}]}`)
	put("LEGION-3", "verifying", 2, nil, `{"entered": `+earlier+`, "enteredGeneration": 2}`)
	put("LEGION-4", "implementing", 2, 2, `{"entered": `+earlier+`, "enteredGeneration": 1}`)
	put("LEGION-5", "implementing", 2, nil, nil)
	put("LEGION-6", "verifying", 2, nil, `{"entered": "0001-01-01T00:00:00Z", "enteredGeneration": 2}`)
	put("LEGION-7", "implementing", 4, 4, nil)
	put("LEGION-8", "verifying", 2, nil, `{"entered": `+earlier+`}`)
	var before time.Time
	if err := st.Pool().QueryRow(ctx, "select now()").Scan(&before); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	type entry struct {
		record.StoredWait
		EnteredGeneration uint64 `json:"enteredGeneration"`
	}
	stored := func(key string) (entry, []byte) {
		t.Helper()
		var raw []byte
		if err := st.Pool().QueryRow(ctx, `select close_wait from issues where key = $1`, key).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var wait entry
		if raw != nil {
			if err := json.Unmarshal(raw, &wait); err != nil {
				t.Fatalf("%s: decode stored wait %s: %v", key, raw, err)
			}
		}
		return wait, raw
	}
	wantStamped := func(key string, generation uint64, started time.Time) {
		t.Helper()
		wait, raw := stored(key)
		if wait.Entered.IsZero() || wait.Entered.Before(started) || wait.EnteredGeneration != generation {
			t.Errorf("%s: close entry after migration = %s, want the upgrade time in generation %d", key, raw, generation)
		}
	}
	stamps := []struct {
		key        string
		generation uint64
	}{{"LEGION-1", 2}, {"LEGION-2", 3}, {"LEGION-4", 2}, {"LEGION-6", 2}, {"LEGION-7", 4}, {"LEGION-8", 2}}
	for _, stamp := range stamps {
		wantStamped(stamp.key, stamp.generation, before)
	}
	if wait, raw := stored("LEGION-2"); len(wait.Checks) != 1 || wait.Checks[0].ID != "c1" {
		t.Errorf("LEGION-2: stored wait = %s, want check c1 preserved", raw)
	}
	if wait, raw := stored("LEGION-3"); !wait.Entered.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || wait.EnteredGeneration != 2 {
		t.Errorf("LEGION-3: stored wait = %s, want the existing entry in generation 2", raw)
	}
	if _, raw := stored("LEGION-5"); raw != nil {
		t.Errorf("LEGION-5: stored wait = %s, want none for an issue that is not waiting", raw)
	}
	upgraded, _ := stored("LEGION-2")
	seeded, _ := stored("LEGION-3")
	entryOnly, _ := stored("LEGION-8")
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, closeEntryVersion, closeEntryRelease)); err != nil {
		t.Fatal(err)
	}
	const generations = `select count(*)::text from issues where close_wait ? 'enteredGeneration'`
	const version = `select count(*)::text from schema_version where version = $1`
	if got := append(rowsAsText(t, st, generations), rowsAsText(t, st, version, closeEntryVersion)...); !slices.Equal(got, []string{"0", "0"}) {
		t.Fatalf("generation stamps and migration rows after rollback = %v, want [0 0]", got)
	}
	for _, key := range []string{"LEGION-1", "LEGION-7"} {
		if _, raw := stored(key); raw != nil {
			t.Errorf("%s: rollback stored wait = %s, want SQL NULL", key, raw)
		}
	}
	for _, want := range []struct {
		key     string
		entered time.Time
	}{{"LEGION-2", upgraded.Entered}, {"LEGION-3", seeded.Entered}, {"LEGION-8", entryOnly.Entered}} {
		if wait, raw := stored(want.key); !wait.Entered.Equal(want.entered) {
			t.Errorf("%s: rollback stored wait = %s, want entry time %s unchanged", want.key, raw, want.entered)
		}
	}
	var againStarted time.Time
	if err := st.Pool().QueryRow(ctx, "select now()").Scan(&againStarted); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range stamps {
		wantStamped(stamp.key, stamp.generation, againStarted)
	}
	wantStamped("LEGION-3", 2, againStarted)
}

func TestTheCloseRollbackKeepsAnUnmergedTaskCommitAsAnOpenDefect(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	ctx := t.Context()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'Keep the task commit', 'verifying', 2, 'testing', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	const commit = "1111111111111111111111111111111111111111"
	const description = "task t passed at " + commit
	const pending = "2222222222222222222222222222222222222222"
	if _, err := st.Pool().Exec(ctx, `insert into defects (issue, generation, kind, text, head, reported_at, carried_by, merged_at)
		values ('LEGION-1', 2, 'unmerged_head', $1, $2, now(), null, null),
			('LEGION-1', 1, 'unmerged_head', $3, $4, now(), 2, now())`,
		description, commit, "task pending passed at "+pending, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, unmergedHeadVersion, unmergedHeadRelease)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ head, text string }{{commit, description}, {pending, "task pending passed at " + pending}} {
		var kind, text string
		var open bool
		if err := st.Pool().QueryRow(ctx, `select kind, text, merged_at is null and withdrawn_at is null
			from defects where issue = 'LEGION-1' and head = $1`, want.head).Scan(&kind, &text, &open); err != nil {
			t.Fatal(err)
		}
		if kind != "defect" || text != want.text || !open {
			t.Errorf("rollback kept kind=%q text=%q open=%t; want an open reported defect for %s", kind, text, open, want.head)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

// The ways back of this release's two close migrations go up, back and up again over a stored wait
// and a reported defect. The entry stamp's way back keeps the entry time for the older daemon;
// going up again stamps a fresh time. Only that value is allowed to differ; a wait made from
// SQL NULL goes back to NULL. The controls keep the seeded row's entry generation and keep the
// unmerged_task column respectively, which the comparison must report. Its index drop cannot
// serve as a control: dropping unmerged_head_proved_at drops the index with it.
func TestTheCloseWayBacksRestoreTheDatabaseBeforeTheirMigrations(t *testing.T) {
	t.Parallel()
	for _, m := range []struct {
		version int
		release string
	}{{closeEntryVersion, closeEntryRelease}, {unmergedHeadVersion, unmergedHeadRelease}} {
		t.Run(strconv.Itoa(m.version), func(t *testing.T) {
			t.Parallel()
			store := emptyStore(t)
			migrateThrough(t, store, m.version-1)
			var wait any
			if m.version == closeEntryVersion {
				wait = `{"entered": "2026-12-01T00:00:00Z", "checks": [{"id": "c1"}]}`
			}
			seedCloseRoundTripIssue(t, store, "LEGION-1", wait)
			if m.version == closeEntryVersion {
				seedCloseRoundTripIssue(t, store, "LEGION-2", nil)
			}
			if m.version == unmergedHeadVersion {
				// The old kind constraint does not admit unmerged_head. An ordinary defect must
				// survive the added columns; the downgrade of a new reason has its own test.
				if _, err := store.Pool().Exec(t.Context(), `insert into defects (issue, generation, kind, text, head, reported_at)
					values ('LEGION-1', 2, 'defect', 'Fix the stored check', '1111111111111111111111111111111111111111', now())`); err != nil {
					t.Fatal(err)
				}
			}
			backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, m.version, wayBackOf(t, m.version, m.release))
			if m.version == closeEntryVersion {
				if len(backExtra) != 1 || len(backMissing) != 1 {
					t.Errorf("after the entry stamp's way back, want one changed issue row, got extra %q and missing %q", backExtra, backMissing)
				}
				backExtra, backMissing = closeEntryTimeDiff(backExtra, backMissing)
				againExtra, againMissing = closeEntryTimeDiff(againExtra, againMissing)
			}
			if len(backExtra)+len(backMissing) != 0 {
				t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q", m.version, backExtra, backMissing)
			}
			if len(againExtra)+len(againMissing) != 0 {
				t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q", m.version, againExtra, againMissing)
			}
		})
	}
	t.Run("control: a way back that leaves the entry generation", func(t *testing.T) {
		t.Parallel()
		store := emptyStore(t)
		migrateThrough(t, store, closeEntryVersion-1)
		seedCloseRoundTripIssue(t, store, "LEGION-1", `{"entered": "2026-12-01T00:00:00Z", "checks": [{"id": "c1"}]}`)
		before := databaseState(t, store)
		migrateThrough(t, store, closeEntryVersion)
		full := wayBackOf(t, closeEntryVersion, closeEntryRelease)
		broken := strings.Replace(full, `close_wait - 'enteredGeneration'`, "close_wait", 1)
		if broken == full {
			t.Fatal("the way back does not remove enteredGeneration")
		}
		if err := runWayBack(t, store, broken); err != nil {
			t.Fatal(err)
		}
		extra, missing := shapeDiff(databaseState(t, store), before)
		extra, _ = closeEntryTimeDiff(extra, missing)
		if !slices.ContainsFunc(extra, func(row string) bool {
			return strings.HasPrefix(row, "row issues (LEGION-1,") && strings.Contains(row, `""enteredGeneration"": 2`)
		}) {
			t.Fatalf("the broken way back left %q, want the seeded LEGION-1 row with its entry generation", extra)
		}
	})
	t.Run("control: a way back that leaves unmerged_task standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, unmergedHeadVersion, unmergedHeadRelease, "drop column unmerged_task, ")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.Contains(line, "unmerged_task") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the unmerged_task column reported", extra)
		}
	})
}

func seedCloseRoundTripIssue(t *testing.T, store *Store, key string, wait any) {
	t.Helper()
	if _, err := store.Pool().Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, close_wait)
		values ($1, $1, 'LEGION', 'Waiting on checks', 'verifying', 2, 'testing', 'A', 1, $2::jsonb)`, key, wait); err != nil {
		t.Fatal(err)
	}
}

// closeEntryTimeDiff compares the changed rows with just the two seeded issue entry times erased.
// The composite row text doubles the quotes of its JSON field.
func closeEntryTimeDiff(extra, missing []string) ([]string, []string) {
	for _, rows := range [][]string{extra, missing} {
		for i, row := range rows {
			if !strings.HasPrefix(row, "row issues (LEGION-1,") && !strings.HasPrefix(row, "row issues (LEGION-2,") {
				continue
			}
			const entry = `""entered"": ""`
			before, rest, hasEntry := strings.Cut(row, entry)
			stamp, after, hasEnd := strings.Cut(rest, `""`)
			if _, err := time.Parse(time.RFC3339Nano, stamp); hasEntry && hasEnd && err == nil {
				rows[i] = before + entry + `""` + after
			}
		}
	}
	return shapeDiff(extra, missing)
}
