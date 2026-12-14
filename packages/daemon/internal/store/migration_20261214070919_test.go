package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// mergeForwardConflictVersion is the version of the migration this file tests.
const mergeForwardConflictVersion = 20261214070919

// mergeForwardConflictRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const mergeForwardConflictRelease = "the release that keeps a merge forward's notice to the architect while its conflict is owed"

// mergeForwardConflictNoticeFields are the fields this migration's release added to the notice
// payload the release before decodes: the conflict a merge forward's checks-red notice tells
// (record.Notice.Conflict).
var mergeForwardConflictNoticeFields = []string{"Conflict"}

// 20261214070919 changes no table. Its release writes the key `conflict` on the checks-red notice a
// merge forward queues for the architect (record.Notice.Conflict), which the release before decodes
// strictly and knows nothing of. The way back, the last paragraph of the migration's header
// (migrations.WayBack), takes that key off each queued notice and leaves every other key of it. It
// leaves an ordinary checks-red notice as it was queued, and the key `conflict` of a conflict
// notice to a worker (record.RoleMessage.Conflict), which the release before reads. It deletes the
// version row and runs again with no error, and the roll forward then records the migration again.
// Each block runs as one exec, the simple protocol a psql run uses.
//
// The control is the release before's strict decode of the notice as this release queues it
// (decodeWithout): it refuses the conflict, and after the way back it takes the row.
func TestTheWayBackOfAMergeForwardNoticesConflictLeavesWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const notice = `{"kind":"checks-red","role":"architect","phase":"merging",` +
		`"reason":"the head c0de conflicts with main (merge-next): the merger is asked to merge main forward, and the issue stays in merging",` +
		`"conflict":{"generation":1,"phase":"merging","repo":"acme/widgets","number":86,"head":"c0de"}}`
	const ordinary = `{"kind":"checks-red","role":"architect","phase":"testing","reason":"CI is red at head: pytest"}`
	const toTheTester = `{"role":"legion-legion-legion-208-tester",` +
		`"body":"Pull request https://github.com/acme/widgets/pull/86 at c0de conflicts with main. No merge forward request is open.",` +
		`"conflict":{"generation":1,"phase":"testing","repo":"acme/widgets","number":86,"head":"c0de"}}`
	if err := decodeWithout([]byte(notice), record.Notice{}, mergeForwardConflictNoticeFields); err == nil ||
		!strings.Contains(err.Error(), `unknown field "conflict"`) {
		t.Fatalf("the release before decoding the merge forward's notice %s = %v, want the strict decode's refusal of its conflict", notice, err)
	}
	queued := []struct{ name, kind, payload string }{
		{"the merge forward's notice", "notice", notice},
		{"an ordinary checks-red notice", "notice", ordinary},
		{"the conflict notice to the tester", "role_message", toTheTester},
	}
	ids := make([]int64, len(queued))
	for i, row := range queued {
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, row.kind, row.payload).Scan(&ids[i]); err != nil {
			t.Fatalf("queue %s: %v", row.name, err)
		}
	}

	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, wayBackOf(t, mergeForwardConflictVersion, mergeForwardConflictRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := timesRecorded(t, store, mergeForwardConflictVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
		payloads := make([][]byte, len(queued))
		for i, row := range queued {
			if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[i]).Scan(&payloads[i]); err != nil {
				t.Fatalf("read %s after way back run %d: %v", row.name, run, err)
			}
		}
		if err := decodeWithout(payloads[0], record.Notice{}, mergeForwardConflictNoticeFields); err != nil {
			t.Fatalf("the release before decoding the merge forward's notice after way back run %d = %v, want it decoded: %s", run, err, payloads[0])
		}
		keptAllBut(t, queued[0].name, notice, payloads[0], "conflict")
		keptAllBut(t, queued[1].name, ordinary, payloads[1])
		keptAllBut(t, queued[2].name, toTheTester, payloads[2])
	}

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the one the way back re-armed", applied, err)
	}
	if got := timesRecorded(t, store, mergeForwardConflictVersion); got != 1 {
		t.Fatalf("the version rows of the migration after the roll forward = %d, want one", got)
	}
}
