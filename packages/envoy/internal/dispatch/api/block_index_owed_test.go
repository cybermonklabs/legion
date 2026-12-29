package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const owedSpecFirstVersion = ":::decision{#d0}\nThe spec keeps one decision.\n:::\n\n" +
	":::requirement{#r9}\nThe first version's requirement.\n:::\n"

type owedSpecRig struct {
	t                    *testing.T
	handler              http.Handler
	database             *store.Store
	deps                 Deps
	issue                string
	spec, specID, refKey string
	owed                 int
}

func newOwedSpecRig(t *testing.T) owedSpecRig {
	t.Helper()
	return newOwedSpecRigOn(t, testServerOptions{settle: time.Hour})
}

func newOwedSpecRigOn(t *testing.T, options testServerOptions) owedSpecRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, "OWED", "A spec past the block bound", owedSpecFirstVersion)
	rig := owedSpecRig{t: t, handler: handler, database: database, deps: deps, issue: issue.Key,
		spec: "dispatch://" + issue.Key + "/spec", specID: issue.PrimaryArtifactID}
	if err := database.Pool.QueryRow(context.Background(),
		`select ref_key from artifacts where id = $1::uuid`, rig.specID).Scan(&rig.refKey); err != nil {
		t.Fatalf("read the spec's ref_key: %v", err)
	}
	if indexed := blockIndexVersion(t, database, rig.specID); indexed == nil || *indexed != 1 {
		t.Fatalf("the spec's first version is indexed at %v, want version 1, which its own write indexes", indexed)
	}
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md", rig.secondVersion())
	if uploaded.Artifact.ID != rig.specID {
		t.Fatalf("the upload of spec.md wrote document %s, want the spec %s", uploaded.Artifact.ID, rig.specID)
	}
	rig.owed = uploaded.Version.Number
	if indexed := blockIndexVersion(t, database, rig.specID); indexed != nil {
		t.Fatalf("version %d of the spec is indexed at %d, want its block index owed: a version past the bound leaves its blocks to the reconciliation",
			rig.owed, *indexed)
	}
	return rig
}

func (r owedSpecRig) secondVersion(drop ...string) string {
	var heavy strings.Builder
	for range itemsOverTheBlockBound {
		heavy.WriteString("- x\n")
	}
	for _, block := range []struct{ id, markdown string }{
		{"d0", ":::decision{#d0}\nThe spec keeps one decision.\n:::\n"},
		{"d1", ":::decision{#d1}\nThe heavy spec decides once.\n:::\n"},
		{"d2", ":::decision{#d2}\nThe heavy spec decides twice.\n:::\n"},
		{"r1", ":::requirement{#r1}\nEvery write is idempotent.\n:::\n"},
		{"k1", checkServing("k1", r.address("r1"))},
		{"k2", checkServing("k2", r.address("r1"))},
	} {
		if !slices.Contains(drop, block.id) {
			heavy.WriteString("\n" + block.markdown)
		}
	}
	return heavy.String()
}

func (r owedSpecRig) address(id string) string { return refs.BlockRef(r.spec, id) }

func (r owedSpecRig) post(path string, body any, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	return dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+path, body, login)
}

func (r owedSpecRig) reconcile() {
	r.t.Helper()
	reconcileBlockIndexPass(r.t, r.deps)
	if indexed := blockIndexVersion(r.t, r.database, r.specID); indexed == nil || *indexed != r.owed {
		r.t.Fatalf("one pass of the block-index reconciliation left the spec indexed at %v, want version %d", indexed, r.owed)
	}
}

func (r owedSpecRig) requireOwed(name string, response *httptest.ResponseRecorder) refusalAnswer {
	r.t.Helper()
	refusal := requireRefusedNaming(r.t, name, response, http.StatusConflict, "BLOCK_INDEX_OWED", r.spec, strconv.Itoa(r.owed))
	if got, want := response.Header().Get("Retry-After"), strconv.Itoa(int(docs.BlockIndexReconcileInterval/time.Second)); got != want {
		r.t.Fatalf("%s: Retry-After %q, want %q, the block-index reconciliation's period", name, got, want)
	}
	return refusal
}

func requireSameRefusal(t *testing.T, name string, before, after *httptest.ResponseRecorder) {
	t.Helper()
	t.Logf("%s: status=%d body=%s while owed, status=%d body=%s once indexed", name, before.Code, before.Body.String(), after.Code, after.Body.String())
	if before.Code != after.Code || before.Code < http.StatusBadRequest {
		t.Fatalf("%s: status=%d while owed and status=%d once indexed, want one refusal", name, before.Code, after.Code)
	}
	owed, indexed := decodeBody[refusalAnswer](t, before), decodeBody[refusalAnswer](t, after)
	if owed.Code != indexed.Code || owed.Code == "BLOCK_INDEX_OWED" {
		t.Fatalf("%s: status=%d %s while owed and %s once indexed, want one refusal", name, before.Code, owed.Code, indexed.Code)
	}
}

func sameMakerAndChange(a, b model.GraphNode) bool {
	madeAt := a.MadeAt == nil && b.MadeAt == nil || a.MadeAt != nil && b.MadeAt != nil && a.MadeAt.Equal(*b.MadeAt)
	return madeAt && reflect.DeepEqual(a.MadeBy, b.MadeBy) && reflect.DeepEqual(a.ChangedBy, b.ChangedBy)
}

func TestTheStateRouteWritesAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	decided := wantStatus(t, "proposed on the owed version's decision d1",
		writeStateAs(t, rig.handler, rig.issue, rig.address("d1"), graphstore.StateProposed, "alice"), http.StatusOK)
	before := decodeBody[nodeStateWritten](t, decided)
	rig.requireOwed("proposed on the owed version's requirement r1", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"))
	rig.requireOwed("proposed on the owed version's check k1", writeStateAs(t, rig.handler, rig.issue, rig.address("k1"), graphstore.StateProposed, "alice"))

	rig.reconcile()
	wantStatus(t, "proposed on r1 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"), http.StatusOK)
	after := decodeBody[nodeStateWritten](t, wantStatus(t, "proposed on d2 once indexed",
		writeStateAs(t, rig.handler, rig.issue, rig.address("d2"), graphstore.StateProposed, "alice"), http.StatusOK))
	if before.Node.Address != rig.address("d1") || after.Node.Address != rig.address("d2") ||
		before.Node.Kind != after.Node.Kind || before.Node.State != after.Node.State ||
		before.Node.Visibility != after.Node.Visibility || before.Previous != after.Previous {
		t.Fatalf("d1 while owed answers %+v, and d2 once indexed %+v: want the same answer but the address", before, after)
	}
}

func TestAWriteOnABlockTheOwedVersionDroppedIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	ctx := context.Background()
	node := rig.refKey + "#r9"
	var rows int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from document_blocks where node_id = $1`, node).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("document_blocks holds %d rows of r9 (%v), want version 1's row standing", rows, err)
	}
	rig.requireOwed("proposed on r9, which the owed version dropped", writeStateAs(t, rig.handler, rig.issue, rig.address("r9"), graphstore.StateProposed, "alice"))
	var state string
	if err := rig.database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`, refs.BlockNodeKind, node).Scan(&state); err != nil || state != graphstore.StateLive {
		t.Fatalf("r9's node is %q (%v) after the refused write, want live, as version 1 left it", state, err)
	}

	rig.reconcile()
	requireRefusedNaming(t, "proposed on r9 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("r9"), graphstore.StateProposed, "alice"),
		http.StatusConflict, "NODE_GONE")
}

func TestAnOwedSpecsBlockIsNotFoundForACallerWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	other := createProjectIssue(t, rig.handler, "OWED", "Another issue of the project", ":::requirement{#r7}\nAnother issue's requirement.\n:::\n")
	requireNodeNotFound := func(name, key string, response *httptest.ResponseRecorder) {
		t.Helper()
		if text := requireRefusedNaming(t, name, response, http.StatusNotFound, "NOT_FOUND").Error; text != nodeNotFound(key, rig.address("r1")).Error() {
			t.Fatalf("%s: 404 %q, want the words of a node nobody holds, %q", name, text, nodeNotFound(key, rig.address("r1")).Error())
		}
	}
	withHiddenDocument(t, rig.database, rig.refKey, func() {
		requireNodeNotFound("bob's proposed on r1 of the spec alice keeps to herself", rig.issue,
			writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "bob"))
		rig.requireOwed("alice's proposed on r1 of her own spec", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"))
	})
	requireNodeNotFound("proposed on r1 under another issue", other,
		writeStateAs(t, rig.handler, other, rig.address("r1"), graphstore.StateProposed, "alice"))
}

func TestTheSettleSettlesAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	settle := func(address string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, statePath(rig.issue, address, "settle"), nil, "alice")
	}
	wantStatus(t, "proposed on the owed version's decision d1", writeStateAs(t, rig.handler, rig.issue, rig.address("d1"), graphstore.StateProposed, "alice"), http.StatusOK)
	before := decodeBody[nodeStateWritten](t, wantStatus(t, "the settle of d1", settle(rig.address("d1")), http.StatusOK))
	rig.requireOwed("the settle of the owed version's requirement r1", settle(rig.address("r1")))

	rig.reconcile()
	wantStatus(t, "proposed on r1 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"), http.StatusOK)
	wantStatus(t, "the settle of r1 once indexed", settle(rig.address("r1")), http.StatusOK)
	wantStatus(t, "proposed on d2 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("d2"), graphstore.StateProposed, "alice"), http.StatusOK)
	after := decodeBody[nodeStateWritten](t, wantStatus(t, "the settle of d2 once indexed", settle(rig.address("d2")), http.StatusOK))
	if before.Node.State != graphstore.StateSettled || before.Node.Kind != after.Node.Kind || before.Node.State != after.Node.State ||
		before.Node.Visibility != after.Node.Visibility || before.Previous != after.Previous {
		t.Fatalf("the settle of d1 while owed answers %+v, and of d2 once indexed %+v: want the same answer but the address", before, after)
	}
}

func TestTheFindingRouteReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	finding := map[string]any{"text": "A finding under a block."}
	requireRefusedNaming(t, "a finding under the owed version's decision d1", rig.post(nodePath(rig.address("d1"), "findings"), finding, "alice"),
		http.StatusBadRequest, "INVALID_POINTER", rig.address("d1"))
	rig.requireOwed("a finding under the owed version's requirement r1", rig.post(nodePath(rig.address("r1"), "findings"), finding, "alice"))

	rig.reconcile()
	requireRefusedNaming(t, "a finding under r1 once indexed", rig.post(nodePath(rig.address("r1"), "findings"), finding, "alice"),
		http.StatusBadRequest, "INVALID_POINTER", rig.address("r1"))
	requireRefusedNaming(t, "a finding under d2 once indexed", rig.post(nodePath(rig.address("d2"), "findings"), finding, "alice"),
		http.StatusBadRequest, "INVALID_POINTER", rig.address("d2"))
}

func TestThePointerRouteReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	constraint := decodeBody[constraintRead](t, wantStatus(t, "write a constraint", rig.post("/constraints",
		map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice"), http.StatusCreated))
	premortem := decodeBody[lensInvoked](t, wantStatus(t, "invoke a pre-mortem on the issue", rig.post("/lenses",
		map[string]any{"on": "dispatch://" + rig.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := decodeBody[riskWritten](t, wantStatus(t, "write a risk under it", rig.post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
	}, "alice"), http.StatusCreated))
	constrained := func(from string) *httptest.ResponseRecorder {
		return rig.post(nodePath(from, "pointers"), map[string]any{
			"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint.Address,
		}, "alice")
	}
	prevented := func(check string) *httptest.ResponseRecorder {
		return rig.post(nodePath(risk.Address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": check,
		}, "alice")
	}
	requireRefusedNaming(t, "a constrained_by out of the owed version's decision d1", constrained(rig.address("d1")), http.StatusBadRequest, "INVALID_POINTER")
	rig.requireOwed("a constrained_by out of the owed version's requirement r1", constrained(rig.address("r1")))
	rig.requireOwed("a prevented_by to the owed version's check k1", prevented(rig.address("k1")))

	rig.reconcile()
	wantStatus(t, "a constrained_by out of r1 once indexed", constrained(rig.address("r1")), http.StatusOK)
	written := decodeBody[pointerWritten](t, wantStatus(t, "a prevented_by to k1 once indexed", prevented(rig.address("k1")), http.StatusOK))
	if written.To.Address != rig.address("k1") {
		t.Fatalf("the prevented_by once indexed is at %+v, want k1 at %s", written.To, rig.address("k1"))
	}
	requireRefusedNaming(t, "a constrained_by out of d2 once indexed", constrained(rig.address("d2")), http.StatusBadRequest, "INVALID_POINTER")
}

func TestTheLensRouteInvokesOnAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	invoke := func(on string) *httptest.ResponseRecorder {
		return rig.post("/lenses", map[string]any{"on": on, "kind": "trade-off"}, "alice")
	}
	before := decodeBody[lensInvoked](t, wantStatus(t, "a lens on the owed version's decision d1", invoke(rig.address("d1")), http.StatusCreated))
	rig.requireOwed("a lens on the owed version's requirement r1", invoke(rig.address("r1")))

	rig.reconcile()
	wantStatus(t, "a lens on r1 once indexed", invoke(rig.address("r1")), http.StatusCreated)
	after := decodeBody[lensInvoked](t, wantStatus(t, "a lens on d2 once indexed", invoke(rig.address("d2")), http.StatusCreated))
	if before.On != rig.address("d1") || after.On != rig.address("d2") || before.Kind != after.Kind ||
		before.State != after.State || before.Visibility != after.Visibility {
		t.Fatalf("the lens on d1 while owed answers %+v, and on d2 once indexed %+v: want the same answer but its on", before, after)
	}
}

func TestTheRiskRouteReadsAnOwedSpecsDecisionAndRefusesItsCheck(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	premortem := decodeBody[lensInvoked](t, wantStatus(t, "invoke a pre-mortem on the issue", rig.post("/lenses",
		map[string]any{"on": "dispatch://" + rig.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := func(check string) *httptest.ResponseRecorder {
		return rig.post("/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.",
			"prevention": "Key every write.", "prevented_by": check,
		}, "alice")
	}
	requireRefusedNaming(t, "a risk prevented by the owed version's decision d1", risk(rig.address("d1")), http.StatusBadRequest, "INVALID_POINTER")
	rig.requireOwed("a risk prevented by the owed version's check k1", risk(rig.address("k1")))

	rig.reconcile()
	written := decodeBody[riskWritten](t, wantStatus(t, "a risk prevented by k1 once indexed", risk(rig.address("k1")), http.StatusCreated))
	if !slices.Equal(written.PreventedBy, []string{rig.address("k1")}) {
		t.Fatalf("the risk once indexed is prevented by %v, want k1 at %s", written.PreventedBy, rig.address("k1"))
	}
	requireRefusedNaming(t, "a risk prevented by d2 once indexed", risk(rig.address("d2")), http.StatusBadRequest, "INVALID_POINTER")
}

func TestThePremortemConversionRefusesAnOwedSpecsCheck(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	capture := readPremortemCapture(t)
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "graph-premortem.md", capture.Document.Markdown)
	convert := func(check string, dryRun bool) *httptest.ResponseRecorder {
		entries := make([]map[string]any, 0, 11)
		for risk := range 11 {
			checks := []string{}
			if risk == 0 {
				checks = []string{check}
			}
			entries = append(entries, map[string]any{"risk": risk, "checks": checks, "reason": fmt.Sprintf("Risk %d's checks.", risk)})
		}
		return rig.post("/artifacts/"+document.Artifact.Slug+"/premortem-convert", map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice")
	}
	storeCounts := func() (counts [2]int) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&counts[0], &counts[1]); err != nil {
			t.Fatalf("count the store's nodes and tuples: %v", err)
		}
		return counts
	}
	stored := storeCounts()
	for _, dryRun := range []bool{true, false} {
		name := fmt.Sprintf("a conversion with dry_run %t whose risk 0 names the owed version's check k1", dryRun)
		if text := rig.requireOwed(name, convert(rig.address("k1"), dryRun)).Error; !strings.HasPrefix(text, "prevented_by entry 1 (risk 0): ") {
			t.Fatalf("%s: the 409 reads %q, want it naming entry 1 and risk 0", name, text)
		}
		if after := storeCounts(); after != stored {
			t.Fatalf("%s left %v nodes and tuples, want the %v it found", name, after, stored)
		}
	}
	requireRefusedNaming(t, "a conversion whose risk 0 names the owed version's decision d1", convert(rig.address("d1"), true), http.StatusBadRequest, "ARTIFACT_INPUT")

	rig.reconcile()
	report := decodeBody[PremortemReport](t, wantStatus(t, "a conversion naming k1 once indexed", convert(rig.address("k1"), true), http.StatusOK))
	if len(report.Risks) == 0 || !slices.Equal(report.Risks[0].PreventedBy, []string{rig.address("k1")}) {
		t.Fatalf("the dry run once indexed answers %+v, want risk 0 prevented by k1 at %s", report.Risks, rig.address("k1"))
	}
	requireRefusedNaming(t, "a conversion naming d2 once indexed", convert(rig.address("d2"), true), http.StatusBadRequest, "ARTIFACT_INPUT")
}

func TestTheLensReadReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	read := func(on string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(on), nil, "alice")
	}
	invoke := func(on string) {
		t.Helper()
		wantStatus(t, "a lens on "+on, rig.post("/lenses", map[string]any{"on": on, "kind": "trade-off"}, "alice"), http.StatusCreated)
	}
	invoke(rig.address("d1"))
	before := decodeBody[nodeLenses](t, wantStatus(t, "the lens read of the owed version's decision d1", read(rig.address("d1")), http.StatusOK))
	rig.requireOwed("the lens read of the owed version's requirement r1", read(rig.address("r1")))

	rig.reconcile()
	wantStatus(t, "the lens read of r1 once indexed", read(rig.address("r1")), http.StatusOK)
	invoke(rig.address("d2"))
	after := decodeBody[nodeLenses](t, wantStatus(t, "the lens read of d2 once indexed", read(rig.address("d2")), http.StatusOK))
	if before.On.Address != rig.address("d1") || after.On.Address != rig.address("d2") || before.On.Kind != after.On.Kind ||
		before.On.State != after.On.State || before.On.Visibility != after.On.Visibility ||
		len(before.Lenses) != 1 || len(after.Lenses) != 1 {
		t.Fatalf("the lens read of d1 while owed answers %+v with %d lenses, and of d2 once indexed %+v with %d: want the same but the address",
			before.On, len(before.Lenses), after.On, len(after.Lenses))
	}
}

func TestTheReferencesReadReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	type nodeRead struct {
		Node model.GraphNode `json:"node"`
	}
	v2 := func(address string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/references?to="+url.QueryEscape(address), nil, "alice")
	}
	before := decodeBody[nodeRead](t, wantStatus(t, "?to= the owed version's decision d1",
		referencesAt(t, rig.handler, "to", rig.address("d1"), "alice"), http.StatusOK)).Node
	if before.Kind != refs.BlockNodeKind || before.ID != rig.refKey+"#d1" || before.BlockID != "d1" || before.Ref != rig.address("d1") ||
		before.Document != rig.spec || before.ChangedVersion != rig.owed || !strings.Contains(before.Text, "The heavy spec decides once.") ||
		len(before.MadeBy) == 0 || before.MadeAt == nil || len(before.ChangedBy) == 0 {
		t.Fatalf("?to= d1 while owed answers %+v, want the block d1 of %s at version %d with its words, its maker and its last change", before, rig.spec, rig.owed)
	}
	kept := decodeBody[nodeRead](t, wantStatus(t, "?to= d0, which both versions hold",
		referencesAt(t, rig.handler, "to", rig.address("d0"), "alice"), http.StatusOK)).Node
	if kept.ID != rig.refKey+"#d0" || !strings.Contains(kept.Text, "The spec keeps one decision.") ||
		kept.ChangedVersion != 1 || kept.ParentVersion == nil || *kept.ParentVersion != 1 {
		t.Fatalf("?to= d0 while owed answers %+v, want the block d0 with its words, last changed at version 1, which wrote them", kept)
	}
	if read := decodeBody[nodeRead](t, wantStatus(t, "GET /api/v2/references?to= d1", v2(rig.address("d1")), http.StatusOK)).Node; read.ID != before.ID {
		t.Fatalf("GET /api/v2/references?to= d1 while owed answers %+v, want the block d1", read)
	}
	rig.requireOwed("?to= the owed version's requirement r1", referencesAt(t, rig.handler, "to", rig.address("r1"), "alice"))
	rig.requireOwed("?to= r9, which the owed version dropped", referencesAt(t, rig.handler, "to", rig.address("r9"), "alice"))
	rig.requireOwed("GET /api/v2/references?to= r1", v2(rig.address("r1")))

	rig.reconcile()
	after := decodeBody[nodeRead](t, wantStatus(t, "?to= d1 once indexed",
		referencesAt(t, rig.handler, "to", rig.address("d1"), "alice"), http.StatusOK)).Node
	same := before.Kind == after.Kind && before.ID == after.ID && before.BlockID == after.BlockID && before.Ref == after.Ref &&
		before.Document == after.Document && before.Project == after.Project && before.State == after.State &&
		before.Visibility == after.Visibility && before.ChangedVersion == after.ChangedVersion && before.Text == after.Text &&
		before.IssueKey != nil && after.IssueKey != nil && *before.IssueKey == *after.IssueKey &&
		before.Parent != nil && after.Parent != nil && *before.Parent == *after.Parent &&
		before.ParentVersion != nil && after.ParentVersion != nil && *before.ParentVersion == *after.ParentVersion &&
		sameMakerAndChange(before, after)
	if !same {
		t.Fatalf("?to= d1 while owed answers %+v, and once indexed %+v: want the same node", before, after)
	}
	if after.ChangedVersion != rig.owed {
		t.Fatalf("?to= d1 once indexed answers changed_version %d, want %d, the version that wrote it", after.ChangedVersion, rig.owed)
	}
	keptAfter := decodeBody[nodeRead](t, wantStatus(t, "?to= d0 once indexed",
		referencesAt(t, rig.handler, "to", rig.address("d0"), "alice"), http.StatusOK)).Node
	if keptAfter.ChangedVersion != kept.ChangedVersion || keptAfter.ParentVersion == nil || *keptAfter.ParentVersion != *kept.ParentVersion ||
		kept.ChangedAt == nil || keptAfter.ChangedAt == nil || !keptAfter.ChangedAt.Equal(*kept.ChangedAt) ||
		len(kept.MadeBy) == 0 || !sameMakerAndChange(kept, keptAfter) {
		t.Fatalf("?to= d0 while owed answers %+v, and once indexed %+v: want the same maker and the same last change",
			kept, keptAfter)
	}
	if read := decodeBody[nodeRead](t, wantStatus(t, "?to= r1 once indexed",
		referencesAt(t, rig.handler, "to", rig.address("r1"), "alice"), http.StatusOK)).Node; read.ID != rig.refKey+"#r1" {
		t.Fatalf("?to= r1 once indexed answers %+v, want the block r1", read)
	}
	wantStatus(t, "?to= r9 once indexed", referencesAt(t, rig.handler, "to", rig.address("r9"), "alice"), http.StatusNotFound)
}

func (r owedSpecRig) readNode(name, id, login string) model.GraphNode {
	r.t.Helper()
	return decodeBody[struct {
		Node model.GraphNode `json:"node"`
	}](r.t, wantStatus(r.t, name, referencesAt(r.t, r.handler, "to", r.address(id), login), http.StatusOK)).Node
}

func TestTheReferencesReadOfAnOwedDecisionAnswersTheOwedVersionsWordsNotAnEditsAfterIt(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRigOn(t, testServerOptions{settle: time.Hour, documentSocket: true})
	ctx := context.Background()
	const owedWords, editedWords = "The heavy spec decides once.", "The served spec decides otherwise."
	documentService := rig.deps.Docs.(*docs.Service)
	peer := connectBrowserPeer(t, documentService, rig.specID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		edited := false
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "text" && node.Text == owedWords {
				node.Text, edited = editedWords, true
			}
			return !edited
		})
		if !edited {
			return fmt.Errorf("the spec holds no text run %q", owedWords)
		}
		return nil
	})
	waitForLiveText(t, documentService, rig.specID, editedWords)
	served, _, err := rig.deps.Docs.TextWithBlocks(ctx, rig.specID)
	if err != nil {
		t.Fatalf("read the spec the server serves after the edit: %v", err)
	}
	if strings.Contains(served, owedWords) {
		t.Fatalf("the spec the server serves after the edit still holds %q, want the edit's words %q alone", owedWords, editedWords)
	}
	var newest int
	if err := rig.database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1::uuid`,
		rig.specID).Scan(&newest); err != nil || newest != rig.owed {
		t.Fatalf("the spec's newest version after the edit is %d (%v), want %d, the owed one: the server holds the edit's settlement",
			newest, err, rig.owed)
	}
	if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed != nil {
		t.Fatalf("the edit left the spec indexed at version %d, want its block index still owed", *indexed)
	}
	read := rig.readNode("?to= d1 while the served spec holds an edit of it", "d1", "alice")
	if !strings.Contains(read.Text, owedWords) || strings.Contains(read.Text, editedWords) {
		t.Fatalf("?to= d1 while the served spec holds an edit of it answers the text %q, want version %d's words %q and not the edit's %q",
			read.Text, rig.owed, owedWords, editedWords)
	}
}

func TestAReferencesReadOfADecisionTheOwedVersionDroppedIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	dropped := rig.owed + 1
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, $2::integer, $3::text, authors from artifact_versions where artifact_id = $1::uuid and number = $4::integer
	`, rig.specID, dropped, rig.secondVersion("d1"), rig.owed); err != nil {
		t.Fatalf("write version %d of the spec, without d1, as an older build would: %v", dropped, err)
	}
	version := strconv.Itoa(dropped)
	requireRefusedNaming(t, "?to= d1, which version "+version+" dropped", referencesAt(t, rig.handler, "to", rig.address("d1"), "alice"),
		http.StatusConflict, "BLOCK_INDEX_OWED", rig.spec, version)
	if kept := rig.readNode("?to= d0, which version "+version+" holds", "d0", "alice"); !strings.Contains(kept.Text, "The spec keeps one decision.") {
		t.Fatalf("?to= d0 answers the text %q, want its words as version %s holds them", kept.Text, version)
	}
	wantStatus(t, "proposed on d1, whose node stands", writeStateAs(t, rig.handler, rig.issue, rig.address("d1"), graphstore.StateProposed, "alice"),
		http.StatusOK)
}

