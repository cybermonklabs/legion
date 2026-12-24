package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = moduleRoutes("dispatch-projects",
	"DELETE /api/v1/projects/{key}/access/persons/{email}",
	"DELETE /api/v2/projects/{key}/access/persons/{email}",
	"GET /api/v1/access/person",
	"GET /api/v1/members",
	"GET /api/v1/projects/{key}/access",
	"GET /api/v1/projects/{key}/controller",
	"GET /api/v1/projects/{key}/membership",
	"GET /api/v1/projects/{key}/privacy-state",
	"GET /api/v2/access/person",
	"GET /api/v2/access/projects/{key}/repositories",
	"GET /api/v2/members",
	"GET /api/v2/projects",
	"GET /api/v2/projects/{key}/access",
	"GET /api/v2/projects/{key}/controller",
	"GET /api/v2/projects/{key}/exclusion-roster",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/v2/projects/{key}/privacy-state",
	"PATCH /api/v2/projects/{key}",
	"POST /api/v2/projects",
	"PUT /api/v1/members/{email}",
	"PUT /api/v1/projects/{key}/access",
	"PUT /api/v1/projects/{key}/access/persons/{email}",
	"PUT /api/v1/projects/{key}/controller",
	"PUT /api/v1/projects/{key}/privacy-state/acks/{store}",
	"PUT /api/v2/members/{email}",
	"PUT /api/v2/projects/{key}/access",
	"PUT /api/v2/projects/{key}/access/persons/{email}",
	"PUT /api/v2/projects/{key}/controller",
	"PUT /api/v2/projects/{key}/privacy-state/acks/{store}",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/projects/{key}/controller": {
		target:    "/api/v1/projects/$project/controller",
		statement: projectControllerReadStatement,
	},
	"GET /api/v2/projects/{key}/controller": {
		target:    "/api/v2/projects/$project/controller",
		statement: projectControllerReadStatement,
	},
	"GET /api/v2/projects": {target: "/api/v2/projects?include=default_assignee", statement: statementOf(`\bfrom\s+projects\b`)},
	"GET /api/v2/access/projects/{key}/repositories": {
		target:     "/api/v2/access/projects/$project/repositories",
		fromMemory: "it refuses 403 PROJECT_REPOSITORY_READER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/exclusion-roster": {
		target:     "/api/v2/projects/$project/exclusion-roster",
		fromMemory: "the drive's credential acts for a person, not for the configured read-only service, so the route refuses 403 without reading",
		status:     http.StatusForbidden,
	},
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/projects/{key}/exclusion-roster":    "a configured read-only broker service, which the probe's person is not",
	"GET /api/v1/members":                            "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v2/members":                            "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v1/access/person":                      "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/access/person":                      "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/membership":          "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/projects/{key}/membership":          "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/privacy-state":       "a listed privacy store, which the probe's person is not",
	"GET /api/v2/projects/{key}/privacy-state":       "a listed privacy store, which the probe's person is not",
	"GET /api/v2/access/projects/{key}/repositories": "a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names, which the probe's person is not",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/projects": {
		{Name: "a key that is no project key", Change: refusalBody("key", "lower"), Code: apicode.InvalidProject},
	},
})

var _ = AddSightBlindExempt(map[string]string{
	"GET /api/v2/access/projects/{key}/repositories": "a listed reader's alone: every person, the control viewer among them, is refused " +
		"403 PROJECT_REPOSITORY_READER_REQUIRED before anything is read",
	"GET /api/v1/members": "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED " +
		"before anything is read, and a member is a person, no project's row",
	"GET /api/v2/members": "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED " +
		"before anything is read, and a member is a person, no project's row",
	"GET /api/v1/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: " +
		"every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: " +
		"every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v1/projects/{key}/membership": "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every " +
		"person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; " +
		"TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/membership": "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every " +
		"person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; " +
		"TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v1/projects/{key}/privacy-state": "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/projects/{key}/privacy-state": "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
})

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/projects/{key}/access": {
		target:    "/api/v1/projects/$project/access",
		statement: statementOf(`\bfrom\s+project_access\s+listed\b`),
	},
	"GET /api/v2/projects/{key}/access": {
		target:    "/api/v2/projects/$project/access",
		statement: statementOf(`\bfrom\s+project_access\s+listed\b`),
	},
	"GET /api/v1/projects/{key}/privacy-state": {
		target:     "/api/v1/projects/$project/privacy-state",
		fromMemory: "the drive's caller is not a listed privacy store, so it cannot read the privacy preparation",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/privacy-state": {
		target:     "/api/v2/projects/$project/privacy-state",
		fromMemory: "the drive's caller is not a listed privacy store, so it cannot read the privacy preparation",
		status:     http.StatusForbidden,
	},
	"GET /api/v1/members": {
		target:     "/api/v1/members",
		fromMemory: "it refuses 403 ADMIN_REQUIRED a person DISPATCH_ADMINS does not name, as the drive names none, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/members": {
		target:     "/api/v2/members",
		fromMemory: "it refuses 403 ADMIN_REQUIRED a person DISPATCH_ADMINS does not name, as the drive names none, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v1/access/person": {
		target:     "/api/v1/access/person?person=$person",
		fromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/access/person": {
		target:     "/api/v2/access/person?person=$person",
		fromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v1/projects/{key}/membership": {
		target:     "/api/v1/projects/$project/membership?person=$person",
		fromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/membership": {
		target:     "/api/v2/projects/$project/membership?person=$person",
		fromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		status:     http.StatusForbidden,
	},
})

