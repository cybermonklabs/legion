//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (r *StoreWriterRig) ObjectCreate(name, object, table, insert string, owner []apitest.StoreStep, route string, body map[string]any) apitest.StoreWriter {
	return apitest.StoreWriter{
		Name:  name,
		Steps: append(append([]apitest.StoreStep(nil), owner...), r.ObjectNodeSteps(object, table, insert)...),
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, route, body, "alice"), http.StatusCreated)
			}}
		},
	}
}

func (r *StoreWriterRig) ApprovalRequest() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "an approval request",
		Steps: append([]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(r.Issue))},
			r.ObjectNodeSteps("the approval request", "asks", "insert into asks (")...),
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			document := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+r.Issue, r.fresh("approval")+".md",
				"# Approval\n\nWhat the request asks about.\n").Artifact.ID
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.BearerRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests",
					map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}), http.StatusCreated)
			}}
		},
	}
}

func (r *StoreWriterRig) AskBlockSettle(t *testing.T) apitest.StoreWriter {
	settler := docs.New(docs.Deps{Store: r.CallStore, Events: api.ServerDepsForTest(r.Direct).Events, Origins: apitest.TestOrigins, Clock: clocktest.New(time.Now())})
	apitest.ShutDownAtEnd(t, settler)
	return apitest.StoreWriter{
		Name: "an ask block",
		Steps: append([]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(r.Issue))},
			r.ObjectNodeSteps("the ask", "asks", "insert into asks (")...),
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			block := r.fresh("lock-block")
			document := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+r.Issue, block+".md",
				"# Decision\n\n"+apitest.AskBlockMarkdown(block, "Does the settled ask take the lock order?")).Artifact.ID
			return apitest.StoreWriterRun{Write: func() error {
				settler.SettleNow(document)
				return r.askBlockOpened(ctx, document, block)
			}}
		},
	}
}

func (r *StoreWriterRig) askBlockOpened(ctx context.Context, document, block string) error {
	var readErr error
	if err := testwait.InHelper("api", fmt.Sprintf("the settlement of %s to open an ask for block %s", document, block), func() bool {
		var open bool
		if err := r.Database.Pool.QueryRow(ctx, `
			select exists (select 1 from asks where block_artifact_id = $1::uuid and block_id = $2)
		`, document, block).Scan(&open); err != nil {
			readErr = fmt.Errorf("read the ask of block %s: %w", block, err)
			return true
		}
		return open
	}); err != nil {
		return err
	}
	return readErr
}

func (r *StoreWriterRig) BroadcastCopy() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "writeBroadcast",
		Steps: append([]apitest.StoreStep{{
			Name: "the broadcast's row", Order: apitest.OwnerStep,
			Hold: holdTableWrites(r, "broadcasts"), At: "insert into broadcasts (",
			Takes: []apitest.TableLock{{Table: "broadcasts", Mode: apitest.RowExclusiveMode}},
		}}, r.ObjectNodeSteps("the copy", "messages", "insert into messages (")...),
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			actor := model.Actor{Kind: "user", ID: "alice"}
			return apitest.StoreWriterRun{Write: func() error {
				_, _, _, err := api.ServerWriteBroadcastForTest(r.Direct, ctx, actor, "A broadcast the lock steps hold.", "btw",
					[]conversations.BroadcastTargetForTest{*conversations.NewBroadcastTargetForTest(conversations.BroadcastTargetFieldsForTest{SessionID: "s1", Title: "planner"})}, []core.BroadcastExclusionForTest{}, core.RecoveryHandle[core.BroadcastRecoveryForTest]{})
				return err
			}}
		},
	}
}

const attemptRowStatement = "select " + conversationkit.MessageDeliveryColumnsForTest + " from message_deliveries where message_id = $1 and attempt = $2 for update"

func (r *StoreWriterRig) SessionReply() apitest.StoreWriter {
	var parent string
	return apitest.StoreWriter{
		Name: "insertSessionReply",
		Steps: append([]apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the answered attempt's row", Order: apitest.ProjectionStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from message_deliveries where message_id = $1::uuid and attempt = 1 for update`, parent)
				},
				At:    attemptRowStatement,
				Takes: []apitest.TableLock{{Table: "message_deliveries", Mode: apitest.RowShareMode}},
			},
		}, r.ObjectNodeSteps("the reply", "messages", "insert into messages (")...),
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			parent = apitest.CreateIssueMessage(t, r.Handler, r.Issue, map[string]any{
				"body": "Does the reply take the lock order?", "target": "session:s1", "delivery": "steer",
			}, "alice").ID
			RelaySeededIntents(t, r.Served, r.Database, parent)
			answered := parent
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.BearerRequest(t, r.call, http.MethodPost, "/api/v1/messages/"+answered+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "It does.",
				}), http.StatusCreated)
			}}
		},
	}
}

func (r *StoreWriterRig) DocumentRemoval() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "removeArtifact",
		Steps: append([]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(r.Issue))},
			r.ObjectNodeSteps("the document", "artifacts", "delete from artifacts where id = $1")...),
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			document := apitest.EmptyDocument(t, r.Handler, r.Issue, r.fresh("Lock steps removal")+".md")
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice"),
					http.StatusNoContent)
			}}
		},
	}
}

func (r *StoreWriterRig) LensedDocumentRemoval() apitest.StoreWriter {
	var refKey, lens, finding string
	removal := r.ObjectNodeSteps("the document", "artifacts", "delete from artifacts where id = $1")
	node, row, event, gone := removal[0], removal[1], removal[2], removal[3]
	gone.Hold = apitest.HoldGoneTupleUnderTheNextEvents(&refKey)
	return apitest.StoreWriter{
		Name: "removeArtifact of a document a lens stands on",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)), node, row,
			{
				Name: "the finding's node row", Order: apitest.NodeStep,
				Hold: apitest.HoldNodeRow(refs.BlockNodeKind, &finding), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the lens's node row", Order: apitest.NodeStep,
				Hold: apitest.HoldNodeRow(graphstore.KindLens, &lens), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the lens's and the finding's state tuples", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.KeptCauseMoveStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			event, gone,
		},
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			document := apitest.EmptyDocument(t, r.Handler, r.Issue, r.fresh("Lock steps lensed removal")+".md")
			invoked := apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.Created(t, "invoke a lens with a finding on "+document.RefKey,
				apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v2/issues/"+r.Issue+"/lenses", map[string]any{
					"on": "dispatch://" + r.Issue + "/artifact/" + document.Slug, "kind": "trade-off",
					"findings": []string{"A finding the removal takes gone with its lens."},
				}, "alice")))
			if len(invoked.Findings) != 1 {
				t.Fatalf("the lens on %s holds %d findings, want the one it was invoked with", document.RefKey, len(invoked.Findings))
			}
			refKey, lens, finding = document.RefKey, invoked.ID, invoked.Findings[0].ID
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice"),
					http.StatusNoContent)
			}}
		},
	}
}
