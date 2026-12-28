package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestEveryAskTransitionAndKeepTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	for _, writer := range []storeWriter{
		rig.askAnswer(),
		rig.issueCloseWithdrawing(),
		rig.issueReopenRestoring(),
		rig.decisionKeep(t, ctx),
	} {
		t.Run(writer.name, func(t *testing.T) {
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}

const settledRowStatement = "update asks set state = $2,"

func (r *storeWriterRig) askRowWrittenStep() storeStep {
	return storeStep{
		name: "the ask's row written", order: projectionStep,
		hold: holdTableWrites(r, "asks"), at: settledRowStatement,
		takes: []tableLock{{"asks", rowExclusiveMode}},
	}
}

func runOwnerLockStep(issue *string) storeStep {
	return storeStep{
		name: "the owner lock", order: ownerStep,
		hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
			t.Helper()
			ownerLockStep(store.IssueOwner(*issue)).hold(t, ctx, holder, run)
		},
		at: store.OwnerLockStatement,
	}
}

func (r *storeWriterRig) askAnswer() storeWriter {
	return storeWriter{
		name: "closeAskTx answering",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the answerer's node", order: nodeStep,
				hold: holdNewNode, at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			r.askRowWrittenStep(),
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			ask := decodeBody[model.Ask](t, created(t, "open the ask the run answers", dispatchRequest(t, r.handler, http.MethodPost,
				"/api/v1/issues/"+r.issue+"/asks", map[string]any{"question": r.fresh("Which way do the lock steps answer, number") + "?"}, "alice"))).ID
			login := r.fresh("lock-answerer")
			return storeWriterRun{
				made: graphstore.PersonNode(login, model.Actor{Kind: "user", ID: login}, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(dispatchRequest(t, r.call, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
						map[string]any{"text": "This way."}, login), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) plainIssueWithAsk(t *testing.T) string {
	t.Helper()
	issue := decodeBody[model.Issue](t, created(t, "create the issue the run closes", dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.project, "title": r.fresh("The lock steps of a close, number"), "force": true}, "alice"))).Key
	created(t, "open the ask the close withdraws", dispatchRequest(t, r.handler, http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Does the close withdraw this?"}, "alice"))
	if err := r.direct.deps.Docs.SettleIssueDocuments(context.Background(), issue); err != nil {
		t.Fatalf("settle the documents of %s: %v", issue, err)
	}
	return issue
}

func (r *storeWriterRig) patchIssueSteps(issue *string) []storeStep {
	return []storeStep{runOwnerLockStep(issue), r.askRowWrittenStep(), r.eventAppendStep(), r.plainTupleAppendStep()}
}

func (r *storeWriterRig) plainTupleAppendStep() storeStep {
	step := r.tupleAppendStep()
	step.at = plainTupleAppendStatement
	return step
}

func (r *storeWriterRig) issueCloseWithdrawing() storeWriter {
	var issue string
	return storeWriter{
		name: "recordWithdrawnAsksTx closing", projectKeyShare: true,
		steps: r.patchIssueSteps(&issue),
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			issue = r.plainIssueWithAsk(t)
			closing := issue
			return storeWriterRun{write: func() error {
				return statusOrError(dispatchRequest(t, r.call, http.MethodPatch, "/api/v1/issues/"+closing,
					map[string]any{"status": "done"}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *storeWriterRig) issueReopenRestoring() storeWriter {
	var issue string
	return storeWriter{
		name: "queueRestoredAskEvents reopening", projectKeyShare: true,
		steps: r.patchIssueSteps(&issue),
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			issue = r.plainIssueWithAsk(t)
			if closed := dispatchRequest(t, r.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
				t.Fatalf("close %s before its reopen: status=%d body=%s", issue, closed.Code, closed.Body.String())
			}
			reopening := issue
			return storeWriterRun{write: func() error {
				return statusOrError(dispatchRequest(t, r.call, http.MethodPatch, "/api/v1/issues/"+reopening,
					map[string]any{"status": "todo"}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *storeWriterRig) decisionKeep(t *testing.T, ctx context.Context) storeWriter {
	const name = "lock-steps-choices.md"
	requireAgentWrite(t, "upload the agent's decision", sessionRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
		"name": name, "content": "::::decision{#d1}\nThe lock steps hold REST first.\n::::\n", "actor": sessionActor(),
	}), http.StatusCreated)
	choices := readDecisionDocument(t, r.database, r.issue, model.ArtifactSlug(name))
	document, err := r.direct.loadArtifact(ctx, r.database.Pool, choices.id)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	decision, found, err := r.direct.readDecisionNode(ctx, r.database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, "d1")
	if err != nil || !found {
		t.Fatalf("read the decision d1 of %s: found %t, %v", name, found, err)
	}
	return storeWriter{
		name: "keepDecisionNode",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the keeper's node", order: nodeStep,
				hold: holdNewNode, at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the Keep's row", order: projectionStep, names: "the keeper's node",
				hold: holdTableWrites(r, "decision_keeps"), at: "insert into decision_keeps (",
				takes: []tableLock{{"decision_keeps", rowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			login := r.fresh("lock-keeper")
			return storeWriterRun{
				made: graphstore.PersonNode(login, model.Actor{Kind: "user", ID: login}, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(dispatchRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/blocks/d1/keep",
						map[string]any{"text_sha256": decision.TextSHA256}, login), http.StatusOK)
				},
			}
		},
	}
}

func TestDocumentDeleteAndRestoreTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		restore, closed bool
	}{
		{name: "delete withdraws the open ask"},
		{name: "restore opens the withdrawn ask", restore: true},
		{name: "restore rewrites the withdrawn ask on a closed issue", restore: true, closed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreWriterRigWithDeleteFile(t, documentDeleteOn(t))
			var issue, document string
			room := storeStep{
				name: "the document's room lock", order: roomStep, at: "select pg_advisory_xact_lock(hashtext($1))",
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
					t.Helper()
					if err := docs.LockDocumentRoom(ctx, holder, document); err != nil {
						t.Fatalf("hold the room lock of %s: %v", document, err)
					}
				},
			}
			mark := storeStep{
				name: "the delete mark", order: projectionStep, at: "insert into artifact_deletions",
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
					t.Helper()
					holdRow(t, ctx, holder, `insert into artifact_deletions (artifact_id) values ($1::uuid)
						on conflict (artifact_id) do update set delete_count = artifact_deletions.delete_count`, document)
				},
				takes: []tableLock{{"artifact_deletions", rowExclusiveMode}},
			}
			if row.restore {
				mark.at = "update artifact_deletions"
			}
			steps := []storeStep{runOwnerLockStep(&issue), room, rig.askRowWrittenStep(), rig.eventAppendStep(), rig.plainTupleAppendStep(), mark}
			if row.restore {
				steps = []storeStep{runOwnerLockStep(&issue), room, mark, rig.askRowWrittenStep(), rig.eventAppendStep(), rig.plainTupleAppendStep()}
			}
			writer := storeWriter{
				name: row.name, steps: steps, projectKeyShare: true,
				ready: func(t *testing.T, ctx context.Context) storeWriterRun {
					issue = issueIn(t, rig.handler, rig.project, rig.fresh("The lock steps of a document ask"))
					document = uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "notes.md", documentOf("Notes",
						askBlockText("doc_q", "Does the delete withdraw this?"))).Artifact.ID
					if err := rig.direct.deps.Docs.SettleIssueDocuments(ctx, issue); err != nil {
						t.Fatalf("settle the documents of %s: %v", issue, err)
					}
					requireBlockAsk(t, rig.handler, issue, document, "doc_q")
					if row.closed {
						closeArtifactIssue(t, rig.handler, issue)
					}
					path := "/api/v1/artifacts/" + document
					method, status := http.MethodDelete, http.StatusNoContent
					if row.restore {
						removedDocument(t, rig.handler, document)
						method, path, status = http.MethodPost, path+"/restores", http.StatusOK
					}
					request := newDispatchRequest(t, method, path, nil, "alice")
					return storeWriterRun{write: func() error {
						response := httptest.NewRecorder()
						rig.call.ServeHTTP(response, request)
						return statusOrError(response, status)
					}}
				},
			}
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, t.Context(), rig, writer)
		})
	}
}
