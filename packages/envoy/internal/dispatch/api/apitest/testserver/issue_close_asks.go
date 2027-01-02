//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func NewCloseAsksFixtureSettlingAfter(t *testing.T, settle time.Duration) apitest.CloseAsksFixture {
	t.Helper()
	var documents *docs.Service
	handler, database := NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: settle})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closing with asks", apitest.CloseDecision)
	f := apitest.CloseAsksFixture{Handler: handler, Database: database, Documents: documents, Issue: issue.Key, Spec: issue.PrimaryArtifactID}
	settleDocuments := func(what string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), f.Issue); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
	}
	settleDocuments("the spec")
	apitest.AwaitIndexedAskBlock(t, handler, f.Spec, "close-decision", "Ship it?")
	f.BlockAsk = apitest.RequireBlockAsk(t, handler, f.Issue, f.Spec, "close-decision")
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": apitest.CloseDecision,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	f.Copy = apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	settleDocuments("the copy")
	apitest.AwaitTextShows(t, handler, f.Copy, "the copy of the open decision", apitest.Contains(
		`#close-decision state="open" copied_from="`+f.BlockAsk+`"`,
	), nil)
	AwaitSettled(t, database, f.Spec, f.Copy)
	f.ApprovalAsk = apitest.RequestApproval(t, handler, f.Spec).ID

	f.PersonAsk = apitest.CreateSessionAsk(t, handler, f.Issue, "Which region?")
	f.AgentAsk = apitest.CreateSessionAsk(t, handler, f.Issue, "Which owner?")
	if reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"body": "Who are the candidates?", "ask_id": f.AgentAsk,
	}, "alice"); reply.Code != http.StatusCreated {
		t.Fatalf("reply to the agent's ask: status=%d body=%s", reply.Code, reply.Body.String())
	}
	f.AnsweredAsk = apitest.CreateSessionAsk(t, handler, f.Issue, "Ship on Monday?")
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+f.AnsweredAsk+"/answer", map[string]any{
		"text": "Yes.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	f.RetractedAsk = apitest.CreateSessionAsk(t, handler, f.Issue, "Still needed?")
	if retracted := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+f.RetractedAsk+"/resolve", map[string]any{
		"kind": "retracted", "reason": "Not needed.", "actor": apitest.SessionActor(),
	}); retracted.Code != http.StatusOK {
		t.Fatalf("retract: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	for ask, want := range map[string]string{f.PersonAsk: "human", f.AgentAsk: "agent", f.BlockAsk: "human", f.ApprovalAsk: "human"} {
		if got := ReadBlockAsk(t, handler, ask); got.State != "open" || got.WaitingOn != want {
			t.Fatalf("ask %s = %s waiting on %q, want open waiting on %s", ask, got.State, got.WaitingOn, want)
		}
	}
	settleDocuments("the issue's documents")
	AwaitSettled(t, database, f.Spec, f.Copy)
	return f
}

func RequireWithdrawn(t *testing.T, handler http.Handler, issue, ask string, closedBy model.Actor) {
	t.Helper()
	got := ReadBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil {
		t.Fatalf("ask %s = %s %#v, want resolved", ask, got.State, got.Resolution)
	}
	if got.Resolution.Kind != "withdrawn" || got.Resolution.Reason != "Withdrawn by the close of "+issue+"." {
		t.Fatalf("ask %s resolution = %#v, want withdrawn by the close of %s", ask, got.Resolution, issue)
	}
	if !reflect.DeepEqual(got.Resolution.Actor, closedBy) {
		t.Fatalf("ask %s withdrawn by %#v, want the closer %#v", ask, got.Resolution.Actor, closedBy)
	}
	if got.Resolution.At.IsZero() {
		t.Fatalf("ask %s resolution has no time", ask)
	}
}

type documentSettlements struct {
	Pending, Running int
}

func AwaitSettled(t *testing.T, database *store.Store, documents ...string) {
	t.Helper()
	var clocks []*clocktest.Fake
	var services []*docs.Service
	for _, quiet := range QuietServersOn(database.Pool.Config().ConnConfig.Database) {
		if quiet.documentClock != nil {
			clocks = append(clocks, quiet.documentClock)
		}
		if quiet.Documents != nil && !slices.Contains(services, quiet.Documents) {
			services = append(services, quiet.Documents)
		}
	}
	apitest.AwaitSettledOn(t, fmt.Sprintf("documents %v to owe no settlement and run none (their pending settlements, and the settlements of them running)", documents), func() (documentSettlements, bool) {
		var settlements documentSettlements
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])
		`, documents).Scan(&settlements.Pending); err != nil {
			t.Fatalf("read pending settlements: %v", err)
		}
		for _, service := range services {
			for _, document := range documents {
				if service.SettlesForTest(document) {
					settlements.Running++
				}
			}
		}
		return settlements, settlements == documentSettlements{}
	}, clocks...)
}
