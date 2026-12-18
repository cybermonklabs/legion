package api

import (
	"context"
	"encoding/json"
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

// owedSpecFirstVersion is the spec an owedSpecRig's issue is created with: a decision, d0, and a
// requirement, r9, which the spec's next version drops.
const owedSpecFirstVersion = ":::decision{#d0}\nThe spec keeps one decision.\n:::\n\n" +
	":::requirement{#r9}\nThe first version's requirement.\n:::\n"

// owedSpecRig is one issue whose spec's newest version owes its block index. Version 1, written
// with the issue, is indexed by its own write. Version 2, uploaded over it at the deployed bound
// (docs' deferBlockIndexBlocks), holds a list of itemsOverTheBlockBound items, d0 again, the
// decisions d1 and d2, the requirement r1 and its two checks k1 and k2, and no r9, so its write
// leaves its blocks to the block-index reconciliation: document_blocks holds version 1's rows, d0's
// and r9's, and the write's typed-node pass states the nodes of d0, d1 and d2. The test server
// starts no reconciliation and settles nothing within the test (settle), so the version stays owed
// until the test runs a pass of its own (reconcile).
type owedSpecRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	deps     Deps
	// served is the server Register mounted, whose cache of the owed version's block texts a test
	// reads (server.owedVersionTexts).
	served *server
	issue  string
	// spec is the spec's dispatch:// address, specID the id of its artifacts row and refKey its
	// ref_key; owed is the version whose block index is owed.
	spec, specID, refKey string
	owed                 int
}

func newOwedSpecRig(t *testing.T) owedSpecRig {
	t.Helper()
	return newOwedSpecRigOn(t, testServerOptions{settle: time.Hour})
}

// newOwedSpecRigOn is newOwedSpecRig on a server built with options, whose settle holds every
// settlement past the test.
func newOwedSpecRigOn(t *testing.T, options testServerOptions) owedSpecRig {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, "OWED", "A spec past the block bound", owedSpecFirstVersion)
	rig := owedSpecRig{t: t, handler: handler, database: database, deps: deps, served: served, issue: issue.Key,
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

// secondVersion is the markdown of the spec's second version, the owed one (newOwedSpecRig), with
// every block of it but those whose ids drop names.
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

// address is the dispatch:// address of block id of the spec.
func (r owedSpecRig) address(id string) string { return refs.BlockRef(r.spec, id) }

// post sends body to the issue's route path as login, a person's cookie.
func (r owedSpecRig) post(path string, body any, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	return dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+path, body, login)
}

// reconcile runs one pass of the block-index reconciliation and fails unless it indexed the
// spec's owed version.
func (r owedSpecRig) reconcile() {
	r.t.Helper()
	reconcileBlockIndexPass(r.t, r.deps)
	if indexed := blockIndexVersion(r.t, r.database, r.specID); indexed == nil || *indexed != r.owed {
		r.t.Fatalf("one pass of the block-index reconciliation left the spec indexed at %v, want version %d", indexed, r.owed)
	}
}

// requireOwed fails unless response is 409 BLOCK_INDEX_OWED naming the spec and its owed version
// as words of their own (requireRefusedNaming), with a Retry-After of the reconciliation's period,
// and answers the refusal.
func (r owedSpecRig) requireOwed(name string, response *httptest.ResponseRecorder) refusalAnswer {
	r.t.Helper()
	refusal := requireRefusedNaming(r.t, name, response, http.StatusConflict, "BLOCK_INDEX_OWED", r.spec, strconv.Itoa(r.owed))
	if got, want := response.Header().Get("Retry-After"), strconv.Itoa(int(docs.BlockIndexReconcileInterval/time.Second)); got != want {
		r.t.Fatalf("%s: Retry-After %q, want %q, the block-index reconciliation's period", name, got, want)
	}
	return refusal
}

// requireSameRefusal fails unless before, a request naming a block of the owed version, and after,
// the same request naming another block of that kind once indexed, are one refusal - one status
// and one code - and neither is 409 BLOCK_INDEX_OWED: the block answered while owed as it answers
// once indexed.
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

// sameMakerAndChange reports whether a and b answer one maker and one last change's authors:
// made_by, made_at and changed_by.
func sameMakerAndChange(a, b model.GraphNode) bool {
	madeAt := a.MadeAt == nil && b.MadeAt == nil || a.MadeAt != nil && b.MadeAt != nil && a.MadeAt.Equal(*b.MadeAt)
	return madeAt && reflect.DeepEqual(a.MadeBy, b.MadeBy) && reflect.DeepEqual(a.ChangedBy, b.ChangedBy)
}

