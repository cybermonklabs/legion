//go:build testhooks

package locksteps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (r *StoreWriterRig) AskAnswer() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "an ask's answer",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the answerer's node", Order: apitest.NodeStep,
				Hold: apitest.HoldNewNode, At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.askRowWrittenStep(),
			r.eventAppendStep(),
			r.plainTupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			ask := apitest.DecodeBody[model.Ask](t, apitest.Created(t, "open the ask the run answers", apitest.DispatchRequest(t, r.Handler, http.MethodPost,
				"/api/v1/issues/"+r.Issue+"/asks", map[string]any{"question": r.fresh("Which way do the lock steps answer, number") + "?"}, "alice"))).ID
			login := r.fresh("lock-answerer")
			return apitest.StoreWriterRun{
				Made: graphstore.PersonNode(login, model.Actor{Kind: "user", ID: login}, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
						map[string]any{"text": "This way."}, login), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) plainIssueWithAsk(t *testing.T) string {
	t.Helper()
	issue := apitest.DecodeBody[model.Issue](t, apitest.Created(t, "create the issue the run closes", apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": r.project, "title": r.fresh("The lock steps of a close, number"), "force": true}, "alice"))).Key
	apitest.Created(t, "open the ask the close withdraws", apitest.DispatchRequest(t, r.Handler, http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Does the close withdraw this?"}, "alice"))
	if err := api.ServerDepsForTest(r.Direct).Docs.SettleIssueDocuments(context.Background(), issue); err != nil {
		t.Fatalf("settle the documents of %s: %v", issue, err)
	}
	return issue
}

func (r *StoreWriterRig) IssueCloseWithdrawing() apitest.StoreWriter {
	var issue string
	return apitest.StoreWriter{
		Name: "an issue's close withdrawing its asks", ProjectKeyShare: true,
		Steps: r.patchIssueSteps(&issue),
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			issue = r.plainIssueWithAsk(t)
			closing := issue
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPatch, "/api/v2/issues/"+closing,
					map[string]any{"status": "done"}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *StoreWriterRig) IssueReopenRestoring() apitest.StoreWriter {
	var issue string
	return apitest.StoreWriter{
		Name: "an issue's reopen restoring its asks", ProjectKeyShare: true,
		Steps: r.patchIssueSteps(&issue),
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			issue = r.plainIssueWithAsk(t)
			apitest.ChangeIssue(t, r.Handler, issue, map[string]any{"status": "done"}, "alice")
			reopening := issue
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPatch, "/api/v2/issues/"+reopening,
					map[string]any{"status": "todo"}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *StoreWriterRig) DecisionKeep(t *testing.T, ctx context.Context) apitest.StoreWriter {
	const name = "lock-steps-choices.md"
	apitest.RequireAgentWrite(t, "upload the agent's decision", apitest.SessionRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Issue+"/artifacts", map[string]any{
		"name": name, "content": "::::decision{#d1}\nThe lock steps hold REST first.\n::::\n", "actor": apitest.SessionActor(),
	}), http.StatusCreated)
	choices := apitest.ReadDecisionDocument(t, r.Database, r.Issue, model.ArtifactSlug(name))
	document, err := api.ServerLoadArtifactForTest(r.Direct, ctx, r.Database.Pool, choices.Id)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	decision, found, err := api.ServerReadDecisionNodeForTest(r.Direct, ctx, r.Database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, "d1")
	if err != nil || !found {
		t.Fatalf("read the decision d1 of %s: found %t, %v", name, found, err)
	}
	return apitest.StoreWriter{
		Name: "WriteDecisionKeep",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the agreement", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "agreements"), At: "with before as (select token_id, session, agreed_at from agreements",
				Takes: []apitest.TableLock{{Table: "agreements", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			{
				Name: "the row that an older build reads", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "decision_keeps"), At: "commit",
				Takes: []apitest.TableLock{{Table: "decision_keeps", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the links that an older build reads", Order: apitest.TupleStep, Caused: true,
				Hold: holdTableWrites(r, "graph_tuples"), At: "commit",
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the keeper's node", Order: apitest.NodeStep,
				Hold: apitest.HoldNewNode, At: "commit",
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
			login := r.fresh("lock-keeper")
			return apitest.StoreWriterRun{
				Made: graphstore.PersonNode(login, model.Actor{Kind: "user", ID: login}, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+choices.Id+"/blocks/d1/keep",
						map[string]any{"text_sha256": decision.TextSHA256}, login), http.StatusOK)
				},
			}
		},
	}
}

const documentAskLockStepsText = "# Notes\n\n:::ask{#doc_q urgency=\"med\" multiple=\"false\"}\nDoes the delete withdraw this?\n\n" +
	"- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"

func (r *StoreWriterRig) DocumentDeleteOrRestore(name string, restore, closed bool) apitest.StoreWriter {
	var issue, document string
	room := apitest.StoreStep{
		Name: "the document's room lock", Order: apitest.RoomStep, At: "select pg_advisory_xact_lock(hashtext($1))",
		Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ apitest.StoreWriterRun) {
			t.Helper()
			if err := docs.LockDocumentRoom(ctx, holder, document); err != nil {
				t.Fatalf("hold the room lock of %s: %v", document, err)
			}
		},
	}
	mark := apitest.StoreStep{
		Name: "the delete mark", Order: apitest.ProjectionStep, At: "insert into artifact_deletions",
		Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ apitest.StoreWriterRun) {
			t.Helper()
			apitest.HoldRow(t, ctx, holder, `insert into artifact_deletions (artifact_id) values ($1::uuid)
				on conflict (artifact_id) do update set delete_count = artifact_deletions.delete_count`, document)
		},
		Takes: []apitest.TableLock{{Table: "artifact_deletions", Mode: apitest.RowExclusiveMode}},
	}
	if restore {
		mark.At = "update artifact_deletions"
	}
	steps := []apitest.StoreStep{apitest.RunOwnerLockStep(&issue), room, r.askRowWrittenStep(), r.eventAppendStep(), r.plainTupleAppendStep(), mark}
	if restore {
		steps = []apitest.StoreStep{apitest.RunOwnerLockStep(&issue), room, mark, r.askRowWrittenStep(), r.eventAppendStep(), r.plainTupleAppendStep()}
	}
	return apitest.StoreWriter{
		Name: name, Steps: steps, ProjectKeyShare: true,
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			issue = apitest.IssueIn(t, r.Handler, r.project, r.fresh("The lock steps of a document ask"))
			document = apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "notes.md", documentAskLockStepsText).Artifact.ID
			if err := api.ServerDepsForTest(r.Direct).Docs.SettleIssueDocuments(ctx, issue); err != nil {
				t.Fatalf("settle the documents of %s: %v", issue, err)
			}
			apitest.RequireBlockAsk(t, r.Handler, issue, document, "doc_q")
			if closed {
				apitest.CloseArtifactIssue(t, r.Handler, issue)
			}
			path := "/api/v1/artifacts/" + document
			method, status := http.MethodDelete, http.StatusNoContent
			if restore {
				apitest.RemovedDocument(t, r.Handler, document)
				method, path, status = http.MethodPost, path+"/restores", http.StatusOK
			}
			request := apitest.NewDispatchRequest(t, method, path, nil, "alice")
			return apitest.StoreWriterRun{Write: func() error {
				response := httptest.NewRecorder()
				r.call.ServeHTTP(response, request)
				return apitest.StatusOrError(response, status)
			}}
		},
	}
}
