package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestShortCardSourceRowsKeepDeniedInputsForWithdrawal(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	private := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	public := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	ctx := store.WithSystemWork(t.Context())
	question, err := f.served.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "bob"}, "", "Explain both inputs")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.served.recordGoingSources(ctx, question.ID, []going.Hit{{Kind: "issue", ID: private}, {Kind: "issue", ID: public}}, nil); err != nil {
		t.Fatal(err)
	}
	reader := model.BrowserActor("bob")
	replay := func(id string, want bool) {
		t.Helper()
		request := f.served.requestContext(withRequestViewer(t.Context(), reader))
		visible, err := f.served.canReplayShortCard(request, id, reader)
		if err != nil || visible != want {
			t.Fatalf("replay %s = %t (%v), want %t", id, visible, err, want)
		}
	}
	replay(question.ID, true)
	setVaultVisibility(t, f, model.ProjectPrivate)
	wantStatus(t, "deny the original source", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+private, nil, "bob"), http.StatusNotFound)
	request := f.served.requestContext(withRequestViewer(t.Context(), reader))
	viewer, err := f.served.requestViewer(request)
	if err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, f.database)
	var sources int
	if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: viewer.Person, Sees: viewer.Sees, Open: viewer.Open}),
		`select count(*) from going_request_sources where request_id = $1::uuid`, question.ID).Scan(&sources); err != nil || sources != 2 {
		t.Fatalf("request-readable source evidence = %d (%v), want both original inputs", sources, err)
	}
	replay(question.ID, false)
	replay("99000000-0000-4000-8000-000000000001", false)
}

func TestAGoingRunGoesOnWithoutAnItemThatWasRemovedAfterItsSearch(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	hidden := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	public := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	removed := createIssueDocument(t, f.handler, public, "removed-notes.md", "# Notes\n\nThe run found these.\n")
	asker := model.Actor{Kind: "user", ID: "bob"}
	question, err := f.served.recordGoingRequest(store.WithSystemWork(t.Context()), asker, "", "Explain the inputs")
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "remove the document", removeDocument(t, f.handler, removed.ID), http.StatusNoContent)
	request := f.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor("bob")))
	if err := f.served.recordGoingSources(request, question.ID, []going.Hit{
		{Kind: "issue", ID: hidden}, {Kind: "document", ID: removed.ID}, {Kind: "issue", ID: public},
	}, nil); err != nil {
		t.Fatalf("record the sources after the removal of one: %v", err)
	}
	var sources []string
	if err := f.database.Pool.QueryRow(t.Context(), `select array_agg(item_id order by item_id) from going_request_sources where request_id = $1::uuid`, question.ID).Scan(&sources); err != nil {
		t.Fatal(err)
	}
	want := []string{hidden, public}
	slices.Sort(want)
	if !slices.Equal(sources, want) {
		t.Errorf("the run holds the sources %q, want %q: the item that bob may not see any more, and the one that he may", sources, want)
	}
	if _, err := appendGoingEvent(request, f.served.deps.Store.Pool, question.ID, going.Item(going.Hit{Kind: "document", ID: removed.ID, Title: "removed-notes.md"})); err != nil {
		t.Errorf("list the removed document in the run's card: %v", err)
	}
}
