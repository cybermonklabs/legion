//go:build testhooks

package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type createProofFixture struct {
	Route           string
	Variant         string
	Setup           func(*testing.T, *routeTour) (*routeTour, tourRequest)
	SetupExternal   func(*testing.T, *routeTour) (*routeTour, tourRequest, func(*testing.T) []createProofRow)
	ExternalPrimary []string
	EventAbsence    string
	ExpectEvents    func(*testing.T, *routeTour, tourRequest) createProofEventBuilder
	Change          func(*testing.T, tourRequest) tourRequest
	Status          int
	Primary         []string
	ReplayMoves     []string
	AckRowFields    []string
	Source          string
	NaturalIdentity string
	Acknowledgement func(*testing.T, *httptest.ResponseRecorder)
	Before          func(*testing.T, *routeTour, tourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent)
	Replay          func(*testing.T, *store.Store, *httptest.ResponseRecorder, *httptest.ResponseRecorder)
}

var createProofTourTables = map[string][]string{
	"POST /agents/{session_id}/artifacts":                     {"artifacts", "artifact_versions"},
	"POST /agents/{session_id}/messages":                      {"messages"},
	"POST /artifacts/{id}/approval-requests":                  {"asks"},
	"POST /artifacts/{id}/asks":                               {"asks"},
	"POST /artifacts/{id}/comments":                           {"comments"},
	"POST /artifacts/{id}/edits":                              {"artifact_versions"},
	"POST /artifacts/{id}/plan-reviews":                       {"artifact_reviews"},
	"POST /artifacts/{id}/rebuilds":                           {"doc_updates"},
	"POST /artifacts/{id}/reviews":                            {"artifact_reviews"},
	"POST /artifacts/{id}/versions":                           {"artifact_versions"},
	"POST /issues/{key}/artifacts":                            {"artifacts", "artifact_versions"},
	"POST /projects/{key}/artifacts":                          {"artifacts", "artifact_versions"},
	"POST /issues":                                            {"issues"},
	"POST /issues/{key}/asks":                                 {"asks"},
	"POST /issues/{key}/comments":                             {"comments"},
	"POST /issues/{key}/messages":                             {"messages"},
	"POST /comments/{id}/replies":                             {"comments"},
	"POST /messages/{id}/replies":                             {"messages"},
	"POST /comments/{id}/deliveries":                          {"comment_deliveries"},
	"POST /messages/{id}/deliveries":                          {"message_deliveries"},
	"POST /broadcasts":                                        {"broadcasts", "messages"},
	"POST /issues/{key}/handoffs":                             {"handoffs"},
	"POST /issues/{key}/parent-approvals":                     {"artifact_reviews"},
	"POST /projects/{key}/legion-outages":                     {"issues", "comments", "core_outage_items", "core_outage_effects"},
	"POST /issues/{key}/lenses":                               {"graph_nodes"},
	"POST /issues/{key}/results":                              {"check_results"},
	"POST /issues/{key}/result-carries":                       {"check_results"},
	"POST /me/agent-tokens":                                   {"agent_tokens"},
	"POST /priorities":                                        {"priority_nodes"},
	"POST /projects":                                          {"projects"},
	"POST /deploys":                                           {"deploys"},
	"POST /going-requests":                                    {"going_requests"},
	"POST /going-runs":                                        {"going_runs"},
	"POST /definitions":                                       {"definitions"},
	"POST /asks/{id}/rewrites":                                {"ask_rewrites"},
	"POST /asks/{id}/instructed-rewrites":                     {"ask_rewrites"},
	"POST /me/push-subscriptions":                             {"push_subscriptions"},
	"POST /search-records/{id}/opened-hits":                   {"search_opened_hits"},
	"PUT /projects/{key}/architecture-sources/{owner}/{repo}": {"architecture_sources"},
	"PUT /issues/{key}/plans/{id}":                            {"workflow_nodes"},
	"PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}":                                      {"workflow_nodes"},
	"PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}": {"workflow_nodes"},
	"PUT /results/{id}/supersession":                  {"check_result_supersessions"},
	"DELETE /issues/{key}/subscribers/{session_id}":   {"events"},
	"DELETE /artifacts/{id}/subscribers/{session_id}": {"events"},
}

