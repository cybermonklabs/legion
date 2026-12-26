package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	reasoningNodesPlanSite   = "api/reasoning_write.go#writeReasoningNodes"
	reasoningPointerPlanSite = "api/reasoning_write.go#writeReasoningPointer"
	reasoningStatePlanSite   = "api/reasoning_write.go#writeNodeState"
	lensRoutePlanSite        = "api/reasoning_routes.go#invokeLensFrom"
	findingRoutePlanSite     = "api/reasoning_routes.go#addLensFinding"
	riskRoutePlanSite        = "api/reasoning_routes.go#writeRisk"
	pointerRoutePlanSite     = "api/pointer_routes.go#writePointer"
)

// These requests use the existing single-backend lock driver. Every owner must be
// taken before a graph read, and every written node must belong to the first plan.
func testReasoningTransactionPlans(t *testing.T) {
	for _, site := range []string{reasoningNodesPlanSite, reasoningPointerPlanSite, reasoningStatePlanSite} {
		t.Run(site, func(t *testing.T) {
			rig := newReasoningRig(t)
			lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
			var risk riskWritten
			if site != reasoningNodesPlanSite {
				author := "alice"
				if site == reasoningStatePlanSite {
					author = "bob"
				}
				response := rig.post("/risks", map[string]any{
					"lens": lens.Address, "heading": "A hidden descendant",
					"early_warning": "An early warning", "prevention": "A prevention", "visibility": "author",
				}, author)
				if err := statusOrError(response, http.StatusCreated); err != nil {
					t.Fatal(err)
				}
				risk = decodeBody[riskWritten](t, response)
			}
			owners := []string{rig.issue}
			checkAddress := rig.check
			if site != reasoningStatePlanSite {
				other, check := otherIssueCheck(t, rig)
				checkAddress = check
				owners = append(owners, other)
			}
			var holds []*lockstep.Hold
			for _, key := range owners {
				holds = append(holds, lockstep.HoldOwner(t, rig.database, &lockstep.Hold{
					Name: key + " owner", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: key,
					Statement: lockstep.OwnerLockStatement, Unlocked: []string{"graph_nodes", "graph_tuples", "graph_node_heads", "graph_document_gates"},
				}, store.IssueOwner(key)))
			}
			trace, handler, pid := reasoningPlanHandler(t, rig)
			rig.handler = handler
			var send func() *httptest.ResponseRecorder
			var extra []store.GraphNode
			want := http.StatusOK
			switch site {
			case reasoningNodesPlanSite:
				want = http.StatusCreated
				send = func() *httptest.ResponseRecorder {
					return rig.post("/risks", map[string]any{
						"lens": lens.Address, "heading": "The checked risk",
						"early_warning": "Writes queue", "prevention": "Avoid the lock", "prevented_by": checkAddress,
					}, "bob")
				}
				extra = []store.GraphNode{{Kind: graphstore.KindPerson, ID: "bob"}}
			case reasoningPointerPlanSite:
				send = func() *httptest.ResponseRecorder {
					return rig.post(nodePath(risk.Address, "pointers"), map[string]any{
						"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": checkAddress,
					}, "alice")
				}
			case reasoningStatePlanSite:
				send = func() *httptest.ResponseRecorder {
					return writeStateAs(t, handler, rig.issue, lens.Address, graphstore.StateGone, "alice")
				}
				extra = []store.GraphNode{{Kind: graphstore.KindLens, ID: lens.ID}, {Kind: graphstore.KindRisk, ID: risk.ID}}
			}
			trace.Begin()
			done := make(chan error, 1)
			go func() { done <- statusOrError(send(), want) }()
			lockstep.Follow(t, rig.database, site, pid, done, holds)
			lockstep.RequireTransactionPlan(t, rig.database, trace, site, extra...)
		})
	}
	for _, route := range reasoningRoutePlans() {
		t.Run(route.site, func(t *testing.T) { testReasoningRoutePlan(t, route) })
	}
}

// reasoningRoutePlan is one route branch that takes the issue's owner lock alone before its write
// transaction reads a node (store.LockOwner). ready writes on rig what the branch's request needs,
// before any hold.
type reasoningRoutePlan struct {
	site  string
	ready func(t *testing.T, rig reasoningRig) routePlanRequest
}

