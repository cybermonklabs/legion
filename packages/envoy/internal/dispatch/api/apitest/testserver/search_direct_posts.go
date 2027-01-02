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
	var id string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, moved) values ($1, '{"kind":"user","id":"alice"}', $2, true) returning id::text`,
		session, body).Scan(&id); err != nil {
		t.Fatalf("write a base direct message to %s: %v", session, err)
	}
	apitest.SeedExec(t, rig.Database, "the mention of the base message "+id, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:' || $2::text, 'steer', $2)`, id, session)
	apitest.SeedExec(t, rig.Database, "the sent attempt of the base message "+id, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session)
		values ($1, 'session:' || $2::text, 1, 'steer', $2, 'sent', true)`, id, session)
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

func (rig *ReleaseOneRig) rewordMovedPost(t *testing.T, id, body string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "the new words of the moved post "+id,
		`update comments set body = $2, edited_at = now() where id = $1::uuid and moved`, id, body)
}
