package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func installAtDirectCommit(t *testing.T, schemas ...pmdoc.BlockSchema) *int {
	t.Helper()
	checks := 0
	docs.OnTransactionSchemaCheckForTest(func() {
		if checks < len(schemas) {
			if err := pmdoc.Install(schemas[checks]); err != nil {
				t.Errorf("install schema at the transaction commit: %v", err)
			}
		}
		checks++
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	return &checks
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestADirectMessageAnInstallOvertakesIsValidatedAgainBeforeItStoresAnything(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SCHEMA", "Direct message schema", "Plain spec.")
	var before int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	installAtDirectCommit(t, waiting)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": ":::ask{#question}\nShould this be allowed?\n:::\n",
	}, "alice")
	if response.Code < 400 || response.Code >= 500 {
		t.Fatalf("message response=%d %s, want the installed schema's body refusal", response.Code, response.Body.String())
	}
	var messages, after int
	if err := database.Pool.QueryRow(context.Background(), `select (select count(*) from messages where issue_key = $1), (select count(*) from events)`, issue.Key).Scan(&messages, &after); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || after != before {
		t.Fatalf("refused message stored %d messages and %d events, want 0 and %d", messages, after, before)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestADirectMessageTwoInstallsOvertakeStoresNoRowsOrEvents(t *testing.T) {
	useServedBlockSchema(t)
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SCHEMA", "Direct message retry", "Plain spec.")
	var before int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 2), pmdoctest.CalloutKindCreatableSince(t, 3))
	input := map[string]any{"body": "A message whose first two attempts are rolled back."}
	path := "/api/v1/issues/" + issue.Key + "/messages"
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("message response=%d %s, want retryable 503", response.Code, response.Body.String())
	}
	var messages, after int
	if err := database.Pool.QueryRow(context.Background(), `select (select count(*) from messages where issue_key = $1), (select count(*) from events)`, issue.Key).Scan(&messages, &after); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || after != before {
		t.Fatalf("two installs stored %d messages and %d events, want 0 and %d", messages, after, before)
	}
	response = dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("same message sent again=%d %s, want 201", response.Code, response.Body.String())
	}
}