// routePlanRequest is the request a route plan drives: send sends it through the rig it is given,
// whose handler is the plan's one backend, and want is its status. untaken names the issues whose
// owner locks the request must never queue behind, and extra the nodes its first plan must
// declare, read off its answer.
type routePlanRequest struct {
	send    func(rig reasoningRig) *httptest.ResponseRecorder
	want    int
	untaken []string
	extra   func(t *testing.T, answer *httptest.ResponseRecorder) []store.GraphNode
}

// reasoningRoutePlans are the route branches that take the issue's owner lock alone before their
// write transaction reads a node: a lens invoked on a lens, a lens invoked on a document, a
// finding added to a lens, a risk that names no prevented_by, and two pointer writes, a
// retraction of a prevented_by at a check of another issue, whose owner the retraction does not
// take, and an append of a triggered_by. Each reads a lens, a risk or a document, through rows of
// graph_nodes, so a branch whose transaction read it before the lock would hold a lock on that
// table while it waits. The lens on a document reads the document in a read-only transaction it
// releases before its write transaction begins, on the same backend, so that read's locks end
// with it.
func reasoningRoutePlans() []reasoningRoutePlan {
	// alice makes each request, and a write of nodes declares her node with them.
	alice := store.GraphNode{Kind: graphstore.KindPerson, ID: "alice"}
	return []reasoningRoutePlan{
		{site: lensRoutePlanSite, ready: func(t *testing.T, rig reasoningRig) routePlanRequest {
			on := rig.invoke(rig.spec, "trade-off", "alice", nil)
			return routePlanRequest{
				send: func(rig reasoningRig) *httptest.ResponseRecorder {
					return rig.post("/lenses", map[string]any{"on": on.Address, "kind": "botec"}, "alice")
				},
				want: http.StatusCreated,
				extra: func(t *testing.T, answer *httptest.ResponseRecorder) []store.GraphNode {
					return []store.GraphNode{{Kind: graphstore.KindLens, ID: decodeBody[lensInvoked](t, answer).ID}, alice}
				},
			}
		}},
		{site: lensRoutePlanSite + "/document", ready: func(t *testing.T, rig reasoningRig) routePlanRequest {
			return routePlanRequest{
				send: func(rig reasoningRig) *httptest.ResponseRecorder {
					return rig.post("/lenses", map[string]any{"on": rig.spec, "kind": "trade-off"}, "alice")
				},
				want: http.StatusCreated,
				extra: func(t *testing.T, answer *httptest.ResponseRecorder) []store.GraphNode {
					return []store.GraphNode{{Kind: graphstore.KindLens, ID: decodeBody[lensInvoked](t, answer).ID}, alice}
				},
			}
		}},
		{site: findingRoutePlanSite, ready: func(t *testing.T, rig reasoningRig) routePlanRequest {
			lens := rig.invoke(rig.spec, "trade-off", "alice", nil)
			return routePlanRequest{
				send: func(rig reasoningRig) *httptest.ResponseRecorder {
					return rig.post(nodePath(lens.Address, "findings"), map[string]any{"text": "A finding its plan declares."}, "alice")
				},
				want: http.StatusCreated,
				extra: func(t *testing.T, answer *httptest.ResponseRecorder) []store.GraphNode {
					return []store.GraphNode{{Kind: refs.BlockNodeKind, ID: decodeBody[lensFinding](t, answer).ID}, alice}
				},
			}
		}},
		{site: riskRoutePlanSite, ready: func(t *testing.T, rig reasoningRig) routePlanRequest {
			premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
			return routePlanRequest{
				send: func(rig reasoningRig) *httptest.ResponseRecorder {
					return rig.post("/risks", map[string]any{
						"lens": premortem.Address, "heading": "An unchecked risk",
						"early_warning": "Writes queue", "prevention": "Lock the owner first",
					}, "alice")
				},
				want: http.StatusCreated,
				extra: func(t *testing.T, answer *httptest.ResponseRecorder) []store.GraphNode {
					return []store.GraphNode{{Kind: graphstore.KindRisk, ID: decodeBody[riskWritten](t, answer).ID}, alice}
				},
			}
		}},
		{site: pointerRoutePlanSite + "/retract", ready: func(t *testing.T, rig reasoningRig) routePlanRequest {
			premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
			written := rig.post("/risks", map[string]any{
				"lens": premortem.Address, "heading": "A risk whose check is retracted",
				"early_warning": "The check moves", "prevention": "Retract it",
			}, "alice")
			if err := statusOrError(written, http.StatusCreated); err != nil {
				t.Fatal(err)
			}
			risk := decodeBody[riskWritten](t, written)
			other, check := otherIssueCheck(t, rig)
			pointer := func(rig reasoningRig, action string) *httptest.ResponseRecorder {
				return rig.post(nodePath(risk.Address, "pointers"), map[string]any{
					"kind": graphstore.TuplePreventedBy, "action": action, "to": check,
				}, "alice")
			}
			if err := statusOrError(pointer(rig, pointerAppend), http.StatusOK); err != nil {
				t.Fatal(err)
			}
			return routePlanRequest{
				send:    func(rig reasoningRig) *httptest.ResponseRecorder { return pointer(rig, pointerRetract) },
				want:    http.StatusOK,
				untaken: []string{other},
				extra: func(*testing.T, *httptest.ResponseRecorder) []store.GraphNode {
					return []store.GraphNode{{Kind: graphstore.KindRisk, ID: risk.ID}}
				},
			}
		}},
		{site: pointerRoutePlanSite + "/triggered_by", ready: func(t *testing.T, rig reasoningRig) routePlanRequest {
			earlier := rig.invoke(rig.spec, "trade-off", "alice", nil)
			later := rig.invoke(rig.spec, "botec", "alice", nil)
			return routePlanRequest{
				send: func(rig reasoningRig) *httptest.ResponseRecorder {
					return rig.post(nodePath(later.Address, "pointers"), map[string]any{
						"kind": graphstore.TupleTriggeredBy, "action": pointerAppend, "to": earlier.Address,
					}, "alice")
				},
				want: http.StatusOK,
				extra: func(*testing.T, *httptest.ResponseRecorder) []store.GraphNode {
					return []store.GraphNode{{Kind: graphstore.KindLens, ID: later.ID}}
				},
			}
		}},
	}
}

