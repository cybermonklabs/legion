package graphstore

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestARestatingWriteKeepsTheValuesItDoesNotOwn(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedSupertags(t, ctx, database, authorOnlyTestKind)
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}

	for _, marked := range []string{StateProposed, StateSettled, StateOvertaken} {
		t.Run(marked, func(t *testing.T) {
			restated := Node{
				Type: NodeType{kind: authorOnlyTestKind, supertag: authorOnlyTestKind}, ID: "RESTATE-" + marked,
				Visibility: VisibilityProject, State: StateLive, Project: "CORE",
				MadeAt: at, MadeBy: who, SourceEvent: NoEvent, Restates: true,
			}
			states := []string{StateLive}
			visibilities := []string{VisibilityProject}
			writes := 0
			write := func(node Node) {
				t.Helper()
				node.MadeAt = at.Add(time.Duration(writes) * time.Minute)
				writes++
				writeNode(t, ctx, database, node)
			}

			write(restated)
			requireBaseLog(t, ctx, database, restated, StateLive, VisibilityProject, states, visibilities)

			marking := restated
			marking.Restates = false
			marking.State, marking.Visibility = marked, VisibilityAuthor
			write(marking)
			states, visibilities = append(states, marked), append(visibilities, VisibilityAuthor)
			requireBaseLog(t, ctx, database, restated, marked, VisibilityAuthor, states, visibilities)

			write(restated)
			requireBaseLog(t, ctx, database, restated, marked, VisibilityAuthor, states, visibilities)

			gone := restated
			gone.State = StateGone
			write(gone)
			states = append(states, StateGone)
			requireBaseLog(t, ctx, database, restated, StateGone, VisibilityAuthor, states, visibilities)

			write(restated)
			states = append(states, StateLive)
			requireBaseLog(t, ctx, database, restated, StateLive, VisibilityAuthor, states, visibilities)

			write(restated)
			requireBaseLog(t, ctx, database, restated, StateLive, VisibilityAuthor, states, visibilities)

			plain := marking
			plain.Visibility = VisibilityProject
			write(plain)
			states, visibilities = append(states, marked), append(visibilities, VisibilityProject)
			requireBaseLog(t, ctx, database, restated, marked, VisibilityProject, states, visibilities)
		})
	}

	t.Run("one write restating one node and moving another", func(t *testing.T) {
		node := func(id string) Node {
			return Node{
				Type: TypeIssue, ID: id,
				Visibility: VisibilityProject, State: StateProposed, Project: "CORE",
				MadeAt: at, MadeBy: who, SourceEvent: NoEvent,
			}
		}
		moving, kept := node("MIXED-A"), node("MIXED-B")
		writeNode(t, ctx, database, moving)
		writeNode(t, ctx, database, kept)

		moving.State, moving.MadeAt = StateLive, at.Add(time.Minute)
		kept.State, kept.MadeAt, kept.Restates = StateLive, at.Add(time.Minute), true
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return Write(ctx, tx, []Node{kept, moving}, nil)
		}); err != nil {
			t.Fatalf("write the two nodes: %v", err)
		}
		requireBaseLog(t, ctx, database, kept, StateProposed, VisibilityProject,
			[]string{StateProposed}, []string{VisibilityProject})
		requireBaseLog(t, ctx, database, moving, StateLive, VisibilityProject,
			[]string{StateProposed, StateLive}, []string{VisibilityProject})
	})
}

func TestEveryObjectWriterRestatesItsNode(t *testing.T) {
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	comment, _ := CommentFacts(nil, "11111111-1111-4111-8111-111111111111", who, at, NoEvent, "", "", "CORE", nil)
	for name, node := range map[string]Node{
		"IssueNode":    IssueNode("CORE-1", "CORE", who, at),
		"ArtifactNode": ArtifactNode("CORE-1/spec", "CORE", "", who, at),
		"AskNode":      AskNode("22222222-2222-4222-8222-222222222222", "CORE", nil, who, at),
		"MessageNode":  MessageNode("33333333-3333-4333-8333-333333333333", "CORE", nil, who, at),
		"CommentFacts": comment,
	} {
		if !node.Restates {
			t.Errorf("%s writes a node that does not restate it: a re-write would move a proposed %s back to live",
				name, node.Type.Kind())
		}
	}
}

