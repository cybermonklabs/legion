package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The routes module dispatch-deploys holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-deploys",
	"DELETE /api/v2/session-groups/{id}",
	"GET /api/v1/covered-repositories",
	"GET /api/v1/delivery/measures",
	"GET /api/v1/delivery/pipeline",
	"GET /api/v1/delivery/timeline",
	"GET /api/v1/settings/delivery",
	"GET /api/v2/covered-repositories",
	"GET /api/v2/delivery/measures",
	"GET /api/v2/delivery/pipeline",
	"GET /api/v2/delivery/timeline",
	"GET /api/v2/deploy-runs/{id}",
	"GET /api/v2/deploys",
	"GET /api/v2/merge-bot/groups",
	"GET /api/v2/merge-bot/journal",
	"GET /api/v2/merge-bot/shadow",
	"GET /api/v2/merge-bot/staging",
	"GET /api/v2/merge-bot/tree-checks",
	"GET /api/v2/merge-window/decisions",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge",
	"GET /api/v2/settings/delivery",
	"PATCH /api/v2/session-groups/{id}",
	"POST /api/v2/deploys",
	"POST /api/v2/session-groups",
	"PUT /api/v1/settings/delivery",
	"PUT /api/v2/settings/delivery",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/settings/delivery": {target: "/api/v1/settings/delivery", statement: statementOf(`\bfrom\s+delivery_settings\b`)},
	// The merge bot's reads of a repository's day: its groups, and the shadow read, which reads the
	// bot's records and then GitHub's runs, which the drive's GitHub, with the App installed on no
	// repository, answers with no token: 502 GITHUB_UNREADABLE.
	"GET /api/v2/merge-bot/groups": {target: "/api/v2/merge-bot/groups?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_groups\b`)},
	"GET /api/v2/merge-bot/shadow": {target: "/api/v2/merge-bot/shadow?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_groups\b`), status: http.StatusBadGateway},
	"GET /api/v2/merge-bot/staging": {target: "/api/v2/merge-bot/staging?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_stagings\b`)},
	"GET /api/v2/merge-bot/journal": {target: "/api/v2/merge-bot/journal?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_merges\b`)},
	"GET /api/v2/merge-bot/tree-checks": {target: "/api/v2/merge-bot/tree-checks?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_tree_checks\b`)},
	"GET /api/v2/merge-window/decisions": {target: "/api/v2/merge-window/decisions?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_window_events\b`)},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": {
		target:     "/api/v2/repositories/acme/widgets/forward-merge?base=main&from=1111111111111111111111111111111111111111&to=2222222222222222222222222222222222222222",
		fromMemory: "the drive rig has no conflict worker configured, so the read answers read=false without touching Postgres",
	},
	// One row serves the covered repositories at both versions. It answers two callers alone
	// (provesServiceAlone): a verified service-account token, and the broker token of an account
	// entry that names no person and no project. Every credential of both pairs acts for P, so
	// each is refused before the handler reads anything.
	"GET /api/v1/covered-repositories": {
		target:     "/api/v1/covered-repositories",
		fromMemory: "it refuses 403 SERVICE_CALLER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/covered-repositories": {
		target:     "/api/v2/covered-repositories",
		fromMemory: "it refuses 403 SERVICE_CALLER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		status:     http.StatusForbidden,
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/deploys":           {from: "GET /api/v1/deploys"},
	"GET /api/v2/settings/delivery": {from: "GET /api/v1/settings/delivery"},
	"GET /api/v2/deploy-runs/{id}":  {from: "GET /api/v1/delivery/runs/{id}", target: "/api/v2/deploy-runs/$pipelineRun"},
})

var _ = AddGetWriteDrives(map[string]rowDrive{
	"GET /api/v1/delivery/timeline": {
		target:    "/api/v1/delivery/timeline?from=$timelineFrom&to=$timelineTo",
		statement: statementOf(`\binsert\s+into\s+delivery_run_warnings\b`),
		stored:    "select count(*) from delivery_run_warnings where run_id = $timelineRun",
	},
	"GET /api/v1/delivery/measures": {
		target:    "/api/v1/delivery/measures?from=$measuresFrom&to=$measuresTo",
		statement: statementOf(`\binsert\s+into\s+delivery_run_warnings\b`),
		stored:    "select count(*) from delivery_run_warnings where run_id = $measuresRun",
		sendAfter: []string{"GET /api/v1/delivery/timeline"},
	},
	"GET /api/v1/delivery/pipeline": {
		target:    "/api/v1/delivery/pipeline?at=$pipelineAt",
		statement: statementOf(`\binsert\s+into\s+delivery_run_warnings\b`),
		stored:    "select count(*) from delivery_run_warnings where run_id = $pipelineRun",
		sendAfter: []string{"GET /api/v1/delivery/timeline", "GET /api/v1/delivery/measures"},
	},
})

var _ = AddGetWriteDriveCopies(map[string]driveCopy{
	"GET /api/v2/delivery/timeline": {from: "GET /api/v1/delivery/timeline"},
	"GET /api/v2/delivery/measures": {from: "GET /api/v1/delivery/measures"},
	"GET /api/v2/delivery/pipeline": {from: "GET /api/v1/delivery/pipeline"},
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	"PUT /api/v1/settings/delivery",
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v1/delivery/timeline":    "delivery settings",
	"GET /api/v1/delivery/measures":    "delivery settings",
	"GET /api/v1/delivery/pipeline":    "delivery settings",
	"GET /api/v1/covered-repositories": "a verified service-account token, or the broker token of an account entry that names no person and no project, which the probe's person is not",
	"GET /api/v2/delivery/timeline":    "delivery settings",
	"GET /api/v2/delivery/measures":    "delivery settings",
	"GET /api/v2/delivery/pipeline":    "delivery settings",
	"GET /api/v2/deploy-runs/{id}":     "a run of the deploy repository",
	"GET /api/v2/merge-bot/groups":     "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the recorded-group read",
	"GET /api/v2/merge-bot/shadow":     "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the records or GitHub reads",
	"GET /api/v2/covered-repositories": "a verified service-account token, or the broker token of an account entry that names no person and no project, which the probe's person is not",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/deploy-runs/{id}": {
		{Name: "an id that is not a positive integer", Change: refusalPath("id", "0"), Code: apicode.RunIDInput},
		{Name: "no delivery settings", Change: withoutDeliverySettings, Code: apicode.DeliveryNotConfigured},
	},
	"GET /api/v2/merge-bot/groups": {
		{Name: "a day that is no date", Change: refusalQueryReplaced("day", "2026-13-07"), Code: apicode.InvalidQuery},
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "cybermonklabs"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a from commit that is no full SHA", Change: refusalQueryReplaced("from", "not-a-sha"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/session-groups": {
		{Name: "a blank name", Change: refusalBody("name", "  "), Code: apicode.SessionGroupInput},
	},
	"DELETE /api/v2/session-groups/{id}": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SessionGroupNotFound},
	},
	"PATCH /api/v2/session-groups/{id}": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SessionGroupNotFound},
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/covered-repositories", class: noVersion, handler: "(*server).listCoveredRepositories"},
	{route: "GET /api/v1/delivery/measures", class: noVersion, handler: "(*server).getDeliveryMeasures"},
	{route: "GET /api/v1/delivery/pipeline", class: noVersion, handler: "(*server).getDeliveryPipeline"},
	{route: "GET /api/v1/delivery/timeline", class: noVersion, handler: "(*server).getDeliveryTimeline"},
	{route: "GET /api/v1/settings/delivery", class: noVersion, handler: "(*server).getDeliverySettings"},
	{route: "GET /api/v2/covered-repositories", class: noVersion, handler: "(*server).listCoveredRepositories"},
	{route: "GET /api/v2/delivery/measures", class: noVersion, handler: "(*server).getDeliveryMeasures"},
	{route: "GET /api/v2/delivery/pipeline", class: noVersion, handler: "(*server).getDeliveryPipeline"},
	{route: "GET /api/v2/delivery/timeline", class: noVersion, handler: "(*server).getDeliveryTimeline"},
	{route: "GET /api/v2/deploy-runs/{id}", class: noVersion, handler: "(*server).getDeliveryRun"},
	{route: "GET /api/v2/deploys", class: noVersion, handler: "(*server).listDeploysV2"},
	{route: "GET /api/v2/merge-bot/groups", class: noVersion, handler: "(*server).getMergeBotGroups"},
	{route: "GET /api/v2/merge-bot/journal", class: noVersion, handler: "(*server).getMergeBotJournal"},
	{route: "GET /api/v2/merge-bot/shadow", class: noVersion, handler: "(*server).getMergeBotShadow"},
	{route: "GET /api/v2/merge-bot/staging", class: noVersion, handler: "(*server).getMergeBotStaging"},
	{route: "GET /api/v2/merge-bot/tree-checks", class: noVersion, handler: "(*server).getMergeBotTreeChecks"},
	{route: "GET /api/v2/merge-window/decisions", class: noVersion, handler: "(*server).getMergeWindowDecisions"},
	// Reads the base branch from GitHub and the pair from the conflict worker; no artifact or version.
	{route: "GET /api/v2/repositories/{owner}/{repo}/forward-merge", class: noVersion, handler: "(*server).getForwardMerges"},
	{route: "GET /api/v2/settings/delivery", class: noVersion, handler: "(*server).getDeliverySettings"},
})

var _ = AddTourSteps("merge-bot", mergeBotTourSteps)

// mergeBotTourSteps covers the day reads and the shadow route's repository boundary.
// The configured shadow read reaches the tour's unavailable GitHub and answers 502. A repository
// outside the configured window answers 404 without a GitHub read.
func mergeBotTourSteps() []tourStep {
	day := func(*testing.T, *routeTour) tourRequest {
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
	}
	shadow := func(t *testing.T, tour *routeTour) tourRequest {
		previous := tour.served.deps.MergeWindowRepos
		tour.served.deps.MergeWindowRepos = []string{"cybermonklabs/legion"}
		testcleanup.Add(t, func() { tour.served.deps.MergeWindowRepos = previous })
		return day(t, tour)
	}
	unserved := func(t *testing.T, tour *routeTour) tourRequest {
		request := shadow(t, tour)
		request.Query.Set("repo", "another/repo")
		return request
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}

var _ = AddTourSteps("merge-window", mergeWindowTourSteps)

// mergeWindowTourSteps reads the decision journal of a day holding one decided event, so the
// tour's contract holds an event's members to the committed document.
func mergeWindowTourSteps() []tourStep {
	day := func(t *testing.T, tour *routeTour) tourRequest {
		seedExec(t, tour.database, "a decided merge window event", `insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
			values ('cybermonklabs/legion', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z',
				'held', true, '[{"number": 3, "head": "h3"}]', 'MERGEABLE')
			on conflict do nothing`)
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/merge-window/decisions", Status: http.StatusOK, Setup: day},
	}
}

var _ = AddTourSteps("misc-deploys", miscDeploysTourSteps)

// miscDeploysTourSteps are the route tour's steps of the deploys, the session groups, a deploy
// run and the covered repositories.
func miscDeploysTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	groupMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.SessionGroupNotFound}}
	onGroup := func(body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.sessionGroup(t)}, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			// A program of its own for each send, so each send records a deploy rather than naming
			// another send's build again. GitHub answers no installation of the repository, so the
			// commit is not proven absent and the deploy is recorded.
			Method: http.MethodPost, Pattern: "/deploys", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{
					"repo": "acme/widgets", "program": "tour-" + uuid.NewString()[:8], "commit": tourDeployCommit,
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/deploys", Status: http.StatusOK,
			Setup: asAlice(url.Values{"repo": {"acme/widgets"}, "limit": {"5"}}),
		},
		{
			Method: http.MethodPost, Pattern: "/session-groups", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{
					"name": "tour group " + uuid.NewString(), "sessions": []string{"session-tour-" + uuid.NewString()},
				}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/session-groups/{id}", Status: http.StatusNoContent,
			Setup: onGroup(nil), Missing: groupMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/session-groups/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return onGroup(map[string]any{"name": "tour group " + uuid.NewString()})(t, tour)
			},
			Missing: groupMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/deploy-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.deployRun(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: "999999", Code: apicode.DeployRunNotFound}},
		},
		{
			// The broker token of an account entry that names no person and no project, one of the
			// two credentials the route answers, reads a page holding a merged head's repository.
			Method: http.MethodGet, Pattern: "/covered-repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				seedExec(t, tour.database, "a merged head of the tour", `
					insert into pull_request_heads (repo, number, head_sha, state)
					values ('acme/toured', 1, '0123456789abcdef0123456789abcdef01234567', 'merged')
					on conflict do nothing
				`)
				caller := newBrokerCaller(t)
				token := "a-tour-token-for-a-service-" + uuid.NewString()
				tour.brokerTokens.Says(token, personlessAccountToken(caller.jkt))
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: tourCaller{Token: token, Broker: caller}}
			},
		},
	}
}

var _ = AddTourSteps("projects-deploys", projectsDeploysTourSteps)

// projectsDeploysTourSteps is the route tour's step of a repository's forward merge.
func projectsDeploysTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			// The tour's server runs no conflict worker, so a valid request answers 200 read=false,
			// and an unknown repository keeps that answer rather than 404 (ruling A).
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/forward-merge", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"owner": "tour", "repo": "widgets"},
					Query: url.Values{
						"base": {"main"},
						"from": {"1111111111111111111111111111111111111111"},
						"to":   {"2222222222222222222222222222222222222222"},
					},
					As: alice,
				}
			},
		},
	}
}