// testReasoningRoutePlan holds the owner lock of the rig's issue, and of each issue whose lock
// route's request does not take, and drives that request through one backend of its own
// (lockstep.Follow). The request must queue behind the issue's lock before its transaction holds
// any lock on a graph table, a plain read's AccessShareLock included (lockstep.TablesLockedBy reads
// every mode), must never queue behind the others, and must declare its whole write in its first
// plan (lockstep.RequireTransactionPlan).
func testReasoningRoutePlan(t *testing.T, route reasoningRoutePlan) {
	rig := newReasoningRig(t)
	request := route.ready(t, rig)
	holds := []*lockstep.Hold{holdReasoningOwner(t, rig.database, rig.issue, true)}
	for _, key := range request.untaken {
		holds = append(holds, holdReasoningOwner(t, rig.database, key, false))
	}
	trace, handler, pid := reasoningPlanHandler(t, rig)
	rig.handler = handler
	trace.Begin()
	// The answer is read once done has carried its status, which Follow receives.
	var answer *httptest.ResponseRecorder
	done := make(chan error, 1)
	go func() {
		answer = request.send(rig)
		done <- statusOrError(answer, request.want)
	}()
	lockstep.Follow(t, rig.database, route.site, pid, done, holds)
	lockstep.RequireTransactionPlan(t, rig.database, trace, route.site, request.extra(t, answer)...)
}

// holdReasoningOwner holds the owner lock of the issue key as the plans above hold each owner,
// taken by the request or not.
func holdReasoningOwner(t *testing.T, database *store.Store, key string, taken bool) *lockstep.Hold {
	t.Helper()
	return lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: key + " owner", Step: lockstep.StepOwner, Taken: taken, Kind: "issue", ID: key,
		Statement: lockstep.OwnerLockStatement, Unlocked: []string{"graph_nodes", "graph_tuples", "graph_node_heads", "graph_document_gates"},
	}, store.IssueOwner(key))
}

