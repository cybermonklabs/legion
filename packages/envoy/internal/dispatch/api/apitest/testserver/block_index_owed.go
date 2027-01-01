//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type owedSpecRig struct {
	t                    *testing.T
	Handler              http.Handler
	Database             *store.Store
	Deps                 core.Deps
	Issue                string
	Routes               apitest.NodeRoutes
	Spec, SpecID, RefKey string
	Owed                 int
}

func NewOwedSpecRig(t *testing.T) owedSpecRig {
	t.Helper()
	return NewOwedSpecRigOn(t, TestServerOptions{Settle: time.Hour})
}

func NewOwedSpecRigOn(t *testing.T, options TestServerOptions) owedSpecRig {
	t.Helper()
	handler, database, deps, _ := NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "OWED", "A spec past the block bound", apitest.OwedSpecFirstVersion)
	rig := owedSpecRig{t: t, Handler: handler, Database: database, Deps: deps, Issue: issue.Key, Routes: apitest.NodeRoutes{Version: "v1"},
		Spec: "dispatch://" + issue.Key + "/spec", SpecID: issue.PrimaryArtifactID}
	if err := database.Pool.QueryRow(context.Background(),
		`select ref_key from artifacts where id = $1::uuid`, rig.SpecID).Scan(&rig.RefKey); err != nil {
		t.Fatalf("read the spec's ref_key: %v", err)
	}
	if indexed := apitest.BlockIndexVersion(t, database, rig.SpecID); indexed == nil || *indexed != 1 {
		t.Fatalf("the spec's first version is indexed at %v, want version 1, which its own write indexes", indexed)
	}
	uploaded := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md", rig.SecondVersion())
	if uploaded.Artifact.ID != rig.SpecID {
		t.Fatalf("the upload of spec.md wrote document %s, want the spec %s", uploaded.Artifact.ID, rig.SpecID)
	}
	rig.Owed = uploaded.Version.Number
	if indexed := apitest.BlockIndexVersion(t, database, rig.SpecID); indexed != nil {
		t.Fatalf("version %d of the spec is indexed at %d, want its block index owed: a version past the bound leaves its blocks to the reconciliation",
			rig.Owed, *indexed)
	}
	return rig
}

func (r owedSpecRig) SecondVersion(drop ...string) string {
	var heavy strings.Builder
	for range apitest.ItemsOverTheBlockBound {
		heavy.WriteString("- x\n")
	}
	for _, block := range []struct{ id, markdown string }{
		{"d0", ":::decision{#d0}\nThe spec keeps one decision.\n:::\n"},
		{"d1", ":::decision{#d1}\nThe heavy spec decides once.\n:::\n"},
		{"d2", ":::decision{#d2}\nThe heavy spec decides twice.\n:::\n"},
		{"r1", ":::requirement{#r1}\nEvery write is idempotent.\n:::\n"},
		{"k1", apitest.CheckServing("k1", r.Address("r1"))},
		{"k2", apitest.CheckServing("k2", r.Address("r1"))},
	} {
		if !slices.Contains(drop, block.id) {
			heavy.WriteString("\n" + block.markdown)
		}
	}
	return heavy.String()
}

func (r owedSpecRig) Address(id string) string { return refs.BlockRef(r.Spec, id) }

func (r owedSpecRig) Post(path string, body any, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.Handler, http.MethodPost, r.Routes.Under(r.Issue, path), body, login)
}

func (r owedSpecRig) Reconcile() {
	r.t.Helper()
	ReconcileBlockIndexPass(r.t, r.Deps)
	if indexed := apitest.BlockIndexVersion(r.t, r.Database, r.SpecID); indexed == nil || *indexed != r.Owed {
		r.t.Fatalf("one pass of the block-index reconciliation left the spec indexed at %v, want version %d", indexed, r.Owed)
	}
}

func (r owedSpecRig) RequireOwed(name string, response *httptest.ResponseRecorder) apitest.RefusalAnswer {
	r.t.Helper()
	refusal := apitest.RequireRefusedNaming(r.t, name, response, http.StatusConflict, "BLOCK_INDEX_OWED", r.Spec, strconv.Itoa(r.Owed))
	if got, want := response.Header().Get("Retry-After"), strconv.Itoa(int(docs.BlockIndexReconcileInterval/time.Second)); got != want {
		r.t.Fatalf("%s: Retry-After %q, want %q, the block-index reconciliation's period", name, got, want)
	}
	return refusal
}

func (r owedSpecRig) ReadNode(name, id, login string) model.GraphNode {
	r.t.Helper()
	return apitest.DecodeBody[struct {
		Node model.GraphNode `json:"node"`
	}](r.t, apitest.WantStatus(r.t, name, apitest.ReferencesAt(r.t, r.Handler, "to", r.Address(id), login), http.StatusOK)).Node
}
