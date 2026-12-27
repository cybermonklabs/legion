package access

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestDirectPostPartiesSQLMatchesThreadParties: DirectPostPartiesSQL reads each post of a
// conversation of no issue and no document between the parties graphstore.ThreadParties gives
// its root row: the root's author as graphstore.AuthorOf names it (a person by their canonical
// login, a session by its id, a personal token's owner by theirs) and the session that owns the
// root. A root by a person, a root by a person whose login is written in mixed case with spaces
// around it, a root by a session and a root by a personal token's owner are read so, and so is a
// reply in the first and in the third, whose own author is someone else; a carried post to a role
// that no session owns is read with its author alone. SQL that read the reply's author rather than
// its root's fails each reply's row.
func TestDirectPostPartiesSQLMatchesThreadParties(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	type post struct {
		what, id, author string
		session, role    *string
		replyTo          *string
	}
	byPerson, byMixedCase, bySession, byOwner, carried := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	posts := []post{
		{what: "a root a person wrote", id: byPerson, author: `{"kind":"user","id":"alice@example.com"}`, session: new("s-one")},
		{what: "a session's reply to the person's root", id: uuid.NewString(), author: `{"kind":"session","id":"s-two"}`, session: new("s-one"), replyTo: &byPerson},
		{what: "a root a person wrote under a mixed-case login", id: byMixedCase, author: `{"kind":"user","id":"  Erin@Example.COM "}`, session: new("s-six")},
		{what: "a root a session wrote", id: bySession, author: `{"kind":"session","id":"s-three"}`, session: new("s-four")},
		{what: "a person's reply to the session's root", id: uuid.NewString(), author: `{"kind":"user","id":"bob@other.example"}`, session: new("s-four"), replyTo: &bySession},
		{what: "a root a personal token's owner wrote", id: byOwner, author: `{"kind":"session","owner":" Carol@Example.com"}`, session: new("s-five")},
		{what: "a carried post to a role no session owns", id: carried, author: `{"kind":"user","id":"dave@example.com"}`, role: new("role:r-one")},
	}
	roots := map[string]post{}
	for _, row := range posts {
		if _, err := database.Pool.Exec(ctx, `
			insert into comments (id, direct_session_id, carried_role, reply_to, author, body, send_key_form)
			values ($1, $2, $3, $4, $5::jsonb, 'A post of a conversation of no issue.', 'message')`,
			row.id, row.session, row.role, row.replyTo, row.author); err != nil {
			t.Fatalf("write %s: %v", row.what, err)
		}
		if row.replyTo == nil {
			roots[row.id] = row
		}
	}
	for _, row := range posts {
		root := row
		if row.replyTo != nil {
			root = roots[*row.replyTo]
		}
		var author model.Actor
		if err := json.Unmarshal([]byte(root.author), &author); err != nil {
			t.Fatalf("decode the author of %s's root: %v", row.what, err)
		}
		var target *string
		if root.session != nil {
			target = new(graphstore.PartySession(*root.session))
		}
		want := graphstore.ThreadParties(author, target)
		var got []string
		if err := database.Pool.QueryRow(ctx, `select `+DirectPostPartiesSQL("$1::uuid"), row.id).Scan(&got); err != nil {
			t.Fatalf("read the parties of %s: %v", row.what, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("DirectPostPartiesSQL of %s = %q, want ThreadParties' %q", row.what, got, want)
		}
	}
}
