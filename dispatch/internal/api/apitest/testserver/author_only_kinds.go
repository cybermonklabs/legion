//go:build testhooks

package testserver

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// InAProcessWhoseGateKeeps runs the calling test again, in a child process whose reads keep the
// visibility test of kinds (refs.GateKeepsKindsEnvForTest), and reports whether this process is that
// child. A test that reserves a node of a kind that no server takes needs it, because the reads of
// every other process leave the test of such a kind out.
func InAProcessWhoseGateKeeps(t *testing.T, guard time.Duration, kinds ...string) bool {
	t.Helper()
	if os.Getenv(refs.GateKeepsKindsEnvForTest) != "" {
		return true
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], guard, "^"+t.Name()+"$", refs.GateKeepsKindsEnvForTest+"="+strings.Join(kinds, " "))
	if err != nil {
		t.Fatalf("%s in a process whose gate keeps %q: %v\nstdout:\n%s\nstderr:\n%s", t.Name(), kinds, err, stdout, stderr)
	}
	return false
}

func SeedAuthorOnlyComment(t *testing.T, database *store.Store, issue string, author model.Actor, body string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&id); err != nil {
		t.Fatalf("draw the comment's id: %v", err)
	}
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comment's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Type: graphstore.TypeComment, ID: id, State: graphstore.StateLive,
		MadeAt: at, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("seed the comment's node: %v", err)
	}
	encoded, err := core.EncodeJSONForTest(author)
	if err != nil {
		t.Fatalf("encode the comment's author: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, node_kind, node_address, created_at)
		values ($1::uuid, $2, $3, $4, $5, $1, $6)
	`, id, issue, encoded, body, graphstore.KindComment, at); err != nil {
		t.Fatalf("write the comment's row: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return graphstore.QueueAuthored(b, graphstore.KindComment, id, author, at, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("record who wrote the comment: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the comment's write: %v", err)
	}
	return id
}