// otherIssueCheck files a second issue whose spec holds a requirement, r1, and uploads on it a
// Verification document whose one check, other-check, serves that requirement, and answers the
// issue's key and the check's address: a check under another owner than the rig's issue. The rig
// made project RSN already, and a risk's check stands under an issue of the risk's project, so the
// issue is filed in RSN (createProjectIssue). A check serves only a block of its own issue or of an
// issue above it (pmdoc.ErrBlockPointer), so it serves the issue's own requirement.
func otherIssueCheck(t *testing.T, rig reasoningRig) (string, string) {
	t.Helper()
	other := createProjectIssue(t, rig.handler, "RSN", "The check's other owner",
		":::requirement{#r1}\nThe check document's issue holds its own requirement.\n:::\n")
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+other, "verification.md",
		checkServing("other-check", refs.BlockRef("dispatch://"+other+"/spec", "r1")))
	return other, refs.BlockRef("dispatch://"+other+"/artifact/"+document.Artifact.Slug, "other-check")
}

func reasoningPlanHandler(t *testing.T, rig reasoningRig) (*lockstep.PlanTrace, http.Handler, uint32) {
	t.Helper()
	trace := new(lockstep.PlanTrace)
	deps := rig.deps
	deps.Store = storetest.TracedStore(t, rig.database, trace)
	handler, pid := oneConnectionHandler(t, deps)
	return trace, handler, pid
}

// A child committed while the open waits on a declared head rolls back that
// attempt. The same request replans and takes both nodes gone exactly once.
func TestAStateWriteReplansAChangedSubtree(t *testing.T) {
	t.Parallel()
	testStateWriteReplanning(t, 1)
}

func TestAStateWriteRefusesASubtreeChangingOnEveryAttempt(t *testing.T) {
	t.Parallel()
	testStateWriteReplanning(t, statePlanAttempts)
}

func testStateWriteReplanning(t *testing.T, changes int) {
	t.Helper()
	ctx := context.Background()
	rig := newReasoningRig(t)
	lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	var eventsBefore, identitiesBefore int
	if err := rig.database.Pool.QueryRow(ctx, `select (select count(*) from events), (select count(*) from graph_transactions)`).Scan(&eventsBefore, &identitiesBefore); err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodPost, statePath(rig.issue, lens.Address, "state"),
		map[string]any{"state": graphstore.StateGone}, "alice")
	answer, children := raceStatePlanChanges(t, rig, store.GraphNode{Kind: graphstore.KindLens, ID: lens.ID}, lens.ID, changes, request)
	ids := append([]string{lens.ID}, children...)
	var gone, stateTuples, statedNodes, eventsAfter, identitiesAfter int
	if err := rig.database.Pool.QueryRow(ctx, `
		select (select count(*) from graph_nodes where state = 'gone' and id = any($1::text[])),
		       (select count(*) from graph_tuples where kind = 'state' and to_id = 'gone' and from_id = any($1::text[])),
		       (select count(distinct (from_kind, from_id)) from graph_tuples where kind = 'state' and to_id = 'gone' and from_id = any($1::text[])),
		       (select count(*) from events), (select count(*) from graph_transactions)
	`, ids).Scan(&gone, &stateTuples, &statedNodes, &eventsAfter, &identitiesAfter); err != nil {
		t.Fatal(err)
	}
	if changes == statePlanAttempts {
		requireStateContended(t, answer)
		if gone != 0 || stateTuples != 0 || eventsAfter != eventsBefore || identitiesAfter != identitiesBefore {
			t.Fatalf("refused state write left gone=%d state-tuples=%d events=%d/%d identities=%d/%d", gone, stateTuples, eventsAfter, eventsBefore, identitiesAfter, identitiesBefore)
		}
		return
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("replanned state request: %d %s", answer.Code, answer.Body.String())
	}
	if result := decodeBody[nodeStateWritten](t, answer); result.Previous != graphstore.StateLive || result.Node.State != graphstore.StateGone {
		t.Fatalf("replanned state answer = %#v; want live to gone", result)
	}
	if gone != len(ids) || stateTuples != len(ids) || statedNodes != len(ids) || eventsAfter != eventsBefore || identitiesAfter != identitiesBefore+1 {
		t.Fatalf("replanned state write left gone=%d state-tuples=%d stated-nodes=%d (want %d each) events=%d/%d identities=%d/%d", gone, stateTuples, statedNodes, len(ids), eventsAfter, eventsBefore, identitiesAfter, identitiesBefore+1)
	}
}

