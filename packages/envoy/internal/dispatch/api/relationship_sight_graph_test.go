package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const relationshipSightPriority = "sight-shared-goal"

func init() {
	sightWalkSeeds = append(sightWalkSeeds, seedRelationshipSightGraph)
}

func seedRelationshipSightGraph(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	createTestPriority(t, tour.handler, map[string]any{
		"id": relationshipSightPriority, "title": "A shared strategic goal", "owner": "alice",
	}, "alice")
	versions := map[string]int{}
	for _, of := range []projectFixture{f.hidden, f.seen} {
		version := editSpec(t, tour.handler, of.issue, []map[string]any{{
			"op": "insert", "after": "end", "markdown": ":::callout{#sight-target kind=\"note\" title=\"\"}\n" + of.key + " cited words.\n:::\n\n" +
				":::ask{#sight-question}\nWhich route carries " + of.key + "?\n:::\n",
		}})
		versions[of.issue] = version.Number
		spec := readTestIssue(t, tour.handler, of.issue).PrimaryArtifactID
		awaitSettled(t, tour.database, spec)
		ask := blockAskID(t, tour.handler, of.issue, "sight-question")
		var state string
		if err := tour.database.Pool.QueryRow(t.Context(), `select state from asks where id = $1::uuid`, ask).Scan(&state); err != nil || state != "open" {
			t.Fatalf("%s's graph question is not open: state=%q error=%v", of.key, state, err)
		}
		values := f.seenValues
		if of.key == sightHidden {
			values = f.walkValues
		}
		values["relationship-open-ask"] = ask
		if of.key == sightHidden {
			f.walkMarkers = append(f.walkMarkers, ask)
		}
	}
	for _, of := range []projectFixture{f.hidden, f.seen} {
		other := f.hidden
		if of.key == sightHidden {
			other = f.seen
		}
		block := refs.BlockRef("dispatch://"+of.issue+"/spec", "sight-target")
		otherBlock := refs.BlockRef("dispatch://"+other.issue+"/spec", "sight-target")
		if of.key == sightSeen {
			f.seenCites = otherBlock
		}
		written := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+of.document+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Read " + block + " and its retained version " + block + "@v" + strconv.Itoa(versions[of.issue]) +
				". The other endpoint is " + otherBlock + ".\n"}},
			"summary": "Add graph citations",
		}, "alice")
		wantStatus(t, "write "+of.key+" graph citations", written, http.StatusOK)

		rig := reasoningRig{t: t, handler: tour.handler, database: tour.database, deps: tour.served.deps, issue: of.issue}
		on := "dispatch://" + of.issue + "/spec"
		lens := rig.invoke(on, "trade-off", "alice", map[string]any{
			"verdict": of.key + " keeps both endpoints.", "findings": []string{of.key + " finding words."},
		})
		premortem := rig.invoke(on, graphstore.LensKindPreMortem, "alice", map[string]any{"triggered_by": lens.Address})
		risk := rig.post("/risks", map[string]any{
			"lens": premortem.Address, "heading": of.key + " risk words.",
			"early_warning": "The endpoint disappears.", "prevention": "Keep both endpoint checks.",
		}, "alice")
		wantStatus(t, "write "+of.key+" lens risk", risk, http.StatusCreated)
		private := rig.invoke(on, "inversion", "alice", map[string]any{
			"visibility": graphstore.VisibilityAuthor, "findings": []string{"Only the author reads these words."},
		})
		if of.key == sightHidden {
			f.walkMarkers = append(f.walkMarkers, lens.ID, premortem.ID, private.ID, decodeBody[riskWritten](t, risk).ID)
			for _, finding := range lens.Findings {
				f.walkMarkers = append(f.walkMarkers, finding.ID)
			}
			sessionLens := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+of.issue+"/lenses", map[string]any{
				"on": on, "kind": "botec", "verdict": of.key + " session-authored verdict.",
				"actor": map[string]string{"kind": "session", "id": f.hiddenSession},
			})
			wantStatus(t, "invoke HIDDEN's session-authored lens", sessionLens, http.StatusCreated)
			f.walkMarkers = append(f.walkMarkers, decodeBody[lensInvoked](t, sessionLens).ID)
		}
		issue := readTestIssue(t, tour.handler, of.issue)
		advanced := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+of.issue, map[string]any{
			"advances": []string{relationshipSightPriority}, "advances_revision": issue.AdvancesRevision,
		}, "alice")
		wantStatus(t, "state "+of.key+" priority membership", advanced, http.StatusOK)
	}
	awaitSettledDocuments(t, tour.database)
	for _, place := range []struct {
		of     projectFixture
		values map[string]string
	}{{f.hidden, f.walkValues}, {f.seen, f.seenValues}} {
		relationshipSightGraphValues(t, f, place.of, place.values)
	}
}

