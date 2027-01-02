//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ReasoningRig struct {
	t                                                *testing.T
	Handler                                          http.Handler
	Database                                         *store.Store
	Deps                                             core.Deps
	Issue                                            string
	Routes                                           apitest.NodeRoutes
	Spec, Requirement, Paragraph, Check, SecondCheck string
	RequirementNode                                  string
}

func NewReasoningRig(t *testing.T) ReasoningRig {
	t.Helper()
	return NewReasoningRigOn(t, TestServerOptions{})
}

func NewReasoningRigOn(t *testing.T, options TestServerOptions) ReasoningRig {
	t.Helper()
	handler, database, deps := NewTestServer(t, options)
	return SeedReasoningRig(t, handler, database, deps)
}

func SeedReasoningRig(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps) ReasoningRig {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "RSN", "Reasoned work",
		"An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	rig := ReasoningRig{t: t, Handler: handler, Database: database, Deps: deps, Issue: issue.Key, Routes: apitest.NodeRoutes{Version: "v1"}}
	rig.Spec = "dispatch://" + issue.Key + "/spec"
	rig.Requirement = refs.BlockRef(rig.Spec, "r1")
	rig.Paragraph = refs.BlockRef(rig.Spec, FirstBlockOf(t, handler, issue.PrimaryArtifactID))
	if err := database.Pool.QueryRow(context.Background(),
		`select ref_key || '#r1' from artifacts where id = $1::uuid`, issue.PrimaryArtifactID).Scan(&rig.RequirementNode); err != nil {
		t.Fatalf("read the requirement's node id: %v", err)
	}
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", rig.Requirement)+"\n"+apitest.CheckServing("k2", rig.Requirement))
	document := "dispatch://" + issue.Key + "/artifact/" + verification.Artifact.Slug
	rig.Check, rig.SecondCheck = refs.BlockRef(document, "k1"), refs.BlockRef(document, "k2")
	return rig
}

func (r ReasoningRig) Post(path string, body map[string]any, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.Handler, http.MethodPost, r.Routes.Under(r.Issue, path), body, login)
}

func (r ReasoningRig) PostLens(body map[string]any, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.Handler, http.MethodPost, r.Routes.Lenses(r.Issue), body, login)
}

func (r ReasoningRig) As() apitest.Sender {
	return func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(r.t, r.Handler, method, path, body, "alice")
	}
}

func (r ReasoningRig) Invoke(on, kind, login string, extra map[string]any) issues.LensInvokedForTest {
	r.t.Helper()
	body := map[string]any{"on": on, "kind": kind}
	for key, value := range extra {
		body[key] = value
	}
	response := r.PostLens(body, login)
	if response.Code != http.StatusCreated {
		r.t.Fatalf("invoke a %s lens on %s as %s: status=%d body=%s", kind, on, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.LensInvokedForTest](r.t, response)
}

func (r ReasoningRig) Counts(kind, tupleKind string) (nodes, tuples int) {
	r.t.Helper()
	if err := r.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes where kind = $1), (select count(*) from graph_tuples where kind = $2)
	`, kind, tupleKind).Scan(&nodes, &tuples); err != nil {
		r.t.Fatalf("count the %s nodes and the %s tuples: %v", kind, tupleKind, err)
	}
	return nodes, tuples
}

func (r ReasoningRig) Current(fromKind, fromID, kind string) []string {
	r.t.Helper()
	ends := apitest.FarEnds(r.t, r.Database, fromKind, fromID, kind)
	slices.Sort(ends)
	return ends
}