// The state route on a spec whose block index is owed: a decision of the owed version takes a
// state as it takes one once indexed, and its requirement and its check are 409 BLOCK_INDEX_OWED
// until one pass of the reconciliation, after which the requirement takes the state.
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

// A block whose document_blocks row stands from version 1 and which the owed version dropped, r9,
// takes no state while the index is owed: 409 BLOCK_INDEX_OWED, with its node left as version 1
// left it, where the row alone would have taken the write. Once indexed, r9's node is gone.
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

// A caller who may not see an owed spec, and a route under another issue, get the one 404 a
// node nobody holds answers, in its words; the spec's author, who may see it, gets the 409.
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

// The settle on a spec whose block index is owed: a decision of the owed version, proposed, is
// settled as once indexed, and its requirement is 409 BLOCK_INDEX_OWED until one pass of the
// reconciliation, after which it is proposed and settled.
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

// A finding names a lens: a decision of an owed spec is the 400 INVALID_POINTER of a node that is
// no lens, as it is once indexed, and the owed version's requirement is 409 BLOCK_INDEX_OWED until
// one pass of the reconciliation, after which it too is that 400, naming it.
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

// The pointer route on a spec whose block index is owed: a constrained_by out of the owed
// version's decision is the store's 400 INVALID_POINTER, as it is once indexed, and a
// constrained_by out of its requirement r1, and a prevented_by to its check k1, the far end read
// at pointerEnd, are 409 BLOCK_INDEX_OWED until one pass of the reconciliation, after which each is
// appended.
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

// A lens invoked on a spec whose block index is owed: on the owed version's decision it is written
// as once indexed, and on its requirement it is 409 BLOCK_INDEX_OWED until one pass of the
// reconciliation, after which it is written.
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

// A risk under a pre-mortem whose prevented_by is a block of a spec whose block index is owed:
// the owed version's decision is no check, the store's 400 INVALID_POINTER as once indexed, and
// its check k1 is 409 BLOCK_INDEX_OWED until one pass of the reconciliation, after which the risk
// is written prevented by it.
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

// The pre-mortem conversion's map naming a check of a spec whose block index is owed is 409
// BLOCK_INDEX_OWED, naming the entry, the spec and the owed version, in a dry run as in a real one,
// and writes nothing, until one pass of the reconciliation, after which the dry run answers the
// risk prevented by that check. A decision of the owed version is no check, 400 ARTIFACT_INPUT as
// once indexed.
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

// The lens read of a spec whose block index is owed: the owed version's decision, with a lens
// invoked on it, reads as once indexed, and its requirement is 409 BLOCK_INDEX_OWED until one pass
// of the reconciliation, after which it reads.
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

// The references read of a spec whose block index is owed: the owed version's decision d1 reads,
// with its words as the version holds them, as it reads once indexed, at the owed version, which
// wrote it and made it, by that version's authors; d0, which version 1 held with the same words,
// reads at version 1, the version its words last changed in and that made it, before the
// reconciliation runs and after it. The owed version's requirement r1, and r9, which the owed
// version dropped and whose version 1 row still stands, are 409 BLOCK_INDEX_OWED, through GET
// /api/v2/references as well, until one pass of the reconciliation, after which r1 reads and r9
// is no block.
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

// readNode is the node GET /api/v1/references?to= answers login for block id of the spec, failing
// unless it answers 200.
func (r owedSpecRig) readNode(name, id, login string) model.GraphNode {
	r.t.Helper()
	return decodeBody[struct {
		Node model.GraphNode `json:"node"`
	}](r.t, wantStatus(r.t, name, referencesAt(r.t, r.handler, "to", r.address(id), login), http.StatusOK)).Node
}

// The references read of an owed spec's decision answers its words as the owed version holds them
// while the document the server serves holds an edit of them that no version holds yet: a browser
// peer's edit of d1, whose settlement the rig's server holds past the test (settle), leaves the
// owed version the spec's newest, and the read answers that version's words, not the edit's.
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
	served, _, _, err := rig.deps.Docs.TextWithBlocks(ctx, rig.specID)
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