var createProofNonCreatingSteps = map[string]string{
	"POST /artifacts/{id}/approval-requests: a hand-back": "requestApproval edits the open approval ask in place, so the step stores no second ask",
}

var createProofNaturalIdentity = map[string]string{
	"POST /agents/{session_id}/artifacts":                                   "owner and slug identify the artifact; another upload can add a version",
	"POST /issues/{key}/artifacts":                                          "owner and slug identify the artifact; another upload can add a version",
	"POST /projects/{key}/artifacts":                                        "owner and slug identify the artifact; another upload can add a version",
	"POST /artifacts/{id}/approval-requests":                                "one open approval ask is renewed rather than duplicated",
	"POST /artifacts/{id}/rebuilds":                                         "a repaired document loads and cannot be rebuilt again",
	"POST /issues/{key}/parent-approvals":                                   "the standing review of the same version is returned",
	"POST /projects/{key}/legion-outages":                                   "project/item/effect is naturally unique independently of a request key",
	"POST /priorities":                                                      "the supplied or title-derived priority id is unique",
	"POST /projects":                                                        "the project key is unique",
	"POST /deploys":                                                         "RepeatedDeploy returns the equivalent current deployment",
	"POST /asks/{id}/rewrites":                                              "one ask_rewrites row per ask; another run replaces it",
	"POST /asks/{id}/instructed-rewrites":                                   "one ask_rewrites row per ask; another run replaces it",
	"POST /me/push-subscriptions":                                           "endpoint is the registration primary key",
	"PUT /projects/{key}/architecture-sources/{owner}/{repo}":               "project and repository identify the upserted source",
	"PUT /results/{id}/supersession":                                        "the later result identifies its one supersession",
	"PUT /issues/{key}/plans/{id}":                                          "caller plan id identifies one workflow node",
	"PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}": "current and per-run attestation ids derive from their complete identities",
	"PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}": "attestation identity also includes the pull request",
}

func createProofTourName(route apiRoute) string {
	method, pattern := route.Method, strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	if route.Version == apiV1 && route.Successor.Pattern != "" {
		method, pattern = route.Successor.Method, route.Successor.Pattern
	}
	return method + " " + pattern
}

