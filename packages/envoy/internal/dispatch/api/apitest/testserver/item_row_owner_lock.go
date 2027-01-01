//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ItemRowFixture struct {
	Handler    http.Handler
	Database   *store.Store
	Deps       core.Deps
	Served     *api.ServerForTest
	IssueKey   string
	ArtifactID string
}

func NewItemRowFixture(t *testing.T, options TestServerOptions, title, spec string) ItemRowFixture {
	t.Helper()
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	return SeedItemRowFixture(t, handler, database, deps, served, title, spec)
}

func SeedItemRowFixture(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest, title, spec string) ItemRowFixture {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "LOCK", title, spec)
	return ItemRowFixture{
		Handler:    handler,
		Database:   database,
		Deps:       deps,
		Served:     served,
		IssueKey:   issue.Key,
		ArtifactID: issue.PrimaryArtifactID,
	}
}

func (f ItemRowFixture) RouteWrite(
	t *testing.T,
	writes string,
	send func(handler http.Handler) *httptest.ResponseRecorder,
	wrote func(t *testing.T, answer *httptest.ResponseRecorder),
) apitest.LockedItemWrite {
	t.Helper()
	handler, pid := OneConnectionHandler(t, f.Deps)
	var answer *httptest.ResponseRecorder
	return apitest.LockedItemWrite{
		Database: f.Database,
		Owner:    store.IssueOwner(f.IssueKey),
		Pid:      pid,
		Writes:   writes,
		Call: func() string {
			answer = send(handler)
			return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
		},
		Wrote:    func(t *testing.T) { wrote(t, answer) },
		Server:   f.Handler,
		Send:     send,
		Answered: wrote,
	}
}

func SessionReplyWrite(
	t *testing.T,
	answered func(t *testing.T, answer *httptest.ResponseRecorder, fixture ItemRowFixture, messageID string),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture ItemRowFixture, messageID string),
) apitest.LockedItemWrite {
	t.Helper()
	listener := apitest.ItemRowSessionListener(t, "btw")
	fixture := NewItemRowFixture(t, TestServerOptions{EnvoyURL: listener.URL}, "Session reply", "A spec.\n")
	message := apitest.CreateIssueMessage(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	RelaySeededIntents(t, fixture.Served, fixture.Database, message.ID)
	if state := AwaitAttemptSettled(t, fixture.Database, message.ID, "", 1); state != "sent" {
		t.Fatalf("the message this row is answered settled %s, want one attempt sent to the listener's session", state)
	}
	write := fixture.RouteWrite(t, "the reply message it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
				"actor":   map[string]any{"kind": "session", "id": "s1"},
				"attempt": 1,
				"body":    "The reply the held lock delays.",
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) { answered(t, answer, fixture, message.ID) })
	if meanwhile != nil {
		write.Meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, message.ID) }
	}
	return write
}

func (f ItemRowFixture) CommentBody(t *testing.T, commentID string) string {
	t.Helper()
	var body string
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select body from comments where id = $1`, commentID).Scan(&body); err != nil {
		t.Fatalf("read the comment's body: %v", err)
	}
	return body
}

func (f ItemRowFixture) CommentResolved(t *testing.T, commentID string) bool {
	t.Helper()
	var resolved bool
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select resolved from comments where id = $1`, commentID).Scan(&resolved); err != nil {
		t.Fatalf("read the comment's resolution: %v", err)
	}
	return resolved
}

func (f ItemRowFixture) MessageBody(t *testing.T, messageID string) string {
	t.Helper()
	var body string
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select body from messages where id = $1`, messageID).Scan(&body); err != nil {
		t.Fatalf("read the message's body: %v", err)
	}
	return body
}

func (f ItemRowFixture) AskQuestion(t *testing.T, askID string) string {
	t.Helper()
	var question string
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select question from asks where id = $1`, askID).Scan(&question); err != nil {
		t.Fatalf("read the ask's question: %v", err)
	}
	return question
}

func (f ItemRowFixture) AskState(t *testing.T, askID string) string {
	t.Helper()
	var state string
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select state from asks where id = $1`, askID).Scan(&state); err != nil {
		t.Fatalf("read the ask's state: %v", err)
	}
	return state
}

func (f ItemRowFixture) AskIsApproval(t *testing.T, askID string) bool {
	t.Helper()
	var approval bool
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select approval is not null from asks where id = $1`, askID).Scan(&approval); err != nil {
		t.Fatalf("read the ask's approval: %v", err)
	}
	return approval
}

func (f ItemRowFixture) AnchorBlockID(t *testing.T, commentID string) string {
	t.Helper()
	var blockID *string
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select anchor->>'block_id' from comments where id = $1`, commentID).Scan(&blockID); err != nil {
		t.Fatalf("read the comment's anchor block: %v", err)
	}
	if blockID == nil {
		return ""
	}
	return *blockID
}

func (f ItemRowFixture) AskAnchorArtifactID(t *testing.T, askID string) string {
	t.Helper()
	var artifactID string
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select anchor->>'artifact_id' from asks where id = $1`, askID).Scan(&artifactID); err != nil {
		t.Fatalf("read the document the ask's anchor names: %v", err)
	}
	return artifactID
}

func OneConnectionStore(t *testing.T, deps core.Deps) (*store.Store, storetest.CurrentPID) {
	t.Helper()
	return apitest.OneConnectionStoreOn(t, deps.Store.Pool.Config())
}