// A decision whose node stands but which the owed version does not hold is 409 BLOCK_INDEX_OWED
// on the references read, naming the spec and that version, where its node alone would answer it
// with no text. The version, the spec's second without d1, is written as an older build writes
// one, by its row alone, so no typed-node pass took d1's node gone (refs' writeStatedBlock): d0,
// which the version holds, reads, and the state route, which reads no text, still writes on d1.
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

// A retarget of a risk's prevented_by names its tuple's far end in from, read as its to is
// (pointerEnd): a from at the owed version's decision d1 is refused as one at d2 is once indexed,
// in the words of a pointer the risk does not hold (graphstore.ErrPointerNotHeld), so d1 resolved,
// where a from at no node the caller may see is the same 404 in a node nobody holds' words
// (nodeNotFound); and a from at its check k1 is 409 BLOCK_INDEX_OWED until one pass of the
// reconciliation, after which the risk's tuple at k1 moves to k2. Each to while owed is d0, a
// decision the owed version keeps, which resolves while the index is owed.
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

// A lens invoked on the issue and triggered by a block of a spec whose block index is owed: the
// owed version's decision d1 is refused as d2 is once indexed, a node that is no lens, and its
// requirement r1 is 409 BLOCK_INDEX_OWED until one pass of the reconciliation, after which it is
// refused as d2 is.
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

// A risk whose lens is a block of a spec whose block index is owed: the owed version's decision d1
// is refused as d2 is once indexed, a node that is no lens, and its requirement r1 is 409
// BLOCK_INDEX_OWED until one pass of the reconciliation, after which it is refused as d2 is.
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

// A block of an owed spec that a caller may not see, in a spec the caller may see, answers that
// caller what a block id the spec does not hold answers him, in the same words but for the block's
// own id, on the references read and on the state route alike: 409 BLOCK_INDEX_OWED naming the
// spec and the owed version while the index is owed, with the same Retry-After, and the 404 of a
// block nobody holds once it is indexed. The block's own predicate, which refs.OwedBlockNode binds
// where it reads the node, is what turns him away, where the decision's node would answer him the
// block; its maker, alice, who may see it, reads it.
func TestAnOwedSpecsBlockACallerMayNotSeeAnswersAsABlockTheSpecDoesNotHold(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	// requireAsNobodys fails unless hidden, bob's answer to what for d1, and nobody, his answer to it
	// for d404, are one refusal with one Retry-After, in one body but for the block's id.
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

// withHiddenBlock runs fn with the graph_nodes row of the document block nodeID, and that row
// alone, reserved for its author, and sets it back to the project's after: the document stays
// visible to every reader of the project.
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

// A risk prevented by a check of an owed spec a caller may not see is that caller's 404 of a check
// nobody holds, in its words, where a 409 would tell the spec exists; the spec's author, who may
// see it, gets the 409.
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

// A spec rebuild-refs marked owed a block index again (refs.RebuildAll sets every document's
// document_block_versions version to null and keeps its rows), whose newest version the block
// index recorded, owes nothing: its requirement takes a state and reads on GET /api/v1/references
// from the index's rows, as before the mark, and no route answers it 409 BLOCK_INDEX_OWED.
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

// owedDollarRow is one row of owedDollarRows.
type owedDollarRow struct {
	name, words       string
	first, owedStamp  int
	formula, codeSpan bool
	keepsFirst        bool
}

// owedDollarRows are the rows of the two references reads of an owed block below: the words of the
// decision d0, which version 1 and the owed version both hold, the renderer stamps of version 1
// (first) and of the owed version (owedStamp), each a base or a math renderer's, what the owed
// version's d0 reads as (formula, codeSpan), and whether d0 was last changed at version 1
// (keepsFirst). A stored version is cut in the grammar its stamp reads on every build, and d0
// keeps version 1 as its last change by the rule the block-index reconciliation records it by:
// only where the owed version's bytes are version 1's and the two stamps cannot read them apart,
// as bytes holding a `$` can wherever the stamps read two grammars (pmdoc.ReadsApart):
//   - `$x$` stamped base in both reads as text, and d0 was last changed at version 1;
//   - `$x$` stamped math in the owed version is the formula x there, another tree, so d0 was last
//     changed at the owed version;
//   - "use `$x` here" reads as the code span `$x` in either grammar, but its dollar still decides
//     by the stamps, so d0 was last changed at the owed version where version 1 is stamped base,
//     and at version 1 where both are stamped math.
var owedDollarRows = []owedDollarRow{
	{name: "text stamped base", words: "Costs $x$ here.", first: pmdoc.RendererVersion, owedStamp: pmdoc.RendererVersion, keepsFirst: true},
	{name: "a formula stamped math", words: "Costs $x$ here.", first: pmdoc.RendererVersion, owedStamp: pmdoc.MathRendererVersion, formula: true},
	{name: "a code span stamped math after base", words: "use `$x` here", first: pmdoc.RendererVersion, owedStamp: pmdoc.MathRendererVersion, codeSpan: true},
	{name: "a code span stamped math after math", words: "use `$x` here", first: pmdoc.MathRendererVersion, owedStamp: pmdoc.MathRendererVersion, codeSpan: true, keepsFirst: true},
}

// owedDollarSpec is the spec newOwedDollarSpec wrote: specID is its artifacts row, block the
// address of its decision d0, owed the number of its version whose block index is owed, and want
// the changed_version every read of d0 answers, while owed and once indexed.
type owedDollarSpec struct {
	specID, block string
	owed, want    int
}

// newOwedDollarSpec creates an issue on handler whose spec's version 1 holds d0 of row's words,
// uploads over it a version holding a list of itemsOverTheBlockBound items and d0 again, which
// leaves its blocks to the block-index reconciliation, and stamps version 1 row.first and the owed
// version row.owedStamp. The stamps are written over versions this build stored, so the spec's
// room still holds this build's base-grammar tree, which reads apart from math-stamped markdown.
func newOwedDollarSpec(t *testing.T, handler http.Handler, database *store.Store, row owedDollarRow) owedDollarSpec {
	t.Helper()
	decision := ":::decision{#d0}\n" + row.words + "\n:::\n"
	issue := createInteractionIssue(t, handler, "OWED", "An owed spec whose decision holds dollars", decision)
	var heavy strings.Builder
	for range itemsOverTheBlockBound {
		heavy.WriteString("- x\n")
	}
	heavy.WriteString("\n" + decision)
	owed := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md", heavy.String()).Version.Number
	if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
		t.Fatalf("version %d of the spec is indexed at %d, want its block index owed", owed, *indexed)
	}
	stampVersion(t, database, issue.PrimaryArtifactID, 1, &row.first)
	stampVersion(t, database, issue.PrimaryArtifactID, owed, &row.owedStamp)
	spec := owedDollarSpec{specID: issue.PrimaryArtifactID, block: refs.BlockRef("dispatch://"+issue.Key+"/spec", "d0"), owed: owed, want: owed}
	if row.keepsFirst {
		spec.want = 1
	}
	return spec
}