var _ = AddTourSteps("access", accessTourSteps)

func accessTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(path map[string]string, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			values := map[string]string{"key": tour.project(t)}
			for name, value := range path {
				values[name] = value
			}
			return tourRequest{Path: values, Body: body, As: alice}
		}
	}
	const listed = "listed@example.com"
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, map[string]any{"visibility": model.ProjectPublic}), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/members", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				seedMember(t, tour.database, tour.served.deps, "member@example.com", "full", "")
				return tourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: alice}
			},
			Missing: []tourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/access/person", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"person": {listed}}, As: tourBearer(tour.serviceTokens.mintAs(t, tourAccessAccount))}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/membership", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)}, Query: url.Values{"person": {listed}},
					As: tourBearer(tour.serviceTokens.mintAs(t, tourAccessAccount)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					As:   tourBearer(tour.serviceTokens.mintAs(t, privacyTestStoreSubject)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key := tour.project(t)
				seedPrivacyPreparation(t, accessFixture{database: tour.database}, key, "preparing", 1)
				return tourRequest{
					Path: map[string]string{"key": key, "store": "archive"},
					Body: map[string]any{"revision": 1, "held": "held"},
					As:   tourBearer(tour.serviceTokens.mintAs(t, privacyTestStoreSubject)),
				}
			},
			Missing: []tourMissing{
				{Param: "key", Value: "NOPE", Code: apicode.PrivacyRevisionStale},
				{Param: "store", Value: "unlisted", Code: apicode.PrivacyStoreRequired},
			},
		},
	}
}

var _ = AddTourSteps("misc-projects", miscProjectsTourSteps)

func miscProjectsTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/access/projects/{key}/repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					As:   tourBearer(tour.serviceTokens.mintAs(t, projectRepositoryReader)),
				}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				createTestProject(t, tour.handler, tourExclusionProject)
				caller := newBrokerCaller(t)
				token := "a-tour-roster-token-" + uuid.NewString()
				answer := readOnlyToken(caller.jkt)
				answer.Service, answer.Session = tourExclusionService, tourExclusionService
				tour.brokerTokens.Says(token, answer)
				return tourRequest{Path: map[string]string{"key": tourExclusionProject}, As: tourCaller{Token: token, Broker: caller}}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOROSTER", Code: apicode.ProjectNotFound}},
		},
	}
}

var _ = AddTourSteps("projects", projectsTourSteps)

func projectsTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.project(t)}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.project(t)
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects", Name: "with their default assignees", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.project(t)
				return tourRequest{Query: url.Values{"include": {"default_assignee"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/projects", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"key": fmt.Sprintf("NEW%d", tour.keys.Add(1)), "name": "A project the tour creates"}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Status: http.StatusOK,
			Setup:   onProject(nil, map[string]any{"default_assignee": "alice", "gated_steps": []string{"spec"}}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its gated steps, by the deployment's daemon",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					Body: map[string]any{
						"gated_steps": []string{"decisions", "spec"},
						"actor":       map[string]any{"kind": "session", "id": tourSession},
					},
					As: tourBearer("agent-token"),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its default repository",
			Status:  http.StatusOK,
			Setup:   onProject(nil, map[string]any{"default_repository": "Tour/Default-Repository.git"}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its proven-sessions setting on, by a person",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					Body: map[string]any{"proven_sessions": true},
					As:   alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its proven-sessions setting off, by a person",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key := tour.project(t)
				if on := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/proven-sessions", nil, "alice"); on.Code != http.StatusOK {
					t.Fatalf("turn %s's proven-sessions setting on: %d %s", key, on.Code, on.Body.String())
				}
				return tourRequest{Path: map[string]string{"key": key}, Body: map[string]any{"proven_sessions": false}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/controller", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/controller", Name: "clear by a person", Status: http.StatusOK,
			Setup: onProject(nil, map[string]any{"session": nil}), Missing: projectMissing,
		},
	}
}
