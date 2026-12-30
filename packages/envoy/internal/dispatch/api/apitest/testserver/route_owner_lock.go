//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type RouteFixture struct {
	Options TestServerOptions
	Spec    string
}

func (b RouteFixture) Issue(t *testing.T, title string) ItemRowFixture {
	t.Helper()
	return NewItemRowFixture(t, b.Options, title, b.IssueSpec())
}

// DaemonIssue is Issue on a server whose handler also sends daemon records as a proven daemon.
func (b RouteFixture) DaemonIssue(t *testing.T, title string) (ItemRowFixture, *DaemonStepHandler) {
	t.Helper()
	handler, database, deps, served := NewStepTestServer(t, b.Options)
	return SeedItemRowFixture(t, handler, database, deps, served, title, b.IssueSpec()), handler
}

func (b RouteFixture) IssueSpec() string {
	if b.Spec == "" {
		return "A spec.\n"
	}
	return b.Spec
}

func MentionRetryWrite(
	t *testing.T,
	base RouteFixture,
	listenerURL, body string,
	answered func(t *testing.T, answer *httptest.ResponseRecorder),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture ItemRowFixture, commentID string),
) apitest.LockedItemWrite {
	t.Helper()
	base.Options.EnvoyURL = listenerURL
	fixture := base.Issue(t, "Mention retry")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body":     body,
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !base.Options.Relay {
		RelaySeededIntents(t, fixture.Served, fixture.Database, comment.ID)
	}
	SettledCommentDeliveries(t, fixture.Database, comment.ID)
	write := fixture.RouteWrite(t, "the delivery attempt it claims",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
		},
		answered)
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, comment.ID) }
	return write
}

func MessageRetryWrite(
	t *testing.T,
	base RouteFixture,
	listenerURL, body string,
	answered func(t *testing.T, answer *httptest.ResponseRecorder),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture ItemRowFixture, messageID string),
) apitest.LockedItemWrite {
	t.Helper()
	base.Options.EnvoyURL, base.Options.Relay = listenerURL, true
	fixture := base.Issue(t, "Message retry")
	message := apitest.CreateIssueMessage(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body": body, "target": "session:s1", "delivery": "btw",
	}, "alice")
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("the message this row retries = %#v, want one attempt sent to the listener's session",
			message.Deliveries)
	}
	write := fixture.RouteWrite(t, "the delivery attempt it claims",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": "btw"}, "alice")
		},
		answered)
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, message.ID) }
	return write
}

func (f ItemRowFixture) RowCount(t *testing.T, query string, arg any) int {
	t.Helper()
	var count int
	if err := f.Database.Pool.QueryRow(context.Background(), query, arg).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	return count
}

func (f ItemRowFixture) ReviewCount(t *testing.T, artifactID string) int {
	t.Helper()
	var count int
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_reviews where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the document's reviews: %v", err)
	}
	return count
}
