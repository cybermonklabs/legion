package asof_test

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// TestAPastReadShowsAWaitingPostToNobodyThatItOnlyNames: a direct post that waits for its keys keeps the names of its writer and
// of the agent's person. Neither lets a limited person read it, now or at a past time. The control gives the post to those two
// people, and then each of them reads it at both times. A full member reads a post of no project in any case.
func TestAPastReadShowsAWaitingPostToNobodyThatItOnlyNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const post = "7c000000-0000-4000-8000-0000000000aa"
	change := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	change(`insert into projects (key, name, default_assignee, visibility, owner) values ('DIRPUB', 'direct public', 'alice', 'public', null), ('DIRPRIV', 'direct private', 'alice', 'private', 'alice')`)
	change(`insert into comments (id, author, body, direct_session_id, created_at) values ($1, '{"kind":"user","id":"carol"}', 'Words.', 'an-agent', '2026-11-01T00:00:00Z')`, post)
	change(`insert into events (type, actor, payload, notify, seq, created_at) values ('comment.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text, 'body', 'Words.'), false, 1, '2026-11-01T00:00:00Z')`, post)
	// The event is for everybody here, so that what a reader misses is the post.
	withoutStamps := func(statement string) {
		t.Helper()
		if err := storetest.RunScript(t.Context(), database.Pool, `begin; set local session_replication_role = replica; `+statement+`; commit`); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	withoutStamps(`update events set subject_project = 'DIRPUB', owner = null, parties = null, target_project_keys = '{}', target_owner_required = false, target_parties = '{}' where type = 'comment.created'`)
	request := storetest.Request(t, database).Pool
	cut := mustCut(t, "2026-11-10T00:00:00Z")

	const named = `writer_person = 'carol', recipient_person = 'bob', writer_project = 'DIRPRIV', recipient_project = 'DIRPRIV', recipient_decided = 'seen'`
	for _, state := range []struct {
		name, keys string
		reads      bool
	}{
		{"without keys", `project_key = null, owner = null, parties = null, target_project_keys = null`, false},
		{"control: with the two as its people", `project_key = null, owner = 'person:carol', parties = '{person:bob,person:carol}', target_project_keys = '{}', target_owner_required = false, target_parties = '{}'`, true},
	} {
		withoutStamps(`update comments set ` + state.keys + `, ` + named)
		for _, reader := range []struct {
			viewer store.Viewer
			reads  bool
		}{
			{store.Viewer{Person: "carol", Sees: []string{"DIRPUB"}}, state.reads},
			{store.Viewer{Person: "bob", Sees: []string{"DIRPUB"}}, state.reads},
			{store.Viewer{Person: "dave", Open: true, Sees: []string{"DIRPUB", "DIRPRIV"}}, true},
		} {
			ctx := store.WithViewer(t.Context(), reader.viewer)
			now, past := false, false
			if err := request.QueryRow(ctx, `select exists (select from comments where id = $1::uuid)`, post).Scan(&now); err != nil {
				t.Fatal(err)
			}
			if err := request.QueryRow(asof.WithCut(ctx, cut), `select exists (select from comments where id = $1::uuid)`, post).Scan(&past); err != nil {
				t.Fatal(err)
			}
			if got, want := fmt.Sprintf("now %t, at the past time %t", now, past), fmt.Sprintf("now %[1]t, at the past time %[1]t", reader.reads); got != want {
				t.Errorf("%s: %s reads the post %s, want %s", state.name, reader.viewer.Person, got, want)
			}
		}
	}
}
