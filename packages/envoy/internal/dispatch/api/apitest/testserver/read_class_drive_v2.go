//go:build testhooks

package testserver

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() {
	copyRead := func(v2, v1, target string) {
		drive := ReadRowDrives["GET /api/v1"+v1]
		if target == "" {
			drive.Target = strings.Replace(drive.Target, "/api/v1", "/api/v2", 1)
		} else {
			drive.Target = "/api/v2" + target
		}
		ReadRowDrives["GET /api/v2"+v2] = drive
	}
	for _, path := range []string{
		"", "/agents", "/agents/states", "/agents/{session_id}/messages", "/artifacts/{id}/blocks/{block_id}",
		"/artifacts/{id}/events", "/artifacts/{id}/reviews", "/artifacts/{id}/spec-form", "/artifacts/{id}/subscribers", "/artifacts/{id}/versions/{number}",
		"/block-links", "/broadcasts", "/broadcasts/{id}", "/credential-requests", "/credential-grants", "/deploys",
		"/handoffs/{id}", "/issues/{key}/collaborators", "/issues/{key}/coverage",
		"/reference-reads",
		"/issues/{key}/constraints", "/issues/{key}/decisions", "/issues/{key}/references", "/issues/{key}/steps", "/issues/{key}/subscribers", "/lenses",
		"/me/agent-tokens", "/me/answers", "/me/asks/by-session", "/me/github-account",
		"/priorities", "/projects/{key}/architecture", "/projects/{key}/architecture-sources",
		"/projects/{key}/asks/waiting-count", "/projects/{key}/legion/board", "/projects/{key}/legion/daemon",
		"/projects/{key}/plans", "/reference-targets",
		"/repositories/{owner}/{repo}/snippet", "/settings/delivery", "/settings/new-issue",
	} {
		copyRead(path, path, "")
	}
	copyRead("/agents/{session_id}/answers", "/agents/{session_id}/answers", "/agents/$session/answers?from=$answersSince")
	copyRead("/artifacts/{id}", "/artifacts/{id}/text", "/artifacts/$notes?include=text,blocks")
	copyRead("/artifacts/{id}/asks", "/artifacts/{id}/asks", "/artifacts/$guide/asks?include=thread&limit=10")
	copyRead("/artifacts/{id}/changes", "/artifacts/{id}/changes", "/artifacts/$notes/changes?version_from=1&version_to=2")
	copyRead("/artifacts/{id}/comments", "/artifacts/{id}/comments", "")
	copyRead("/artifacts/{id}/references", "/artifacts/{id}/references", "/artifacts/$spec/references?direction=out")
	copyRead("/snippets", "/repositories/{owner}/{repo}/snippet",
		"/snippets?repo=$githubOwner/$githubRepo&blob="+apitest.ShaOne+"/"+apitest.DriveSnippetPath+"&from=1&to=2")
	copyRead("/comments/{id}", "/comments/{id}", "/comments/$comment?include=blocks")
	copyRead("/comments/{id}/followers", "/comments/{id}/followers", "")
	copyRead("/comments/{id}/body", "/comments/{id}/blocks", "/comments/$comment/body")
	copyRead("/comments/{id}/corrections", "/comments/{id}/history", "/comments/$correctedComment/corrections")
	copyRead("/dashboard-builds", "/dashboard/builds", "/dashboard-builds")
	copyRead("/events", "/events/log", "/events?after=0")
	copyRead("/issues/{key}", "/issues/{key}", "/issues/$issue?include=design_gates,reach,legion")
	copyRead("/issues/{key}/asks", "/issues/{key}/asks", "/issues/$issue/asks?include=thread&limit=10")
	copyRead("/issues/{key}/events", "/issues/{key}/events", "")
	copyRead("/issues/{key}/nodes", "/issues/{key}/proposed", "/issues/$issue/nodes?state=proposed")
	copyRead("/issues/{key}/checks", "/issues/{key}/results", "/issues/$issue/checks")
	checks := ReadRowDrives["GET /api/v2/issues/{key}/checks"]
	for index, member := range checks.Volatile {
		if index == 0 {
			checks.Volatile = append([]apitest.VolatileMember(nil), checks.Volatile...)
		}
		checks.Volatile[index].Path = strings.Replace(member.Path, "checks.", "items.", 1)
	}
	ReadRowDrives["GET /api/v2/issues/{key}/checks"] = checks
	copyRead("/issues/{key}/role-holder-set", "/issues/{key}/role-holders", "/issues/$issue/role-holder-set")
	copyRead("/issues/{key}/step-tasks", "/issues/{key}/steps", "/issues/$issue/step-tasks")
	copyRead("/known-sessions", "/agents/known", "/known-sessions?id=$session")
	copyRead("/limit-set", "/limits", "/limit-set")
	copyRead("/me", "/whoami", "/me")
	copyRead("/me/threads", "/me/replies", "/me/threads?state=inbox")
	copyRead("/messages/{id}", "/messages/{id}", "/messages/$message?include=blocks")
	copyRead("/messages/{id}/corrections", "/messages/{id}/history", "/messages/$correctedMessage/corrections")
	copyRead("/nodes", "/people/{login}/nodes", "/nodes?person=$person")
	copyRead("/priorities/{id}/acts", "/priorities/{id}/history", "/priorities/$priority/acts")
	copyRead("/references", "/references", "/references?to=$issueRef&after=0")
	copyRead("/issues/{key}/reference-summary", "/issues/{key}/references", "/issues/$issue/reference-summary")
	copyRead("/related-check-stats", "/related-checks", "/related-check-stats")
	copyRead("/search-results", "/search/results", "/search-results?q=drive")
	copyRead("/settings/credential-broker", "/credentials/capabilities", "/settings/credential-broker")
	copyRead("/settings/text-model", "/going/capability", "/settings/text-model")
	copyRead("/_test/artifacts/rooms", "/artifacts/_test/rooms", "/_test/artifacts/rooms")
	copyRead("/_test/artifacts/room-faults", "/artifacts/_test/room-faults", "/_test/artifacts/room-faults")
	copyRead("/_test/artifacts/schema-rechecks", "/artifacts/_test/schema-rechecks", "/_test/artifacts/schema-rechecks")
	copyRead("/_test/artifacts/{id}/ask-attributes", "/artifacts/{id}/_test/ask-attributes", "/_test/artifacts/$spec/ask-attributes")
	copyRead("/_test/artifacts/{id}/room-counters", "/artifacts/{id}/_test/room-counters", "/_test/artifacts/$spec/room-counters")
	copyRead("/_test/artifacts/{id}/hold-verdicts", "/artifacts/{id}/_test/hold-verdicts", "/_test/artifacts/$spec/hold-verdicts")
	copyRead("/_test/artifacts/{id}/yjs-state", "/artifacts/{id}/_test/yjs-state", "/_test/artifacts/$spec/yjs-state")
	copyRead("/_test/artifacts/{id}/live-write-pauses/{point}", "/artifacts/{id}/_test/live-write-pauses/{point}", "/_test/artifacts/$spec/live-write-pauses/after-commit?wait=100ms")
	copyRead("/_test/artifacts/{id}/socket-pauses/{point}", "/artifacts/{id}/_test/socket-pauses/{point}", "/_test/artifacts/$spec/socket-pauses/before-token?wait=100ms")
	copyRead("/_test/artifacts/{id}/write-pauses/{point}", "/artifacts/{id}/_test/write-pauses/{point}", "/_test/artifacts/$spec/write-pauses/after-read?wait=100ms")
	copyRead("/_test/artifacts/{id}/compaction-pauses/{point}", "/artifacts/{id}/_test/compaction-pauses/{point}", "/_test/artifacts/$spec/compaction-pauses/after-fold?wait=100ms")
	copyRead("/_test/messages/queued", "/messages/_test/queued", "/_test/messages/queued")
	copyRead("/_test/github/authority", "/github/_test/authority", "/_test/github/authority?kind=generation&repository=acme/widgets")
	copyRead("/_test/issues/task-progress-worker", "/issues/_test/task-progress-worker", "/_test/issues/task-progress-worker")
	copyRead("/_test/read-check/{kind}/{id}", "/_test/read-check/{kind}/{id}", "/_test/read-check/message/$message")

	read := func(pattern, target, sql string) {
		ReadRowDrives["GET /api/v2"+pattern] = apitest.RowDrive{Target: "/api/v2" + target, Statement: apitest.StatementOf(sql)}
	}
	read("/agents/{session_id}/artifacts", "/agents/$session/artifacts", `\bfrom\s+artifacts\s+where\b`)
	read("/agents/{session_id}/unsubscribe-requests", "/agents/$session/unsubscribe-requests", `\bfrom\s+events\b`)
	read("/agents/{session_id}/check-ins", "/agents/$session/check-ins", `\bfrom\s+public\.check_ins\s+ci\b`)
	sessionCheckIns := ReadRowDrives["GET /api/v2/agents/{session_id}/check-ins"]
	sessionCheckIns.Volatile = []apitest.VolatileMember{{Path: "now", Reason: apitest.ReadTime}}
	ReadRowDrives["GET /api/v2/agents/{session_id}/check-ins"] = sessionCheckIns
	read("/issues/{key}/check-in", "/issues/$issue/check-in", `\bfrom\s+public\.check_ins\s+ci\b`)
	read("/issues/{key}/check-in/reminders", "/issues/$issue/check-in/reminders", `\bfrom\s+check_ins\s+ci\s+cross\s+join\s+lateral\b`)
	read("/artifacts/{id}/versions", "/artifacts/$notes/versions", `\bfrom\s+artifact_versions\s+v\s+where\b`)
	read("/asks", "/asks?project=$project&include=thread&limit=10", `\bfrom\s+asks\s+a\b`)
	asks := ReadRowDrives["GET /api/v2/asks"]
	asks.Volatile = []apitest.VolatileMember{{Path: "as_of", Reason: apitest.ReadTime}}
	ReadRowDrives["GET /api/v2/asks"] = asks
	read("/asks/{id}", "/asks/$ask?include=thread", `\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`)
	read("/ci-reconcile-passes", "/ci-reconcile-passes", `\bci_reconcile_passes\b`)
	read("/ci-verification", "/ci-verification?issue=$issue&owner=$githubOwner&repo=$githubRepo&number=17&sha="+strings.Repeat("a", 40), `\brepo_chain\b`)
	read("/definitions", "/definitions", `\bfrom\s+definitions\s+where\s+person\b`)
	read("/definitions/{id}", "/definitions/$definition", `\bfrom\s+definitions\s+where\s+id\b`)
	read("/definitions/{id}/stream", "/definitions/$definition/stream", `\bfrom\s+definitions\s+where\s+id\b`)
	read("/events/pages", "/events/pages?issue=$issue", `\bfrom\s+events\s+e\b`)
	read("/issues/{key}/artifacts", "/issues/$issue/artifacts?include=text,blocks&limit=10", `\bfrom\s+artifacts\s+where\b`)
	read("/issues/{key}/ask-threads", "/issues/$issue/ask-threads", `\bfrom\s+comments\s+c\s+where\s+c\.ask_id\s*=\s*a\.id\b`)
	read("/issues/{key}/comments", "/issues/$issue/comments", `\bfrom\s+comment_watermarks\b`)
	read("/issues/{key}/comment-threads", "/issues/$issue/comment-threads", `\bfrom\s+comment_watermarks\b`)
	read("/issues/{key}/handoffs", "/issues/$issue/handoffs", `\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\b`)
	copyRead("/issues/{key}/handoffs/bodies", "/issues/{key}/handoffs/bodies", "")
	copyRead("/projects/{key}/spec-check-results", "/projects/{key}/results", "/projects/$project/spec-check-results?commit=0123456789abcdef0123456789abcdef01234567")
	read("/projects/{key}/spec-check-run-reads", "/projects/$project/spec-check-run-reads?commit=0123456789abcdef0123456789abcdef01234567", `\bfrom\s+spec_check_run_reads\s+where\s+project_key\b`)
	copyRead("/merge-window/tail", "/merge-window/repos/{owner}/{name}/tail", "/merge-window/tail?repo=$windowOwner/$windowRepo")
	read("/issues/{key}/messages", "/issues/$issue/messages", `\bfrom\s+messages\b`)
	read("/issues/{key}/message-threads", "/issues/$issue/message-threads", `\bfrom\s+entries\s+e\s+join\s+messages\s+m\b`)
	read("/issues/{key}/pull-requests", "/issues/$pullRequestIssue/pull-requests", `\bfrom\s+pull_request_heads\s+h\b`)
	read("/me/definitions", "/me/definitions", `\bfrom\s+definitions\s+where\s+person\b`)
	read("/me/marks", "/me/marks?kind=issue", `\bfrom\s+user_issue_state\b`)
	read("/me/marks/{kind}/{id}", "/me/marks/document/$notes", `\bfrom\s+user_document_reads\b`)
	read("/near-copy-checks/{id}", "/near-copy-checks/$nearCopy", `\bfrom\s+near_copy_checks\b`)
	read("/projects", "/projects?include=default_assignee", `\bfrom\s+projects\b`)
	read("/projects/{key}/artifacts", "/projects/$project/artifacts?include=text,blocks&limit=10", `\bfrom\s+artifacts\s+where\b`)
	read("/projects/{key}/spec-sources", "/projects/$project/spec-sources", `\bfrom\s+spec_sources\s+where\s+project_key\s*=\s*\$1\s+order\s+by\s+repo\b`)
	read("/users", "/users", `\bselect\s+email,\s*name\s+from\s+people\s+order\s+by\s+email\b`)
	read("/projects/{key}/legion/observations", "/projects/$project/legion/observations?from=2026-01-01T00:00:00Z&to=2027-01-01T00:00:00Z",
		`\bfrom\s+legion_observations\s+where\s+project\b`)
	read("/search-records", "/search-records?real_callers=true&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", `\bfrom\s+search_records\s+r\s+where\b`)
	read("/search-coverage", "/search-coverage", `\bwith\s+deltas\s+as\b`)
	coverage := ReadRowDrives["GET /api/v2/search-coverage"]
	coverage.Volatile = []apitest.VolatileMember{
		{Path: "kinds.*.oldest_lacking_seconds", Reason: "how long the oldest item lacking a vector has waited, counted to the moment of the read"},
		{Path: "total.oldest_lacking_seconds", Reason: "the same wait, over every kind"},
	}
	ReadRowDrives["GET /api/v2/search-coverage"] = coverage
	read("/words", "/words?reader=$person", `\bfrom\s+word_questions\s+q\b`)
	read("/issues/{key}/role-holder-session-set", "/issues/$issue/role-holder-session-set", `\bleft\s+join\s+issue_role_session_holders\b`)
	read("/projects/{key}/near-copy-checks", "/projects/$project/near-copy-checks", `\bfrom\s+near_copy_checks\b`)
	read("/server-processes", "/server-processes", `\bfrom\s+server_processes\s+where\s+heartbeat_at\b`)
	read("/lens-kinds", "/lens-kinds", `\bfrom\s+graph_nodes\s+catalogued\b`)
	read("/schema", "/schema", `\bfrom\s+graph_nodes\s+catalogued\b`)
	continued := `\binsert\s+into\s+issue_continuations\b.*\binsert\s+into\s+issue_continuation_keys\b`
	read("/issues", "/issues?project=$project&continuation=true&limit=1", continued)
	read("/projects/{key}/issues", "/projects/$project/issues?continuation=true&limit=1", continued)
	plainPage := apitest.StatementOf(`^\s*select\s+i\.key\s+from\s+issues\s+i\s+where\b.*\blimit\s+\$4\s+offset\s+\$5\b`)
	for pattern, target := range map[string]string{
		"/issues":                "/issues?project=$project&limit=1",
		"/projects/{key}/issues": "/projects/$project/issues?limit=1",
	} {
		drive := ReadRowDrives["GET /api/v2"+pattern]
		drive.Plain = &apitest.RowDrive{Target: "/api/v2" + target, Statement: plainPage}
		ReadRowDrives["GET /api/v2"+pattern] = drive
	}
	read("/going-runs/{id}", "/going-runs/$goingRun", `\bfrom\s+going_runs\s+r\s+where\b`)
	read("/going-runs/{id}/events", "/going-runs/$goingRun/events", `\bfrom\s+going_run_events\b`)
	ReadRowDrives["GET /api/v2/going-runs/{id}/plan"] = apitest.RowDrive{
		Target:    "/api/v2/going-runs/$goingRun/plan",
		Statement: apitest.StatementOf(`\bfrom\s+going_plans\s+p\b`),
		Status:    http.StatusNotFound,
	}
	copyRead("/repositories/{owner}/{repo}/app-installation", "/github/app-installation/{owner}/{repo}", "/repositories/acme/widgets/app-installation")
	ReadRowDrives["GET /api/v2/repositories/{owner}/{repo}/forward-merge"] = apitest.RowDrive{
		Target:     "/api/v2/repositories/acme/widgets/forward-merge?base=main&from=1111111111111111111111111111111111111111&to=2222222222222222222222222222222222222222",
		FromMemory: "the drive rig has no conflict worker configured, so the read answers read=false without touching Postgres",
	}
	ReadRowDrives["GET /api/v2/block-schema"] = apitest.RowDrive{
		Target: "/api/v2/block-schema", FromMemory: "the block schema is a constant of the document package",
	}
	ReadRowDrives["GET /api/v2/going-actions"] = apitest.RowDrive{
		Target: "/api/v2/going-actions", FromMemory: "the catalogue is built from the table when it is registered",
	}
	for _, path := range []string{"/machine-logins", "/me/signins"} {
		ReadRowDrives["GET /api/v2"+path] = apitest.RowDrive{
			Target: "/api/v2" + path, FromMemory: apitest.NoBroker, Status: http.StatusNotFound,
		}
	}
	ReadRowDrives["GET /api/v2/openapi"] = apitest.RowDrive{
		Target: "/api/v2/openapi", FromMemory: "the OpenAPI document is rendered from the mounted route table and held in memory",
	}
	ReadRowDrives["GET /api/internal/openapi"] = apitest.RowDrive{
		Target: "/api/internal/openapi", FromMemory: "the OpenAPI document is rendered from the mounted route table and held in memory",
	}
	referencedBy := "?to=$issueRef&surface=header&kind=mentions,child_of,attached_to&node_kind=artifact,block,issue,comment&session=$session"
	read("/reference-rows", "/reference-rows"+referencedBy, `\)\s+as\s+c\s+\(kind,\s*from_kind,\s*from_id,\s*created_at,\s*ref_key\)`)
	read("/reference-row-count", "/reference-row-count"+referencedBy,
		`\bselect\s+count\(\*\)\s+from\s+\(.*\bfrom\s+graph_edges\s+g\b.*\)\s+as\s+e\s+where\b`)
	for _, both := range []struct{ pattern, target, sql string }{
		{"/issues/{key}/attestations", "/issues/$issue/attestations", `\bt\.from_kind\s+in\s+\('attestation',\s*'pull_request_attestation',\s*'attestation_run'\)`},
	} {
		read(both.pattern, both.target, both.sql)
		ReadRowDrives["GET /api/v1"+both.pattern] = apitest.RowDrive{Target: "/api/v1" + both.target, Statement: apitest.StatementOf(both.sql)}
	}

	pods := apitest.GetWriteDrives["GET /api/v1/agents/pods"]
	pods.Target = strings.Replace(pods.Target, "/api/v1", "/api/v2", 1)
	apitest.GetWriteDrives["GET /api/v2/agents/pods"] = pods
	for _, pattern := range []string{"/credential-grants", "/credential-requests"} {
		key := "GET /api/v2" + pattern
		drive := ReadRowDrives[key]
		drive.Target = "/api/v2" + pattern
		if pattern == "/credential-requests" {
			drive.Status = http.StatusNotFound
		}
		ReadRowDrives[key] = drive
	}
	ReadRowDrives["GET /api/v2/covered-repositories"] = apitest.RowDrive{
		Target:     "/api/v2/covered-repositories",
		FromMemory: "it refuses 403 SERVICE_CALLER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		Status:     http.StatusForbidden,
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, answer := range []struct{ pattern, target string }{
			{"/access/person", "/access/person?person=$person"},
			{"/projects/{key}/membership", "/projects/$project/membership?person=$person"},
		} {
			ReadRowDrives["GET "+version+answer.pattern] = apitest.RowDrive{
				Target:     version + answer.target,
				FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
				Status:     http.StatusForbidden,
			}
		}
	}
	ReadRowDrives["GET /api/v2/projects/{key}/privacy-state"] = apitest.RowDrive{
		Target:     "/api/v2/projects/$project/privacy-state",
		FromMemory: "the drive's caller is not a listed privacy store, so it cannot read the privacy preparation",
		Status:     http.StatusForbidden,
	}
	read("/projects/{key}/access", "/projects/$project/access", `\bfrom\s+project_access\s+listed\b`)
	ReadRowDrives["GET /api/v2/members"] = apitest.RowDrive{
		Target:     "/api/v2/members",
		FromMemory: "it refuses 403 ADMIN_REQUIRED a person DISPATCH_ADMINS does not name, as the drive names none, before it reads anything",
		Status:     http.StatusForbidden,
	}
	ReadRowDrives["GET /api/v2/access/projects/{key}/repositories"] = apitest.RowDrive{
		Target:     "/api/v2/access/projects/$project/repositories",
		FromMemory: "it refuses 403 PROJECT_REPOSITORY_READER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		Status:     http.StatusForbidden,
	}
	ReadRowDrives["GET /api/v2/projects/{key}/exclusion-roster"] = apitest.RowDrive{
		Target:     "/api/v2/projects/$project/exclusion-roster",
		FromMemory: "the drive's credential acts for a person, not for the configured read-only service, so the route refuses 403 without reading",
		Status:     http.StatusForbidden,
	}
}
