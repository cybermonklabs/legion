package api

import (
	"net/http"
	"strings"
)

// Each v2 read has a driven request, even where the main-side v1 drive's SQL assertion
// applies unchanged. New paths and query keys are written explicitly where they differ.
func init() {
	copyRead := func(v2, v1, target string) {
		drive := readRowDrives["GET /api/v1"+v1]
		if target == "" {
			drive.target = strings.Replace(drive.target, "/api/v1", "/api/v2", 1)
		} else {
			drive.target = "/api/v2" + target
		}
		readRowDrives["GET /api/v2"+v2] = drive
	}
	for _, path := range []string{
		"", "/agents", "/agents/states", "/agents/{session_id}/messages", "/artifacts/{id}/blocks/{block_id}",
		"/artifacts/{id}/events", "/artifacts/{id}/reviews", "/artifacts/{id}/subscribers", "/artifacts/{id}/versions/{number}",
		"/block-links", "/broadcasts", "/broadcasts/{id}", "/credential-requests", "/credential-grants", "/deploys", "/machine-logins",
		"/handoffs/{id}", "/issues", "/issues/{key}/collaborators", "/issues/{key}/coverage",
		"/reference-reads",
		"/issues/{key}/decisions", "/issues/{key}/references", "/issues/{key}/steps", "/issues/{key}/subscribers", "/lenses",
		"/me/agent-tokens", "/me/answers", "/me/asks/by-session", "/me/asks/waiting-count", "/me/github-account",
		"/near-copy-checks/{id}", "/priorities", "/projects/{key}/architecture", "/projects/{key}/architecture-sources",
		"/projects/{key}/asks/waiting-count", "/projects/{key}/legion/board", "/projects/{key}/legion/daemon",
		"/projects/{key}/legion/observations", "/projects/{key}/plans", "/reference-targets",
		"/repositories/{owner}/{repo}/snippet", "/search-records", "/settings/delivery", "/settings/new-issue", "/users",
	} {
		copyRead(path, path, "")
	}
	copyRead("/agents/{session_id}/answers", "/agents/{session_id}/answers", "/agents/$session/answers?from=$answersSince")
	copyRead("/artifacts/{id}", "/artifacts/{id}/text", "/artifacts/$notes?include=text,blocks")
	copyRead("/artifacts/{id}/asks", "/artifacts/{id}/asks", "/artifacts/$guide/asks?include=thread&limit=10")
	copyRead("/artifacts/{id}/changes", "/artifacts/{id}/changes", "/artifacts/$notes/changes?version_from=1&version_to=2")
	copyRead("/artifacts/{id}/comments", "/artifacts/{id}/comments", "")
	copyRead("/artifacts/{id}/references", "/artifacts/{id}/references", "/artifacts/$spec/references?direction=out")
	copyRead("/block-schema", "/schema/blocks", "/block-schema")
	copyRead("/ci-reconcile-passes", "/ci-reconcile/passes", "/ci-reconcile-passes")
	copyRead("/comments/{id}", "/comments/{id}", "/comments/$comment?include=blocks")
	copyRead("/comments/{id}/followers", "/comments/{id}/followers", "")
	// The body read sends the blocks read's one statement (itemBlockRowsQueries), which joins
	// comment_block_state.
	copyRead("/comments/{id}/body", "/comments/{id}/blocks", "/comments/$comment/body")
	copyRead("/comments/{id}/corrections", "/comments/{id}/history", "/comments/$correctedComment/corrections")
	copyRead("/dashboard-builds", "/dashboard/builds", "/dashboard-builds")
	copyRead("/deploy-runs/{id}", "/delivery/runs/{id}", "/deploy-runs/$pipelineRun")
	copyRead("/events", "/events/log", "/events?after=0")
	copyRead("/going-actions", strings.TrimPrefix(goingCataloguePath, "/api/v1"), "/going-actions")
	copyRead("/issues/{key}", "/issues/{key}", "/issues/$issue?include=design_gates,reach,legion")
	copyRead("/issues/{key}/asks", "/issues/{key}/asks", "/issues/$issue/asks?include=thread&limit=10")
	copyRead("/issues/{key}/events", "/issues/{key}/events", "")
	copyRead("/issues/{key}/checks", "/issues/{key}/results", "/issues/$issue/checks")
	checks := readRowDrives["GET /api/v2/issues/{key}/checks"]
	for index, member := range checks.volatile {
		if index == 0 {
			checks.volatile = append([]volatileMember(nil), checks.volatile...)
		}
		checks.volatile[index].path = strings.Replace(member.path, "checks.", "items.", 1)
	}
	readRowDrives["GET /api/v2/issues/{key}/checks"] = checks
	copyRead("/issues/{key}/role-holder-set", "/issues/{key}/role-holders", "/issues/$issue/role-holder-set")
	copyRead("/issues/{key}/step-tasks", "/issues/{key}/steps", "/issues/$issue/step-tasks")
	copyRead("/known-sessions", "/agents/known", "/known-sessions?id=$session")
	copyRead("/limit-set", "/limits", "/limit-set")
	copyRead("/me", "/whoami", "/me")
	copyRead("/me/signins", "/signins", "/me/signins")
	copyRead("/me/threads", "/me/replies", "/me/threads?state=inbox")
	copyRead("/messages/{id}", "/messages/{id}", "/messages/$message?include=blocks")
	copyRead("/messages/{id}/corrections", "/messages/{id}/history", "/messages/$correctedMessage/corrections")
	copyRead("/nodes", "/people/{login}/nodes", "/nodes?person=$person")
	copyRead("/priorities/{id}/acts", "/priorities/{id}/history", "/priorities/$priority/acts")
	copyRead("/search-coverage", "/search/coverage", "/search-coverage")
	copyRead("/projects/{key}/issues", "/issues", "/projects/$project/issues")
	copyRead("/projects/{key}/near-copy-checks", "/near-copy-checks", "/projects/$project/near-copy-checks")
	copyRead("/references", "/references", "/references?to=$issueRef&after=0")
	copyRead("/related-check-stats", "/related-checks", "/related-check-stats")
	copyRead("/search-results", "/search/results", "/search-results?q=drive")
	copyRead("/settings/credential-broker", "/credentials/capabilities", "/settings/credential-broker")
	copyRead("/settings/text-model", "/going/capability", "/settings/text-model")
	copyRead("/_test/artifacts/rooms", "/artifacts/_test/rooms", "/_test/artifacts/rooms")
	copyRead("/_test/artifacts/schema-rechecks", "/artifacts/_test/schema-rechecks", "/_test/artifacts/schema-rechecks")
	copyRead("/_test/artifacts/{id}/ask-attributes", "/artifacts/{id}/_test/ask-attributes", "/_test/artifacts/$spec/ask-attributes")
	copyRead("/_test/artifacts/{id}/room-counters", "/artifacts/{id}/_test/room-counters", "/_test/artifacts/$spec/room-counters")
	copyRead("/_test/artifacts/{id}/hold-verdicts", "/artifacts/{id}/_test/hold-verdicts", "/_test/artifacts/$spec/hold-verdicts")
	copyRead("/_test/artifacts/{id}/yjs-state", "/artifacts/{id}/_test/yjs-state", "/_test/artifacts/$spec/yjs-state")
	copyRead("/_test/artifacts/{id}/live-write-pauses/{point}", "/artifacts/{id}/_test/live-write-pauses/{point}", "/_test/artifacts/$spec/live-write-pauses/after-commit?wait=100ms")
	copyRead("/_test/artifacts/{id}/socket-pauses/{point}", "/artifacts/{id}/_test/socket-pauses/{point}", "/_test/artifacts/$spec/socket-pauses/before-token?wait=100ms")
	copyRead("/_test/artifacts/{id}/write-pauses/{point}", "/artifacts/{id}/_test/write-pauses/{point}", "/_test/artifacts/$spec/write-pauses/after-read?wait=100ms")
	copyRead("/_test/messages/queued", "/messages/_test/queued", "/_test/messages/queued")
	copyRead("/_test/github/authority", "/github/_test/authority", "/_test/github/authority?kind=generation&repository=acme/widgets")
	copyRead("/_test/issues/task-progress-worker", "/issues/_test/task-progress-worker", "/_test/issues/task-progress-worker")

	read := func(pattern, target, sql string) {
		readRowDrives["GET /api/v2"+pattern] = rowDrive{target: "/api/v2" + target, statement: statementOf(sql)}
	}
	read("/agents/{session_id}/artifacts", "/agents/$session/artifacts", `\bfrom\s+artifacts\s+where\b`)
	read("/artifacts/{id}/versions", "/artifacts/$notes/versions", `\bfrom\s+artifact_versions\s+v\s+where\b`)
	read("/asks", "/asks?project=$project&include=thread&limit=10", `\bfrom\s+asks\s+a\b`)
	asks := readRowDrives["GET /api/v2/asks"]
	asks.volatile = []volatileMember{{"as_of", readTime}}
	readRowDrives["GET /api/v2/asks"] = asks
	read("/asks/{id}", "/asks/$ask?include=thread", `\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*any\b`)
	read("/events/pages", "/events/pages?issue=$issue", `\bfrom\s+events\s+e\b`)
	read("/issues/{key}/artifacts", "/issues/$issue/artifacts?include=text,blocks&limit=10", `\bfrom\s+artifacts\s+where\b`)
	// Even when the first reader populated the response cache, the handler reads its watermark.
	read("/issues/{key}/comments", "/issues/$issue/comments", `\bfrom\s+comment_watermarks\b`)
	read("/issues/{key}/handoffs", "/issues/$issue/handoffs", `\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\b`)
	read("/issues/{key}/messages", "/issues/$issue/messages", `\bfrom\s+messages\b`)
	read("/me/marks", "/me/marks?kind=issue", `\bfrom\s+user_issue_state\b`)
	read("/me/marks/{kind}/{id}", "/me/marks/document/$notes", `\bfrom\s+user_document_reads\b`)
	read("/projects", "/projects?include=default_assignee", `\bfrom\s+projects\b`)
	read("/projects/{key}/artifacts", "/projects/$project/artifacts?include=text,blocks&limit=10", `\bfrom\s+artifacts\s+where\b`)
	read("/issues/{key}/role-holder-session-set", "/issues/$issue/role-holder-session-set", `\bleft\s+join\s+issue_role_session_holders\b`)
	read("/lens-kinds", "/lens-kinds", `\bfrom\s+graph_nodes\s+catalogued\b`)
	// P's command-bar run, which the seed stopped (driveWorld.stoppedGoingRun): its owner's read of
	// the run, and of its frames, whose stream sends the stopped run's ending and closes.
	read("/going-runs/{id}", "/going-runs/$goingRun", `\bfrom\s+going_runs\s+r\s+where\b`)
	read("/going-runs/{id}/events", "/going-runs/$goingRun/events", `\bfrom\s+going_run_events\b`)
	// The stopped run never proposed a plan. Require its plan-table query and
	// the same not-found answer for both credentials.
	readRowDrives["GET /api/v2/going-runs/{id}/plan"] = rowDrive{
		target:    "/api/v2/going-runs/$goingRun/plan",
		statement: statementOf(`\bfrom\s+going_plans\s+p\b`),
		status:    http.StatusNotFound,
	}
	copyRead("/repositories/{owner}/{repo}/app-installation", "/github/app-installation/{owner}/{repo}", "/repositories/acme/widgets/app-installation")
	readRowDrives["GET /api/v2/repositories/{owner}/{repo}/forward-merge"] = rowDrive{
		target:     "/api/v2/repositories/acme/widgets/forward-merge?base=main&from=1111111111111111111111111111111111111111&to=2222222222222222222222222222222222222222",
		fromMemory: "the drive rig has no conflict worker configured, so the read answers read=false without touching Postgres",
	}
	readRowDrives["GET /api/v2/openapi"] = rowDrive{
		target: "/api/v2/openapi", fromMemory: "the OpenAPI document is rendered from the mounted route table and held in memory",
	}
	// Rows served at both versions by one declaration take the same drive at each mount. The CI
	// verification stamp's head is of driveRepo, the drive issue's repository by its project's
	// default, and the drive's CI reader stamps every head (stampedCIStamps); the read resolves
	// that repository through the walk of the issue's chain (refs.IssueRepoTerms).
	for _, both := range []struct{ pattern, target, sql string }{
		{"/definitions/{id}", "/definitions/$definition", `\bfrom\s+definitions\s+where\s+id\b`},
		{"/me/definitions", "/me/definitions", `\bfrom\s+definitions\s+where\s+person\b`},
		{"/words", "/words?reader=$person", `\bfrom\s+word_questions\s+q\b`},
		{"/ci-verification", "/ci-verification?issue=$issue&owner=acme&repo=widgets&number=17&sha=" + strings.Repeat("a", 40), `\brepo_chain\b`},
		{"/server-processes", "/server-processes", `\bfrom\s+server_processes\s+where\s+heartbeat_at\b`},
		{"/issues/{key}/attestations", "/issues/$issue/attestations", `\bt\.from_kind\s*=\s*'attestation'`},
	} {
		read(both.pattern, both.target, both.sql)
		readRowDrives["GET /api/v1"+both.pattern] = rowDrive{target: "/api/v1" + both.target, statement: statementOf(both.sql)}
	}
	// A deployment reads the map from dashboard_assets through the router's asset store; the
	// drive's store is a fake that holds its map in memory.
	readRowDrives["GET /api/v2/source-maps/{file}"] = rowDrive{
		target:     "/api/v2/source-maps/" + driveSourceMap,
		fromMemory: "the drive's store of the dashboard builds' files is a fake that holds its one map in memory",
	}

	for _, pattern := range []string{"/delivery/timeline", "/delivery/measures", "/delivery/pipeline"} {
		drive := getWriteDrives["GET /api/v1"+pattern]
		drive.target = strings.Replace(drive.target, "/api/v1", "/api/v2", 1)
		getWriteDrives["GET /api/v2"+pattern] = drive
	}
	going := getWriteDrives["GET /api/v1/going/requests/{id}/stream"]
	going.target = "/api/v2/going-requests/$going/stream"
	getWriteDrives["GET /api/v2/going-requests/{id}/stream"] = going
	for _, pattern := range []string{"/credential-grants", "/credential-requests"} {
		key := "GET /api/v2" + pattern
		drive := readRowDrives[key]
		drive.target = "/api/v2" + pattern // the one caller needs no approver=me selector
		if pattern == "/credential-requests" {
			drive.status = http.StatusNotFound
		}
		readRowDrives[key] = drive
	}
	// One row serves the covered repositories at both versions. It answers two callers alone
	// (provesServiceAlone): a verified service-account token, and the broker token of an account
	// entry that names no person and no project. Every credential of both pairs acts for P, so
	// each is refused before the handler reads anything.
	for _, version := range []string{"/api/v1", "/api/v2"} {
		readRowDrives["GET "+version+"/covered-repositories"] = rowDrive{
			target:     version + "/covered-repositories",
			fromMemory: "it refuses 403 SERVICE_CALLER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
			status:     http.StatusForbidden,
		}
	}
	// A project's access record, which P reads for a project P sees. The members and the secrets
	// broker's access answers answer an administrator and an access account alone, and the drive
	// names neither, so each of its credentials is refused before the handler reads anything.
	for _, version := range []string{"/api/v1", "/api/v2"} {
		readRowDrives["GET "+version+"/projects/{key}/access"] = rowDrive{
			target:    version + "/projects/$project/access",
			statement: statementOf(`\bfrom\s+project_access\s+listed\b`),
		}
		readRowDrives["GET "+version+"/members"] = rowDrive{
			target:     version + "/members",
			fromMemory: "it refuses 403 ADMIN_REQUIRED a person DISPATCH_ADMINS does not name, as the drive names none, before it reads anything",
			status:     http.StatusForbidden,
		}
		for _, answer := range []struct{ pattern, target string }{
			{"/access/person", "/access/person?person=$person"},
			{"/projects/{key}/membership", "/projects/$project/membership?person=$person"},
		} {
			readRowDrives["GET "+version+answer.pattern] = rowDrive{
				target:     version + answer.target,
				fromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
				status:     http.StatusForbidden,
			}
		}
	}
	// The project's repositories, served at /api/v2 alone, answer a verified service-account token
	// whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names alone, and every
	// credential of both pairs acts for P, so each is refused before the handler reads anything.
	readRowDrives["GET /api/v2/access/projects/{key}/repositories"] = rowDrive{
		target:     "/api/v2/access/projects/$project/repositories",
		fromMemory: "it refuses 403 PROJECT_REPOSITORY_READER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		status:     http.StatusForbidden,
	}
	readRowDrives["GET /api/v2/projects/{key}/exclusion-roster"] = rowDrive{
		target:     "/api/v2/projects/$project/exclusion-roster",
		fromMemory: "the drive's credential acts for a person, not for the configured read-only service, so the route refuses 403 without reading",
		status:     http.StatusForbidden,
	}
}
