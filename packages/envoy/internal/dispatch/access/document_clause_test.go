package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDocumentClauseAndItemClauseAnswerAsItemOwnerClauseOverEveryOwner(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values
			('ses_priv', 'PRIV', true, 'carol@example.com', array['PRIV']),
			('ses_pub_carol', 'PUB', true, 'carol@example.com', array['PUB']);
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('PRIV-1', 'PRIV', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"olga@example.com"}');
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PUB', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"olga@example.com"}');
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('ses_priv', 'plan', 'plan.md', 'doc', '{"kind":"session","id":"ses_priv"}');
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('ses_pub_carol', 'shot', 'shot.png', 'image', '{"kind":"session","id":"ses_pub_carol"}');
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('ses_unplaced', 'party', 'party.png', 'image', '{"kind":"user","id":"bob@other.example"}');
		insert into comments (id, issue_key, artifact_id, author, body)
		select gen_random_uuid(), null, id, created_by, slug from artifacts
		union all select gen_random_uuid(), key, null, created_by, key from issues;
		insert into asks (id, issue_key, artifact_id, author, question)
		select gen_random_uuid(), null, id, created_by, slug from artifacts
		union all select gen_random_uuid(), key, null, created_by, key from issues;
	`); err != nil {
		t.Fatalf("seed the documents, and a comment and an ask on each document and on the issue: %v", err)
	}
	callers := map[string]model.Actor{
		"alice": cookie(alice), "bob": cookie(bob), "carol's token naming PRIV": personalToken(carol, "PRIV"),
		"bob's token naming PRIV": personalToken(bob, "PRIV"),
	}
	viewers := map[string]model.Viewer{"the server": *model.ServerViewer}
	for name, actor := range callers {
		viewer, err := Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", name, err)
		}
		viewers[name] = viewer
	}
	want := map[string]map[string]bool{
		"PRIV-1": {"alice": false, "bob": true, "carol's token naming PRIV": true, "bob's token naming PRIV": true, "the server": true},
		"spec":   {"alice": false, "bob": true, "carol's token naming PRIV": true, "bob's token naming PRIV": true, "the server": true},
		"notes":  {"alice": true, "bob": false, "carol's token naming PRIV": true, "bob's token naming PRIV": false, "the server": true},
		"plan":   {"alice": false, "bob": true, "carol's token naming PRIV": true, "bob's token naming PRIV": true, "the server": true},
		"shot":   {"alice": true, "bob": false, "carol's token naming PRIV": true, "bob's token naming PRIV": false, "the server": true},
		"party":  {"alice": true, "bob": true, "carol's token naming PRIV": true, "bob's token naming PRIV": true, "the server": true},
	}
	owned := []struct {
		kind, clause, owner, rows string
		owners                    int
	}{
		{"document", DocumentClause("a", "$1"), ItemOwnerClause("a.issue_key", "a.id", "$1"), "(select *, slug as label from artifacts) a", len(want) - 1},
		{"comment", ItemClause("c", "$1"), ItemOwnerClause("c.issue_key", "c.artifact_id", "$1"), "(select *, body as label from comments) c", len(want)},
		{"ask", ItemClause("k", "$1"), ItemOwnerClause("k.issue_key", "k.artifact_id", "$1"), "(select *, question as label from asks) k", len(want)},
	}
	type row struct{ kind, owner string }
	read := func(viewer model.Viewer) map[row][2]bool {
		t.Helper()
		answers := map[row][2]bool{}
		for _, one := range owned {
			rows, err := database.Pool.Query(ctx, `select label, `+one.clause+`, `+one.owner+` from `+one.rows, viewerArg(t, viewer))
			if err != nil {
				t.Fatalf("read each %s: %v", one.kind, err)
			}
			var owner string
			var clause, itemOwner bool
			if _, err := pgx.ForEachRow(rows, []any{&owner, &clause, &itemOwner}, func() error {
				answers[row{one.kind, owner}] = [2]bool{clause, itemOwner}
				return nil
			}); err != nil {
				t.Fatalf("read each %s: %v", one.kind, err)
			}
		}
		return answers
	}
	for name, viewer := range viewers {
		answers := read(viewer)
		for _, one := range owned {
			answered := 0
			for of := range answers {
				if of.kind == one.kind {
					answered++
				}
			}
			if answered != one.owners {
				t.Fatalf("%s reads %d %ss, want the %d of the seed", name, answered, one.kind, one.owners)
			}
		}
		for of, answer := range answers {
			if answer[0] != answer[1] {
				t.Errorf("%s reads the %s of %s: its clause %t, ItemOwnerClause %t", name, of.kind, of.owner, answer[0], answer[1])
			}
			if expected, ok := want[of.owner][name]; !ok || answer[0] != expected {
				t.Errorf("%s reads the %s of %s: its clause %t, want %t (known %t)", name, of.kind, of.owner, answer[0], expected, ok)
			}
		}
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	alice, err := Resolve(ctx, database.Pool, callers["alice"])
	if err != nil {
		t.Fatalf("alice: Resolve: %v", err)
	}
	if alice.AnyPrivate || !alice.Open {
		t.Fatalf("alice resolves as %+v with every project public, want an open viewer and no private project", alice)
	}
	answers := read(alice)
	for _, one := range owned {
		for _, slug := range []string{"plan", "shot"} {
			if answer, ok := answers[row{one.kind, slug}]; !ok || !answer[0] || !answer[1] {
				t.Errorf("with no private project alice reads the %s of %s: its clause and ItemOwnerClause %v (read %t), want both true (R9)", one.kind, slug, answer, ok)
			}
		}
	}
}
