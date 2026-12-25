package store

import (
	"context"
	"testing"
)

func TestTheQueuedWaitingForSlotNoticeIsGoneAfter20261109060737(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, dropSlotNoticeVersion-1)
	queue := func(issue, payload string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('notice', $1, $2::jsonb, 0, now(), '')`, issue, payload); err != nil {
			t.Fatalf("queue the notice of %s as the previous release wrote it: %v", issue, err)
		}
	}
	queue("LEGION-208", `{"kind":"waiting-for-slot","reason":"a person answered the question of LEGION-208; it stands 2nd of 5 in the admission line","waiting_for_slot":{"answered_at":"2026-11-08T12:00:00Z"}}`)
	queue("LEGION-209", `{"kind":"children-first","reason":"LEGION-209 waits for the children open under it"}`)

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the drop of the notice mark: %v", err)
	}

	var stranded int
	if err := store.Pool().QueryRow(ctx,
		`select count(*) from outbox where kind = 'notice' and payload->>'kind' = 'waiting-for-slot'`).Scan(&stranded); err != nil {
		t.Fatalf("count the queued waiting-for-slot notices after the migration: %v", err)
	}
	if stranded != 0 {
		t.Errorf("%d waiting-for-slot notice(s) survive the migration, want none: this release decodes neither the kind nor the payload's waiting_for_slot field, so each one fails for ever and fails every read of the project's state with it", stranded)
	}

	var kept int
	if err := store.Pool().QueryRow(ctx,
		`select count(*) from outbox where kind = 'notice' and payload->>'kind' = 'children-first' and issue = 'LEGION-209'`).Scan(&kept); err != nil {
		t.Fatalf("count the children-first notice after the migration: %v", err)
	}
	if kept != 1 {
		t.Errorf("the children-first notice of LEGION-209 stands %d time(s) after the migration, want 1: the delete takes the rows no daemon can run and no others", kept)
	}
}
