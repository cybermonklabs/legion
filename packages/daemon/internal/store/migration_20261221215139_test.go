package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepPullRequestVersion is the version of the migration this file tests.
const stepPullRequestVersion = 20261221215139

// stepPullRequestRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const stepPullRequestRelease = "the release that names the pull request of each step's run"

// stepPullRequestAddedFields are the fields this migration's release added to the step record the
// release before decodes: the pull request its run worked on (record.StepRecord.StepPullRequest,
// whose two members are the payload's own `repo` and `pull_request`).
var stepPullRequestAddedFields = []string{"StepPullRequest"}

// 20261221215139 changes no table: its release names the pull request of each step's run on the
// step records it queues, under the payload's keys `repo` and `pull_request`, which the release
// before decodes strictly and knows nothing of. The migration carries that release's way back, the
// last paragraph of its header (migrations.WayBack): it takes the two keys off queued step_record
// rows of the rolling-back project, leaves every other key and project, deletes the version row,
// and runs again with no error. The roll forward applies the migration again.
//
// The control is the release before's strict decode of an end as this release queues it
// (decodeWithout): it refuses the pull request, and after the way back it takes the row. A row
// that names no pull request decodes before and after, and keeps every key.
func TestTheStepPullRequestWayBackTakesThePullRequestOffEachQueuedRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepPullRequestVersion-1)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the pull request of each step's run: %v", err)
	}
	if got := timesRecorded(t, store, stepPullRequestVersion); got != 1 {
		t.Fatalf("the version rows of the migration after it applied = %d, want one", got)
	}
	const (
		named = `{"id":"0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b","task":"default","step":3,"kind":"step","role":"tester",` +
			`"type":"testing","agent":"legion-legion-legion-208-tester","generation":1,"session":"ses-tester",` +
			`"ended_at":"2026-12-20T05:00:00Z","result":"passed","repo":"sjawhar/legion","pull_request":42}`
		unnamed = `{"id":"7a1b2c3d-4e5f-5a6b-8c7d-e8f9a0b1c2d3","task":"default","step":2,"kind":"step","role":"implementer",` +
			`"type":"implementation","agent":"legion-legion-legion-208-implementer","generation":1,"started_at":"2026-12-20T03:00:00Z"}`
	)
	if err := decodeWithout([]byte(named), record.StepRecord{}, stepPullRequestAddedFields); err == nil ||
		!strings.Contains(err.Error(), `unknown field "repo"`) {
		t.Fatalf("the release before decoding the end %s = %v, want the strict decode's refusal of its pull request", named, err)
	}
	ids := map[string]int64{}
	for name, payload := range map[string]string{"named": named, "unnamed": unnamed} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('step_record', 'LEGION-208', $1, 0, now(), '', '') returning id`, payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row: %v", name, err)
		}
		ids[name] = id
	}
	var otherID int64
	if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('step_record', 'OTHER-1', $1, 0, now(), '', '') returning id`, named).Scan(&otherID); err != nil {
		t.Fatalf("queue the other project's named row: %v", err)
	}

	wayBack := strings.ReplaceAll(wayBackOf(t, stepPullRequestVersion, stepPullRequestRelease), "<PROJECT>", "LEGION")
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, wayBack); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := timesRecorded(t, store, stepPullRequestVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
		for name, queued := range map[string]string{"named": named, "unnamed": unnamed} {
			var payload []byte
			if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[name]).Scan(&payload); err != nil {
				t.Fatalf("read the %s row after way back run %d: %v", name, run, err)
			}
			if err := decodeWithout(payload, record.StepRecord{}, stepPullRequestAddedFields); err != nil {
				t.Fatalf("the release before decoding the %s row after way back run %d = %v, want it decoded: %s", name, run, err, payload)
			}
			keptAllBut(t, "the queued "+name, queued, payload, "repo", "pull_request")
		}
		var other []byte
		if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, otherID).Scan(&other); err != nil {
			t.Fatalf("read the other project's row after way back run %d: %v", run, err)
		}
		keptAllBut(t, "the other project's queued record", named, other)
	}

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the one the way back re-armed", applied, err)
	}
}
