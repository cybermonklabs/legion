package store

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// deliveryBackgroundHoldVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const deliveryBackgroundHoldVersion = 20261206135428

// The background hold of a pending task (supervise.Delivery.BackgroundHold) reaches the store with
// the delivery and comes back from it whole, as a restart reads it: a holder lost on the way would
// leave the held claim's record naming no hold, and an episode or a queued notice lost would send
// the holder a second notice for a hold that stands. The hold
// follows its task to a new delivery id, as a take-back's rotation writes it, a report that named
// no known kind holds the task with no kinds, and a write of the same task with no hold clears
// every column of the hold it had, rather than leaving it to the delivery id's fence. The delivery
// with no hold reads back with none, and the holder generation at the top of bigint fits.
func TestAPendingTaskKeepsItsBackgroundHoldThroughAWriteAndARead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	hold := supervise.BackgroundHold{
		Holder: "legion-LEGION-209-tester", HolderGeneration: math.MaxInt64,
		Kinds: []string{"async-job", "claude-background-task", "subagent"}, Since: at(0), Episode: "episode-one",
	}
	queued := hold
	queued.NoticeQueued = true
	emptyKinds := queued
	emptyKinds.Kinds = nil
	for _, tc := range []struct {
		name string
		id   string
		hold *supervise.BackgroundHold
	}{
		{"no hold", "delivery-1", nil},
		{"opened", "delivery-1", &hold},
		{"notice queued", "delivery-1", &queued},
		{"the same task under another id", "delivery-2", &queued},
		{"no known kinds", "delivery-2", &emptyKinds},
		{"cleared on the same delivery", "delivery-2", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := c
			want.Pending = &supervise.Delivery{ID: tc.id, Task: "Implement the plan.", Phase: phase.Implementing,
				Generation: 4, QueuedAt: at(1), BackgroundHold: tc.hold}
			if err := st.PutDelivery(ctx, c.Token, *want.Pending); err != nil {
				t.Fatalf("put delivery: %v", err)
			}
			sameClaim(t, onlyClaim(t, st), want)
			if tc.hold != nil {
				if got := rowsAsText(t, st, `select background_delivery_id from pending_task_deliveries`); got[0] != tc.id {
					t.Fatalf("hold written for %q, want %q", got[0], tc.id)
				}
			} else if got := rowsAsText(t, st, `select (background_holder = '' and background_holder_generation = 0
				and background_kinds = '' and background_since is null and background_episode = ''
				and not background_notice_queued and background_delivery_id = '')::text from pending_task_deliveries`); got[0] != "true" {
				t.Fatalf("the write without a hold cleared every hold column = %s, want true", got[0])
			}
		})
	}
}