// passOverOwedDollarSpec takes the settlement mark off spec's room, as a settled room has none, so
// that one pass of the block-index reconciliation judges the owed version from its stored
// markdown by its stamp rather than wait for a settlement, and runs that pass.
func passOverOwedDollarSpec(t *testing.T, database *store.Store, deps Deps, spec owedDollarSpec) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from doc_settlements_pending where artifact_id = $1`, spec.specID); err != nil {
		t.Fatalf("take the spec's settlement mark off: %v", err)
	}
	reconcileBlockIndexPass(t, deps)
}

// indexOwedDollarSpec runs passOverOwedDollarSpec and fails unless the pass indexed the owed
// version and the index holds one row of d0: cut in its stamp's grammar, the owed version still
// holds the block.
func indexOwedDollarSpec(t *testing.T, database *store.Store, deps Deps, spec owedDollarSpec) {
	t.Helper()
	passOverOwedDollarSpec(t, database, deps, spec)
	if indexed := blockIndexVersion(t, database, spec.specID); indexed == nil || *indexed != spec.owed {
		t.Fatalf("one pass of the block-index reconciliation left the spec indexed at %v, want version %d", indexed, spec.owed)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from document_blocks where artifact_id = $1 and block_id = 'd0'`, spec.specID).Scan(&rows); err != nil {
		t.Fatalf("read d0's index row: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the index of the owed version %d holds %d rows of d0, want 1", spec.owed, rows)
	}
}

