package main

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const releaseOneOwnerlessSubtest = "no_ownerless_comment_names_an_owned_item"

func requireNoOwnerlessCommentNamesAnOwnedItem(t *testing.T, database *store.Store) {
	t.Helper()
	t.Run(releaseOneOwnerlessSubtest, func(t *testing.T) {
		named, err := releaseOneOwnerlessNames(database)
		if err != nil {
			t.Fatalf("read each comment of no owner that names an owned item: %v", err)
		}
		for _, one := range named {
			t.Errorf("an ownerless comment names an owned item: %s", one)
		}
	})
}

type releaseOneOwnerlessReadings struct {
	mu    sync.Mutex
	read  int
	named []string
}

func (r *releaseOneOwnerlessReadings) readRoll(t *testing.T, database *store.Store) {
	t.Helper()
	t.Cleanup(func() {
		named, err := releaseOneOwnerlessNames(database)
		if err != nil {
			t.Errorf("read the roll's comments of no owner that name an owned item: %v", err)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.read++
		r.named = append(r.named, named...)
	})
}

func (r *releaseOneOwnerlessReadings) require(t *testing.T, rolls int) {
	t.Helper()
	t.Run(releaseOneOwnerlessSubtest, func(t *testing.T) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, one := range r.named {
			t.Errorf("an ownerless comment names an owned item: %s", one)
		}
		if r.read < rolls {
			t.Errorf("%d of the test's %d rolls recorded a reading of their comments of no owner, want each of them", r.read, rolls)
		}
	})
}

func releaseOneOwnerlessNames(database *store.Store) ([]string, error) {
	rows, err := database.Pool.Query(context.Background(), `
		select concat_ws(' ', 'comment ' || c.id::text,
		       case when c.ask_id is not null then 'holds ask_id ' || c.ask_id::text end,
		       case when parent.issue_key is not null or parent.artifact_id is not null
		            then 'replies to comment ' || parent.id::text || coalesce(' of issue ' || parent.issue_key, ' of document ' || parent.artifact_id::text) end)
		from comments c
		left join comments parent on parent.id = c.reply_to
		where c.issue_key is null and c.artifact_id is null
		  and (c.ask_id is not null or parent.issue_key is not null or parent.artifact_id is not null)
		order by c.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
