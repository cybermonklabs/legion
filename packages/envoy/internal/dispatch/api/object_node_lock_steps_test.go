package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEveryObjectNodeWriterTakesTheStoreLockOrder holds the create sites that write an ask's
// and a message's node, in its project or between its parties, and the removal that states a
// document's node gone, to the store's lock order, as TestEveryApiStoreWriterTakesTheStoreLockOrder
// holds the comment paths, with the same machinery: each path lists its steps in the order it
// takes them, the list is checked against the written order (requireTheWrittenOrderAdmits), and
// each step is held in turn while the path's own backend is read at the statement it waits at and
// the table locks it holds (requireEachStepIsWaitedAtInTurn). The paths are a question and a
// message on an issue, an approval request (openApprovalAsk), the ask a settled document's new
// ask block opens (createAskBlock), a broadcast's copy (writeBroadcast), a session's reply to a
// message (insertSessionReply) and the removal of an untouched document (removeArtifact), once of
// a document no lens stands on and once of one a lens with a finding stands on, whose lens cascade
// that removal is held at between the row's delete and the event (lensedDocumentRemoval). The
// issue create and a document's upload, which write their object's node before the block index
// runs, are paths of TestEveryApiStoreWriterTakesTheStoreLockOrder, which holds that node step
// with the block index's.
//
// What each create is held to is the store's lock order for its object's node: its owner lock
// first, then the object's node, written before the row that holds the object, the event,
// appended after that row, and the facts the node write stated, appended after the event that
// causes them. A message's row goes before its node (messageSteps). The id of each object is drawn
// inside its own transaction, so no other transaction can hold its node or its row before they
// exist: those steps are held as the tables they are written to.
//
// Its controls are the ask create's node write skipped (api/asks.go): held at the ask's node, the
// path then waits at the author follow's node write rather than its own, or at none; the session
// reply's node write moved before its row (api/message_delivery.go insertSessionReply): held at
// the reply's row, the path then already holds the lock its node takes, and held at its node, it
// holds no lock of its row; the removal's gone statement moved after the row's delete
// (api/artifact_removal.go), which fails the same two ways; the removal's lens cascade moved
// before the row's delete, where it reads no stale lens and writes nothing, so held at the
// finding's node row the path never waits there; and the cascade run in a transaction of its own
// after the removal commits, which held at either node row of the cascade holds no lock of the
// document's row, held at the cascade's state tuples waits at the gone statement's append
// instead, and held at the event holds no lock of graph_tuples.
// If this test fails because it is brittle, delete it.
func TestEveryObjectNodeWriterTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	for _, writer := range []storeWriter{
		rig.objectCreate("createAskFor on an issue",
			append([]storeStep{ownerLockStep(store.IssueOwner(rig.issue))}, objectNodeSteps("the ask", "asks", "insert into asks (")...),
			"/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "Does the lock order hold?"}),
		rig.objectCreate("createStoredMessage on an issue",
			append([]storeStep{ownerLockStep(store.IssueOwner(rig.issue))}, messageSteps("the message")...),
			"/api/v1/issues/"+rig.issue+"/messages", map[string]any{"body": "A message the lock steps hold."}),
		rig.approvalRequest(),
		rig.askBlockSettle(t),
		rig.broadcastCopy(),
		rig.sessionReply(),
		rig.documentRemoval(),
		rig.lensedDocumentRemoval(),
	} {
		t.Run(writer.name, func(t *testing.T) {
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}

func objectNodeSteps(object, table, insert string) []storeStep {
	node := object + "'s node"
	return []storeStep{
		{
			name: node, order: nodeStep,
			hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
			takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
		},
		{
			name: object + "'s row", order: projectionStep, names: node,
			hold: holdTableWrites(table), at: insert,
			takes: []tableLock{{table, rowExclusiveMode}},
		},
		eventAppendStep(),
		tupleAppendStep(),
	}
}

// messageSteps takes the message's row before its node. No column of messages names the node, so the row can stand
// first and give the node its keys. A build that writes the node first needs those keys too, so the insert of the row
// also updates graph_nodes, and waits there before the node's own insert does.
func messageSteps(object string) []storeStep {
	const insert = "insert into messages ("
	steps := objectNodeSteps(object, "messages", insert)
	node, row := steps[0], steps[1]
	row.names = ""
	node.at = insert
	return append([]storeStep{row, node}, steps[2:]...)
}

func documentRemovalSteps() []storeStep {
	steps := objectNodeSteps("the document", "artifacts", "delete from artifacts where id = $1")
	steps[1].stamped = true
	return steps
}

func (r *storeWriterRig) objectCreate(name string, steps []storeStep, route string, body map[string]any) storeWriter {
	return storeWriter{
		name:  name,
		steps: steps,
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			return storeWriterRun{write: func() error {
				return statusOrError(dispatchRequest(t, r.call, http.MethodPost, route, body, "alice"), http.StatusCreated)
			}}
		},
	}
}

func (r *storeWriterRig) approvalRequest() storeWriter {
	return storeWriter{
		name: "openApprovalAsk",
		steps: append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))},
			objectNodeSteps("the approval request", "asks", "insert into asks (")...),
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			document := uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, r.fresh("approval")+".md",
				"# Approval\n\nWhat the request asks about.\n").Artifact.ID
			return storeWriterRun{write: func() error {
				return statusOrError(bearerRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests",
					map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}), http.StatusCreated)
			}}
		},
	}
}

