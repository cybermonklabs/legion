package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestConditionalDocumentEditDoesNotOverwriteWriterDuringTableAnchorCheck(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		precondition bool
		opensLate    bool
		behind       bool
		types        string
		want         string
	}{
		{name: "conditional", precondition: true, types: "keep", want: "HUMAN WRITE"},
		{name: "conditional, on a document that the browser opens during the check", precondition: true, opensLate: true, types: "keep", want: "HUMAN WRITE"},
		{name: "conditional, on an open document that takes another server's write during the check", precondition: true, behind: true, types: "row", want: "HUMAN WRITE"},
		{name: "unconditional", types: "keep", want: "HUMAN WRITE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			testwait.Returns(t, "every connection of the test database's first pool to come back, so the pool closes", database.Pool.Close)
			database = storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns = 8 })
			artifactID := createDocument(t, database, "")
			service := lockOrderServiceFor(t, database)
			seedServiceText(t, service, artifactID, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\nkeep")
			actor := model.Actor{Kind: "user", ID: "alice"}
			anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
				Kind: MarkComment,
				ID:   "00000000-0000-4000-8000-000000000003",
				By:   actor,
			}, "delete", nil)

			if err != nil {
				t.Fatalf("mark table cell: %v", err)
			}
			var blockID *string
			if anchored.BlockID != "" {
				blockID = &anchored.BlockID
			}
			anchorJSON, err := json.Marshal(model.Anchor{
				ArtifactID: artifactID,
				MarkID:     "00000000-0000-4000-8000-000000000003",
				Version:    1,
				Quote:      anchored.Quote,
				BlockID:    blockID,
			})
			if err != nil {
				t.Fatalf("encode table anchor: %v", err)
			}
			if _, err := database.Pool.Exec(context.Background(), `
				insert into comments (id, issue_key, author, body, anchor, resolved)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Table anchor', $2, true)
			`, "00000000-0000-4000-8000-000000000003", anchorJSON); err != nil {
				t.Fatalf("index table anchor: %v", err)
			}
			markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read document: %v", err)
			}
			var tableID string
			for _, block := range blocks {
				if block.Type == "table" {
					tableID = block.ID
					break
				}
			}
			if tableID == "" {
				t.Fatalf("blocks = %#v, want table", blocks)
			}
			open := func() {
				t.Helper()
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
			}
			if test.opensLate {
				closeDocumentRoom(t, service, artifactID)
			} else {
				open()
			}
			editor, free := service, func() {}
			if test.behind {
				editor = lockOrderServiceFor(t, storetest.SecondProcess(t, database))
				editAsBrowserPeer(t, editor, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob writes on the other server.\n"))
				waitForLandedAppends(t, editor, artifactID)
				if !roomBehind(t, service, artifactID) {
					t.Fatal("the open document has the other server's write before the edit, so nothing here is tested")
				}
				if markdown, _, err = editor.TextWithBlocks(context.Background(), artifactID); err != nil {
					t.Fatalf("read the document with the other server's write: %v", err)
				}
				instance := service.instanceOf(service.srv.GetDoc(artifactID))
				if err := lockCatchUp(testwait.Context(t), instance.catchUp); err != nil {
					t.Fatalf("keep the open document busy: %v", err)
				}
				free = sync.OnceFunc(func() { instance.catchUp.Release(1) })
				testcleanup.Add(t, free)
			}

			gate, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin asks gate: %v", err)
			}
			defer gate.Rollback(context.Background())
			if _, err := gate.Exec(context.Background(), "lock table asks in access exclusive mode"); err != nil {
				t.Fatalf("lock asks: %v", err)
			}
			conditionalTx, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin edit transaction: %v", err)
			}
			defer conditionalTx.Rollback(context.Background())
			editBackend := storetest.ConnOf(conditionalTx).PgConn().PID()
			joined, ledger := service.Join(context.Background(), conditionalTx)
			defer ledger.Discard()
			result := make(chan error, 1)
			var precondition *model.EditPrecondition
			if test.precondition {
				precondition = &model.EditPrecondition{Document: documentTokenForTest(t, editor, artifactID, markdown)}
			}
			go func() {
				_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{
					Op: "delete_row", Block: tableID, Index: []byte("1"),
				}}, actor, precondition)
				result <- err
			}()
			if err, early := storetest.WaitForQueuedBehind(t, gate, editBackend, result); early {
				t.Fatalf("the edit returned (%v) before it reached the table-anchor query lock behind the asks gate", err)
			}
			if test.opensLate {
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatal("the document is open before the browser opens it")
				}
				open()
			}
			if test.behind {
				free()
				if outcome, err := service.catchUpRoom(context.Background(), database.Pool, artifactID, service.srv.GetDoc(artifactID)); err != nil || outcome != catchUpApplied {
					t.Fatalf("give the open document the other server's write = %v, %v, want catchUpApplied", outcome, err)
				}
			}
			browserMutated := make(chan struct{})
			browserResult := make(chan error, 1)
			go func() {
				err := browserStyleWrite(service, artifactID, replaceRun(test.types, test.types+" HUMAN WRITE"), browserMutated)
				if err != nil {
					close(browserMutated)
				}
				browserResult <- err
			}()
			testwait.Receive(t, "the browser writer to mutate the live tree", browserMutated)
			if err := gate.Commit(context.Background()); err != nil {
				t.Fatalf("release asks gate: %v", err)
			}
			if err := testwait.Receive(t, "the browser writer to return", browserResult); err != nil {
				t.Fatalf("browser writer: %v", err)
			}
			err = testwait.Receive(t, "the edit to return once the asks gate was released", result)
			if test.precondition {
				var stale *ErrPreconditionFailed
				if !errors.As(err, &stale) {
					t.Fatalf("conditional edit error = %v, want ErrPreconditionFailed", err)
				}
				if err := conditionalTx.Rollback(context.Background()); err != nil {
					t.Fatalf("rollback stale conditional edit: %v", err)
				}
				ledger.Discard()
			} else {
				if err != nil {
					t.Fatalf("unconditional edit: %v", err)
				}
				if err := ledger.writes.Commit(context.Background()); err != nil {
					t.Fatalf("commit unconditional edit: %v", err)
				}
				ledger.publish()
			}
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("evict resident document: %v", err)
			}
			persisted, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read durable document: %v", err)
			}
			if !strings.Contains(persisted, test.want) {
				t.Fatalf("durable document = %q, want %q", persisted, test.want)
			}
			if deleted := !strings.Contains(persisted, "| delete |"); deleted == test.precondition {
				t.Fatalf("durable document = %q, want the delete row removed only by the unconditional edit", persisted)
			}
		})
	}
}

func browserStyleWrite(service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node, mutated chan<- struct{}) error {
	doc := service.srv.GetDoc(artifactID)
	if doc == nil {
		return errDocUnloaded
	}
	fragment := doc.GetXmlFragment(fragmentName)
	var writeErr error
	doc.Transact(func(transaction *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			writeErr = err
			return
		}
		writeErr = pmdoc.Update(transaction, fragment, edit(tree))
		if writeErr == nil {
			close(mutated)
		}
	})
	return writeErr
}

func documentTokenForTest(t *testing.T, service *Service, artifactID, markdown string) string {
	t.Helper()
	read, token, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read document token: %v", err)
	}
	if read != markdown || token == "" {
		t.Fatalf("document token read = markdown %q token %q, want markdown %q and token", read, token, markdown)
	}
	return token
}
