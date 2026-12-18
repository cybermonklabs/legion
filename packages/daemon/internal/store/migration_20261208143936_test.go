package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepCommitsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const stepCommitsVersion = 20261208143936

// stepCommitsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const stepCommitsRelease = "the release that names the commits of each step's run"

// stepCommitsAddedFields are the fields this migration's release added to the step record the
// release before decodes: the commits its run started and ended at (record.StepRecord.StartCommit
// and EndCommit).
var stepCommitsAddedFields = []string{"StartCommit", "EndCommit"}

// 20261208143936 adds step_starts.start_commit and step_starts.end_commit, the commits the latest
// start of a place named and the end of its run named (record.StepStart.StartCommit and
// EndCommit), each the empty string for none. A start the release before left reads with no
// commit, and so does every row that release inserts after the upgrade, since it names no such
// column.
//
// The way back, the last paragraph of the migration's header (migrations.WayBack), takes the keys
// startCommit and endCommit, which the release before decodes strictly and knows nothing of, off
// each queued step_record row and off each kept start (step_starts.record), which the roll forward
// of a rollback below the release that records each step copies into a step record; it leaves every
// other key and every other row, drops the two columns, deletes the version row, and runs again
// with no error. The roll forward then runs the migration again, which gives every row the
// defaults.
//
// The control is the release before's strict decode of the end and the kept start as this release
// wrote them (decodeWithout): it refuses the commits, and after the way back it takes both.
func TestTheStepCommitsMigrationKeepsEachRowAndItsWayBackTakesTheCommitsOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepCommitsVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		tester      = "legion-legion-legion-208-tester"
		recordID    = "0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b"
		startCommit = "1111111111111111111111111111111111111111"
		endCommit   = "2222222222222222222222222222222222222222"
		commitless  = `{"id":"7a1b2c3d-4e5f-5a6b-8c7d-e8f9a0b1c2d3","task":"default","step":2,"kind":"step","role":"implementer",` +
			`"type":"implementation","agent":"legion-legion-legion-208-implementer","generation":1,"started_at":"2026-12-07T03:00:00Z"}`
	)
	started := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	testing3 := record.StepPlace{Task: "default", Kind: "step", Place: 3}
	// The release before's start names each column it writes, and none of the new ones is among
	// them.
	exec(`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
		values ('LEGION-208', 'default', 'step', 3, 1, $1, $2, 'open', $3)`, tester, started,
		`{"id":"`+recordID+`","task":"default","step":3,"kind":"step","role":"tester","type":"testing","agent":"`+tester+`","generation":1}`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the commits of each step's run: %v", err)
	}
	for _, column := range []string{"start_commit", "end_commit"} {
		if got, want := columnShape(t, store, "step_starts", column), "text nullable=NO default=''::text"; got != want {
			t.Fatalf("step_starts.%s after the migration is %q, want %q", column, got, want)
		}
	}
	if got, want := storedStepStart(t, store, testing3), (record.StepStart{Starts: 1, Agent: tester, StartedAt: started, Run: record.RunOpen}); got != want {
		t.Fatalf("the start of the release before reads as %+v, want %+v, which names no commit", got, want)
	}

	// The start and the end of the tester's run as this release writes them: the start keeps its
	// commit on the row and in its kept write, the end its own on the row, and the queued end names
	// both. Beside it stands an end that names no commit.
	exec(`update step_starts set start_commit = $1, end_commit = $2, run = 'ended',
		record = record || jsonb_build_object('startCommit', $1::text) where issue = 'LEGION-208'`, startCommit, endCommit)
	end := `{"id":"` + recordID + `","task":"default","step":3,"kind":"step","role":"tester","type":"testing","agent":"` + tester + `",` +
		`"generation":1,"session":"ses-tester","ended_at":"2026-12-07T05:00:00Z","result":"passed",` +
		`"startCommit":"` + startCommit + `","endCommit":"` + endCommit + `"}`
	if err := decodeWithout([]byte(end), record.StepRecord{}, stepCommitsAddedFields); err == nil ||
		!strings.Contains(err.Error(), `unknown field "startCommit"`) {
		t.Fatalf("the release before decoding the end %s = %v, want the strict decode's refusal of its commits", end, err)
	}
	ids := map[string]int64{}
	for name, payload := range map[string]string{"end": end, "commitless": commitless} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('step_record', 'LEGION-208', $1, 0, now(), '', '') returning id`, payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row: %v", name, err)
		}
		ids[name] = id
	}
	kept := rowsAsText(t, store, `select record::text from step_starts where issue = 'LEGION-208'`)
	if len(kept) != 1 || decodeWithout([]byte(kept[0]), record.StepRecord{}, stepCommitsAddedFields) == nil {
		t.Fatalf("control: the kept start %v decodes as the release before reads it, want it refused for its start commit", kept)
	}

	for run := 1; run <= 2; run++ {
		exec(wayBackOf(t, stepCommitsVersion, stepCommitsRelease))
		for _, column := range []string{"start_commit", "end_commit"} {
			if shape := columnShape(t, store, "step_starts", column); shape != "" {
				t.Fatalf("step_starts.%s after way back run %d is %q, want it dropped", column, run, shape)
			}
		}
		if got := timesRecorded(t, store, stepCommitsVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
		for name, queued := range map[string]string{"end": end, "commitless": commitless} {
			var payload []byte
			if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[name]).Scan(&payload); err != nil {
				t.Fatalf("read the %s row after way back run %d: %v", name, run, err)
			}
			if err := decodeWithout(payload, record.StepRecord{}, stepCommitsAddedFields); err != nil {
				t.Fatalf("the release before decoding the %s row after way back run %d = %v, want it decoded: %s", name, run, err, payload)
			}
			keptAllBut(t, "the queued "+name, queued, payload, "startCommit", "endCommit")
		}
		kept := rowsAsText(t, store, `select record::text from step_starts where issue = 'LEGION-208'`)
		if len(kept) != 1 {
			t.Fatalf("the kept starts after way back run %d = %v, want the tester's one", run, kept)
		}
		if err := decodeWithout([]byte(kept[0]), record.StepRecord{}, stepCommitsAddedFields); err != nil {
			t.Fatalf("the release before decoding the kept start after way back run %d = %v, want it decoded: %s", run, err, kept[0])
		}
		keptAllBut(t, "the kept start", `{"id":"`+recordID+`","task":"default","step":3,"kind":"step","role":"tester","type":"testing","agent":"`+tester+`","generation":1,"startCommit":"`+startCommit+`"}`,
			[]byte(kept[0]), "startCommit")
	}

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the one the way back re-armed", applied, err)
	}
	if got, want := storedStepStart(t, store, testing3), (record.StepStart{Starts: 1, Agent: tester, StartedAt: started, Run: record.RunEnded}); got != want {
		t.Fatalf("after the roll forward the start reads as %+v, want %+v, which names no commit", got, want)
	}
}
