package newerversion

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
)

func StoreNewerVersion(t *testing.T, database interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}, id, markdown string) int {
	t.Helper()
	ctx := t.Context()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse the later build's rendering: %v", err)
	}
	markdown, err = pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the later build's version: %v", err)
	}
	tx, err := database.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var compacted bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from doc_checkpoints where artifact_id = $1)`, id).Scan(&compacted); err != nil || compacted {
		t.Fatalf("read uncompacted fixture history: checkpoint %t, error %v", compacted, err)
	}
	doc := crdt.New()
	rows, err := tx.Query(ctx, `select update from doc_updates where artifact_id = $1 order by version`, id)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			rows.Close()
			t.Fatalf("fold the fixture history: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	before := doc.StateVector()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.UpdateHolding(txn, fragment, tree, tree)
	}); err != nil {
		t.Fatalf("encode the later build's update: %v", err)
	}
	statement, args, err := versions.Insert(versions.InsertParams{
		With: `with updated as (
			insert into doc_updates (artifact_id, version, update, content_changed)
			values ($1, (select coalesce(max(version), 0) + 1 from doc_updates where artifact_id = $1), $2, true)
			returning version
		)`,
		Columns:       `artifact_id, number, authors, doc_update_version`,
		Values:        `$1, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1), '[]', (select version from updated)`,
		Args:          []any{id, crdt.EncodeStateAsUpdateV1(doc, before)},
		Markdown:      markdown,
		SchemaVersion: pmdoc.DocumentSince(tree),
	})
	if err != nil {
		t.Fatalf("write the later build's version insert: %v", err)
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("store the later build's version: %v", err)
	}
	var number int
	if err := tx.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, id).Scan(&number); err != nil {
		t.Fatalf("read the later build's version number: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return number
}
