//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RetireTestDocument(t *testing.T, database *store.Store, artifactID string) docs.Retirement {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	retirement, err := docs.RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it.")
	if err != nil {
		t.Fatalf("retire %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	return retirement
}

func ApprovalStateOf(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/artifacts/%s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	artifact := DecodeBody[model.Artifact](t, response)
	if artifact.Approval == nil {
		t.Fatalf("GET /api/v1/artifacts/%s answers no approval", artifactID)
	}
	return artifact.Approval.State
}