func relationshipSightGraphValues(t *testing.T, f *sightFixture, of projectFixture, values map[string]string) {
	t.Helper()
	var spec string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, of.issue).Scan(&spec); err != nil {
		t.Fatalf("read %s's primary document for graph sight: %v", of.key, err)
	}
	document, found, err := refs.Node(t.Context(), f.rig.database.Pool, recordedReader(t, f.rig.database.Pool, model.Actor{Kind: "user", ID: "alice"}), "artifact", of.document, false)
	if err != nil || !found || document.Ref == "" {
		t.Fatalf("read %s's project document address for graph sight: found=%t %v", of.key, found, err)
	}
	on := "dispatch://" + of.issue + "/spec"
	for _, route := range f.rig.served.routes() {
		if route.Method != http.MethodGet {
			continue
		}
		name := relationshipRouteName(route)
		var query url.Values
		switch relationshipRouteSuffix(route) {
		case "/references":
			query = url.Values{"from": {document.Ref}}
		case "/reference-targets":
			query = url.Values{"ref": {"dispatch://" + of.issue, on, "dispatch://" + of.issue + "/comment/" + of.comment}}
		case "/block-links":
			query = url.Values{"from": {document.Ref}, "to": {on}}
		case "/lenses":
			query = url.Values{"on": {on}}
		case "/references/questions":
			query = url.Values{"kind": {"artifact"}, "id": {spec}}
		case "/people/{login}/nodes":
			values[name+" {login}"] = "alice"
			query = url.Values{"limit": {"200"}}
		case "/nodes":
			query = url.Values{"person": {"alice"}, "project": {of.key}, "limit": {"200"}}
		case "/priorities":
			query = url.Values{"project": {of.key}}
			if route.Version == apiV2 {
				query.Set("include", "fault_issues")
			}
		case "/asks/open":
			query = url.Values{"project": {of.key}}
		case "/priorities/{id}/history", "/priorities/{id}/acts":
			values[name+" {id}"] = relationshipSightPriority
		}
		if query != nil {
			values[name+" ?"] = query.Encode()
		}
	}
}