func TestAPointersFromAtAnOwedSpecsBlockReadsItsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	premortem := decodeBody[lensInvoked](t, wantStatus(t, "invoke a pre-mortem on the issue", rig.post("/lenses",
		map[string]any{"on": "dispatch://" + rig.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := decodeBody[riskWritten](t, wantStatus(t, "write a risk under it", rig.post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
	}, "alice"), http.StatusCreated))
	retarget := func(from, to string) *httptest.ResponseRecorder {
		return rig.post(nodePath(risk.Address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": pointerRetarget, "from": from, "to": to,
		}, "alice")
	}
	before := retarget(rig.address("d1"), rig.address("d0"))
	rig.requireOwed("a retarget from the owed version's check k1", retarget(rig.address("k1"), rig.address("d0")))

	rig.reconcile()
	after := retarget(rig.address("d2"), rig.address("d0"))
	requireSameRefusal(t, "a retarget from d1 while owed and from d2 once indexed", before, after)
	for name, response := range map[string]*httptest.ResponseRecorder{"d1 while owed": before, "d2 once indexed": after} {
		if refusal := decodeBody[refusalAnswer](t, response); refusal.Error != graphstore.ErrPointerNotHeld.Error() {
			t.Fatalf("a retarget from %s is refused %q, want %q: the from resolved, and the risk holds no prevented_by to it",
				name, refusal.Error, graphstore.ErrPointerNotHeld.Error())
		}
	}
	wantStatus(t, "a prevented_by to k1 once indexed", rig.post(nodePath(risk.Address, "pointers"), map[string]any{
		"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": rig.address("k1"),
	}, "alice"), http.StatusOK)
	moved := decodeBody[pointerWritten](t, wantStatus(t, "a retarget from k1 to k2 once indexed",
		retarget(rig.address("k1"), rig.address("k2")), http.StatusOK))
	if moved.From == nil || moved.From.Address != rig.address("k1") || moved.To.Address != rig.address("k2") {
		t.Fatalf("the retarget once indexed answers from %+v to %+v, want from k1 at %s to k2 at %s",
			moved.From, moved.To, rig.address("k1"), rig.address("k2"))
	}
}

func TestALensTriggeredByAnOwedSpecsBlockReadsItsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	invoke := func(trigger string) *httptest.ResponseRecorder {
		return rig.post("/lenses", map[string]any{"on": "dispatch://" + rig.issue, "kind": "trade-off", "triggered_by": trigger}, "alice")
	}
	before := invoke(rig.address("d1"))
	rig.requireOwed("a lens triggered by the owed version's requirement r1", invoke(rig.address("r1")))

	rig.reconcile()
	after := invoke(rig.address("d2"))
	requireSameRefusal(t, "a lens triggered by d1 while owed and by d2 once indexed", before, after)
	requireSameRefusal(t, "a lens triggered by r1 and by d2, once indexed", invoke(rig.address("r1")), after)
}

