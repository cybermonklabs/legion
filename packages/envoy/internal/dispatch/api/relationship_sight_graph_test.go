package api

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
	for _, place := range []struct {
		of     projectFixture
		values map[string]string
	}{{f.hidden, f.walkValues}, {f.seen, f.seenValues}} {
		relationshipSightGraphValues(t, f, place.of, place.values)
	}
}

func relationshipSightGraphValues(t *testing.T, f *sightFixture, of projectFixture, values map[string]string) {
	t.Helper()
	var spec, document string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, of.issue).Scan(&spec); err != nil {
		t.Fatalf("read %s's primary document for graph sight: %v", of.key, err)
	}
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, of.document).Scan(&document); err != nil {
		t.Fatalf("read %s's project document reference for graph sight: %v", of.key, err)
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
			query = url.Values{"from": {"dispatch://" + document}}
		case "/reference-targets":
			query = url.Values{"ref": {"dispatch://" + of.issue, on, "dispatch://" + of.issue + "/comment/" + of.comment}}
		case "/block-links":
			query = url.Values{"from": {"dispatch://" + document}, "to": {on}}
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
		case "/priorities/{id}/history", "/priorities/{id}/acts":
			values[name+" {id}"] = relationshipSightPriority
		}
		if query != nil {
			values[name+" ?"] = query.Encode()
		}
	}
}
