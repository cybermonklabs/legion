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
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
	tick := reconcileBlockIndexPass(r.t, r.deps)
	if indexed := blockIndexVersion(r.t, r.database, r.specID); indexed == nil || *indexed != r.owed {
		r.t.Fatalf("one block-index pass indexed %v, want version %d (indexed documents: %d, live room ahead: %d)",
			indexed, r.owed, tick.Documents, tick.LiveAhead)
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

func TestReplayDoesNotResetAProposalWrittenWhileTheLatestVersionIsOwed(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	removed := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", rig.secondVersion("d0"))
	restored := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", rig.secondVersion())
	if removed.Version.Number != 3 || restored.Version.Number != 4 {
		t.Fatalf("the removal and restoration wrote versions %d and %d, want 3 and 4", removed.Version.Number, restored.Version.Number)
	}
	rig.owed = restored.Version.Number
	write := writeStateAs(t, rig.handler, rig.issue, rig.address("d0"), graphstore.StateProposed, "alice")
	wantStatus(t, "propose the restored decision before reconciliation", write, http.StatusOK)
	if got := rig.readNode("read the acknowledged proposal before replay", "d0", "alice"); got.State != graphstore.StateProposed {
		t.Fatalf("the owed decision is %q, want proposed", got.State)
	}
	rig.reconcile()
	got := rig.readNode("read the proposal after replay", "d0", "alice")
	if got.State != graphstore.StateProposed || got.ChangedVersion != 4 {
		t.Errorf("after reconciliation the decision is %q at version %d, want proposed at version 4", got.State, got.ChangedVersion)
	}
}

func TestReplayCommitsEachHistoricalVersionBeforePublishingTheLatest(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	const changedWords = "The decision changed in version three."
	markdown := strings.Replace(rig.secondVersion(), "The spec keeps one decision.", changedWords, 1)
	for i, body := range []string{markdown, markdown + "\nA new paragraph leaves the decision alone.\n"} {
		if got := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", body).Version.Number; got != 3+i {
			t.Fatalf("upload %d wrote version %d, want %d", i, got, 3+i)
		}
	}
	rig.owed = 4
	legionExec(t, rig.database, `
		create function refuse_latest_block_index() returns trigger language plpgsql as $$
		begin
			if new.version = 4 then
				raise exception 'stop the latest index before commit';
			end if;
			return new;
		end $$;
		create trigger refuse_latest_block_index before insert on document_indexed_versions
		for each row execute function refuse_latest_block_index()`)
	reconcileBlockIndexPass(t, rig.deps)
	ctx := t.Context()
	var indexed []int
	if err := rig.database.Pool.QueryRow(ctx, `
		select array_agg(version order by version) from document_indexed_versions where artifact_id = $1`,
		rig.specID).Scan(&indexed); err != nil || !slices.Equal(indexed, []int{1}) {
		t.Fatalf("version 4 failed to publish: public index = %v, want only the original v1: %v", indexed, err)
	}
	var staged []int
	var transactions []string
	if err := rig.database.Pool.QueryRow(ctx, `
		select array_agg(version order by version), array_agg(xmin::text order by version)
		from document_block_replay where artifact_id = $1`, rig.specID).Scan(&staged, &transactions); err != nil {
		t.Fatalf("read separately committed historical work after the latest write rolled back: %v", err)
	}
	if !slices.Equal(staged, []int{2, 3}) || len(transactions) != 2 || transactions[0] == transactions[1] {
		t.Fatalf("historical versions = %v, creating transactions = %v, want v2 and v3 committed separately", staged, transactions)
	}
	t.Logf("historical versions %v committed in PostgreSQL transactions %v", staged, transactions)
	for _, version := range []string{"2", "3", "4"} {
		wantStatus(t, "pin to a version whose index has yet to be published",
			referencesAt(t, rig.handler, "to", rig.address("d0")+"@v"+version, "alice"), http.StatusNotFound)
	}
	text, err := refs.CurrentBlockText(ctx, rig.database.Pool, rig.specID, "d0")
	if want := ":::decision{#d0 replaced=\"false\"}\nThe spec keeps one decision.\n:::"; err != nil || text != want {
		t.Fatalf("current indexed text while historical work is staged = %q, want %q: %v", text, want, err)
	}
	legionExec(t, rig.database, `drop trigger refuse_latest_block_index on document_indexed_versions`)
	rig.reconcile()
	if got := rig.readNode("read the decision after publishing the latest index", "d0", "alice"); got.ChangedVersion != 3 {
		t.Fatalf("the decision changed at version %d, want version 3", got.ChangedVersion)
	}
	if err := rig.database.Pool.QueryRow(ctx, `
		select array_agg(version order by version) from document_indexed_versions where artifact_id = $1`,
		rig.specID).Scan(&indexed); err != nil || !slices.Equal(indexed, []int{1, 2, 3, 4}) {
		t.Fatalf("published history = %v, want v1 through v4: %v", indexed, err)
	}
	for i, want := range []string{"The spec keeps one decision.", changedWords} {
		held := decodeBody[struct{ Node model.GraphNode }](t, wantStatus(t, "read an indexed historical pin",
			referencesAt(t, rig.handler, "to", rig.address("d0")+"@v"+strconv.Itoa(2+i), "alice"), http.StatusOK)).Node
		if held.Pin == nil || held.Pin.Text != ":::decision{#d0 replaced=\"false\"}\n"+want+"\n:::" {
			t.Fatalf("pin to version %d = %+v, want its exact decision containing %q", 2+i, held.Pin, want)
		}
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

func TestAnOwedDecisionKeepsItsChangeAfterAnIntermediateVersion(t *testing.T) {
	t.Parallel()
	const words = "The spec keeps one decision."
	const block = ":::decision{#d0 replaced=\"false\"}\n" + words + "\n:::\n"
	for _, test := range []struct {
		name   string
		change func(string) string
	}{
		{"edited then restored", func(body string) string {
			return strings.Replace(body, words, "A different decision.", 1)
		}},
		{"repeated then removed", func(body string) string {
			return strings.Replace(body, block, block+"\n"+block, 1)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newOwedSpecRig(t)
			ctx := context.Background()
			stored, err := versions.Text(ctx, rig.database.Pool, rig.specID, rig.owed)
			if err != nil {
				t.Fatal(err)
			}
			changed := test.change(stored.Text)
			if changed == stored.Text {
				t.Fatal("the intermediate version must differ from the stored version")
			}
			for offset, markdown := range []string{changed, stored.Text} {
				if _, err := rig.database.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					select artifact_id, $2::integer, $3::text, authors
					from artifact_versions where artifact_id = $1::uuid and number = $4::integer`,
					rig.specID, rig.owed+offset+1, markdown, rig.owed); err != nil {
					t.Fatalf("write version as an older build would: %v", err)
				}
			}
			rig.owed += 2
			got := rig.readNode("read the decision before reconciliation", "d0", "alice")
			if got.Text != strings.TrimSuffix(block, "\n") || got.ChangedVersion != rig.owed {
				t.Errorf("owed #%s = %q, changed at version %d; want the restored words at version %d",
					got.BlockID, got.Text, got.ChangedVersion, rig.owed)
			}
			rig.reconcile()
			indexed := rig.readNode("read the decision after reconciliation", "d0", "alice")
			if indexed.ChangedVersion != rig.owed || indexed.Text != strings.TrimSuffix(block, "\n") {
				t.Errorf("after reconciliation, #%s = %q at version %d, want the restored block at version %d",
					indexed.BlockID, indexed.Text, indexed.ChangedVersion, rig.owed)
			}
		})
	}
}

func TestReplayKeepsAnUnchangedReadingInsideAnUnlistedRewordedDecision(t *testing.T) {
	t.Parallel()
	const reading = ":::reading{#g0}\nThe reading stays the same.\n:::"
	markdown := func(decision string) string {
		return "::::decision{#d0}\n" + decision + "\n\n" + reading + "\n::::\n\n"
	}
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "OWED", "A decision holds one reading", markdown("The first decision."))
	rig := owedSpecRig{t: t, handler: handler, database: database, deps: deps,
		issue: issue.Key, spec: "dispatch://" + issue.Key + "/spec", specID: issue.PrimaryArtifactID, owed: 3}
	owner := "/api/v1/issues/" + rig.issue
	uploadDocument(t, handler, owner, "spec.md", markdown("The rewritten decision.")+strings.Repeat("- x\n", itemsOverTheBlockBound))
	uploadDocument(t, handler, owner, "spec.md", markdown("The rewritten decision.")+"\nA short final paragraph.\n")
	result, err := database.Pool.Exec(t.Context(), `delete from document_version_listings where artifact_id = $1 and version = 2`, rig.specID)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("model an older writer that recorded no ID listing at v2: %v, %s", err, result)
	}
	rig.reconcile()
	got := rig.readNode("read the unchanged nested reading", "g0", "alice")
	if !strings.Contains(got.Text, "The reading stays the same.") || got.ChangedVersion != 1 {
		t.Errorf("nested reading = %q at version %d, want its original text and version 1", got.Text, got.ChangedVersion)
	}
	if got := rig.readNode("read the changed parent decision", "d0", "alice"); got.ChangedVersion != 2 {
		t.Errorf("parent decision changed at %d, want version 2", got.ChangedVersion)
	}
}

func TestReplayDoesNotBridgeMissingOrUnreadableHistory(t *testing.T) {
	t.Parallel()
	for _, unreadable := range []bool{false, true} {
		t.Run(fmt.Sprintf("unreadable_%t", unreadable), func(t *testing.T) {
			rig := newOwedSpecRig(t)
			stored, err := versions.Text(t.Context(), rig.database.Pool, rig.specID, rig.owed)
			if err != nil {
				t.Fatal(err)
			}
			if unreadable {
				insertDeclaredVersion(t, rig.database, rig.specID, 3, stored.Text,
					declaredVariant{name: "unsupported version", declares: pmdoc.SchemaVersion() + 1})
			}
			tag, err := rig.database.Pool.Exec(t.Context(), `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select artifact_id, 4, $2, authors
				from artifact_versions where artifact_id = $1 and number = 2`,
				rig.specID, stored.Text)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store the exact version 2 bytes at version 4: %v, %s", err, tag)
			}
			rig.owed = 4
			if got := rig.readNode("read before replay across a gap", "d0", "alice"); got.ChangedVersion != 4 {
				t.Errorf("owed changed_version = %d across unknown history, want 4", got.ChangedVersion)
			}
			rig.reconcile()
			if got := rig.readNode("read after replay across a gap", "d0", "alice"); got.ChangedVersion != 4 {
				t.Errorf("indexed changed_version = %d across unknown history, want 4", got.ChangedVersion)
			}
		})
	}
}

func TestAnOwedReadDoesNotTrustTheListingOfAnUnsupportedVersion(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	owner := "/api/v1/issues/" + rig.issue
	uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion()+"\nThe intermediate paragraph.\n")
	if latest := uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion()+"\nThe latest paragraph.\n"); latest.Version.Number != 4 {
		t.Fatalf("expected four document versions, got version %d", latest.Version.Number)
	}
	rig.owed = 4
	if got := rig.readNode("read before any version declares a newer schema", "d0", "alice"); got.ChangedVersion != 1 {
		t.Fatalf("an unchanged decision across three readable listings should keep version 1, got %d", got.ChangedVersion)
	}
	storeDeclaredVersion(t, rig.database, rig.specID, 3,
		declaredVariant{name: "unreadable version still holding its original listing", declares: pmdoc.SchemaVersion() + 1})
	const exact = ":::decision{#d0 replaced=\"false\"}\nThe spec keeps one decision.\n:::"
	assertRead := func(when string) {
		t.Helper()
		for _, api := range []string{"v1", "v2"} {
			path := "/api/" + api + "/references?to=" + url.QueryEscape(rig.address("d0"))
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
			node := decodeBody[struct{ Node model.GraphNode }](t, wantStatus(t, api+" decision "+when, response, http.StatusOK)).Node
			if node.ChangedVersion != 4 || node.Text != exact {
				t.Errorf("%s decision %s has change at v%d and text %q, want v4 and %q", api, when, node.ChangedVersion, node.Text, exact)
			}
		}
	}
	assertRead("with unreadable listed history still owed")
	rig.reconcile()
	assertRead("after the index catches up")
}

func TestReplayRecordsTheLatestRemovalAfterAnUnreadableVersion(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	owner := "/api/v1/issues/" + rig.issue
	uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion()+"\nAn intervening paragraph.\n")
	if got := uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion("d0")).Version.Number; got != 4 {
		t.Fatalf("removal wrote version %d, want 4", got)
	}
	storeDeclaredVersion(t, rig.database, rig.specID, 3,
		declaredVariant{name: "unreadable intermediate version", declares: pmdoc.SchemaVersion() + 1})
	rig.owed = 4
	rig.reconcile()
	read := decodeBody[struct{ Node model.GraphNode }](t, wantStatus(t, "read a pin to the removed decision",
		referencesAt(t, rig.handler, "to", rig.address("d0")+"@v1", "alice"), http.StatusOK)).Node
	if read.Pin == nil || read.Pin.State != "removed" || read.Pin.RemovedVersion != 4 {
		t.Fatalf("pinned decision = %+v, want removed at v4", read.Pin)
	}
}

func TestReplayRecordsTheFirstKnownAbsenceAfterAnUnreadableVersion(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	owner := "/api/v1/issues/" + rig.issue
	uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion()+"\nOnly version three has this paragraph.\n")
	uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion("d1"))
	if got := uploadDocument(t, rig.handler, owner, "spec.md", rig.secondVersion("d1")+"\nThe decision is still absent.\n").Version.Number; got != 5 {
		t.Fatalf("latest version = %d, want 5", got)
	}
	storeDeclaredVersion(t, rig.database, rig.specID, 3,
		declaredVariant{name: "unreadable intermediate version", declares: pmdoc.SchemaVersion() + 1})
	rig.owed = 5
	rig.reconcile()
	var versions []int
	var removed []bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select array_agg(version order by version), array_agg(text is null order by version)
		from document_block_texts where artifact_id = $1 and block_id = 'd1'`,
		rig.specID).Scan(&versions, &removed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(versions, []int{2, 4}) || !slices.Equal(removed, []bool{false, true}) {
		t.Fatalf("previously private d1 text history versions=%v removals=%v, want v2 text and v4 tombstone", versions, removed)
	}
}

func TestReplayPlacesDistinctEqualNativeSiblingsAcrossAnUnlistedVersion(t *testing.T) {
	t.Parallel()
	const body = "First paragraph.\n\n---\n\nMiddle paragraph.\n\n---\n\nLast paragraph.\n"
	for _, missingSibling := range []bool{false, true} {
		t.Run(fmt.Sprintf("one_sibling_missing_%t", missingSibling), func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			issue := createInteractionIssue(t, handler, "OWED", "A spec with two identical rules", body)
			rig := owedSpecRig{t: t, handler: handler, database: database, deps: deps,
				issue: issue.Key, specID: issue.PrimaryArtifactID, owed: 3}
			readRules := func() ([]string, []int) {
				t.Helper()
				var ids []string
				var changed []int
				if err := database.Pool.QueryRow(t.Context(), `
					select array_agg(block_id order by position), array_agg(changed_version order by position)
					from document_blocks where artifact_id = $1 and type = 'hr'`,
					rig.specID).Scan(&ids, &changed); err != nil {
					t.Fatal(err)
				}
				return ids, changed
			}
			first, initial := readRules()
			if len(first) != 2 || first[0] == first[1] || !slices.Equal(initial, []int{1, 1}) {
				t.Fatalf("v1 indexed rules = %v at %v, want two different IDs at version 1", first, initial)
			}
			owner := "/api/v1/issues/" + rig.issue
			uploadDocument(t, handler, owner, "spec.md", body+"\n"+strings.Repeat("- x\n", itemsOverTheBlockBound))
			uploadDocument(t, handler, owner, "spec.md", body+"\nThe final paragraph leaves both rules alone.\n")
			legionExec(t, database, `delete from document_version_listings where artifact_id = $1 and version = 2`, rig.specID)
			if missingSibling {
				legionExec(t, database, `
					update artifact_versions set markdown = replace(markdown, E'---\n\nMiddle paragraph.', 'Middle paragraph.')
					where artifact_id = $1 and number = 2`, rig.specID)
			}
			rig.reconcile()
			ids, changed := readRules()
			want := []int{1, 1}
			if missingSibling {
				want = []int{3, 3}
			}
			if !slices.Equal(ids, first) || !slices.Equal(changed, want) {
				t.Fatalf("rules = %v at %v, want %v at %v", ids, changed, first, want)
			}
		})
	}
}

func TestAReferenceAndLensReadAnIndexedPinAgainstTheOwedVersion(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	lastHolder := rig.owed
	owing := rig.address("d1") + "@v" + strconv.Itoa(lastHolder)
	wantStatus(t, "reference pinned to an unindexed version",
		referencesAt(t, rig.handler, "to", owing, "alice"), http.StatusNotFound)

	nonexistent := rig.address("d0") + "@v99999"
	wantStatus(t, "the lens still lists a live block through its existing address rules",
		dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(nonexistent), nil, "alice"), http.StatusOK)
	wantStatus(t, "create a lens on the decision before it is removed",
		rig.post("/lenses", map[string]any{"on": rig.address("d0"), "kind": "trade-off"}, "alice"), http.StatusCreated)
	uploaded := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", rig.secondVersion("d0"))
	rig.owed = uploaded.Version.Number
	address := rig.address("d0") + "@v1"
	response := referencesAt(t, rig.handler, "to", address, "alice")
	node := decodeBody[struct {
		Node model.GraphNode `json:"node"`
	}](t, wantStatus(t, "reference pinned to an indexed version", response, http.StatusOK)).Node
	if node.Pin == nil || node.Pin.Version != 1 || node.Pin.State != "removed" ||
		node.Pin.RemovedVersion != rig.owed || node.ParentVersion == nil || *node.ParentVersion != lastHolder ||
		!strings.Contains(node.Pin.Text, "The spec keeps one decision.") {
		t.Fatalf("pinned decision = %+v, pin %+v; want the original words, last held in version %d and removed in version %d",
			node, node.Pin, lastHolder, rig.owed)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/lenses?on="
		lens := decodeBody[nodeLenses](t, wantStatus(t, version+" lens on the removed decision",
			dispatchRequest(t, rig.handler, http.MethodGet, path+url.QueryEscape(address), nil, "alice"), http.StatusOK))
		if lens.On.Address != address || len(lens.Lenses) != 1 {
			t.Errorf("%s lens answer has parent %q and %d lenses, want the readable pin %q and one lens",
				version, lens.On.Address, len(lens.Lenses), address)
		}
		wantStatus(t, "follow the lens's parent before reconciliation",
			referencesAt(t, rig.handler, "to", lens.On.Address, "alice"), http.StatusOK)
		if len(lens.Lenses) == 1 {
			direct := decodeBody[nodeLenses](t, wantStatus(t, version+" direct lens before reconciliation",
				dispatchRequest(t, rig.handler, http.MethodGet, path+url.QueryEscape(lens.Lenses[0].Address), nil, "alice"), http.StatusOK))
			if direct.Lens == nil || direct.Lens.On == nil || *direct.Lens.On != address {
				t.Errorf("%s direct lens answers %+v, want parent %q", version, direct.Lens, address)
			}
		}
		wantStatus(t, "the lens refuses the removed decision pinned to its unindexed last holder",
			dispatchRequest(t, rig.handler, http.MethodGet, path+url.QueryEscape(rig.address("d0")+"@v"+strconv.Itoa(lastHolder)), nil, "alice"),
			http.StatusNotFound)
	}
}

func TestAnIndexedPinReportsTheSecondRemovalWhileTheIndexIsOwed(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	upload := func(part string, drop ...string) {
		t.Helper()
		written := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", rig.secondVersion(drop...))
		if written.Version.Number != rig.owed+1 {
			t.Fatalf("%s wrote version %d, want %d", part, written.Version.Number, rig.owed+1)
		}
		rig.owed = written.Version.Number
	}
	address := rig.address("d0") + "@v1"
	assertRemoval := func(when string, lastHeld, removed int) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/references?to=" + url.QueryEscape(address)
			node := decodeBody[struct {
				Node model.GraphNode `json:"node"`
			}](t, wantStatus(t, version+" historical decision "+when,
				dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)).Node
			if node.Pin == nil || node.Pin.State != "removed" || node.Pin.RemovedVersion != removed ||
				node.ParentVersion == nil || *node.ParentVersion != lastHeld {
				t.Errorf("%s pin %s has parent version %v and pin %+v, want last held at version %d and removed at version %d",
					version, when, node.ParentVersion, node.Pin, lastHeld, removed)
			}
		}
	}
	upload("first removal", "d0")
	rig.reconcile()
	assertRemoval("after the first removal was indexed", 2, 3)

	upload("restore the decision")
	upload("second removal", "d0")
	assertRemoval("while the second removal is owed", 4, 5)
	rig.reconcile()
	assertRemoval("after the second removal was indexed", 4, 5)
}

func TestAnIdenticalUploadRecordsItsBlockListingWhileItsPredecessorIsOwed(t *testing.T) {
	t.Parallel()
	const decision = ":::decision{#d0 replaced=\"false\"}\nThe spec keeps one decision.\n:::"
	for _, fixture := range []string{"previous writer listed the blocks", "previous writer stored no listing"} {
		t.Run(fixture, func(t *testing.T) {
			rig := newOwedSpecRig(t)
			ctx := t.Context()
			prior, err := versions.Text(ctx, rig.database.Pool, rig.specID, rig.owed)
			if err != nil {
				t.Fatal(err)
			}
			if fixture == "previous writer stored no listing" {
				tag, err := rig.database.Pool.Exec(ctx, `delete from document_version_listings where artifact_id = $1 and version = $2`,
					rig.specID, rig.owed)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove the previous writer's listing to model an older build: %v, %s", err, tag)
				}
			}
			uploaded := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", prior.Text)
			if uploaded.Artifact.ID != rig.specID || uploaded.Version.Number != rig.owed+1 {
				t.Fatalf("identical upload wrote document %s version %d, want %s at version %d",
					uploaded.Artifact.ID, uploaded.Version.Number, rig.specID, rig.owed+1)
			}
			rig.owed = uploaded.Version.Number
			stored, err := versions.Text(ctx, rig.database.Pool, rig.specID, rig.owed)
			if err != nil || stored.Text != prior.Text {
				t.Fatalf("version %d should keep the previous stored bytes: %v", rig.owed, err)
			}
			if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed != nil {
				t.Fatalf("identical upload indexed version %d, want still owed", *indexed)
			}
			var from, to int
			if err := rig.database.Pool.QueryRow(ctx, `
				select (entry->>'from')::int, (entry->>'to')::int
				from document_version_listings, jsonb_array_elements(blocks) entry
				where artifact_id = $1 and version = $2 and not carried and entry->>'id' = 'd0'`,
				rig.specID, rig.owed).Scan(&from, &to); err != nil {
				t.Fatalf("the identical upload did not list d0 in version %d: %v", rig.owed, err)
			}
			if from < 0 || to < from || to > len(stored.Text) || stored.Text[from:to] != decision {
				t.Fatalf("identical upload listed d0 at [%d,%d), want the exact decision in the stored bytes", from, to)
			}
			assertRead := func(when string) {
				t.Helper()
				read := rig.readNode("read d0 "+when, "d0", "alice")
				if read.Text != decision || read.ChangedVersion != 1 {
					t.Errorf("d0 %s has %q at changed version %d, want the unchanged decision at version 1",
						when, read.Text, read.ChangedVersion)
				}
			}
			assertRead("while owed")
			rig.reconcile()
			assertRead("after reconciliation")
		})
	}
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