func TestARiskUnderAnOwedSpecsBlockReadsItsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	risk := func(lens string) *httptest.ResponseRecorder {
		return rig.post("/risks", map[string]any{
			"lens": lens, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
		}, "alice")
	}
	before := risk(rig.address("d1"))
	rig.requireOwed("a risk under the owed version's requirement r1", risk(rig.address("r1")))

	rig.reconcile()
	after := risk(rig.address("d2"))
	requireSameRefusal(t, "a risk under d1 while owed and under d2 once indexed", before, after)
	requireSameRefusal(t, "a risk under r1 and under d2, once indexed", risk(rig.address("r1")), after)
}

func TestAnOwedSpecsBlockACallerMayNotSeeAnswersAsABlockTheSpecDoesNotHold(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	requireAsNobodys := func(what string, hidden, nobody *httptest.ResponseRecorder, status int, code string, names ...string) {
		t.Helper()
		got := requireRefusedNaming(t, "bob's "+what+" d1, which alice keeps to herself", hidden, status, code, names...)
		want := requireRefusedNaming(t, "bob's "+what+" d404, which the spec does not hold", nobody, status, code, names...)
		if spelled := strings.ReplaceAll(want.Error, "d404", "d1"); got.Error != spelled {
			t.Fatalf("bob's %s d1 is refused %q and d404 %q: want the same words but for the block's id", what, got.Error, want.Error)
		}
		if got, want := hidden.Header().Get("Retry-After"), nobody.Header().Get("Retry-After"); got != want {
			t.Fatalf("bob's %s d1 carries Retry-After %q and d404 %q: want the same", what, got, want)
		}
	}
	phase := func(name string, status int, code string, names ...string) {
		t.Helper()
		withHiddenBlock(t, rig.database, rig.refKey+"#d1", func() {
			requireAsNobodys(name+", ?to=", referencesAt(t, rig.handler, "to", rig.address("d1"), "bob"),
				referencesAt(t, rig.handler, "to", rig.address("d404"), "bob"), status, code, names...)
			requireAsNobodys(name+", proposed on", writeStateAs(t, rig.handler, rig.issue, rig.address("d1"), graphstore.StateProposed, "bob"),
				writeStateAs(t, rig.handler, rig.issue, rig.address("d404"), graphstore.StateProposed, "bob"), status, code, names...)
			wantStatus(t, "alice's ?to= her own d1 "+name, referencesAt(t, rig.handler, "to", rig.address("d1"), "alice"), http.StatusOK)
		})
	}
	phase("while owed", http.StatusConflict, "BLOCK_INDEX_OWED", rig.spec, strconv.Itoa(rig.owed))
	rig.reconcile()
	phase("once indexed", http.StatusNotFound, "NOT_FOUND")
}

