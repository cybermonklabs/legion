package admit

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rowRuleCase is one issue of the reading below: a started root of a live tree of its own,
// standing in one phase of the workflow, with whether the fixture gives it a row and whether it
// holds one after the pass.
type rowRuleCase struct {
	key string
	// stands is the phase its record carries, and from the phase a hold came from, which is
	// the phase its work stands at (record.StandsAt).
	stands phase.Phase
	from   phase.Phase
	// status is the Dispatch status an issue in that phase shows.
	status string
	// seeded gives the issue one of the cap's rows before the pass, as the daemon's own start
	// of it did under the release this change replaces.
	seeded bool
	// holds is whether it holds a row once the pass has read it.
	holds bool
	why   string
}

// rowRuleRoot records one case as a root of a live tree of its own: its record, its Dispatch
// mirror row and its tree lifecycle, open under the workflow. A root of its own tree is what
// each case is, so no case can be answered by the tree of another, and none of them registers a
// design gate, so no first phase of any of them is in the waiting line.
func rowRuleRoot(t *testing.T, pool *pgxpool.Pool, row rowRuleCase, rank string) {
	t.Helper()
	stands := record.Issue{Key: row.key, Tree: row.key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: row.key, Phase: row.stands, Generation: 1,
		Status: row.status, DispatchStatus: row.status, Rank: rank, HandedOver: true, LastDispatchSeq: 1}
	if row.from != "" {
		stands.Hold = &record.Hold{From: row.from}
	}
	if row.stands == phase.AwaitingPerson {
		stands.Awaiting = &record.Awaiting{Ask: "ask-" + row.key, Since: record.EventMark{Seq: 5}}
	}
	if row.stands == phase.Held && row.from == "" {
		// The upgrade preserves a legacy hold with no known origin on the task at no act.
		stands.Phase = phase.Admitted
		putIssue(t, pool, stands)
		seedDefaultPlan(t, pool, row.key, 1)
		stands = issue(t, pool, row.key)
		stands.Phase, stands.Hold = phase.Held, &record.Hold{}
		inTx(t, pool, func(tx pgx.Tx) {
			ctx := t.Context()
			if _, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_origin_unknown = true
				where issue = $1 and generation = 1 and task = 'default'`, row.key); err != nil {
				t.Fatalf("seed the migrated hold of %s: %v", row.key, err)
			}
			if err := writesAsSeeded(ctx, tx, record.NewStore(), stands); err != nil {
				t.Fatalf("reconcile the migrated hold of %s: %v", row.key, err)
			}
		})
	} else {
		putIssue(t, pool, stands)
	}
	seedMirror(t, pool, row.key, row.status)
	seedLifecycle(t, pool, row.key)
	if row.seeded {
		takeSlot(t, pool, row.key)
	}
}

// Runnable phases keep rows, including accepting, retro and merging. Actual person waits
// reserve none. A hold keeps the row of the phase it came from (record.StandsAt), unless it is
// a parent held before its retro for its children. The first pass restores rows for legacy
// working phases and releases the person's row. Subsequent phase work keeps the original
// permits and rows; only new work waits for capacity.
func TestRunnablePhasesHoldASlotAndPersonWaitsReleaseIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	rows := []rowRuleCase{
		{key: "LEGION-410", stands: phase.Admitted, status: "in_progress", seeded: true, holds: true,
			why: "the daemon started the root's architect on this row and its design is being written"},
		{key: "LEGION-411", stands: phase.AwaitingPerson, status: "in_progress", seeded: true,
			why: "a person wait releases capacity without ending the run's permit"},
		{key: "LEGION-412", stands: phase.Planning, status: "in_progress", seeded: true, holds: true,
			why: "a worker is writing the change"},
		{key: "LEGION-413", stands: phase.Implementing, status: "in_progress", seeded: true, holds: true,
			why: "a worker is writing the change"},
		{key: "LEGION-414", stands: phase.Testing, status: "testing", seeded: true, holds: true,
			why: "a worker is writing the change"},
		{key: "LEGION-415", stands: phase.Reviewing, status: "needs_review", seeded: true, holds: true,
			why: "reviewing keeps a row: its outcome can send the change back to be written again"},
		{key: "LEGION-416", stands: phase.Held, from: phase.Implementing, status: "in_progress", seeded: true, holds: true,
			why: "a hold leaves the work where it stood, and implementing keeps a row"},
		{key: "LEGION-417", stands: phase.Held, status: "in_progress", seeded: true, holds: true,
			why: "a hold the record names no phase for keeps a row: the daemon knows only that the issue is held"},
		{key: "LEGION-418", stands: phase.Held, from: phase.Merging, status: "in_progress", holds: true,
			why: "a hold from merging keeps merging's row"},
		{key: "LEGION-420", stands: phase.Accepting, status: "needs_review", seeded: true, holds: true,
			why: "accepting is runnable work"},
		{key: "LEGION-421", stands: phase.Retro, status: "retro", seeded: true, holds: true,
			why: "a runnable retro counts once"},
		{key: "LEGION-422", stands: phase.Merging, status: "retro", seeded: true, holds: true,
			why: "a runnable merge counts once"},
		{key: "LEGION-430", stands: phase.Accepting, status: "needs_review", holds: true,
			why: "the release restores a legacy accepting run's row"},
		{key: "LEGION-431", stands: phase.Retro, status: "retro", holds: true,
			why: "the release restores a legacy retro's row"},
		{key: "LEGION-432", stands: phase.Merging, status: "retro", holds: true,
			why: "the release restores a legacy merger's row"},
	}
	var seeded, want []string
	for index, row := range rows {
		rowRuleRoot(t, pool, row, string(rune('a'+index)))
		if row.seeded {
			seeded = append(seeded, row.key)
		}
		if row.holds {
			want = append(want, row.key)
		}
	}
	// The cap is the rows the rule keeps, so it stands full from the first pass on: no row this
	// reading frees is handed to anything, and the waiting line below is held by the cap alone.
	admission := quiet(t, len(want))

	tick(t, pool, admission, "the first reading")

	assertRowHolders(t, pool, want...)
	for _, row := range rows {
		if held := holdsSlot(t, pool, row.key); held != row.holds {
			t.Fatalf("after the pass %s in %s holds one of the cap's rows = %t, want %t: %s", row.key, row.stands, held, row.holds, row.why)
		}
	}
	var deleted []string
	for _, key := range seeded {
		if !holdsSlot(t, pool, key) {
			deleted = append(deleted, key)
		}
	}
	if gone := []string{"LEGION-411"}; !slices.Equal(deleted, gone) {
		t.Fatalf("the pass deleted the rows of %v, want %v: only the person wait releases capacity", deleted, gone)
	}

	// Sending work back to implementing keeps the same run and row.
	before := slots(t, pool)
	for _, key := range []string{"LEGION-420", "LEGION-421"} {
		back := issue(t, pool, key)
		back.Phase, back.Status, back.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, back)
		oweMemberStart(t, pool, key, key, phase.Implementing)
	}
	seedWaiting(t, pool, "LEGION-440", "z")

	tick(t, pool, admission, "the work that came back")

	assertWaiting(t, pool, []string{"LEGION-440"})
	assertSlots(t, pool, before)
	assertRowHolders(t, pool, want...)

	// Only the new root competes for capacity. One finishing run lets it start.
	closeTree(t, pool, admission, "planning-closed", "LEGION-412", "c")
	if !holdsSlot(t, pool, "LEGION-440") || !record.Continues(issue(t, pool, "LEGION-440")) {
		t.Fatalf("the rows after one freed = %#v, want LEGION-440 admitted for the first time", slots(t, pool))
	}
	closeTree(t, pool, admission, "testing-closed", "LEGION-414", "e")
	assertWaiting(t, pool, nil)
}