func createProofFixtures(routes []apiRoute) []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range routes {
		if !keyedMethod(route) {
			continue
		}
		name := createProofTourName(route)
		if route.Pattern == "/api/v1/artifacts/{id}/versions/{number}/reviews" ||
			strings.Contains(route.Pattern, "/artifacts/{slug}/") {
			continue
		}
		primary, creates := createProofTourTables[name]
		if !creates {
			continue
		}
		for _, step := range tourSteps() {
			if step.Method+" "+step.Pattern != name || step.Status < 200 || step.Status >= 300 ||
				createProofNonCreatingSteps[name+": "+step.Name] != "" {
				continue
			}
			fixture := createProofFixture{
				Route: route.Method + " " + route.Pattern, Variant: step.Name, Status: step.Status,
				Primary: slices.Clone(primary), ReplayMoves: slices.Clone(step.ReplayMoves),
				Source:          "routes_v2_tour*_test.go: tourSteps/tourStep.setup (" + step.name() + ")",
				NaturalIdentity: createProofNaturalIdentity[name],
				AckRowFields:    createProofAckFields(name),
			}
			switch name {
			case "POST /agents/{session_id}/messages", "POST /issues/{key}/messages":
				fixture.ReplayMoves = append(fixture.ReplayMoves, "deliveries.*.session_id", "deliveries.*.envelope_id", "deliveries.*.state")
				fixture.Source += "; messages.go: recoveredMessage/replayAgentMessage/replayIssueMessage; relay_message_intent.go: messageRelay.settleRow"
				fixture.Replay = createProofMessageReplay
			case "POST /me/push-subscriptions":
				fixture.Source += "; push_subscriptions_test.go: pushTestBody; push/pushstore/subscriptions.go: Put (endpoint upsert)"
			case "POST /broadcasts":
				fixture.Replay = createProofBroadcastReplay
			case "POST /artifacts/{id}/approval-requests":
				fixture.Acknowledgement = createProofFreshApprovalAck
			case "POST /projects/{key}/legion-outages":
				fixture.Change = createProofChangedOutage
			case "POST /issues/{key}/handoffs":
				fixture.Change = func(t *testing.T, request tourRequest) tourRequest {
					t.Helper()
					body := maps.Clone(request.Body.(map[string]any))
					body["body"] = `{"plan":"another valid keyed handoff"}`
					request.Body = body
					return request
				}
			}
			if fixture.Variant == "" {
				fixture.Variant = "create"
			}
			fixture.Setup = func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				tour, request := step.setup(t, tour)
				if route.Pattern == "/api/v1/issues/{key}/handoffs/{phase}" {
					request.Path["phase"] = "plan"
				}
				if name == "POST /issues" && step.Name == "an import of a reference already imported" {
					project, repo := tour.repository(t)
					request.Body = map[string]any{"project": project, "external": repo + "#7", "title": "A newly imported keyed issue"}
				}
				if name == "POST /me/push-subscriptions" {
					request.Body = pushTestBody(pushTestEndpoint+"/"+uuid.NewString(), "Phone")
				}
				return tour, request
			}
			if name == "POST /issues" && step.Name == "an import of a reference already imported" {
				fixture.Variant, fixture.Status = "first-external-import", http.StatusCreated
				fixture.NaturalIdentity = "an external reference resolves to its imported issue on an unkeyed repeat"
			}
			fixtures = append(fixtures, fixture)
		}
	}
	fixtures = append(fixtures, nativeCreateProofFixtures()...)
	fixtures = append(fixtures, workflowCreateProofFixtures()...)
	fixtures = append(fixtures, runReportCreateProofFixtures()...)
	fixtures = append(fixtures, taskCreateProofFixtures()...)
	fixtures = append(fixtures, additionalCreateProofFixtures(routes)...)
	fixtures = append(fixtures, correctionCreateProofFixtures()...)
	fixtures = append(fixtures, importCreateProofFixtures()...)
	fixtures = append(fixtures, statusCreateProofFixtures()...)
	fixtures = append(fixtures, brokerCreateProofFixtures(routes)...)
	for index := range fixtures {
		fixture := &fixtures[index]
		if len(fixture.AckRowFields) == 0 {
			fixture.AckRowFields = createProofAckFields(fixture.Route)
		}
		createProofEventContract(fixture)
	}
	slices.SortFunc(fixtures, func(a, b createProofFixture) int {
		return strings.Compare(a.Route+"/"+a.Variant, b.Route+"/"+b.Variant)
	})
	return fixtures
}