func withHiddenBlock(t *testing.T, database *store.Store, nodeID string, fn func()) {
	t.Helper()
	setVisibility := func(visibility string) {
		t.Helper()
		written, err := database.Pool.Exec(context.Background(),
			`update graph_nodes set visibility = $3 where kind = $1 and id = $2`, refs.BlockNodeKind, nodeID, visibility)
		if err != nil || written.RowsAffected() != 1 {
			t.Fatalf("set visibility %q on block %s: %v, %d rows, want its one row", visibility, nodeID, err, written.RowsAffected())
		}
	}
	setVisibility(graphstore.VisibilityAuthor)
	defer setVisibility(graphstore.VisibilityProject)
	fn()
}

func TestAnOwedSpecsCheckIsNotFoundAsARisksPreventedByForACallerWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	premortem := decodeBody[lensInvoked](t, wantStatus(t, "invoke a pre-mortem on the issue", rig.post("/lenses",
		map[string]any{"on": "dispatch://" + rig.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := func(login string) *httptest.ResponseRecorder {
		return rig.post("/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.",
			"prevention": "Key every write.", "prevented_by": rig.address("k1"),
		}, login)
	}
	withHiddenDocument(t, rig.database, rig.refKey, func() {
		want := nodeNotFound(rig.issue, rig.address("k1")).Error()
		if text := requireRefusedNaming(t, "bob's risk prevented by k1 of the spec alice keeps to herself", risk("bob"),
			http.StatusNotFound, "NOT_FOUND").Error; text != want {
			t.Fatalf("bob's risk prevented by k1 is 404 %q, want the words of a check nobody holds, %q", text, want)
		}
		rig.requireOwed("alice's risk prevented by k1 of her own spec", risk("alice"))
	})
}

func TestARequirementOfASpecRebuildRefsMarkedAnswersFromItsIndex(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "OWED", "A spec rebuild-refs marks owed", owedSpecFirstVersion)
	if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed == nil || *indexed != 1 {
		t.Fatalf("the spec's first version is indexed at %v, want version 1, which its own write indexes", indexed)
	}
	if _, err := refs.RebuildAll(context.Background(), database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}
	if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
		t.Fatalf("rebuild-refs left the spec's block index at version %d, want it marked owed, its row holding no version", *indexed)
	}
	requirement := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r9")
	wantStatus(t, "proposed on the requirement r9 after rebuild-refs",
		writeStateAs(t, handler, issue.Key, requirement, graphstore.StateProposed, "alice"), http.StatusOK)
	type nodeRead struct {
		Node model.GraphNode `json:"node"`
	}
	read := decodeBody[nodeRead](t, wantStatus(t, "?to= r9 after rebuild-refs",
		referencesAt(t, handler, "to", requirement, "alice"), http.StatusOK)).Node
	if read.Ref != requirement || read.ChangedVersion != 1 || !strings.Contains(read.Text, "The first version's requirement.") {
		t.Fatalf("?to= r9 after rebuild-refs answers %+v, want the block r9 at version 1 with its words", read)
	}
}