func TestARestatingWriteKeepsTheStoredAttributes(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}

	stored := Node{
		Type: TypeSession, ID: "restated-attributes",
		Visibility: VisibilityProject, State: StateLive,
		MadeAt: at, MadeBy: who, SourceEvent: NoEvent,
	}
	writeNode(t, ctx, database, stored)
	if _, err := database.Pool.Exec(ctx, `
		update graph_nodes set attributes = '{"title":"the stored title"}' where kind = $1 and id = $2
	`, stored.Type.Kind(), stored.ID); err != nil {
		t.Fatal(err)
	}
	want := testNodeAttributes{Title: "the stored title"}
	requireNodeAttributes(t, ctx, database, stored, want, "the SQL write that made its attributes")

	restated := stored
	restated.Restates, restated.MadeAt = true, at.Add(time.Minute)
	replacement := testNodeAttributes{Title: "the restated title", Rank: 3}
	restated.Attributes = replacement
	writeNode(t, ctx, database, restated)
	requireNodeAttributes(t, ctx, database, stored, want, "a restating write stating other attributes")

	bare := restated
	bare.Attributes, bare.MadeAt = nil, at.Add(2*time.Minute)
	writeNode(t, ctx, database, bare)
	requireNodeAttributes(t, ctx, database, stored, want, "a restating write stating none")

	gone := restated
	gone.State, gone.MadeAt = StateGone, at.Add(3*time.Minute)
	writeNode(t, ctx, database, gone)
	if row, held, err := ReadNode[testNodeAttributes](ctx, database.Pool, gone.Type.Kind(), gone.ID); err != nil || !held || row.State != StateGone {
		t.Fatalf("read node %s/%s after a restating write that writes it gone: state %q, held %t, %v; want it gone, so that write updated the row",
			gone.Type.Kind(), gone.ID, row.State, held, err)
	}
	requireNodeAttributes(t, ctx, database, stored, want, "a restating write stating other attributes that writes it gone")

	plain := restated
	plain.Restates, plain.MadeAt = false, at.Add(4*time.Minute)
	writeNode(t, ctx, database, plain)
	requireNodeAttributes(t, ctx, database, stored, replacement, "a plain write stating other attributes")
}

func requireNodeAttributes(t *testing.T, ctx context.Context, database *store.Store, node Node, want testNodeAttributes, after string) {
	t.Helper()
	row, held, err := ReadNode[testNodeAttributes](ctx, database.Pool, node.Type.Kind(), node.ID)
	if err != nil || !held {
		t.Fatalf("read node %s/%s after %s: held %t, %v", node.Type.Kind(), node.ID, after, held, err)
	}
	if row.Attributes != want {
		t.Errorf("after %s, node %s/%s's row holds the attributes %v, want %v: a restating write keeps the attributes the row stores, and only a plain write moves them",
			after, node.Type.Kind(), node.ID, row.Attributes, want)
	}
}

func requireBaseLog(
	t *testing.T, ctx context.Context, database *store.Store, node Node,
	state, visibility string, states, visibilities []string,
) {
	t.Helper()
	row, held, err := ReadNode[authorOnlyTestAttributes](ctx, database.Pool, node.Type.Kind(), node.ID)
	if err != nil || !held {
		t.Fatalf("read node %s/%s: held %t, %v", node.Type.Kind(), node.ID, held, err)
	}
	if row.State != state || row.Visibility != visibility {
		t.Errorf("node %s/%s's row reads state %q and visibility %q, want %q and %q",
			node.Type.Kind(), node.ID, row.State, row.Visibility, state, visibility)
	}
	for _, attribute := range []struct {
		name, row string
		want      []string
	}{
		{AttributeState, row.State, states},
		{AttributeVisibility, row.Visibility, visibilities},
	} {
		current, held, err := graphstoretest.CurrentValue(ctx, database.Pool, node.Type.Kind(), node.ID, attribute.name)
		if err != nil || !held || current != attribute.row {
			t.Errorf("node %s/%s's row reads %s %q and the log's newest is %q (held %t, %v): the row is not the projection of its tuples",
				node.Type.Kind(), node.ID, attribute.name, attribute.row, current, held, err)
		}
		history := historyOf(t, ctx, database, node.Type.Kind(), node.ID, attribute.name)
		stated := make([]string, len(history))
		for index, tuple := range history {
			stated[index] = tuple.ToID
		}
		if !slices.Equal(stated, attribute.want) {
			t.Errorf("node %s/%s's log states %s %v, want %v: one tuple for each write that moved it, none for one that kept it",
				node.Type.Kind(), node.ID, attribute.name, stated, attribute.want)
		}
	}
}