// leaveOwedDollarSpecOwed runs passOverOwedDollarSpec and fails unless the pass left the spec's
// block index owed, as newOwedDollarSpec left it, its row holding no version.
func leaveOwedDollarSpecOwed(t *testing.T, database *store.Store, deps Deps, spec owedDollarSpec) {
	t.Helper()
	passOverOwedDollarSpec(t, database, deps, spec)
	if indexed := blockIndexVersion(t, database, spec.specID); indexed != nil {
		t.Fatalf("one pass of the block-index reconciliation indexed the spec at version %d, want its block index still owed, its row holding no version", *indexed)
	}
}

// The references read of a block whose block index is owed draws the owed version's d0 by that
// version's renderer stamp and answers the last change owedDollarRows names, and answers the same
// changed_version once a reconciliation pass indexes the owed version, so the block's last change
// does not move when the index lands.
func TestTheReferencesReadOfAnOwedBlockReadsItByItsVersionsStamp(t *testing.T) {
	t.Parallel()
	for _, row := range owedDollarRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
			spec := newOwedDollarSpec(t, handler, database, row)
			read := graphTreesRead(t, handler, spec.block).Node
			tree := json.RawMessage(read.TextTree)
			if row.codeSpan {
				requireCodeSpanTree(t, tree, "$x")
			} else {
				requireDollarTree(t, tree, row.formula)
			}
			if read.ChangedVersion != spec.want {
				t.Fatalf("?to= d0 of version %d stamped %d, after version 1 stamped %d, answers changed_version %d while owed, want %d",
					spec.owed, row.owedStamp, row.first, read.ChangedVersion, spec.want)
			}
			indexOwedDollarSpec(t, database, deps, spec)
			if after := graphTreesRead(t, handler, spec.block).Node; after.ChangedVersion != spec.want {
				t.Fatalf("?to= d0 answers changed_version %d once indexed, want %d, as while owed", after.ChangedVersion, spec.want)
			}
		})
	}
}

// The references read of an owed block draws the same tree and answers the same last change on a
// build that creates math as on one that does not
// (TestTheReferencesReadOfAnOwedBlockReadsItByItsVersionsStamp): the change is decided by the two
// versions' renderer stamps, which the reader's build does not move. The versions are written by a
// build that creates no math; the reads and the pass then run on a build that creates math, as a
// server of the release that creates the math nodes reads and indexes what an earlier build wrote.
//
// The pass indexes the owed version, and the read once indexed answers the same last change, in
// every row but the formula: there the pass leaves the block index owed. The block-index
// reconciliation records a version only from a read of that version's text (docs'
// readsListedVersion): its bytes, or its tree in its stamp's grammar. The room holds the text tree
// a build that creates no math wrote, which this build renders in the math grammar as
// `Costs \$x\$ here.`, while the owed version, stamped math, stores `Costs $x$ here.`, the formula
// x: neither its bytes nor its tree, so the read is not the version's text, and the spec stays
// owed. The row's state comes only from the stamp newOwedDollarSpec writes over a version this
// build stored: a build that creates math stamps math only for a room holding the formula, whose
// bytes are then the version's. A read after the pass is still a read of the owed block, and
// answers the last change it answered before it.
func TestTheReferencesReadOfAnOwedBlockOnABuildThatCreatesMathReadsItByItsVersionsStamp(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process's creation policy.
	for _, row := range owedDollarRows {
		t.Run(row.name, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
			spec := newOwedDollarSpec(t, handler, database, row)
			defer pmdoc.CreateStagedForTest()()
			read := graphTreesRead(t, handler, spec.block).Node
			tree := json.RawMessage(read.TextTree)
			if read.ChangedVersion != spec.want {
				t.Errorf("on a build that creates math, ?to= d0 of version %d stamped %d, after version 1 stamped %d, answers changed_version %d while owed, want %d (tree %s)",
					spec.owed, row.owedStamp, row.first, read.ChangedVersion, spec.want, tree)
			}
			if row.formula {
				leaveOwedDollarSpecOwed(t, database, deps, spec)
			} else {
				indexOwedDollarSpec(t, database, deps, spec)
			}
			if after := graphTreesRead(t, handler, spec.block).Node; after.ChangedVersion != spec.want {
				t.Errorf("on a build that creates math, ?to= d0 answers changed_version %d after the pass, want %d", after.ChangedVersion, spec.want)
			}
			// The owed read's tree is checked last: its check ends the test, and the checks above
			// report each last change and the index whatever the tree.
			if row.codeSpan {
				requireCodeSpanTree(t, tree, "$x")
			} else {
				requireDollarTree(t, tree, row.formula)
			}
		})
	}
}