func requireStateContended(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "STATE_CONTENDED" || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("state race answered %d Retry-After=%q %s; want 409 STATE_CONTENDED, Retry-After 1", response.Code, response.Header().Get("Retry-After"), response.Body.String())
	}
}

// This competing writer deliberately takes no owner or parent head: it exercises
// the locked reread against a child placed after the initial subtree read.
func insertRacingStateChild(t *testing.T, database *store.Store, lens string) graphstore.Node {
	t.Helper()
	child := graphstore.Node{
		Kind: graphstore.KindRisk, ID: uuid.NewString(), Supertag: graphstore.KindRisk,
		Visibility: graphstore.VisibilityAuthor, State: graphstore.StateLive, Project: "RSN",
		Attributes: graphstore.RiskAttributes{Heading: "A newly placed child", EarlyWarning: "A warning", Prevention: "A prevention"},
		MadeAt:     time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "bob"}, SourceEvent: graphstore.NoEvent,
	}
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(context.Background(), tx, []graphstore.Node{child}, []graphstore.Tuple{{
			FromKind: child.Kind, FromID: child.ID, Kind: graphstore.TuplePartOf,
			ToKind: graphstore.KindLens, ToID: lens, At: child.MadeAt, Who: child.MadeBy,
			SourceEvent: graphstore.NoEvent, Asserted: true,
		}})
	}); err != nil {
		t.Fatal(err)
	}
	return child
}

func TestADocumentRemovalReplansAChangedLensSubtree(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) { testDocumentRemovalReplanning(t, version, 1) })
	}
}

func TestADocumentRemovalRefusesALensSubtreeChangingOnEveryAttempt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) { testDocumentRemovalReplanning(t, version, statePlanAttempts) })
	}
}

func testDocumentRemovalReplanning(t *testing.T, version string, changes int) {
	t.Helper()
	ctx := context.Background()
	rig := newReasoningRig(t)
	document := emptyDocument(t, rig.handler, rig.issue, "Contended removal.md")
	lens := rig.invoke("dispatch://"+rig.issue+"/artifact/"+document.Slug, graphstore.LensKindPreMortem, "alice", nil)
	var eventsBefore, identitiesBefore int
	if err := rig.database.Pool.QueryRow(ctx, `select (select count(*) from events), (select count(*) from graph_transactions)`).Scan(&eventsBefore, &identitiesBefore); err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodDelete, "/api/"+version+"/artifacts/"+document.ID, nil, "alice")
	answer, children := raceStatePlanChanges(t, rig, store.GraphNode{Kind: graphstore.KindArtifact, ID: document.RefKey}, lens.ID, changes, request)
	ids := append([]string{document.RefKey, lens.ID}, children...)
	var documents, versions, gone, stateTuples, statedNodes, eventsAfter, identitiesAfter int
	if err := rig.database.Pool.QueryRow(ctx, `
		select (select count(*) from artifacts where id = $1::uuid),
		       (select count(*) from artifact_versions where artifact_id = $1::uuid),
		       (select count(*) from graph_nodes where id = any($2::text[]) and state = 'gone'),
		       (select count(*) from graph_tuples where kind = 'state' and to_id = 'gone' and from_id = any($2::text[])),
		       (select count(distinct (from_kind, from_id)) from graph_tuples where kind = 'state' and to_id = 'gone' and from_id = any($2::text[])),
		       (select count(*) from events), (select count(*) from graph_transactions)
	`, document.ID, ids).Scan(&documents, &versions, &gone, &stateTuples, &statedNodes, &eventsAfter, &identitiesAfter); err != nil {
		t.Fatal(err)
	}
	if changes == statePlanAttempts {
		requireStateContended(t, answer)
		if documents != 1 || versions != 1 || gone != 0 || stateTuples != 0 || eventsAfter != eventsBefore || identitiesAfter != identitiesBefore {
			t.Fatalf("refused removal left documents=%d versions=%d gone=%d state-tuples=%d events=%d/%d identities=%d/%d", documents, versions, gone, stateTuples, eventsAfter, eventsBefore, identitiesAfter, identitiesBefore)
		}
		return
	}
	if answer.Code != http.StatusNoContent || answer.Body.Len() != 0 {
		t.Fatalf("replanned removal: %d %s", answer.Code, answer.Body.String())
	}
	if documents != 0 || versions != 0 || gone != len(ids) || stateTuples != len(ids) || statedNodes != len(ids) || eventsAfter != eventsBefore+1 || identitiesAfter != identitiesBefore+1 {
		t.Fatalf("replanned removal left documents=%d versions=%d gone=%d state-tuples=%d stated-nodes=%d (want %d each) events=%d/%d identities=%d/%d", documents, versions, gone, stateTuples, statedNodes, len(ids), eventsAfter, eventsBefore+1, identitiesAfter, identitiesBefore+1)
	}
}

