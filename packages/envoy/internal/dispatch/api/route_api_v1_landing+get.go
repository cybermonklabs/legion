package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/landing",
	Auth:        authAny,
	Description: "One page of the dashboard read cold, in one request in place of ten to twenty-two: {viewer, shell, page}. viewer is what GET /auth/whoami answers (event_head, kind, login), with that route's own refusals, 503 EVENT_HEAD_UNAVAILABLE while no event id is proven final and 503 EVENT_HEAD_READ_FAILED when the head could not be read, since the page resumes its event feed from that id. shell is what every page reads whatever its route: the inbox, the caller's pinned issues, the projects, the caller's agent state, the unread-reply count, the pending credential requests (null without a secrets broker), the two priority fault counts (what GET /api/v1/priorities?summary=true answers) and the agent list. page carries what the page ?page= names reads before it draws: issue (with ?key=), board (?project=), inbox, or document (?project= and ?slug=); any other value, and a page without the parameter it needs, is 400 LANDING_INPUT naming what it takes. An issue page opened at one of three tabs names it with ?tab=, and its page then carries that tab's own reads too: plan or verification, the plan's or the Verification document's artifact, text, blocks and read mark (tab_document), and conversation, the issue's asks with their threads (ask_threads) and its handoffs (handoffs), each null for every other tab; ?tab= on any other page, or with any other value, is 400 LANDING_INPUT naming the three. A landing of page=inbox names the Inbox's address and reading column under names of its own, each absent where the address holds its default: ?item= (the row the address names), ?assignee= (repeated: a login, unassigned, or everyone for every person; absent is the caller alone), ?agent= (one session's asks alone), ?section=needs-you, ?show= (inbox or dismissed), ?word= (repeated: each word of the search, lowercased), ?sort=, ?group=, ?filter= (repeated: <field>:<value> for each chosen value of priority, urgency, type and project), ?fold= (repeated: <login>:<band key> for each band a login folded under the grouping the address names, or <login>: for a login that folded none; the caller's are read, and a caller with none named reads Later alone folded) and ?column=1 (sent where the Inbox draws its reading column beside the list or opens ?item= in a reading view). Under ?show=dismissed (unless narrowed to asks alone by ?agent= or ?section=needs-you), its page carries in dismissed the first page of the caller's dismissed threads (GET /api/v1/me/replies?kind=reply,agent&state=dismissed), null otherwise or when that read failed. When ?column=1 is sent, its page names in opened the row the Inbox opens in its reading column at that address for the caller and carries in opened_reads what the column reads of that row, each null where ?column=1 is absent or no row opens; any of these names on another page, or with a value outside its words, is 400 LANDING_INPUT naming the name and its words. A document's text in page is in the form its text route serves the same request: under Dispatch-Asks: 1 markdown with none of an ask block's server-owned attributes, and without it the form kept for one release. Every part but the viewer is null when it could not be read or does not exist - an issue key that is no issue, a slug that is no document, a listener or GitHub that did not answer within a second - and the client then reads that part from the route it stands in for.",
	Handler:     (*server).getLanding,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.

	// The landing carries one person's inbox, their `me` state and their credential requests,
	// each read from a route that needs this scope (GET /api/v1/inbox, GET /api/v1/me/state,
	// GET /api/v1/credential-requests), so the landing needs it too: without it a project-scoped
	// agent token would be served one person's inbox.
	OAuthScopes: routeScopeSet{model.ScopePerson},
	// The landing describes the caller and the live services now, and its parts are the present
	// reads of the routes it stands for: it keeps no history (asOfCaller is whoami's alone).
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: "It answers in one read what the reads it stands for answer (landing.go names each part's route), through those reads' own loaders, and writes only what they write. Its issue page's results part reads as GET /api/v1/issues/{key}/results with no commit named reads: a read-only caller's read reads GitHub and stores nothing, and a writer's read stores what it read from GitHub, as that route does: the pull request heads of a result's commit (pull_request_heads), with the branch commits (branch_commits) and the attribution events (events) that come with them. Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context. Its document parts read the document service as GET /api/v1/artifacts/{id}/text and /blocks do: " + docsCompactionNote},
	Shape: routeShape{Status: http.StatusOK, Response: landingResponse{}, Params: landingQuery{}},
})
