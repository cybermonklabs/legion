package sessionlog

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestListSessionsPagesReadableRootsWithAWorkspace(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const operator = "lister-op@example.com"
	l := migratedActorLog(t, operator)
	owner := event.Person("lister@example.com")
	other := event.Person("lister-other@example.com")
	base, err := canonicalDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string) *event.WorkspaceRef {
		path := filepath.Join(base, name)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return &event.WorkspaceRef{ExecutorID: "lister", Dir: path}
	}
	var shared []uuid.UUID
	for range SessionPageSize + 1 {
		shared = append(shared, createAs(t, l, owner, SessionSpec{Agent: "worker", Workspace: dir("shared")}))
	}
	alone := createAs(t, l, owner, SessionSpec{Agent: "worker", Workspace: dir("alone")})
	theirs := createAs(t, l, other, SessionSpec{Agent: "worker", Workspace: dir("theirs")})
	createAs(t, l, owner, SessionSpec{Agent: "worker"})
	child := createAs(t, l, event.SessionActor(shared[1]), SessionSpec{Agent: "worker", Parent: &shared[1], Key: "child", Workspace: dir("shared")})
	if _, _, err := l.AppendInput(ctx, shared[0], owner, input(t, "lister-first", true, "  first\n\n  words  "), AppendOpts{}); err != nil {
		t.Fatal(err)
	}

	want := []uuid.UUID{shared[0], alone}
	for i := len(shared) - 1; i >= 1; i-- {
		want = append(want, shared[i])
	}
	first, err := l.ListSessions(ctx, owner, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Entries) != SessionPageSize || first.Next == nil {
		t.Fatalf("first page: %d entries, next %v; want %d and a cursor", len(first.Entries), first.Next, SessionPageSize)
	}
	if *first.Next != first.Entries[SessionPageSize-1].SessionCursor {
		t.Fatalf("first page's cursor %+v, want its last entry's %+v", *first.Next, first.Entries[SessionPageSize-1].SessionCursor)
	}
	second, err := l.ListSessions(ctx, owner, "", first.Next)
	if err != nil {
		t.Fatal(err)
	}
	if second.Next != nil {
		t.Fatalf("second page has a cursor %+v, want none", *second.Next)
	}
	all := slices.Concat(first.Entries, second.Entries)
	var got []uuid.UUID
	for _, e := range all {
		got = append(got, e.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v (newest first, no child %s, none of %s's, none without a workspace)", got, want, child, other)
	}
	head := all[0]
	if head.Title != "first words" || head.Agent != "worker" || head.State != StateOpen || head.Dir != filepath.Join(base, "shared") {
		t.Fatalf("first entry %+v, want title %q, agent worker, state open, dir %s", head, "first words", filepath.Join(base, "shared"))
	}
	if all[1].Title != "" {
		t.Fatalf("a session with no input has title %q, want none", all[1].Title)
	}

	only := func(actor event.Actor, cwd string, want uuid.UUID) {
		t.Helper()
		page, err := l.ListSessions(ctx, actor, cwd, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) != 1 || page.Entries[0].ID != want || page.Next != nil {
			t.Fatalf("%s listing %q got %+v, want only %s", actor, cwd, page, want)
		}
	}
	only(owner, filepath.Join(base, "alone")+string(filepath.Separator), alone)
	only(other, "", theirs)

	seen, err := l.ListSessions(ctx, event.Person(operator), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(seen.Entries, func(e SessionEntry) bool { return e.ID == theirs }) || seen.Next == nil {
		t.Fatalf("the operator's first page %+v, want %s on it and a cursor", seen, theirs)
	}
}
