//go:build testhooks

package locksteps

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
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
