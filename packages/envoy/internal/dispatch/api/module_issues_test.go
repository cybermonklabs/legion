package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-issues holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-issues",
	"DELETE /api/v2/issues/{key}/claim",
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}",
	"GET /api/v1/issues/{key}/map",
	"GET /api/v2/design-gate-changes",
	"GET /api/v2/events/pages",
	"GET /api/v2/handoffs/{id}",
	"GET /api/v2/issues",
	"GET /api/v2/issues/{key}",
	"GET /api/v2/issues/{key}/collaborators",
	"GET /api/v2/issues/{key}/events",
	"GET /api/v2/issues/{key}/handoffs",
	"GET /api/v2/issues/{key}/map",
	"GET /api/v2/issues/{key}/role-holder-session-set",
	"GET /api/v2/issues/{key}/role-holder-set",
	"GET /api/v2/issues/{key}/subscribers",
	"GET /api/v2/near-copy-checks/{id}",
	"GET /api/v2/projects/{key}/issues",
	"GET /api/v2/projects/{key}/near-copy-checks",
	"GET /api/v2/settings/new-issue",
	"PATCH /api/v2/issues/{key}",
	"POST /api/v1/delivery-rank",
	"POST /api/v1/issues/{key}/status-writes",
	"POST /api/v1/projects/{key}/delivery-rank",
	"POST /api/v1/settings/new-issue/_test",
	"POST /api/v2/_test/settings/new-issue",
	"POST /api/v2/delivery-rank",
	"POST /api/v2/issues",
	"POST /api/v2/issues/{key}/handoffs",
	"POST /api/v2/issues/{key}/status-writes",
	"POST /api/v2/projects/{key}/delivery-rank",
	"PUT /api/v2/issues/{key}/claim",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/issues/{key}/map":                     {target: "/api/v1/issues/$issue/map", statement: issueMapReadStatement},
	"GET /api/v2/issues/{key}/map":                     {target: "/api/v2/issues/$issue/map", statement: issueMapReadStatement},
	"GET /api/v2/design-gate-changes":                  {target: "/api/v2/design-gate-changes?day=2026-12-07", statement: statementOf(`\bfrom\s+design_gate_changes\s+c\b`)},
	"GET /api/v2/events/pages":                         {target: "/api/v2/events/pages?issue=$issue", statement: statementOf(`\bfrom\s+events\s+e\b`)},
	"GET /api/v2/issues/{key}/handoffs":                {target: "/api/v2/issues/$issue/handoffs", statement: statementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\b`)},
	"GET /api/v2/issues/{key}/role-holder-session-set": {target: "/api/v2/issues/$issue/role-holder-session-set", statement: statementOf(`\bleft\s+join\s+issue_role_session_holders\b`)},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/handoffs/{id}":                   {from: "GET /api/v1/handoffs/{id}"},
	"GET /api/v2/issues":                          {from: "GET /api/v1/issues"},
	"GET /api/v2/issues/{key}/collaborators":      {from: "GET /api/v1/issues/{key}/collaborators"},
	"GET /api/v2/issues/{key}/subscribers":        {from: "GET /api/v1/issues/{key}/subscribers"},
	"GET /api/v2/near-copy-checks/{id}":           {from: "GET /api/v1/near-copy-checks/{id}"},
	"GET /api/v2/settings/new-issue":              {from: "GET /api/v1/settings/new-issue"},
	"GET /api/v2/issues/{key}":                    {from: "GET /api/v1/issues/{key}", target: "/api/v2/issues/$issue?include=design_gates,reach,legion"},
	"GET /api/v2/issues/{key}/events":             {from: "GET /api/v1/issues/{key}/events"},
	"GET /api/v2/issues/{key}/role-holder-set":    {from: "GET /api/v1/issues/{key}/role-holders", target: "/api/v2/issues/$issue/role-holder-set"},
	"GET /api/v2/projects/{key}/issues":           {from: "GET /api/v1/issues", target: "/api/v2/projects/$project/issues"},
	"GET /api/v2/projects/{key}/near-copy-checks": {from: "GET /api/v1/near-copy-checks", target: "/api/v2/projects/$project/near-copy-checks"},
})

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/delivery-rank":                noObject, // Reads a rank order across projects; creates no object.
	"POST /api/v1/projects/{key}/delivery-rank": noObject, // Reads a rank decision; creates no object.
	"POST /api/v1/settings/new-issue/_test":     noObject,
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	"POST /api/v2/issues":        {from: "POST /api/v1/issues"},
	"PATCH /api/v2/issues/{key}": {from: "POST /api/v1/issues/{key}/status-change"},
	// A marked status write writes the status of the issue its path names, as the PATCH's status
	// write does: it appends that issue's events, and a close or a reopen changes the state of the
	// issue's own asks. It makes no issue, document, ask, message or comment, and so no row of a
	// project-owned kind. One row serves both versions (declareRow), so neither path is a route
	// postCalls holds, and no /api/v1 row there answers for it: it is called with the empty body,
	// as every row that can create no such row is (noObject).
	"POST /api/v2/issues/{key}/status-writes": {postCall: noObject},
})

var _ = AddTestHookNames([]string{
	"POST /api/v1/settings/new-issue/_test",
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	// The Legion daemon's marked status write: a status write its consumer tells by the UUID the
	// write stores on its event, which no agent's command makes.
	"POST /api/v1/issues/{key}/status-writes",
	// A read sent as a POST: it answers the delivery rank of issues of several projects and
	// writes nothing, so no tool of the catalogue performs it.
	"POST /api/v1/delivery-rank",
	// A read sent as a POST: the daemon asks it for its waiting line's order, and it writes
	// nothing, so no tool of the catalogue performs it.
	"POST /api/v1/projects/{key}/delivery-rank",
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/issues/{key}": sentAt(issueDocument, issueTarget("v2", ""), nil),
})

var _ = AddDeletedListings(map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v2/issues/{key}": {listedIn("artifacts"), true},
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	"GET /api/v2/issues/{key}": answerListed,
})

var _ = AddDocumentReachingRoutes([]string{
	"GET /api/v2/issues/{key}",
})

var _ = AddRoutesWithTheirOwnValidator(map[string]bool{
	"GET /api/v2/issues/{key}/events": true,
})

var _ = AddP0IssueWrites(map[string]p0IssueWrite{
	"POST /api/v2/issues":        p0Create("/api/v2"),
	"PATCH /api/v2/issues/{key}": p0Patch("/api/v2"),
})

var _ = AddResolvedP0Requests(map[string]func(t *testing.T, rig *legionStatusRig){
	// The /api/v2 issue writes run the /api/v1 routes' work (createIssueFrom, writeIssue), so the
	// rows of those routes' requests reach them, under the same token, at their /api/v2 paths.
	"POST /api/v2/issues": func(t *testing.T, rig *legionStatusRig) {
		t.Helper()
		seed := rig.freshSeed(t)
		title := rig.title()
		response := rig.credential(t, legionSharedToken).send(t, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": brokerTestProject, "title": title, "parent": seed.a, "force": true,
			"actor": map[string]any{"kind": "session", "id": holdsNoRole},
		})
		requireP0Refusal(t, response)
		requireNoIssueTitled(t, rig.brokerTokenRig, title)
	},
	"PATCH /api/v2/issues/{key}": func(t *testing.T, rig *legionStatusRig) {
		t.Helper()
		shared := rig.credential(t, legionSharedToken)
		t.Run("a move of an issue with no priority under A", func(t *testing.T) {
			seed := rig.freshSeed(t)
			y, yc := rig.inheritingPair(t, seed, "Y", "")
			before := rig.readResolvedStates(t, y, yc)
			requireP0Refusal(t, shared.send(t, http.MethodPatch, "/api/v2/issues/"+y, map[string]any{"parent": seed.a}))
			rig.requireResolvedStatesKept(t, seed.issueNames, before)
		})
		t.Run("a clear of M2's own priority", func(t *testing.T) {
			seed := rig.freshSeed(t)
			before := rig.readResolvedStates(t, seed.m2, seed.m2c)
			requireP0Refusal(t, shared.send(t, http.MethodPatch, "/api/v2/issues/"+seed.m2, map[string]any{"priority": nil}))
			rig.requireResolvedStatesKept(t, seed.issueNames, before)
		})
	},
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/issues/{key}/subscribers": "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/handoffs/{id}":            "a handoff",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"PATCH /api/v2/issues/{key}": {
		{Name: "a status-change option beside ordinary patch fields",
			Change: refusalBody("include_children", true), Code: apicode.StatusChangeInput},
		{Name: "a preview blocked by an open child",
			Change: func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
				key := request.Path["key"]
				tourStatusChild(t, tour, tourIssue{Key: key})
				request.Body = map[string]any{"status": "done", "dry_run": true}
				return request
			}, Code: apicode.ParentStatusConflict},
		{Name: "a keyed status change with no credential", Change: refusalKeyedStatusChange, Code: apicode.NoIdentity},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
	},
	"POST /api/v2/issues": {
		{Name: "a spec that is no Proof document", Change: refusalBody("spec", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a spec whose ask breaks its content rule", Change: refusalBody("spec", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a spec whose check breaks a rule of a check CI proves", Change: refusalBody("spec", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "a token that names another project, into a private project it does not name", Change: refusalCreateInAPrivateProject, Code: apicode.NotFound},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
	},
})

var _ = AddDueDateChecks([]dueDateCheck{
	{
		name: "GET /api/v2/issues",
		run: func(t *testing.T, issue dueDateIssue) {
			issue.checkPage(t, dispatchRequest(t, issue.handler, http.MethodGet, "/api/v2/issues?project=ACME", nil, "alice"), "items", "GET /api/v2/issues")
		},
	},
	{
		name: "GET /api/v2/projects/{key}/issues",
		run: func(t *testing.T, issue dueDateIssue) {
			issue.checkPage(t, dispatchRequest(t, issue.handler, http.MethodGet, "/api/v2/projects/ACME/issues", nil, "alice"), "items", "GET /api/v2/projects/{key}/issues")
		},
	},
	{
		name: "GET /api/v2/issues/{key}",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodGet, "/api/v2/issues/"+issue.key, nil, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "GET /api/v2/issues/{key}")
		},
	},
	{
		name: "POST /api/v2/issues",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPost, "/api/v2/issues", map[string]any{
				"project": "ACME", "title": "Created v2", "due_date": *issue.want, "force": true,
			}, "alice")
			if resp.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "POST /api/v2/issues")
		},
	},
	{
		name: "PATCH /api/v2/issues/{key}",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPatch, "/api/v2/issues/"+issue.key, map[string]any{
				"title": "Patched v2",
			}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "PATCH /api/v2/issues/{key}")
		},
	},
	// The marked status write at /api/v1 moves the issue to backlog and the one at /api/v2 moves
	// it to todo, each fenced at the sequence the issue stands at.
	{
		name: "POST /api/v1/issues/{key}/status-writes",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/status-writes", map[string]any{
				"status": "backlog", "expected_sequence": readMarkedIssueState(t, issue.database, issue.key).lastSeq,
				"write_id": uuid.NewString(),
			}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "POST /api/v1/issues/{key}/status-writes")
		},
	},
	{
		name: "POST /api/v2/issues/{key}/status-writes",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPost, "/api/v2/issues/"+issue.key+"/status-writes", map[string]any{
				"status": "todo", "expected_sequence": readMarkedIssueState(t, issue.database, issue.key).lastSeq,
				"write_id": uuid.NewString(),
			}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "POST /api/v2/issues/{key}/status-writes")
		},
	},
	{
		name: "PUT /api/v2/issues/{key}/claim",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPut, "/api/v2/issues/"+issue.key+"/claim", map[string]any{}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "PUT /api/v2/issues/{key}/claim")
		},
	},
	{
		name: "DELETE /api/v2/issues/{key}/claim",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodDelete, "/api/v2/issues/"+issue.key+"/claim", nil, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "DELETE /api/v2/issues/{key}/claim")
		},
	},
})

var _ = AddStoredTextReads(map[string]storedTextRead{
	// A page of one priority's issues, advances=<id> with no other filter, is answered by a
	// statement and a read of its own (readPriorityPage) once priority_members is filled, which
	// newStoredTextWorld's fills are, and the drive reads the listing of a project. The route
	// answers a page whatever its query, so its one target is that priority's page of 50.
	"GET /api/v2/issues": {also: []string{"/api/v2/issues?advances=$priority&limit=50"},
		why: "the drive reads the listing of a project, and a page of one priority's issues is answered by a read of its own"},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"GET /api/v2/issues/{key}": {
		"open_asks.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_asks.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_asks.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_asks.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_asks.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_asks.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_asks.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
		"artifacts.[].markdown":                                        noTextOnTheIssuesDocuments,
		"artifacts.[].asks.[].answer":                                  noTextOnTheIssuesDocuments,
		"artifacts.[].asks.[].selected":                                noTextOnTheIssuesDocuments,
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/issues/{key}/map", class: noVersion, handler: "(*server).getIssueMap"},
	{route: "GET /api/v2/design-gate-changes", class: noVersion, handler: "(*server).getDesignGateChanges"},
	// readIssueEventPagesV2 reads issues and events (seq, type, created_at, actor), no payload.
	{route: "GET /api/v2/events/pages", class: noVersion, handler: "(*server).listEventPagesV2"},
	{route: "GET /api/v2/handoffs/{id}", class: noVersion, handler: "(*server).getHandoffV2"},
	// Shares readIssueListing, but Read.AsOf is asOfNoHistory (v2AsOf), so tasksAtTheCut is unreachable.
	{route: "GET /api/v2/issues", class: noVersion, handler: "(*server).listIssuesV2"},
	// Calls readIssueParts -> readIssueDetails -> queueArtifactDetails -> artifactVersionsStatement -> artifactRowsV2 -> newArtifactV2 (returns artifacts[].latest_version_size).
	{route: "GET /api/v2/issues/{key}", class: returnsVersionText, handler: "(*server).getIssueV2"},
	{route: "GET /api/v2/issues/{key}/collaborators", class: noVersion, handler: "(*server).listIssueCollaboratorsV2"},
	{route: "GET /api/v2/issues/{key}/events", class: noVersion, handler: "(*server).listIssueEventsV2"},
	{route: "GET /api/v2/issues/{key}/handoffs", class: noVersion, handler: "(*server).listIssueHandoffsV2"},
	{route: "GET /api/v2/issues/{key}/map", class: noVersion, handler: "(*server).getIssueMap"},
	// getRoleHolders -> readIssueRoleHolderSet reads issues and issue_role_session_holders only.
	{route: "GET /api/v2/issues/{key}/role-holder-session-set", class: noVersion, handler: "(*server).getIssueRoleHolderSessionSet"},
	{route: "GET /api/v2/issues/{key}/role-holder-set", class: noVersion, handler: "(*server).getIssueRoleHolders"},
	{route: "GET /api/v2/issues/{key}/subscribers", class: noVersion, handler: "(*server).listIssueSubscribersV2"},
	{route: "GET /api/v2/near-copy-checks/{id}", class: noVersion, handler: "(*server).getNearCopyCheckV2"},
	// Shares readIssueListing, but Read.AsOf is asOfNoHistory (v2AsOf), so tasksAtTheCut is unreachable.
	{route: "GET /api/v2/projects/{key}/issues", class: noVersion, handler: "(*server).listProjectIssuesV2"},
	{route: "GET /api/v2/projects/{key}/near-copy-checks", class: noVersion, handler: "(*server).listNearCopyChecksV2"},
	{route: "GET /api/v2/settings/new-issue", class: noVersion, handler: "(*server).getNewIssueSettings"},
})

var _ = AddTourSteps("design-gate-changes", designGateChangesTourSteps)

// designGateChangesTourSteps reads the design-gate changes of a day holding one change of the
// toured issue, so the tour's contract holds a change's members to the committed document.
func designGateChangesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/design-gate-changes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			seedExec(t, tour.database, "a design-gate change of the toured issue",
				`insert into design_gate_changes (issue, changed_at) values ($1, '2026-12-07T10:00:00Z')`, issue.Key)
			return tourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: tourPerson("alice")}
		},
	}}
}

var _ = AddTourSteps("issues", issuesTourSteps)

// issuesTourSteps are the route tour's steps of the issue routes: each route, the list with its
// cross-project filters and its route_status cut, the read with include= and with the Legion
// state a daemon recorded, and the patch of the design gates alone.
func issuesTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	onIssue := func(query url.Values, body func(*testing.T, *routeTour, tourIssue) any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			request := tourRequest{Path: map[string]string{"key": issue.Key}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"project": {tour.projectOf(t, tour.issue(t))}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "across projects, every filter", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{
					"project": {tour.projectOf(t, tour.issue(t)), tour.project(t)}, "status": {"backlog", "doing"},
					"label": {"tour"}, "priority": {"1", "none"}, "advances": {"none"}, "open": {"true"}, "moved": {"true"},
					"updated_from": {"2026-01-01T00:00:00Z"}, "updated_to": {"2099-01-01T00:00:00Z"},
					"closed_from": {"2026-01-01T00:00:00Z"}, "closed_to": {"2099-01-01T00:00:00Z"},
					"limit": {"10"}, "offset": {"0"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "the caller's pins", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"pinned": {"true"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "by an issue reference", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"ref": {tour.issue(t).Key}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "cut after the route_status filter", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"route_status": {"unknown"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/issues", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"project": tour.project(t), "title": "An issue the tour creates"}, As: alice}
			},
		},
		{
			// An import of a reference that already has its issue answers that issue, 200, with the
			// advice and suggestions a create writes (issue_create.go, the existing-issue arm).
			Method: http.MethodPost, Pattern: "/issues", Name: "an import of a reference already imported", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project, repo := tour.repository(t)
				body := map[string]any{"project": project, "external": repo + "#7", "title": "An issue the tour imports"}
				imported := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", body, "alice")
				if imported.Code != http.StatusCreated {
					t.Fatalf("import %s#7: %d %s", repo, imported.Code, imported.Body.String())
				}
				// The import's spec owes a settlement that writes after the import answers, as
				// tour.issue's does: one that lands between the two fingerprints of unknown-keys
				// would read as the refused request's.
				awaitSettled(t, tour.database, decodeBody[tourIssue](t, imported).Document)
				return tourRequest{Body: body, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/issues", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.projectOf(t, tour.issue(t))}, As: alice}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/map", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "its own row alone, with exclude=artifacts", Status: http.StatusOK,
			Setup: onIssue(url.Values{"exclude": {"artifacts"}}, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "with every include", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.ask(t, issue)
				return tourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"include": {"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			// The legion member of an issue whose project names a daemon that recorded it: a state
			// and a read, where every include's step answers its project's configured false body.
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "with the Legion state its daemon recorded", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.legionState(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{"include": {"legion"}}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Status: http.StatusOK,
			Setup: onIssue(nil, func(*testing.T, *routeTour, tourIssue) any {
				return map[string]any{"title": "The tour renamed this issue", "labels_add": []string{"tour"}}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "its design gates alone", Status: http.StatusOK,
			Setup: onIssue(nil, func(_ *testing.T, _ *routeTour, issue tourIssue) any {
				return map[string]any{"design_gates": []map[string]string{{"step": "spec", "artifact_id": issue.Document}}}
			}),
			Missing: issueMissing,
		},
		{
			// The answer to a write of needs_add carries needs_change beside the issue.
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "a blocked-by link added", Status: http.StatusOK,
			Setup: onIssue(nil, func(t *testing.T, tour *routeTour, _ tourIssue) any {
				return map[string]any{"needs_add": []string{tour.issue(t).Key}}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "move open descendants", Status: http.StatusOK,
			Setup: onIssue(nil, func(t *testing.T, tour *routeTour, issue tourIssue) any {
				tourStatusChild(t, tour, issue)
				return map[string]any{"status": "in_progress", "include_children": true}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "preview open descendant moves", Status: http.StatusOK,
			Setup: onIssue(nil, func(t *testing.T, tour *routeTour, issue tourIssue) any {
				tourStatusChild(t, tour, issue)
				return map[string]any{"status": "in_progress", "include_children": true, "dry_run": true}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/issues/{key}/claim", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.claim(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/claim", Status: http.StatusOK,
			Setup:   onIssue(nil, func(*testing.T, *routeTour, tourIssue) any { return map[string]any{} }),
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/collaborators", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.comment(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.subscribeToIssue(t, issue.Key)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{Path: map[string]string{"key": issue.Key, "session_id": tour.subscribeToIssue(t, issue.Key)}, As: alice}
			},
			Missing: issueMissing,
		},
	}
}

var _ = AddTourSteps("logs-issues", logsIssuesTourSteps)

// logsIssuesTourSteps are the route tour's steps of an issue's log, read whole and from a position,
// and of the pages of several issues' events.
func logsIssuesTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueEvents := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, Query: query, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Status: http.StatusOK,
			Setup:   issueEvents(nil),
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Name: "the newest page below a seq", Status: http.StatusOK,
			Setup:   issueEvents(url.Values{"before": {"1000"}, "limit": {"2"}, "offset": {"1"}}),
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/events/pages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				first, second := tour.issueOfEvents(t, 7), tour.issueOfEvents(t, 11)
				return tourRequest{Query: url.Values{
					"issue": {first, "MISSING-404", second}, "issue_before": {first + ":5"}, "events_limit": {"2"},
				}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("projects-issues", projectsIssuesTourSteps)

// projectsIssuesTourSteps are the route tour's steps of the delivery rank across projects and of a
// project's, of the near-copy checks and of the new-issue settings.
func projectsIssuesTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/delivery-rank", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				first, second := tour.project(t), tour.project(t)
				lower := seedLegionIssue(t, tour.database, first, 1, "Issue lower on the board", "b", nil, "")
				higher := seedLegionIssue(t, tour.database, second, 1, "Issue higher on the board", "a", nil, "")
				return tourRequest{Body: deliveryRankOrderRequest{Issues: []string{lower, higher}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/delivery-rank", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				returned := seedLegionIssue(t, tour.database, project, 1, "Returned issue holding a slot", "b", nil, "")
				starting := seedLegionIssue(t, tour.database, project, 2, "Starting issue waiting for a slot", "a", nil, "")
				return tourRequest{
					Path: map[string]string{"key": project},
					Body: deliveryRankRequest{
						Returned: []string{returned},
						Starting: []string{starting},
						Holding:  []string{returned},
						Waiting:  []string{starting},
					},
					As: alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/near-copy-checks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project, _ := tour.nearCopyCheck(t)
				return tourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"from": {"2026-01-01T00:00:00Z"}, "to": {"2099-01-01T00:00:00Z"}, "limit": {"10"}}, As: alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/near-copy-checks/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				_, id := tour.nearCopyCheck(t)
				return tourRequest{Path: map[string]string{"id": id}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NearCopyCheckNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/settings/new-issue", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
	}
}

var _ = AddTourSteps("role-holders", roleHoldersTourSteps)

// roleHoldersTourSteps are the route tour's steps of an issue's role holders: the read, the
// publication the issue's daemon makes, and that publication again naming the stored set in
// another order.
func roleHoldersTourSteps() []tourStep {
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return roleHolderPublication(tour.issue(t), tourHolders)
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Name: "the set it holds, in another order",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.publishRoleHolders(t, issue, tourHolders)
				return roleHolderPublication(issue, reversedTour(tourHolders))
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-session-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return roleHolderPublication(issue, tourSessionHolders(issue))
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Name: "the set it holds, in another order",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				holders := tourSessionHolders(issue)
				tour.publishRoleHolderSessionSet(t, issue, holders)
				return roleHolderPublication(issue, reversedTour(holders))
			},
			Missing: issueMissing,
		},
	}
}

var _ = AddTourSteps("status-writes", statusWritesTourSteps)

// statusWritesTourSteps are the route tour's steps of the marked status write: a person's move of
// a new issue to todo, fenced at the sequence the issue stands at, under a UUID of the step's own.
func statusWritesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/status-writes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			return tourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"status": "todo", "expected_sequence": readMarkedIssueState(t, tour.database, issue.Key).lastSeq,
				"write_id": uuid.NewString(),
			}, As: tourPerson("alice")}
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}

var _ = AddTourSteps("threads-issues", threadsIssuesTourSteps)

// threadsIssuesTourSteps are the route tour's steps of the handoffs: each route, and a phase's
// latest with its body.
func threadsIssuesTourSteps() []tourStep {
	alice := tourPerson("alice")
	// The session the tour's listener delivers to, writing under the shared agent token as an
	// agent's session does, naming itself in actor.
	recipient := tourBearer("agent-token")
	asRecipient := map[string]any{"kind": "session", "id": tourRecipient}
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	// on is a setup that makes the object param names with object and sends query, body and as.
	on := func(param string, object func(*testing.T, *routeTour) string, query url.Values, body any, as tourCaller) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{param: object(t, tour)}, Query: query, Body: body, As: as}
		}
	}
	issueKey := func(t *testing.T, tour *routeTour) string { return tour.issue(t).Key }
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/handoffs/{id}", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *routeTour) string { return tour.handoff(t, tour.issue(t)) }, nil, nil, alice),
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.HandoffNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.handoff(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs", Name: "a phase's latest, with its body", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.handoff(t, issue)
				tour.handoff(t, issue)
				return tourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"phase": {"plan"}, "sort": {"-version"}, "limit": {"1"}, "include": {"body"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/handoffs", Status: http.StatusCreated,
			Setup:   on("key", issueKey, nil, map[string]any{"actor": asRecipient, "phase": "plan", "body": `{"plan":"the tour"}`}, recipient),
			Missing: issueMissing,
		},
	}
}

var _ = AddDelegationComputationRows(map[string]bool{
	"POST /api/v1/projects/{key}/delivery-rank": true,
	"POST /api/v2/projects/{key}/delivery-rank": true,
	"POST /api/v1/delivery-rank":                true,
	"POST /api/v2/delivery-rank":                true,
})
