package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// These are the two new store call sites: the event-caused issue relation append, and the
// legacy filing-source node write. Each step is held and observed by the existing driver.
func TestIssueRelationWritersTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	for _, writer := range []storeWriter{
		{
			name: "queueIssueRelations",
			steps: []storeStep{
				ownerLockStep(store.IssueOwner(rig.issue)),
				{name: "the dependency projection", order: projectionStep, hold: holdTableWrites("issue_links"), at: "insert into issue_links", takes: []tableLock{{"issue_links", rowExclusiveMode}}},
				eventAppendStep(),
				{name: "the dependency fact", order: tupleStep, caused: true, hold: holdTableWrites("graph_tuples"), at: "with graph_relations_appended as (", takes: []tableLock{{"graph_tuples", rowExclusiveMode}}},
			},
			ready: func(t *testing.T, ctx context.Context) storeWriterRun {
				made := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": rig.project, "title": rig.fresh("A dependency the lock steps name"), "force": true,
				}, "alice")
				if made.Code != http.StatusCreated {
					t.Fatalf("create the dependency: %d %s", made.Code, made.Body.String())
				}
				target := decodeBody[model.Issue](t, made).Key
				return storeWriterRun{write: func() error {
					return pgx.BeginFunc(ctx, rig.callStore.Pool, func(tx pgx.Tx) error {
						if err := store.LockOwner(ctx, tx, store.IssueOwner(rig.issue)); err != nil {
							return err
						}
						if _, err := tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key, node_kind, node_address) values ($1, 'blocked_by', $2, 'issue', $1)`, rig.issue, target); err != nil {
							return err
						}
						if _, err := rig.direct.appendEvent(ctx, tx, issueOwner(rig.issue).event("issue.updated", model.Actor{Kind: "user", ID: "alice"}, map[string]any{"key": rig.issue})); err != nil {
							return err
						}
						return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
							return queueIssueRelations(b, issueRelationFacts{tuples: []graphstore.Tuple{
								graphstore.IssueNeeds(rig.issue, target, true, model.Actor{}, time.Now().UTC()),
							}}, model.Actor{Kind: "user", ID: "alice"})
						})
					})
				}}
			},
		},
		{
			name: "stateFiledFromNode",
			steps: []storeStep{
				ownerLockStep(store.IssueOwner(rig.issue)),
				{name: "the source's node", order: nodeStep, hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement, takes: []tableLock{{"graph_nodes", rowExclusiveMode}}},
				{name: "the source's facts", order: tupleStep, hold: holdTableWrites("graph_tuples"), at: tupleAppendStatement, takes: []tableLock{{"graph_tuples", rowExclusiveMode}}},
				{name: "the source's marker", order: projectionStep, names: "the source's node", hold: holdTableWrites("comments"), at: "update comments set node_kind", takes: []tableLock{{"comments", rowExclusiveMode}}},
			},
			ready: func(t *testing.T, ctx context.Context) storeWriterRun {
				var id string
				if err := rig.database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A legacy source for the lock steps.') returning id::text`, rig.issue).Scan(&id); err != nil {
					t.Fatal(err)
				}
				item, public, err := readFiledFromItem(ctx, rig.database.Pool, rig.project, text.Ref{Kind: graphstore.KindComment, ID: id, IssueKey: rig.issue})
				if err != nil || !public || len(item.nodes) == 0 {
					t.Fatalf("read the unmarked source: public=%t err=%v", public, err)
				}
				return storeWriterRun{write: func() error {
					return pgx.BeginFunc(ctx, rig.callStore.Pool, func(tx pgx.Tx) error {
						if err := store.LockOwner(ctx, tx, store.IssueOwner(rig.issue)); err != nil {
							return err
						}
						return stateFiledFromNode(ctx, tx, item)
					})
				}}
			},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}