func additionalCreateProofFixtures(routes []apiRoute) []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		switch name {
		case "POST /api/v1/issues/{key}/artifacts/{slug}/edits", "POST /api/v1/projects/{key}/artifacts/{slug}/edits",
			"POST /api/v1/issues/{key}/artifacts/{slug}/versions", "POST /api/v1/projects/{key}/artifacts/{slug}/versions":
			call := postCalls[name]
			primary, status := []string{"artifact_versions"}, http.StatusCreated
			if strings.HasSuffix(route.Pattern, "/edits") {
				status = http.StatusOK
				primary = append(primary, "asks")
			}
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "legacy-slug-create", Status: status,
				Primary: primary, Source: "every_create_stores_its_node_test.go: postCalls, askBlockEdit; routes_v2_tour_documents_test.go: issueDocument",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					if !call.succeeds || call.body == nil {
						t.Fatalf("%s has no successful postCalls fixture", name)
					}
					issue := tour.issue(t)
					key, slug := issue.Key, "spec"
					if strings.Contains(route.Pattern, "/projects/") {
						key = tour.project(t)
						document := createProjectDocument(t, tour.handler, key, "Keyed slug.md", "# Notes\n\nA keyed slug fixture.\n")
						awaitSettled(t, tour.database, document.ID)
						slug = document.Slug
					}
					return tour, tourRequest{Path: map[string]string{"key": key, "slug": slug}, Body: call.body, As: tourPerson("alice")}
				},
			})
		case "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "review-exact-version", Status: http.StatusCreated,
				Primary: []string{"artifact_reviews"}, Source: "documentsTourSteps: guarded review; createArtifactVersionReview/recordArtifactReview",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					issue := tour.issue(t)
					return tour, tourRequest{Path: map[string]string{"id": issue.Document, "number": strconv.Itoa(tour.latestVersion(t, issue.Document))}, Body: map[string]any{"state": "approved"}, As: tourPerson("alice")}
				},
			})
		}
		if name == "POST /api/v1/me/agent-tokens" || name == "POST /api/v2/me/agent-tokens" {
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "read-only-token", Status: http.StatusCreated,
				Primary: []string{"agent_read_tokens"}, Source: "agent_tokens.go: createAgentTokenFrom read-only branch; meTourSteps",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					return tour, tourRequest{Body: map[string]any{"name": "keyed read token " + uuid.NewString(), "scopes": []string{model.ScopeRead}}, As: tourPerson("alice")}
				},
			})
		}
		if name == "POST /api/v1/issues" || name == "POST /api/v2/issues" {
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "issue-with-primary-document", Status: http.StatusCreated,
				Primary: []string{"issues", "artifacts", "artifact_versions"}, Source: "postCalls[POST /api/v1/issues]; routeTour.issue",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					body := maps.Clone(postCalls["POST /api/v1/issues"].body.(map[string]any))
					body["project"], body["title"] = tour.project(t), "Keyed issue "+uuid.NewString()
					return tour, tourRequest{Body: body, As: tourPerson("alice")}
				},
			})
		}
		if name == "POST /api/v1/artifacts/{id}/rebuild" || name == "POST /api/v2/artifacts/{id}/rebuilds" {
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "rebuild-with-replacement-markdown", Status: http.StatusOK,
				Primary:         []string{"doc_updates", "artifact_versions"},
				Source:          "postCalls[POST /api/v1/artifacts/{id}/rebuild]; routeTour.unloadableDocument; docs.RebuildDocument",
				NaturalIdentity: "rebuild replaces corrupt history and creates a new named text version; a second unkeyed rebuild is refused after the document loads",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					return tour, tourRequest{Path: map[string]string{"id": tour.unloadableDocument(t)}, Body: map[string]any{"markdown": "# Rebuilt\n\nA different complete document.\n"}, As: tourPerson("alice")}
				},
			})
		}
	}
	for _, fixture := range fixtures {
		if fixture.Route == "" || fixture.Setup == nil || len(fixture.Primary) == 0 {
			panic(fmt.Sprintf("invalid create fixture: %+v", fixture))
		}
	}
	return fixtures
}

func createProofAckFields(name string) []string {
	switch {
	case strings.Contains(name, "/comments/{id}/deliveries"):
		return []string{"comment_id", "target", "attempt"}
	case strings.Contains(name, "/messages/{id}/deliveries"):
		return []string{"message_id", "attempt"}
	case strings.Contains(name, "/search-records/{id}/opened-hits"):
		return []string{"search_id"}
	case strings.Contains(name, "/architecture-sources/{owner}/{repo}"):
		return []string{"repo"}
	case strings.Contains(name, "/legion-outages"):
		return []string{"dispatch_issue", "key", "id"}
	case strings.Contains(name, "/results/{id}/supersession"):
		return []string{"earlier_result_id"}
	case strings.Contains(name, "/subscribers/{session_id}"):
		return []string{"id"}
	default:
		return nil
	}
}
