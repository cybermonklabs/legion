package api

import (
	"net/http"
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
	if err := f.served.recordGoingSources(ctx, question.ID, []going.Hit{{Kind: "issue", ID: private}, {Kind: "issue", ID: public}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, event := range []going.Event{going.Text("both source words"), going.End(3, 0)} {
		if _, err := appendGoingEvent(ctx, f.database.Pool, question.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	reader := model.BrowserActor("bob")
	replay := func(id string, want bool) {
		t.Helper()
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, "bob")
		if id != question.ID {
			wantStatus(t, "missing run", response, http.StatusNotFound)
			return
		}
		wantStatus(t, "read admitted run", response, http.StatusOK)
		body := response.Body.String()
		if strings.Contains(body, "both source words") != want || strings.Contains(body, "ANSWER_WITHDRAWN") == want {
			t.Fatalf("replay readable=%t: %s", want, body)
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
		`select count(*) from going_request_sources where request_id = $1::uuid`, question.ID).Scan(&sources); err != nil || sources != 1 {
		t.Fatalf("request-readable source evidence = %d (%v), want only the public input", sources, err)
	}
	if err := f.database.Pool.QueryRow(ctx, `select count(*) from going_request_sources where request_id = $1::uuid`,
		question.ID).Scan(&sources); err != nil || sources != 2 {
		t.Fatalf("retained original evidence = %d (%v), want both inputs", sources, err)
	}
	replay(question.ID, false)
	replay("99000000-0000-4000-8000-000000000001", false)
}