func (r owedSpecRig) insertIn(artifactID, after, markdown string) *httptest.ResponseRecorder {
	r.t.Helper()
	return dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": after, "markdown": markdown}},
	}, "alice")
}

func (r owedSpecRig) uploadChecks(markdown string) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.post("/artifacts", map[string]any{
		"name": "checks.md", "content": markdown,
		"precondition": uploadBaseNamed(r.t, r.handler, "/api/v1/issues/"+r.issue+"/artifacts", "checks.md"),
	}, "alice")
}

func (r owedSpecRig) checksID() string {
	r.t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce((select id::text from artifacts where issue_key = $1 and slug = 'checks-md'), '')
	`, r.issue).Scan(&id); err != nil {
		r.t.Fatalf("read checks.md: %v", err)
	}
	return id
}

func requireNoDocumentHolds(t *testing.T, name string, response *httptest.ResponseRecorder, code, address string) {
	t.Helper()
	expectRefusal(t, name, response, http.StatusBadRequest, code, `"serves"`, address+", which no document holds")
	if retry := response.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("%s: Retry-After %q, want none: a retry of a wrong pointer is refused again", name, retry)
	}
}

func TestAPointerAtANewBlockOfAnOwedDocumentAsksForARetry(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "notes.md", "Notes.\n").Artifact.ID
	serving := checkServing("c1", rig.address("r1"))
	upload := func() *httptest.ResponseRecorder { return rig.uploadChecks(serving) }
	edit := func() *httptest.ResponseRecorder { return rig.insertIn(notes, "end", serving) }
	create := func() *httptest.ResponseRecorder {
		return createIssueRequest(t, rig.handler, map[string]any{
			"project": "OWED", "title": "A child that serves the owed spec", "parent": rig.issue, "force": true,
			"spec": planTaskServing("t1", rig.address("r1")),
		})
	}
	countIssues := func() (issues int) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from issues`).Scan(&issues); err != nil {
			t.Fatalf("count the issues: %v", err)
		}
		return issues
	}
	words, issues := documentMarkdown(t, rig.handler, notes), countIssues()

	rig.requireOwed("an upload whose check serves the owed version's requirement r1", upload())
	if id := rig.checksID(); id != "" {
		t.Fatalf("the refused upload left checks.md %s, want no document", id)
	}
	rig.requireOwed("an edit that inserts a check serving r1", edit())
	if after := documentMarkdown(t, rig.handler, notes); after != words {
		t.Fatalf("notes.md after the refused edit reads %q, want %q unchanged", after, words)
	}
	rig.requireOwed("a child issue whose spec serves r1", create())
	if after := countIssues(); after != issues {
		t.Fatalf("the refused create left %d issues, want %d", after, issues)
	}

	rig.reconcile()
	wantStatus(t, "the same upload once indexed", upload(), http.StatusCreated)
	wantStatus(t, "the same edit once indexed", edit(), http.StatusOK)
	wantStatus(t, "the same create once indexed", create(), http.StatusCreated)
}