func (r *storeWriterRig) askBlockSettle(t *testing.T) storeWriter {
	settler := docs.New(docs.Deps{Store: r.callStore, Events: r.direct.deps.Events, Origins: testOrigins, Clock: clocktest.New(time.Now())})
	shutDownAtEnd(t, settler)
	return storeWriter{
		name: "createAskBlock",
		steps: append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))},
			objectNodeSteps("the ask", "asks", "insert into asks (")...),
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			block := r.fresh("lock-block")
			document := uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, block+".md",
				"# Decision\n\n"+askBlockMarkdown(block, "Does the settled ask take the lock order?")).Artifact.ID
			return storeWriterRun{write: func() error {
				settler.SettleNow(document)
				return r.askBlockOpened(ctx, document, block)
			}}
		},
	}
}

func (r *storeWriterRig) askBlockOpened(ctx context.Context, document, block string) error {
	var readErr error
	if err := testwait.InHelper("api", fmt.Sprintf("the settlement of %s to open an ask for block %s", document, block), func() bool {
		var open bool
		if err := r.database.Pool.QueryRow(ctx, `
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

func (r *storeWriterRig) broadcastCopy() storeWriter {
	return storeWriter{
		name: "writeBroadcast",
		steps: append([]storeStep{{
			name: "the broadcast's row", order: ownerStep,
			hold: holdTableWrites("broadcasts"), at: "insert into broadcasts (",
			takes: []tableLock{{"broadcasts", rowExclusiveMode}},
		}}, messageSteps("the copy")...),
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			actor := model.Actor{Kind: "user", ID: "alice"}
			return storeWriterRun{write: func() error {
				_, _, err := r.direct.writeBroadcast(ctx, actor, "A broadcast the lock steps hold.", "btw",
					[]broadcastTarget{{sessionID: "s1", title: "planner"}}, []broadcastExclusion{})
				return err
			}}
		},
	}
}

const attemptRowStatement = "select " + messageDeliveryColumns + " from message_deliveries where message_id = $1 and attempt = $2 for update"

func (r *storeWriterRig) sessionReply() storeWriter {
	var parent string
	return storeWriter{
		name: "insertSessionReply",
		steps: append([]storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the answered attempt's row", order: projectionStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from message_deliveries where message_id = $1::uuid and attempt = 1 for update`, parent)
				},
				at:    attemptRowStatement,
				takes: []tableLock{{"message_deliveries", rowShareMode}},
			},
		}, messageSteps("the reply")...),
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			parent = createIssueMessage(t, r.handler, r.issue, map[string]any{
				"body": "Does the reply take the lock order?", "target": "session:s1", "delivery": "steer",
			}, "alice").ID
			relaySeededIntents(t, r.served, r.database, parent)
			answered := parent
			return storeWriterRun{write: func() error {
				return statusOrError(bearerRequest(t, r.call, http.MethodPost, "/api/v1/messages/"+answered+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "It does.",
				}), http.StatusCreated)
			}}
		},
	}
}

