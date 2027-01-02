//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (rig *DirectPostRig) BaseDirectMessage(t *testing.T, session, body string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := rig.Database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ($1::jsonb, $2, $3) returning id::text`,
		`{"kind":"user","id":"alice"}`, body, "session:"+session).Scan(&id); err != nil {
		t.Fatalf("write a base direct message to %s: %v", session, err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', $2, 'sent')`, id, session); err != nil {
		t.Fatalf("write the sent attempt of the base message %s: %v", id, err)
	}
	return id
}

func (rig *DirectPostRig) GiveSearchableText(t *testing.T, posts map[string]string) {
	t.Helper()
	for what, id := range posts {
		if _, err := rig.Database.Pool.Exec(context.Background(), `
			update comments set search = search_vector('', search_text(body)) where id = $1::uuid`, id); err != nil {
			t.Fatalf("give %s a search vector: %v", what, err)
		}
		if _, err := rig.Database.Pool.Exec(context.Background(), `
			insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'comment', c.id::text, null, 'REL', 0, 0, c.created_at, c.body, 'event', search_vector('', search_text(c.body))
			  from comments c where c.id = $1::uuid`, id); err != nil {
			t.Fatalf("write the keyword table's version of %s: %v", what, err)
		}
	}
}

func (rig *ReleaseOneRig) drainSearchItems(t *testing.T) {
	t.Helper()
	for {
		taken, err := rig.Database.DrainSearchItemsQueue(context.Background(), versions.HeadForm)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken < store.SearchItemsQueueBatch {
			return
		}
	}
}

func (rig *ReleaseOneRig) baseEditOfAMovedPost(t *testing.T, id, body string) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`update `+apitest.BaseWriteMarker+` messages set body = $2, edited_at = now() where id = $1::uuid`, id, body); err != nil {
		t.Fatalf("edit the moved post %s as a base process does: %v", id, err)
	}
}