// statePlanOpenHook gates each changed attempt before its real graph open is sent.
// The test then holds the same declared head as the single-change race, waits for
// that open in pg_locks, commits a child and releases the head on every attempt.
type statePlanOpenHook struct {
	lockstep.PlanTrace
	changes, opens int
	opening        chan chan struct{}
	ended          <-chan struct{}
}

type statePlanRaceKey struct{}

func (h *statePlanOpenHook) beforeOpen(ctx context.Context, sql string) {
	if ctx.Value(statePlanRaceKey{}) != h || !strings.Contains(sql, "public.graph_tx_open(") {
		return
	}
	h.opens++
	if h.opens > h.changes {
		return
	}
	release := make(chan struct{})
	select {
	case h.opening <- release:
	case <-h.ended:
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-release:
	case <-h.ended:
	case <-ctx.Done():
	}
}

func (h *statePlanOpenHook) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.beforeOpen(ctx, data.SQL)
	return h.PlanTrace.TraceQueryStart(ctx, conn, data)
}

func (h *statePlanOpenHook) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		h.beforeOpen(ctx, query.SQL)
	}
	return h.PlanTrace.TraceBatchStart(ctx, conn, data)
}

func raceStatePlanChanges(t *testing.T, rig reasoningRig, head store.GraphNode, lens string, changes int, request *http.Request) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	ctx := context.Background()
	hook := &statePlanOpenHook{changes: changes, opening: make(chan chan struct{}), ended: t.Context().Done()}
	deps := rig.deps
	deps.Store = storetest.TracedStore(t, rig.database, hook)
	handler, pid := oneConnectionHandler(t, deps)
	request = request.WithContext(context.WithValue(request.Context(), statePlanRaceKey{}, hook))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	var children []string
	for range changes {
		var release chan struct{}
		testwait.Until(t, "the next state plan's open", func() (string, bool) {
			select {
			case release = <-hook.opening:
				return "opening plan", true
			case answer := <-answered:
				t.Fatalf("request answered before its next plan: %d %s", answer.Code, answer.Body.String())
			default:
			}
			return "not yet opening", false
		})
		holder, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(ctx)
		if tag, err := holder.Exec(ctx, `select 1 from graph_node_heads where kind = $1 and id = $2 for update`,
			head.Kind, head.ID); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hold the declared head: rows=%d error=%v", tag.RowsAffected(), err)
		}
		close(release)
		if answer, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); returned {
			t.Fatalf("request answered before its plan waited: %d %s", answer.Code, answer.Body.String())
		}
		if waiting := lockstep.WaitingStatement(t, rig.database, pid); !strings.Contains(waiting, "public.graph_tx_open(") {
			t.Fatalf("request waited at %q, want its opening plan", waiting)
		}
		child := insertRacingStateChild(t, rig.database, lens)
		children = append(children, child.ID)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	answer := testwait.Receive(t, "the replanned request's answer", answered)
	wantOpens := changes
	if changes < statePlanAttempts {
		wantOpens++
	}
	if hook.opens != wantOpens {
		t.Fatalf("request opened %d plans, want %d", hook.opens, wantOpens)
	}
	return answer, children
}
