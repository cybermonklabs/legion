package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const archivedGateRoute = "/legion/v1/gates/register"

type archivedGateCell struct {
	name, issue, doc, basis string
	version, basisVersion   int
}

func TestTheRetiredGateRouteRefusesEveryArchivedRegistration(t *testing.T) {
	t.Parallel()
	pool, records, engine := whoStore(t, quietLogger(), "", "")
	ctx := t.Context()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(time.Now)
	board := newArchivedFixtureBoard()
	server := httptest.NewServer(board)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	handler := api.NewServer("", 0, api.Options{
		Supervisor: sup, Grants: grants, Pool: pool, Record: records, Handlers: []intake.Handler{engine}, Dispatch: client,
		Project: "legion", DispatchProject: "LEGION", Log: quietLogger(),
	}).Handler
	architects := map[string]*supervise.Machine{}

	counts := func(t *testing.T) (facts, outbox, gates int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select (select count(*) from processed_events),
			(select count(*) from outbox), (select count(*) from design_gates)`).Scan(&facts, &outbox, &gates); err != nil {
			t.Fatalf("read the facts, outbox and design gates: %v", err)
		}
		return facts, outbox, gates
	}
	refuse := func(t *testing.T, cell archivedGateCell) {
		t.Helper()
		machine := architects[cell.issue]
		if machine == nil {
			putOutboxIssue(t, pool, records, record.Issue{
				Key: cell.issue, Tree: cell.issue, Project: "LEGION", Title: cell.issue, Phase: phase.Admitted,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "T", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			})
			machine = bootArchivedGateArchitect(t, ctx, sup, cell.issue)
			architects[cell.issue] = machine
		}
		grant, err := grants.Mint(machine.Claim())
		if err != nil || grant.Session == "" || grant.Issue != cell.issue {
			t.Fatalf("mint the ready architect's grant for %s: %+v, %v", cell.issue, grant, err)
		}
		body := map[string]any{"grantId": grant.ID, "issue": cell.issue, "artifactId": docID(cell.doc), "version": cell.version, "step": "spec"}
		if cell.basis != "" {
			body["basisArtifactId"], body["basisVersion"], body["reason"] = docID(cell.basis), cell.basisVersion, "This root delivers r1 of its ancestor."
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		beforeFacts, beforeOutbox, beforeGates := counts(t)
		beforeCalls := board.callCount()
		bodyReader := bytes.NewReader(raw)
		request := httptest.NewRequest(http.MethodPost, archivedGateRoute, bodyReader)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusGone {
			t.Fatalf("POST %s = %d, want 410: %s", archivedGateRoute, response.Code, response.Body)
		}
		var failure api.Failure
		if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || failure.Code != "ROUTE_REMOVED" {
			t.Fatalf("POST %s answered %s, want ROUTE_REMOVED: %v", archivedGateRoute, response.Body, err)
		}
		if calls := board.callsSince(beforeCalls); len(calls) != 0 {
			t.Fatalf("the registration called Dispatch: %v", calls)
		}
		facts, outbox, gates := counts(t)
		if facts != beforeFacts {
			t.Fatalf("the registration committed facts: %d rows before and %d after", beforeFacts, facts)
		}
		if outbox != beforeOutbox {
			t.Fatalf("the registration wrote to the outbox: %d rows before and %d after", beforeOutbox, outbox)
		}
		if gates != beforeGates {
			t.Fatalf("the registration wrote design gates: %d rows before and %d after", beforeGates, gates)
		}
		if left := bodyReader.Len(); left != len(raw) {
			t.Fatalf("the registration consumed %d bytes of the archived request body", len(raw)-left)
		}
	}

	t.Run("register_gate's reads", func(t *testing.T) {
		makers := whoMakers()
		person, session, app := makers[0], makers[3], makers[4]
		const ancestor, sibling = "LEGION-1", "LEGION-2"
		board.issue(ancestor, "", "spec-ok")
		board.issue(sibling, "", "spec-sibling")
		board.show("spec-ok", ancestor, person.shown("approved", 1, 1), "")
		requirement := dispatch.DocumentBlock{ID: "r1", Type: dispatch.RequirementBlockType, Text: "**R1.** The first requirement."}
		verification := dispatch.DocumentBlock{ID: "k1", Type: record.CheckBlockType, Text: "The check k1.",
			Attributes: map[string]string{"serves": "dispatch://" + ancestor + "/spec#b-r1", "surface": "api"}}
		board.add("GET /api/v2/artifacts/"+docID("spec-ok")+"/versions/1", fixtureVersionBlocks(1, []dispatch.DocumentBlock{requirement}))
		board.add("GET /api/v2/artifacts/"+docID("verification")+"/versions/1", fixtureVersionBlocks(1, []dispatch.DocumentBlock{verification}))
		board.add("GET /api/v2/issues/"+ancestor+"/artifacts", map[string]any{"items": []map[string]any{{
			"id": docID("verification"), "slug": "verification-md", "kind": "doc", "primary": false,
			"role": "verification", "latest_version": 1, "version_count": 1,
		}}})
		for _, doc := range []struct {
			name  string
			block dispatch.DocumentBlock
		}{{"spec-ok", requirement}, {"verification", verification}} {
			blocks, err := client.VersionBlocks(t.Context(), docID(doc.name), 1)
			if err != nil || len(blocks) != 1 || blocks[0].ID != doc.block.ID || blocks[0].Type != doc.block.Type || blocks[0].Text != doc.block.Text ||
				!maps.Equal(blocks[0].Attributes, doc.block.Attributes) {
				t.Fatalf("read the archived %s blocks from the fixture: %+v, %v; want %+v", doc.name, blocks, err, doc.block)
			}
		}

		scenarios := []struct {
			name  string
			cells []archivedGateCell
		}{
			{name: "another issue's document"},
			{name: "a version above Dispatch's latest"},
			{name: "a standing ancestor approval at another version"},
			{name: "a stale ancestor approval"},
			{name: "a sibling's document"},
			{name: "an open request on a version the maker approved"},
			{name: "an open request on 5 whose newest review is the maker's approval of 4"},
			{name: "an open request on 5 whose reviews are a person's changes request and the maker's approval of 4"},
			{name: "the root's own approval read going on to a basis"},
			{name: "the root awaiting its newest review the maker's approval of an older version"},
			{name: "a standing ancestor approval at the named version"},
			{name: "a nearer ancestor's approval"},
		}
		for i, maker := range makers {
			n := strconv.Itoa(i)
			key := func(offset int) string { return "LEGION-" + strconv.Itoa(100+10*i+offset) }
			refused, own, awaiting, named, nearerChild, nearer := key(1), key(2), key(3), key(4), key(5), key(6)
			for _, issue := range []string{refused, own, awaiting, named} {
				board.issue(issue, ancestor, "")
			}
			board.issue(nearer, ancestor, "near-"+n)
			board.issue(nearerChild, nearer, "")
			draft := map[string]any{"state": "draft", "latest_version": 1}
			awaitingApproval := func(latest int, ask string) map[string]any {
				return map[string]any{"state": "awaiting", "latest_version": latest, "ask_id": ask + n, "waiting_on": "human"}
			}
			board.show("own-"+n, refused, draft, reviewList())
			board.show("other-"+n, sibling, maker.shown("approved", 1, 1), "")
			board.show("high-"+n, refused, maker.shown("approved", 1, 1), "")
			board.show("mismatch-"+n, ancestor, maker.shown("approved", 2, 2), "")
			board.show("stale-"+n, ancestor, maker.shown("stale", 1, 2), "")
			board.show("sibling-"+n, sibling, maker.shown("approved", 1, 1), "")
			board.show("request-"+n, ancestor, awaitingApproval(5, "ask-request-"), reviewList(maker.listed("approved", 5, basisAt(6))))
			older := maker.listed("approved", 4, basisAt(6))
			board.show("pending-"+n, ancestor, awaitingApproval(5, "ask-pending-"), reviewList(older))
			board.show("changes-"+n, ancestor, awaitingApproval(5, "ask-changes-"), reviewList(person.listed("changes_requested", 4, basisAt(7)), older))
			board.show("root-own-"+n, own, maker.shown("approved", 1, 1), reviewList(maker.listed("approved", 1, basisAt(5))))
			board.show("root-awaiting-"+n, awaiting, awaitingApproval(2, "ask-root-awaiting-"), reviewList(maker.listed("approved", 1, basisAt(5))))
			board.show("own-named-"+n, named, draft, reviewList())
			board.show("named-"+n, ancestor, maker.shown("approved", 1, 1), "")
			board.show("own-nearer-"+n, nearerChild, draft, reviewList())
			board.show("near-"+n, nearer, maker.shown("approved", 1, 1), "")

			cells := []archivedGateCell{
				{maker.name, refused, "other-" + n, "", 1, 0},
				{maker.name, refused, "high-" + n, "", 2, 0},
				{maker.name, refused, "own-" + n, "mismatch-" + n, 1, 1},
				{maker.name, refused, "own-" + n, "stale-" + n, 1, 2},
				{maker.name, refused, "own-" + n, "sibling-" + n, 1, 1},
				{maker.name, refused, "own-" + n, "request-" + n, 1, 5},
				{maker.name, refused, "own-" + n, "pending-" + n, 1, 5},
				{maker.name, refused, "own-" + n, "changes-" + n, 1, 5},
				{maker.name, own, "root-own-" + n, "spec-ok", 1, 1},
				{maker.name, awaiting, "root-awaiting-" + n, "spec-ok", 2, 1},
				{maker.name, named, "own-named-" + n, "named-" + n, 1, 1},
				{maker.name, nearerChild, "own-nearer-" + n, "spec-ok", 1, 1},
			}
			for j, cell := range cells {
				scenarios[j].cells = append(scenarios[j].cells, cell)
			}
		}
		for _, scenario := range scenarios {
			t.Run(scenario.name, func(t *testing.T) {
				for _, cell := range scenario.cells {
					t.Run(cell.name, func(t *testing.T) { refuse(t, cell) })
				}
			})
		}

		multi := []struct {
			cell    archivedGateCell
			reviews string
		}{
			{archivedGateCell{"the same session's approval in the approval read and the reviews read", "LEGION-50", "d23-0", "spec-ok", 4, 1}, reviewList(session.listed("approved", 3, basisAt(5)))},
			{archivedGateCell{"a session's approval in the approval read and an App's newer one in the reviews read", "LEGION-51", "d23-1", "spec-ok", 4, 1}, reviewList(app.listed("approved", 4, basisAt(8)), session.listed("approved", 3, basisAt(5)))},
			{archivedGateCell{"two approvals by the same session of one version one in each read", "LEGION-52", "d23-2", "spec-ok", 4, 1}, reviewList(session.listed("approved", 3, basisAt(6)))},
		}
		for _, row := range multi {
			board.issue(row.cell.issue, ancestor, "")
			board.show(row.cell.doc, row.cell.issue, session.shown("stale", 3, 4), row.reviews)
			t.Run(row.cell.name, func(t *testing.T) { refuse(t, row.cell) })
		}
		const two = "LEGION-60"
		board.issue(two, ancestor, "")
		board.show("own-two", two, map[string]any{"state": "draft", "latest_version": 1}, reviewList())
		board.show("two-refused", ancestor, map[string]any{"state": "awaiting", "latest_version": 5, "ask_id": "ask-two-refused", "waiting_on": "human"},
			reviewList(session.listed("approved", 4, basisAt(6)), app.listed("approved", 3, basisAt(5))))
		board.show("two-persons", ancestor, map[string]any{"state": "awaiting", "latest_version": 5, "ask_id": "ask-two-persons", "waiting_on": "human"},
			reviewList(person.listed("approved", 4, basisAt(6)), person.listed("approved", 3, basisAt(5))))
		for _, cell := range []archivedGateCell{
			{"an open request whose reviews hold two approvals that are no person's", two, "own-two", "two-refused", 1, 5},
			{"an open request whose reviews hold two persons' approvals", two, "own-two", "two-persons", 1, 5},
		} {
			t.Run(cell.name, func(t *testing.T) { refuse(t, cell) })
		}
	})
}

func bootArchivedGateArchitect(t *testing.T, ctx context.Context, sup *supervisor, issue string) *supervise.Machine {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: sup.project, Tree: issue, Issue: issue, Role: claim.RoleArchitect, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create the archived architect claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the archived architect: %v", err)
	}
	readyUpAs(ctx, t, machine, token, "ses-archived-"+issue)
	return machine
}

func (m whoMaker) shown(state string, version, latest int) map[string]any {
	approval := map[string]any{"state": state, "version": version, "latest_version": latest, "seq": 5,
		"at": basisAt(5).Format(time.RFC3339Nano), "carries_version": nil}
	if m.kind != nil {
		approval["kind"] = *m.kind
	}
	if m.carries != nil {
		approval["carries_version"] = *m.carries
	}
	if m.actor.Kind != "" || m.actor.ID != "" {
		approval["by"] = map[string]string{"kind": m.actor.Kind, "id": m.actor.ID}
	}
	return approval
}

func (b *archivedFixtureBoard) issue(key, parent, primary string) {
	issue := map[string]any{"key": key, "status": "in_progress", "handed_over": true, "labels": []string{"legion"}}
	if parent != "" {
		issue["parent"] = parent
	}
	if primary != "" {
		issue["primary_artifact_id"] = docID(primary)
	}
	b.add("GET /api/v2/issues/"+key, issue)
}

func (b *archivedFixtureBoard) show(doc, key string, approval map[string]any, reviews string) {
	path := "/api/v2/artifacts/" + docID(doc)
	b.add("GET "+path, map[string]any{"id": docID(doc), "issue_key": key, "slug": "spec", "primary": true, "approval": approval})
	if reviews != "" {
		b.addRaw("GET "+path+"/reviews", reviews)
	}
}

func (b *archivedFixtureBoard) add(route string, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(fmt.Sprintf("encode fixture response for %s: %v", route, err))
	}
	b.addRaw(route, string(encoded))
}

func (b *archivedFixtureBoard) addRaw(route, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.replies[route] = body
}

type archivedFixtureBoard struct {
	mu      sync.Mutex
	replies map[string]string
	calls   []string
}

func (b *archivedFixtureBoard) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.calls)
}

func (b *archivedFixtureBoard) callsSince(before int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls[before:])
}

func newArchivedFixtureBoard() *archivedFixtureBoard {
	return &archivedFixtureBoard{replies: make(map[string]string)}
}

func (b *archivedFixtureBoard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route := r.Method + " " + r.URL.Path
	b.mu.Lock()
	b.calls = append(b.calls, route)
	body, found := b.replies[route]
	b.mu.Unlock()
	if !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = strings.NewReader(body).WriteTo(w)
}
