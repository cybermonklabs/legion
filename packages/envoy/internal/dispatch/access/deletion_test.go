//go:build testhooks

package access

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A read under WithoutDeleted shows no row of a deleted project, whichever caller it is for and whether the viewer was resolved in Go or in
// the statement. What the viewer may read stays as it was, so the rules about agents and conversations do not move.
func TestAListReadShowsNoDeletedProjectAndNarrowsNothingElse(t *testing.T) {
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'dave@example.com', '{"kind":"user","id":"olga@example.com"}');
		insert into project_deletions (project_key, deleted_at, deleted_by) values ('PUB', now(), '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("let dave see every project, and delete PUB: %v", err)
	}
	passes := func(clause string, viewer []byte) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select p.key from projects p where `+clause+` order by p.key collate "C"`, viewer)
		if err != nil {
			t.Fatalf("%s: %v", clause, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", clause, err)
		}
		return keys
	}
	for name, actor := range map[string]model.Actor{
		"a browser": cookie(dave), "a token": personalToken(dave), "a token listing PRIV": personalToken(dave, "PRIV"),
		"a token listing PUB": personalToken(dave, "PUB"), "PUB's daemon": daemonToken("legion-daemon:PUB", dave, "PUB"),
	} {
		whole, err := Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		list, err := Resolve(WithoutDeleted(ctx), database.Pool, actor)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		shown := slices.DeleteFunc(slices.Clone(whole.Sees), func(key string) bool { return key == "PUB" })
		if len(shown) == len(whole.Sees) || whole.Gone != nil || !slices.Equal(list.Sees, shown) || !slices.Equal(list.May(), whole.Sees) {
			t.Errorf("%s: a list sees %v and may read %v, and another read sees %v and leaves out %v", name, list.Sees, list.May(), whole.Sees, whole.Gone)
		}
		argument, err := CredentialArgumentOf(WithoutDeleted(ctx), actor)
		if err != nil {
			t.Fatal(err)
		}
		var argued []byte
		if err := database.Pool.QueryRow(ctx, `select viewer from `+ResolveArgumentSQL("$1")+` as argued(viewer)`, argument).Scan(&argued); err != nil {
			t.Fatalf("%s: ResolveArgumentSQL: %v", name, err)
		}
		if read, err := ArgumentViewer(argued); err != nil || !viewersEqual(read, list) {
			t.Errorf("%s: the statement resolves %+v (%v), and Go %+v", name, read, err, list)
		}
		for form, viewer := range map[string][]byte{"Go": VisibilityArgument(list), "the statement": argued} {
			if got := passes(ProjectClause("p.key", "$1"), viewer); !slices.Equal(got, shown) {
				t.Errorf("%s, resolved in %s: a list shows rows of %v, want %v", name, form, got, shown)
			}
			if got := passes(EveryProjectClause("$1"), viewer); len(got) != 0 {
				t.Errorf("%s, resolved in %s: a list that leaves PUB out counts as one of every project", name, form)
			}
		}
		if got := passes(ProjectClause("p.key", "$1"), VisibilityArgument(whole)); !slices.Equal(got, whole.Sees) {
			t.Errorf("%s: another read shows rows of %v, want %v", name, got, whole.Sees)
		}
	}

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	for read, want := range map[bool]bool{false: true, true: false} {
		asked := ctx
		if read {
			asked = WithoutDeleted(ctx)
		}
		viewer, err := Resolve(asked, database.Pool, cookie(dave))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(passes(EveryProjectClause("$1"), VisibilityArgument(viewer))) > 0; SeesEveryRow(viewer) != want || got != want {
			t.Errorf("with no private project, a read that leaves the deleted out (%t) filters nothing in Go (%t) and in SQL (%t), want %t", read, SeesEveryRow(viewer), got, want)
		}
	}
}