func TestAPointerAtABlockThatNoIndexedDocumentHoldsIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "notes.md", ":::requirement{#r7}\nThe notes hold one requirement.\n:::\n").Artifact.ID
	if indexed := blockIndexVersion(t, rig.database, notes); indexed == nil {
		t.Fatal("notes.md is owed its block index, want it indexed by its own write")
	}
	document := "dispatch://" + rig.issue + "/artifact/"
	for name, address := range map[string]string{
		"a block that the indexed notes.md does not hold": refs.BlockRef(document+"notes-md", "nowhere"),
		"a block of a document that does not exist":       refs.BlockRef(document+"absent-md", "r1"),
	} {
		requireNoDocumentHolds(t, "an upload serving "+name, rig.uploadChecks(checkServing("c1", address)), "INVALID_MARKDOWN", address)
	}
	if id := rig.checksID(); id != "" {
		t.Fatalf("the refused uploads left checks.md %s, want no document", id)
	}

	rig.reconcile()
	address := rig.address("nowhere")
	requireNoDocumentHolds(t, "an upload serving a block that the spec does not hold once indexed",
		rig.uploadChecks(checkServing("c1", address)), "INVALID_MARKDOWN", address)
}

func TestAPointerIntoAnOwedDocumentTheCallerMayNotSeeIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	upload := func(login string) *httptest.ResponseRecorder {
		return rig.post("/artifacts", map[string]any{"name": "checks.md", "content": checkServing("c1", rig.address("r1"))}, login)
	}
	withHiddenDocument(t, rig.database, rig.refKey, func() {
		requireNoDocumentHolds(t, "bob's upload serving r1 of the spec alice keeps to herself", upload("bob"), "INVALID_MARKDOWN", rig.address("r1"))
		rig.requireOwed("alice's upload serving r1 of her own spec", upload("alice"))
	})
}

func TestAnEditBesideAStandingPointerIntoAnOwedDocumentLands(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	wantStatus(t, "an upload serving r9, whose row version 1 left", rig.uploadChecks(checkServing("c1", rig.address("r9"))), http.StatusCreated)
	checks := rig.checksID()
	rig.reconcile()
	rig.owed = uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", rig.secondVersion("k2")).Version.Number
	if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed != nil {
		t.Fatalf("version %d of the spec is indexed at %d, want its block index owed", rig.owed, *indexed)
	}

	wantStatus(t, "a paragraph inserted beside the standing pointer at r9", rig.insertIn(checks, "end", "A note beside the check."), http.StatusOK)
	rig.requireOwed("a new pointer at r9, whose row is gone", rig.insertIn(checks, "end", checkServing("c2", rig.address("r9"))))
}

func TestAWrongPointerInsideTheOwedDocumentItselfIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	address := rig.address("nowhere")
	requireNoDocumentHolds(t, "an edit of the owed spec that inserts a check serving a block that the spec does not hold",
		rig.insertIn(rig.specID, "end", checkServing("k3", address)), "INVALID_OP", address)
}

func TestAnInsertThatDoesNotFitIsRefusedAsBeforeWhileItsPointersDocumentIsOwed(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "notes.md", ":::requirement{#r7}\nThe notes hold one requirement.\n:::\n").Artifact.ID
	insert := func() *httptest.ResponseRecorder {
		return rig.insertIn(notes, "The notes hold one requirement.", checkServing("c1", rig.address("r1")))
	}
	expectRefusal(t, "a check inserted in a requirement while its target's document is owed", insert(), http.StatusBadRequest, "INSERT_DOES_NOT_FIT", `"r7"`)

	rig.reconcile()
	expectRefusal(t, "the same insert once indexed", insert(), http.StatusBadRequest, "INSERT_DOES_NOT_FIT", `after: "block:r7"`)
}

// A document a project holds points only at a block of itself, so no owed index can defer a write
// of one.
func TestEachRouteThatWritesADocumentNamesTheOwedBlockIndex(t *testing.T) {
	t.Parallel()
	_, v1 := readOpenAPI(t, apiV1)
	for path, promised := range map[string]bool{
		"/api/v1/artifacts/{id}/edits":                  true,
		"/api/v1/artifacts/{id}/rebuild":                true,
		"/api/v1/comments/{id}/accept":                  true,
		"/api/v1/issues":                                true,
		"/api/v1/issues/{key}/artifacts":                true,
		"/api/v1/issues/{key}/artifacts/{slug}/edits":   true,
		"/api/v1/projects/{key}/artifacts":              false,
		"/api/v1/projects/{key}/artifacts/{slug}/edits": false,
	} {
		operation, described := v1.Paths[path]["post"]
		if !described {
			t.Errorf("POST %s is not described", path)
		} else if says := strings.Contains(operation.Description, "BLOCK_INDEX_OWED"); says != promised {
			t.Errorf("the description of POST %s names 409 BLOCK_INDEX_OWED: %t, want %t", path, says, promised)
		}
	}
	_, v2 := readOpenAPI(t, apiV2)
	for _, route := range []struct {
		method, path string
		promised     bool
	}{
		{"post", "/api/v2/artifacts/{id}/edits", true},
		{"post", "/api/v2/artifacts/{id}/rebuilds", true},
		{"put", "/api/v2/comments/{id}/state", true},
		{"post", "/api/v2/issues", true},
		{"post", "/api/v2/issues/{key}/artifacts", true},
		{"post", "/api/v2/projects/{key}/artifacts", false},
	} {
		operation, described := v2.Paths[route.path][route.method]
		if !described {
			t.Errorf("%s %s is not described", route.method, route.path)
		} else if _, listed := operation.RefusalCodes["BLOCK_INDEX_OWED"]; listed != route.promised {
			t.Errorf("the x-refusal-codes of %s %s list BLOCK_INDEX_OWED: %t, want %t", route.method, route.path, listed, route.promised)
		}
	}
}
