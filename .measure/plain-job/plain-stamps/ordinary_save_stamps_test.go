package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const fullWayRefused = "a stamp judges a row the full way"

// TestAnOrdinarySaveTakesTheShortWayOfEveryStamp saves the first version of a document whose blocks cite its issue, on a
// database where the full way of each stamp refuses the row. A condition of the short way that no ordinary row meets
// would leave the keys right and every save slow.
func TestAnOrdinarySaveTakesTheShortWayOfEveryStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	save := func(name string, prepare func(parentDocument)) error {
		t.Helper()
		document := newParentDocument(t, database, name, "spec")
		blocks := []part{
			{"b1", "paragraph", "The first paragraph cites dispatch://" + document.issue + "."},
			{"b2", "paragraph", "The second paragraph cites dispatch://" + document.issue + " too."},
			{"b3", "paragraph", "The third paragraph cites nothing."},
		}
		markdown, cut := documentOf(blocks)
		record := document.writeVersion(t, 1, markdown, writer)
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return graphstore.Write(ctx, tx, []graphstore.Node{
				graphstore.IssueNode(document.issue, parentProject(name), writer, record.at),
				graphstore.ArtifactNode(document.refKey, parentProject(name), "", writer, record.at),
			}, nil)
		}); err != nil {
			t.Fatalf("write the nodes of the document %s: %v", document.refKey, err)
		}
		if prepare != nil {
			prepare(document)
		}
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 1, record.at, markdown, cut, nil, nil, text.Origins{}, TypedFacts{})
			if err != nil {
				return err
			}
			if !won {
				t.Fatalf("the first version of %s is not indexed", document.refKey)
			}
			return graphstore.Caused(ctx, tx, write, record.event)
		})
	}

	for _, table := range []string{"graph_nodes", "graph_tuples", "block_refs"} {
		var definition string
		if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef(('public.' || $1 || '_row_security_stamp()')::regprocedure)`, table).Scan(&definition); err != nil {
			t.Fatalf("read the stamp of %s: %v", table, err)
		}
		const leaves = "\nend plain;\n"
		if strings.Count(definition, leaves) != 1 {
			t.Fatalf("the stamp of %s has no short way", table)
		}
		if _, err := database.Pool.Exec(ctx, strings.Replace(definition, leaves, leaves+"raise exception '"+fullWayRefused+" of "+table+"';\n", 1)); err != nil {
			t.Fatalf("let the full way of %s refuse its rows: %v", table, err)
		}
	}
	if err := save("SHORT", nil); err != nil {
		t.Errorf("save an ordinary document: %v", err)
	}
	var tuples, links int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from graph_tuples where from_id like 'BLKSHORT-1/%#%'),
		(select count(*) from block_refs where to_id = 'BLKSHORT-1')`).Scan(&tuples, &links); err != nil {
		t.Fatal(err)
	}
	if tuples < 15 || links != 2 {
		t.Errorf("the save wrote %d tuples of its three blocks and %d links, want at least 15 and 2", tuples, links)
	}
	if err := save("GONE", func(document parentDocument) {
		if _, err := database.Pool.Exec(ctx, `update graph_nodes set state = 'gone' where kind = 'artifact' and id = $1`, document.refKey); err != nil {
			t.Fatal(err)
		}
	}); err == nil || !strings.Contains(err.Error(), fullWayRefused) {
		t.Errorf("control: the save of a document whose node is gone answers %v, want the refusal of the full way", err)
	}
}
