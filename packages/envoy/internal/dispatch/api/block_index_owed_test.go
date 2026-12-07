package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	issue    string
	// spec is the spec's dispatch:// address, specID the id of its artifacts row and refKey its
	// ref_key; owed is the version whose block index is owed.
	spec, specID, refKey string
	owed                 int
}

func newOwedSpecRig(t *testing.T) owedSpecRig {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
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
	var heavy strings.Builder
	for range itemsOverTheBlockBound {
		heavy.WriteString("- x\n")
	}
	heavy.WriteString("\n:::decision{#d0}\nThe spec keeps one decision.\n:::\n")
	heavy.WriteString("\n:::decision{#d1}\nThe heavy spec decides once.\n:::\n")
	heavy.WriteString("\n:::decision{#d2}\nThe heavy spec decides twice.\n:::\n")
	heavy.WriteString("\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	heavy.WriteString("\n" + checkServing("k1", rig.address("r1")))
	heavy.WriteString("\n" + checkServing("k2", rig.address("r1")))
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md", heavy.String())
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

// requireOwed fails unless response is 409 BLOCK_INDEX_OWED with a Retry-After of the
// reconciliation's period, naming the spec and its owed version as words of their own.
func (r owedSpecRig) requireOwed(name string, response *httptest.ResponseRecorder) {
	r.t.Helper()
	if response.Code != http.StatusConflict {
		r.t.Fatalf("%s: status=%d body=%s, want 409 BLOCK_INDEX_OWED", name, response.Code, response.Body.String())
	}
	code, text := refusalOf(r.t, response)
	if code != "BLOCK_INDEX_OWED" || !graphstoretest.NamesAsAWord(text, r.spec, strconv.Itoa(r.owed)) {
		r.t.Fatalf("%s: 409 %s %q, want BLOCK_INDEX_OWED naming %s and version %d", name, code, text, r.spec, r.owed)
	}
	if got, want := response.Header().Get("Retry-After"), strconv.Itoa(int(docs.BlockIndexReconcileInterval/time.Second)); got != want {
		r.t.Fatalf("%s: Retry-After %q, want %q, the block-index reconciliation's period", name, got, want)
	}
}

// requireAnswered fails unless response is status, naming the status it got.
func requireAnswered(t *testing.T, name string, response *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", name, response.Code, response.Body.String(), status)
	}
	return response
}

// requireRefusedAs fails unless response is status with code, naming what it got.
func requireRefusedAs(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	requireAnswered(t, name, response, status)
	if got, text := refusalOf(t, response); got != code {
		t.Fatalf("%s: %d %s %q, want %d %s", name, response.Code, got, text, status, code)
	}
}

// The state route on a spec whose block index is owed: a decision of the owed version takes a
// state as it takes one once indexed, and its requirement and its check are 409 BLOCK_INDEX_OWED
// until one pass of the reconciliation, after which the requirement takes the state.
func TestTheStateRouteWritesAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	decided := requireAnswered(t, "proposed on the owed version's decision d1",
		writeStateAs(t, rig.handler, rig.issue, rig.address("d1"), graphstore.StateProposed, "alice"), http.StatusOK)
	before := decodeBody[nodeStateWritten](t, decided)
	rig.requireOwed("proposed on the owed version's requirement r1", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"))
	rig.requireOwed("proposed on the owed version's check k1", writeStateAs(t, rig.handler, rig.issue, rig.address("k1"), graphstore.StateProposed, "alice"))

	rig.reconcile()
	requireAnswered(t, "proposed on r1 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"), http.StatusOK)
	after := decodeBody[nodeStateWritten](t, requireAnswered(t, "proposed on d2 once indexed",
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
	requireRefusedAs(t, "proposed on r9 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("r9"), graphstore.StateProposed, "alice"),
		http.StatusConflict, "NODE_GONE")
}

// A caller who may not see an owed spec, and a route under another issue, get the one 404 a
// node nobody holds answers, in its words; the spec's author, who may see it, gets the 409.
func TestAnOwedSpecsBlockIsNotFoundForACallerWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	created := requireAnswered(t, "create a second issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "OWED", "title": "Another issue of the project", "spec": ":::requirement{#r7}\nAnother issue's requirement.\n:::\n",
	}, "alice"), http.StatusCreated)
	other := decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	requireNodeNotFound := func(name, key string, response *httptest.ResponseRecorder) {
		t.Helper()
		requireRefusedAs(t, name, response, http.StatusNotFound, "NOT_FOUND")
		if _, text := refusalOf(t, response); text != nodeNotFound(key, rig.address("r1")).Error() {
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
	requireAnswered(t, "proposed on the owed version's decision d1", writeStateAs(t, rig.handler, rig.issue, rig.address("d1"), graphstore.StateProposed, "alice"), http.StatusOK)
	before := decodeBody[nodeStateWritten](t, requireAnswered(t, "the settle of d1", settle(rig.address("d1")), http.StatusOK))
	rig.requireOwed("the settle of the owed version's requirement r1", settle(rig.address("r1")))

	rig.reconcile()
	requireAnswered(t, "proposed on r1 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("r1"), graphstore.StateProposed, "alice"), http.StatusOK)
	requireAnswered(t, "the settle of r1 once indexed", settle(rig.address("r1")), http.StatusOK)
	requireAnswered(t, "proposed on d2 once indexed", writeStateAs(t, rig.handler, rig.issue, rig.address("d2"), graphstore.StateProposed, "alice"), http.StatusOK)
	after := decodeBody[nodeStateWritten](t, requireAnswered(t, "the settle of d2 once indexed", settle(rig.address("d2")), http.StatusOK))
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
	constraint := decodeBody[constraintRead](t, requireAnswered(t, "write a constraint", rig.post("/constraints",
		map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice"), http.StatusCreated))
	premortem := decodeBody[lensInvoked](t, requireAnswered(t, "invoke a pre-mortem on the issue", rig.post("/lenses",
		map[string]any{"on": "dispatch://" + rig.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := decodeBody[riskWritten](t, requireAnswered(t, "write a risk under it", rig.post("/risks", map[string]any{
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
	requireRefusedAs(t, "a constrained_by out of the owed version's decision d1", constrained(rig.address("d1")), http.StatusBadRequest, "INVALID_POINTER")
	rig.requireOwed("a constrained_by out of the owed version's requirement r1", constrained(rig.address("r1")))
	rig.requireOwed("a prevented_by to the owed version's check k1", prevented(rig.address("k1")))

	rig.reconcile()
	requireAnswered(t, "a constrained_by out of r1 once indexed", constrained(rig.address("r1")), http.StatusOK)
	written := decodeBody[pointerWritten](t, requireAnswered(t, "a prevented_by to k1 once indexed", prevented(rig.address("k1")), http.StatusOK))
	if written.To.Address != rig.address("k1") {
		t.Fatalf("the prevented_by once indexed is at %+v, want k1 at %s", written.To, rig.address("k1"))
	}
	requireRefusedAs(t, "a constrained_by out of d2 once indexed", constrained(rig.address("d2")), http.StatusBadRequest, "INVALID_POINTER")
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
	before := decodeBody[lensInvoked](t, requireAnswered(t, "a lens on the owed version's decision d1", invoke(rig.address("d1")), http.StatusCreated))
	rig.requireOwed("a lens on the owed version's requirement r1", invoke(rig.address("r1")))

	rig.reconcile()
	requireAnswered(t, "a lens on r1 once indexed", invoke(rig.address("r1")), http.StatusCreated)
	after := decodeBody[lensInvoked](t, requireAnswered(t, "a lens on d2 once indexed", invoke(rig.address("d2")), http.StatusCreated))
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
	premortem := decodeBody[lensInvoked](t, requireAnswered(t, "invoke a pre-mortem on the issue", rig.post("/lenses",
		map[string]any{"on": "dispatch://" + rig.issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := func(check string) *httptest.ResponseRecorder {
		return rig.post("/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.",
			"prevention": "Key every write.", "prevented_by": check,
		}, "alice")
	}
	requireRefusedAs(t, "a risk prevented by the owed version's decision d1", risk(rig.address("d1")), http.StatusBadRequest, "INVALID_POINTER")
	rig.requireOwed("a risk prevented by the owed version's check k1", risk(rig.address("k1")))

	rig.reconcile()
	written := decodeBody[riskWritten](t, requireAnswered(t, "a risk prevented by k1 once indexed", risk(rig.address("k1")), http.StatusCreated))
	if !slices.Equal(written.PreventedBy, []string{rig.address("k1")}) {
		t.Fatalf("the risk once indexed is prevented by %v, want k1 at %s", written.PreventedBy, rig.address("k1"))
	}
	requireRefusedAs(t, "a risk prevented by d2 once indexed", risk(rig.address("d2")), http.StatusBadRequest, "INVALID_POINTER")
}

// The pre-mortem conversion's map naming a check of a spec whose block index is owed is 409
// BLOCK_INDEX_OWED, naming the entry, the spec and the owed version, in a dry run as in a real one,
// until one pass of the reconciliation, after which the dry run answers the risk prevented by that
// check. A decision of the owed version is no check, 400 ARTIFACT_INPUT as once indexed.
func TestThePremortemConversionRefusesAnOwedSpecsCheck(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	capture := readPremortemCapture(t)
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "graph-premortem.md", capture.Document.Markdown)
	convert := func(check string) *httptest.ResponseRecorder {
		entries := make([]map[string]any, 0, 11)
		for risk := range 11 {
			checks := []string{}
			if risk == 0 {
				checks = []string{check}
			}
			entries = append(entries, map[string]any{"risk": risk, "checks": checks, "reason": fmt.Sprintf("Risk %d's checks.", risk)})
		}
		return rig.post("/artifacts/"+document.Artifact.Slug+"/premortem-convert", map[string]any{"prevented_by": entries, "dry_run": true}, "alice")
	}
	owed := convert(rig.address("k1"))
	rig.requireOwed("a conversion whose risk 0 names the owed version's check k1", owed)
	if _, text := refusalOf(t, owed); !strings.HasPrefix(text, "prevented_by entry 1 (risk 0): ") {
		t.Fatalf("the conversion's 409 reads %q, want it naming entry 1 and risk 0", text)
	}
	requireRefusedAs(t, "a conversion whose risk 0 names the owed version's decision d1", convert(rig.address("d1")), http.StatusBadRequest, "ARTIFACT_INPUT")

	rig.reconcile()
	report := decodeBody[PremortemReport](t, requireAnswered(t, "a conversion naming k1 once indexed", convert(rig.address("k1")), http.StatusOK))
	if len(report.Risks) == 0 || !slices.Equal(report.Risks[0].PreventedBy, []string{rig.address("k1")}) {
		t.Fatalf("the dry run once indexed answers %+v, want risk 0 prevented by k1 at %s", report.Risks, rig.address("k1"))
	}
	requireRefusedAs(t, "a conversion naming d2 once indexed", convert(rig.address("d2")), http.StatusBadRequest, "ARTIFACT_INPUT")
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
		requireAnswered(t, "a lens on "+on, rig.post("/lenses", map[string]any{"on": on, "kind": "trade-off"}, "alice"), http.StatusCreated)
	}
	invoke(rig.address("d1"))
	before := decodeBody[nodeLenses](t, requireAnswered(t, "the lens read of the owed version's decision d1", read(rig.address("d1")), http.StatusOK))
	rig.requireOwed("the lens read of the owed version's requirement r1", read(rig.address("r1")))

	rig.reconcile()
	requireAnswered(t, "the lens read of r1 once indexed", read(rig.address("r1")), http.StatusOK)
	invoke(rig.address("d2"))
	after := decodeBody[nodeLenses](t, requireAnswered(t, "the lens read of d2 once indexed", read(rig.address("d2")), http.StatusOK))
	if before.On.Address != rig.address("d1") || after.On.Address != rig.address("d2") || before.On.Kind != after.On.Kind ||
		before.On.State != after.On.State || before.On.Visibility != after.On.Visibility ||
		len(before.Lenses) != 1 || len(after.Lenses) != 1 {
		t.Fatalf("the lens read of d1 while owed answers %+v with %d lenses, and of d2 once indexed %+v with %d: want the same but the address",
			before.On, len(before.Lenses), after.On, len(after.Lenses))
	}
}

// The references read of a spec whose block index is owed: the owed version's decision d1 reads,
// with its words as the version holds them, as it reads once indexed, at the owed version, which
// wrote it; d0, which version 1 held with the same words, reads at version 1, the version its words
// last changed in, before the reconciliation runs and after it. The owed version's requirement r1,
// and r9, which the owed version dropped and whose version 1 row still stands, are 409
// BLOCK_INDEX_OWED, through GET /api/v2/references as well, until one pass of the reconciliation,
// after which r1 reads and r9 is no block.
func TestTheReferencesReadReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	type nodeRead struct {
		Node model.GraphNode `json:"node"`
	}
	v2 := func(address string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/references?to="+url.QueryEscape(address), nil, "alice")
	}
	before := decodeBody[nodeRead](t, requireAnswered(t, "?to= the owed version's decision d1",
		referencesAt(t, rig.handler, "to", rig.address("d1"), "alice"), http.StatusOK)).Node
	if before.Kind != refs.BlockNodeKind || before.ID != rig.refKey+"#d1" || before.BlockID != "d1" || before.Ref != rig.address("d1") ||
		before.Document != rig.spec || before.ChangedVersion != rig.owed || !strings.Contains(before.Text, "The heavy spec decides once.") {
		t.Fatalf("?to= d1 while owed answers %+v, want the block d1 of %s at version %d with its words", before, rig.spec, rig.owed)
	}
	kept := decodeBody[nodeRead](t, requireAnswered(t, "?to= d0, which both versions hold",
		referencesAt(t, rig.handler, "to", rig.address("d0"), "alice"), http.StatusOK)).Node
	if kept.ID != rig.refKey+"#d0" || !strings.Contains(kept.Text, "The spec keeps one decision.") ||
		kept.ChangedVersion != 1 || kept.ParentVersion == nil || *kept.ParentVersion != 1 {
		t.Fatalf("?to= d0 while owed answers %+v, want the block d0 with its words, last changed at version 1, which wrote them", kept)
	}
	if read := decodeBody[nodeRead](t, requireAnswered(t, "GET /api/v2/references?to= d1", v2(rig.address("d1")), http.StatusOK)).Node; read.ID != before.ID {
		t.Fatalf("GET /api/v2/references?to= d1 while owed answers %+v, want the block d1", read)
	}
	rig.requireOwed("?to= the owed version's requirement r1", referencesAt(t, rig.handler, "to", rig.address("r1"), "alice"))
	rig.requireOwed("?to= r9, which the owed version dropped", referencesAt(t, rig.handler, "to", rig.address("r9"), "alice"))
	rig.requireOwed("GET /api/v2/references?to= r1", v2(rig.address("r1")))

	rig.reconcile()
	after := decodeBody[nodeRead](t, requireAnswered(t, "?to= d1 once indexed",
		referencesAt(t, rig.handler, "to", rig.address("d1"), "alice"), http.StatusOK)).Node
	same := before.Kind == after.Kind && before.ID == after.ID && before.BlockID == after.BlockID && before.Ref == after.Ref &&
		before.Document == after.Document && before.Project == after.Project && before.State == after.State &&
		before.Visibility == after.Visibility && before.ChangedVersion == after.ChangedVersion && before.Text == after.Text &&
		before.IssueKey != nil && after.IssueKey != nil && *before.IssueKey == *after.IssueKey &&
		before.Parent != nil && after.Parent != nil && *before.Parent == *after.Parent &&
		before.ParentVersion != nil && after.ParentVersion != nil && *before.ParentVersion == *after.ParentVersion
	if !same {
		t.Fatalf("?to= d1 while owed answers %+v, and once indexed %+v: want the same node", before, after)
	}
	if after.ChangedVersion != rig.owed {
		t.Fatalf("?to= d1 once indexed answers changed_version %d, want %d, the version that wrote it", after.ChangedVersion, rig.owed)
	}
	keptAfter := decodeBody[nodeRead](t, requireAnswered(t, "?to= d0 once indexed",
		referencesAt(t, rig.handler, "to", rig.address("d0"), "alice"), http.StatusOK)).Node
	if keptAfter.ChangedVersion != kept.ChangedVersion || keptAfter.ParentVersion == nil || *keptAfter.ParentVersion != *kept.ParentVersion ||
		kept.ChangedAt == nil || keptAfter.ChangedAt == nil || !keptAfter.ChangedAt.Equal(*kept.ChangedAt) {
		t.Fatalf("?to= d0 while owed answers changed_version %d at %v, and once indexed %d at %v: want the same last change",
			kept.ChangedVersion, kept.ChangedAt, keptAfter.ChangedVersion, keptAfter.ChangedAt)
	}
	if read := decodeBody[nodeRead](t, requireAnswered(t, "?to= r1 once indexed",
		referencesAt(t, rig.handler, "to", rig.address("r1"), "alice"), http.StatusOK)).Node; read.ID != rig.refKey+"#r1" {
		t.Fatalf("?to= r1 once indexed answers %+v, want the block r1", read)
	}
	requireAnswered(t, "?to= r9 once indexed", referencesAt(t, rig.handler, "to", rig.address("r9"), "alice"), http.StatusNotFound)
}
