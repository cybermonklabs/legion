package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func TestWriteRecipientsHideUnreachableSubscribersOnWriteAndReplay(t *testing.T) {
	fixture := newFollowerReachFixture(t, false)
	const privateSubscriber = "proved-private-receipt-subscriber"
	const publicSubscriber = "proved-public-receipt-subscriber"
	const issueTopic = "notifications.dispatch.issue.TEST-1.>"
	listenerURL, _ := newReachHTTPListener(t, map[string][]string{
		privateSubscriber: {issueTopic},
		publicSubscriber:  {reachHTTPWideTopic},
	}, []map[string]any{
		liveRow(privateSubscriber, fakeSession{title: "Private subscriber"}),
		liveRow(publicSubscriber, fakeSession{title: "Public subscriber"}),
	}, nil, map[string][]string{
		privateSubscriber: {privateTestProject},
		publicSubscriber:  {"TEST"},
	})
	handler, _, _, server := newRegisteredTestServer(t, testServerOptions{store: fixture.database, envoyURL: listenerURL})
	server.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: fixture.database}, ids)
	}
	post := func(token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/issues/TEST-1/comments", strings.NewReader(`{"body":"Reply with subscriber audience."}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dispatch-User", followerReader)
		req.Header.Set("Idempotency-Key", token)
		req.Header.Set("Prefer", `return=representation; include="dispatch-recipients"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusCreated {
			t.Fatalf("post returned %d %s", response.Code, response.Body)
		}
		return response
	}
	ids := func(response *httptest.ResponseRecorder) []string {
		t.Helper()
		body := decodeBody[struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}](t, response)
		if body.Recipients == nil {
			t.Fatalf("post did not return write_recipients: %s", response.Body)
		}
		var sessions []string
		for _, item := range body.Recipients.Items {
			if item.Kind == "session" && item.State == "subscribed" {
				sessions = append(sessions, item.ID)
			}
		}
		slices.Sort(sessions)
		return sessions
	}
	seedExec(t, fixture.database, "the writer can initially reach both subscribers", `insert into project_access
		(project_key, principal_kind, principal, added_by) values ($1, 'person', $2, '{"kind":"user","id":"alice"}')`, privateTestProject, followerReader)
	const key = "receipt-reach-before-revocation"
	if got := ids(post(key)); !slices.Equal(got, []string{privateSubscriber, publicSubscriber}) {
		t.Fatalf("authorized subscription audience = %v, want both exact and wildcard recipients", got)
	}
	seedExec(t, fixture.database, "revoke the writer's private access", `delete from project_access
		where project_key = $1 and principal_kind = 'person' and principal = $2`, privateTestProject, followerReader)
	replay := post(key)
	if !replayed(replay) {
		t.Fatalf("the first key did not replay its answer: %s", replay.Body)
	}
	for _, answer := range []*httptest.ResponseRecorder{replay, post("receipt-reach-after-revocation")} {
		if got := ids(answer); !slices.Equal(got, []string{publicSubscriber}) || strings.Contains(answer.Body.String(), privateSubscriber) {
			t.Errorf("subscriber audience after access loss = %v, want only %s, body %s", got, publicSubscriber, answer.Body)
		}
	}
}