func relationshipSightGraphPositive(t *testing.T, f *sightFixture, route apiRoute, call sightCall, status int, body []byte) bool {
	t.Helper()
	suffix := relationshipRouteSuffix(route)
	switch suffix {
	case "/asks/open", "/references", "/block-links", "/me/replies", "/me/threads":
	default:
		return false
	}
	request, err := url.Parse(call.target)
	if err != nil {
		t.Fatal(err)
	}
	query := request.Query()
	if suffix == "/me/replies" || suffix == "/me/threads" {
		if len(query) != 0 {
			return false
		}
	} else if request.RawQuery != f.walkValues[relationshipRouteName(route)+" ?"] {
		return false
	}
	if status != http.StatusOK {
		t.Errorf("%s authorized content read answered %d %s, want 200", call.target, status, body)
		return false
	}
	switch suffix {
	case "/asks/open":
		var answer openAsksResponse
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		ask := f.walkValues["relationship-open-ask"]
		found := slices.ContainsFunc(answer.Asks, func(row openAsk) bool {
			return row.ID == ask && row.Owner.Issue != nil && row.Owner.Issue.Key == f.hidden.issue
		})
		if ask == "" || !found || answer.Count != len(answer.Asks) || answer.WaitingOnHuman+answer.WaitingOnAgent != answer.Count {
			t.Errorf("%s lost the seeded open ask %s or its totals: %s", call.target, ask, body)
			return false
		}
	case "/references", "/block-links":
		var source, target string
		if err := f.rig.database.Pool.QueryRow(t.Context(), `select b.node_id from document_blocks b join artifacts a on a.id = b.artifact_id where a.issue_key = $1 and a.is_primary and b.block_id = 'sight-target'`, f.hidden.issue).Scan(&target); err != nil {
			t.Fatalf("read the seeded cited block: %v", err)
		}
		if err := f.rig.database.Pool.QueryRow(t.Context(), `select from_node from block_refs where artifact_id = $1::uuid and kind = 'mentions' and to_kind = 'block' and to_id = $2`, f.hidden.document, target).Scan(&source); err != nil {
			t.Fatalf("read the seeded citing block: %v", err)
		}
		if suffix == "/references" {
			var answer struct {
				Node  model.GraphNode `json:"node"`
				Edges []graphEdgeRead `json:"edges"`
				Items []graphEdgeRead `json:"items"`
			}
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			if answer.Node.ID != f.hidden.document || !slices.ContainsFunc(append(answer.Edges, answer.Items...), func(edge graphEdgeRead) bool {
				return edge.Kind == "mentions" && edge.Direction == "out" && edge.Node.ID == target && edge.Block != nil && edge.Block.ID == source
			}) {
				t.Errorf("%s lost the seeded document-to-block citation %s -> %s: %s", call.target, source, target, body)
				return false
			}
		} else {
			var answer struct {
				Links []model.BlockLink `json:"links"`
				Items []model.BlockLink `json:"items"`
			}
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(append(answer.Links, answer.Items...), func(link model.BlockLink) bool {
				return link.Kind == "mentions" && link.From.ID == source && link.To.ID == target
			}) {
				t.Errorf("%s lost the seeded block pair %s -> %s: %s", call.target, source, target, body)
				return false
			}
		}
	case "/me/replies", "/me/threads":
		var answer struct {
			Rows  []displaymodel.MyReplyRow `json:"rows"`
			Items []displaymodel.MyReplyRow `json:"items"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		root, reply := f.walkValues["relationship-thread/"+sightControl], f.walkValues["relationship-reply/"+sightControl]
		if root == "" || reply == "" || !slices.ContainsFunc(append(answer.Rows, answer.Items...), func(row displaymodel.MyReplyRow) bool {
			return row.ThreadID == root && row.Kind == "comment" && row.Issue != nil && row.Issue.Key == f.hidden.issue &&
				row.Reply.ID == reply && row.Unread && row.UnreadCount == 1
		}) {
			t.Errorf("%s lost the control reader's seeded unread thread %s/reply %s: %s", call.target, root, reply, body)
			return false
		}
	}
	return true
}

const relationshipAbsentProject = "ZNOPE"

func relationshipRequireAbsentDocument(t *testing.T, f *sightFixture) {
	t.Helper()
	var project, document bool
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select
		exists (select from projects where key = $1),
		exists (select from artifacts where ref_key = $2)`,
		relationshipAbsentProject, relationshipAbsentProject+"/no-such-document-md").Scan(&project, &document); err != nil {
		t.Fatal(err)
	}
	if project || document {
		t.Fatal("the reference echo counterpart has an existing project or document")
	}
}

func relationshipReferenceEchoAddress(route apiRoute, call sightCall, project string) (string, bool) {
	if route.Method != http.MethodGet || route.Pattern != "/api/v1/references" && route.Pattern != "/api/v2/references" {
		return "", false
	}
	target, err := url.Parse(call.target)
	if err != nil || target.Path != route.Pattern {
		return "", false
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil || len(query) != 1 || len(query["from"]) != 1 {
		return "", false
	}
	document, held := strings.CutPrefix(query.Get("from"), "dispatch://"+project+"/artifact/")
	if !held || document == "" || strings.ContainsAny(document, "/#@?") {
		return "", false
	}
	return project + "/" + document, true
}

func relationshipReferenceEchoMissing(route apiRoute, call sightCall) (sightCall, bool) {
	if _, echoes := relationshipReferenceEchoAddress(route, call, sightHidden); !echoes {
		return sightCall{}, false
	}
	absent := "dispatch://" + relationshipAbsentProject + "/artifact/no-such-document-md"
	return sightCall{target: route.Pattern + "?" + url.Values{"from": {absent}}.Encode(), sent: []string{absent}}, true
}

func relationshipReferenceEchoScan(route apiRoute, call, missingCall sightCall, response, missing *httptest.ResponseRecorder) (string, error) {
	const refusal = `{"code":"NOT_FOUND","error":"no document at %s"}`
	for _, side := range []struct {
		project string
		call    sightCall
		answer  *httptest.ResponseRecorder
	}{{sightHidden, call, response}, {relationshipAbsentProject, missingCall, missing}} {
		address, echoes := relationshipReferenceEchoAddress(route, side.call, side.project)
		if !echoes {
			return "", fmt.Errorf("%s names no whole document of %s", side.call.target, side.project)
		}
		if want := fmt.Sprintf(refusal, address) + "\n"; side.answer.Code != http.StatusNotFound || side.answer.Body.String() != want {
			return "", fmt.Errorf("%s answered %d %q, want 404 %q", side.call.target, side.answer.Code, side.answer.Body.String(), want)
		}
	}
	if hidden, absent := response.Result().Header, missing.Result().Header; !sightSameHeaders(hidden, call, absent, missingCall) {
		return "", fmt.Errorf("%s answers headers %v, and a document nobody holds %v", call.target, hidden, absent)
	}
	return fmt.Sprintf(refusal, "<the requested document>"), nil
}

func TestRelationshipReferenceEchoScanKeepsUnexpectedReferencesVisible(t *testing.T) {
	t.Parallel()
	const from = "dispatch://" + sightHidden + "/artifact/notes-md"
	const exact = `{"code":"NOT_FOUND","error":"no document at ` + sightHidden + `/notes-md"}` + "\n"
	for _, pattern := range []string{"/api/v1/references", "/api/v2/references"} {
		route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: pattern}}
		call := sightCall{target: pattern + "?" + url.Values{"from": {from}}.Encode(), sent: []string{from}}
		missingCall, echoes := relationshipReferenceEchoMissing(route, call)
		if !echoes {
			t.Fatalf("%s is not taken as the outgoing document request", call.target)
		}
		answer := func(status int, body string) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			recorder.Header().Set("Content-Type", "application/json")
			recorder.WriteHeader(status)
			_, _ = recorder.WriteString(body)
			return recorder
		}
		absent := strings.ReplaceAll(exact, sightHidden+"/notes-md", relationshipAbsentProject+"/no-such-document-md")
		scanned, err := relationshipReferenceEchoScan(route, call, missingCall, answer(http.StatusNotFound, exact), answer(http.StatusNotFound, absent))
		if err != nil || len(leakedFields(scanned, []string{sightHidden}, call)) != 0 {
			t.Errorf("%s: the exact refusal scanned as %s, %v", pattern, scanned, err)
		}
		if fields := leakedFields(exact, []string{sightHidden}, call); !slices.Equal(fields, []string{"error"}) {
			t.Errorf("%s: the shared scan names %v of the unvalidated refusal, want its error", pattern, fields)
		}
		for name, refused := range map[string]*httptest.ResponseRecorder{
			"a success":         answer(http.StatusOK, exact),
			"another status":    answer(http.StatusForbidden, exact),
			"another code":      answer(http.StatusNotFound, strings.Replace(exact, "NOT_FOUND", "ARTIFACT_NOT_FOUND", 1)),
			"another member":    answer(http.StatusNotFound, strings.Replace(exact, `}`, `,"copy":"`+sightHidden+`"}`, 1)),
			"a repeated member": answer(http.StatusNotFound, strings.Replace(exact, `}`, `,"code":"NOT_FOUND"}`, 1)),
			"appended words":    answer(http.StatusNotFound, strings.Replace(exact, `"}`, ` (Hidden notes)"}`, 1)),
			"another address":   answer(http.StatusNotFound, strings.Replace(exact, "notes-md", "plan-md", 1)),
			"trailing bytes":    answer(http.StatusNotFound, exact+sightHidden),
		} {
			if scanned, err := relationshipReferenceEchoScan(route, call, missingCall, refused, answer(http.StatusNotFound, absent)); err == nil {
				t.Errorf("%s: %s was accepted as the request's own address: %s", pattern, name, scanned)
			}
		}
		held := httptest.NewRecorder()
		held.Header().Set("Content-Type", "application/json")
		held.Header().Set("X-Document", "held")
		held.WriteHeader(http.StatusNotFound)
		_, _ = held.WriteString(exact)
		if _, err := relationshipReferenceEchoScan(route, call, missingCall, held, answer(http.StatusNotFound, absent)); err == nil {
			t.Errorf("%s: a header only the hidden document's refusal carries was accepted", pattern)
		}
		if _, err := relationshipReferenceEchoScan(route, call, missingCall, answer(http.StatusNotFound, exact), answer(http.StatusNotFound, exact)); err == nil {
			t.Errorf("%s: an absent document's refusal naming the hidden address was accepted", pattern)
		}
		for _, query := range []url.Values{
			{"to": {from}}, {"from": {from}, "kind": {"mentions"}}, {"from": {from, from}}, {"from": {from + "#b-b1"}},
			{"from": {from + "@v1"}}, {"from": {"dispatch://" + sightHidden + "-1/spec"}}, {"from": {"dispatch://" + sightSeen + "/artifact/notes-md"}},
		} {
			if _, echoes := relationshipReferenceEchoMissing(route, sightCall{target: pattern + "?" + query.Encode()}); echoes {
				t.Errorf("%s?%s left the shared scan", pattern, query.Encode())
			}
		}
	}
	other := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/reference-targets"}}
	if _, echoes := relationshipReferenceEchoMissing(other, sightCall{target: other.Pattern + "?" + url.Values{"from": {from}}.Encode()}); echoes {
		t.Error("another route left the shared scan")
	}
}