// A daemon of the release before writes the claim's next task over the row of a held one naming
// none of the hold's columns, its upsert on claim_token, which leaves the hold of the task it
// replaced on the row. The store reads a hold only under the delivery id it was written for
// (background_delivery_id), so the new task holds none. The negative control is that fence
// removed from scanClaim, where the new task reads back holding the old task's hold.
func TestAHoldWrittenForAnotherDeliveryReadsAsNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	d := supervise.Delivery{ID: "delivery-held", Task: "Implement it.", Phase: phase.Implementing, QueuedAt: at(1),
		BackgroundHold: &supervise.BackgroundHold{Holder: "legion-LEGION-209-tester", HolderGeneration: 4,
			Kinds: []string{"async-job"}, Since: at(0), Episode: "episode-held", NoticeQueued: true}}
	if err := st.PutDelivery(ctx, c.Token, d); err != nil {
		t.Fatalf("put held task: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, 'delivery-replacement', 'Implement the next task.', 'implementing', 5, $2)
		on conflict (claim_token) do update set delivery_id = excluded.delivery_id, task = excluded.task,
		phase = excluded.phase, generation = excluded.generation, queued_at = excluded.queued_at`, string(c.Token), at(2)); err != nil {
		t.Fatalf("upsert as the release before does: %v", err)
	}
	if got := rowsAsText(t, st, `select background_delivery_id || ' ' || background_episode from pending_task_deliveries`); got[0] != "delivery-held episode-held" {
		t.Fatalf("the earlier upsert left %q, want the old hold columns still present", got)
	}
	if got := onlyClaim(t, st).Pending; got == nil || got.ID != "delivery-replacement" || got.BackgroundHold != nil {
		t.Fatalf("replacement task = %+v, want delivery-replacement with no background hold", got)
	}
}

// 20261206135428 adds the seven columns of a pending task's background hold to
// pending_task_deliveries, each with its default: the task the upgrade finds, and one the release
// before inserts after it naming none of them, hold no hold. The way back the header gives drops
// the seven and deletes the migration's version row, runs again with no error, and leaves a row
// the release before can write; the roll forward then runs the migration again, which adds the
// columns again with no hold on the task, though a hold stood on it before the way back.
func TestTheDeliveryBackgroundHoldMigrationRunsForwardAndBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, deliveryBackgroundHoldVersion-1)
	const columns = `select column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, 'null')
		from information_schema.columns where table_schema = current_schema() and table_name = 'pending_task_deliveries'
		and column_name like 'background_%' order by column_name`
	if got := rowsAsText(t, st, columns); len(got) != 0 {
		t.Fatalf("hold columns before the migration = %q, want none", got)
	}
	// The claim is written as the release before writes it, naming each column it writes: this
	// release's PutClaim names columns that migrations above this one add.
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, 0, 0, 0)`,
		string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.Session, c.SessionFile, string(c.State)); err != nil {
		t.Fatalf("put claim before the migration: %v", err)
	}
	const insert = `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, $2, 'Implement it.', 'implementing', 4, $3)`
	if _, err := st.pool.Exec(ctx, insert, string(c.Token), "delivery-before", at(1)); err != nil {
		t.Fatalf("write task in the earlier schema: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate forward: %v", err)
	}
	wantColumns := []string{
		"background_delivery_id text NO ''::text",
		"background_episode text NO ''::text",
		"background_holder text NO ''::text",
		"background_holder_generation bigint NO 0",
		"background_kinds text NO ''::text",
		"background_notice_queued boolean NO false",
		"background_since timestamp with time zone YES null",
	}
	if got := rowsAsText(t, st, columns); !reflect.DeepEqual(got, wantColumns) {
		t.Fatalf("hold columns and defaults = %q, want %q", got, wantColumns)
	}
	if got := onlyClaim(t, st).Pending; got == nil || got.ID != "delivery-before" || got.BackgroundHold != nil {
		t.Fatalf("upgraded task = %+v, want delivery-before with no hold", got)
	}
	if _, err := st.pool.Exec(ctx, `delete from pending_task_deliveries where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, insert, string(c.Token), "delivery-after", at(2)); err != nil {
		t.Fatalf("insert as the earlier release after the migration: %v", err)
	}
	if got := onlyClaim(t, st).Pending; got == nil || got.ID != "delivery-after" || got.BackgroundHold != nil {
		t.Fatalf("earlier release's inserted task = %+v, want delivery-after with no hold", got)
	}
	d := *onlyClaim(t, st).Pending
	d.BackgroundHold = &supervise.BackgroundHold{Holder: c.Token, HolderGeneration: 4,
		Kinds: []string{"subagent"}, Since: at(0), Episode: "episode-before-rollback", NoticeQueued: true}
	if err := st.PutDelivery(ctx, c.Token, d); err != nil {
		t.Fatalf("record a hold before the way back: %v", err)
	}
	back := wayBackOf(t, deliveryBackgroundHoldVersion, "the pending task's background hold")
	for range 2 {
		if _, err := st.pool.Exec(ctx, back); err != nil {
			t.Fatalf("run the way back: %v", err)
		}
	}
	if got := rowsAsText(t, st, columns); len(got) != 0 {
		t.Fatalf("hold columns after the way back = %q, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, deliveryBackgroundHoldVersion); got[0] != "0" {
		t.Fatalf("migration's version rows after the way back = %s, want none", got[0])
	}
	if _, err := st.pool.Exec(ctx, `update pending_task_deliveries set task = 'Implement the next part.' where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatalf("write an earlier-release column after the way back: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := onlyClaim(t, st).Pending; got == nil || got.ID != "delivery-after" || !strings.Contains(got.Task, "next part") || got.BackgroundHold != nil {
		t.Fatalf("task after roll-forward = %+v, want the earlier release's task with no hold", got)
	}
}