func (r *storeWriterRig) documentRemoval() storeWriter {
	return storeWriter{
		name:  "removeArtifact",
		steps: append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))}, documentRemovalSteps()...),
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			document := emptyDocument(t, r.handler, r.issue, r.fresh("Lock steps removal")+".md")
			return storeWriterRun{write: func() error {
				return statusOrError(dispatchRequest(t, r.call, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice"),
					http.StatusNoContent)
			}}
		},
	}
}

const (
	keptCauseMoveStatement = "with incoming as ("
	// graphInputLockStatement takes the stored nodes that a graph write names, by kind and id as the write itself does.
	graphInputLockStatement = "select public.dispatch_lock_graph_inputs("
)

func (r *storeWriterRig) lensedDocumentRemoval() storeWriter {
	var refKey, lens, finding string
	removal := documentRemovalSteps()
	node, row, event, gone := removal[0], removal[1], removal[2], removal[3]
	gone.hold = holdGoneTupleUnderTheNextEvents(&refKey)
	return storeWriter{
		name: "removeArtifact of a document a lens stands on",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)), node, row,
			{
				name: "the finding's node row", order: nodeStep,
				hold: holdNodeRow(refs.BlockNodeKind, &finding), at: graphInputLockStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the lens's node row", order: nodeStep,
				hold: holdNodeRow(graphstore.KindLens, &lens), at: graphInputLockStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the lens's and the finding's state tuples", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: keptCauseMoveStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
			event, gone,
		},
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			document := emptyDocument(t, r.handler, r.issue, r.fresh("Lock steps lensed removal")+".md")
			invoked := decodeBody[lensInvoked](t, created(t, "invoke a lens with a finding on "+document.RefKey,
				dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses", map[string]any{
					"on": "dispatch://" + r.issue + "/artifact/" + document.Slug, "kind": "trade-off",
					"findings": []string{"A finding the removal takes gone with its lens."},
				}, "alice")))
			if len(invoked.Findings) != 1 {
				t.Fatalf("the lens on %s holds %d findings, want the one it was invoked with", document.RefKey, len(invoked.Findings))
			}
			refKey, lens, finding = document.RefKey, invoked.ID, invoked.Findings[0].ID
			return storeWriterRun{write: func() error {
				return statusOrError(dispatchRequest(t, r.call, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice"),
					http.StatusNoContent)
			}}
		},
	}
}

func holdNodeRow(kind string, id *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
		t.Helper()
		holdRow(t, ctx, holder, `select 1 from graph_nodes where kind = '`+kind+`' and id = $1 for update`, *id)
	}
}

const heldEventIDs = 64

func holdGoneTupleUnderTheNextEvents(refKey *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
		t.Helper()
		holdStateUnderTheNextEvents(t, ctx, holder, graphstore.KindArtifact, *refKey, graphstore.StateGone)
	}
}

// holdStateUnderTheNextEvents holds the tuple that states state of the node under each of the next events, so a write
// waits only where it appends that tuple, and not at an earlier statement that writes graph_tuples.
func holdStateUnderTheNextEvents(t *testing.T, ctx context.Context, holder pgx.Tx, kind, id, state string) {
	t.Helper()
	var drawn int64
	if err := holder.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&drawn); err != nil {
		t.Fatalf("draw the next id of the events sequence: %v", err)
	}
	at := time.Now().UTC()
	tuples := make([]graphstore.Tuple, heldEventIDs)
	for index := range tuples {
		tuples[index] = graphstore.Tuple{
			FromKind: kind, FromID: id, Kind: graphstore.AttributeState,
			ToKind: graphstore.KindValue, ToID: state,
			At: at, Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: drawn + 1 + int64(index), Asserted: true,
		}
	}
	if err := graphstore.Write(ctx, holder, nil, tuples); err != nil {
		t.Fatalf("hold the %s tuple of %s %s under events %d to %d: %v", state, kind, id, drawn+1, drawn+heldEventIDs, err)
	}
}
