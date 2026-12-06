package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The landing composes its answer out of the loaders the per-resource routes call, so each part
// of it must be exactly what the route it stands in for answers. This walk reads one issue
// landing and then reads every route behind it, and compares the two bodies part by part: a part
// that goes missing, or that drifts from its route, fails here rather than drawing a page that
// disagrees with the page the same dashboard draws from the routes themselves.
//
// The fake listener answers the interests and sessions reads, so the subscribers and the agents
// parts are lists on both sides rather than the 503 a deployment with no listener gives. The
// documents never settle during the test (settle), so the spec's versions, text and blocks are
// the ones this test's own requests wrote and cannot change between the landing read and the
// per-resource reads. The server serves an address beside its canonical one and served another
// before, and names all three as the router names them (whoamiOrigins), so the viewer's origins
// are a list on both sides rather than the key a server at one address leaves out.
func TestLandingAnswersWhatThePerResourceRoutesAnswer(t *testing.T) {
	t.Parallel()
	listenerURL, _ := newFakeListener(t,
		map[string][]string{"ses-1": {"notifications.dispatch.>"}},
		[]map[string]any{{"session_id": "ses-1", "title": "planner", "machine_id": "box-1", "last_seen": 100}})
	served, former := []string{"https://b.dispatch.example"}, []string{"https://old.dispatch.example"}
	// The GitHub stand-in the results tests read (resultsGitHubOptions): the project's repository
	// holds the commit a result is recorded at, so the results part carries a check with a
	// result, compared with what GitHub answers, on both sides.
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, map[string]bool{headCommit: true}, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	options.settle, options.envoyURL, options.servedOrigins, options.formerOrigins = time.Hour, listenerURL, served, former
	// The list the router builds of the three (routes: hostOrigins.origins), canonical first.
	options.whoamiOrigins = slices.Concat([]string{testServerURL}, served, former)
	handler, database, _ := newTestServer(t, options)
	createTestProject(t, handler, "LAND")
	// A second project with a source of its own: the issue page's sources are the sources of the
	// issue's own project, so a landing that read any other project's would answer this row here
	// and fail against what the route answers.
	createTestProject(t, handler, "OTHER")
	addArchitectureSource(t, database, "LAND", "legion/land")
	addArchitectureSource(t, database, "OTHER", "legion/other")
	// A default repository, so the projects part carries the member the issue header's repository
	// control reads its suggestion from (`default_repo`), which a project with none leaves out.
	setDefaultRepository(t, handler, "LAND", "acme/widgets")
	// The spec marks two requirements, so the coverage part carries requirements and gap lines
	// rather than the one line a spec that marks none earns.
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nThe landing reads this document.\n\n"+twoRequirements)
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "a comment the landing carries"}, "alice")
	// A reply of somebody else's under alice's comment, so the issue holds a thread alice has not
	// read and the threads part carries a row rather than the empty list.
	createThreadComment(t, handler, issue.Key,
		map[string]any{"body": "a reply alice has not read", "reply_to": root.ID}, "bob")
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Does the landing carry this ask?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	question := decodeBody[model.Ask](t, asked).ID
	// The plan and Verification documents, each a part of its own blocks, with a result recorded
	// against the Verification document's check, so the results part carries a row. The agent
	// decides once in the spec and once in choices.md, and alice asks a Change of each, so the
	// decision changes part carries the comments of both documents; alice decides in notes.md
	// herself, and no Change is asked of what a person decided, so that part reads nothing of it.
	owner := "/api/v1/issues/" + issue.Key
	plan := uploadDocument(t, handler, owner, "plan.md", ":::plan_task{#t1}\nThe landing reads the plan.\n:::\n")
	verification := uploadDocument(t, handler, owner, "verification.md", twoChecks)
	if recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	const specChoice, choice = "The landing reads the spec's own decisions.", "The landing reads every document's blocks."
	agentEdit(t, handler, issue.PrimaryArtifactID, 2, map[string]string{
		"op": "insert", "after": "end", "markdown": "## Decisions\n\n:::decision{#d1}\n" + specChoice + "\n:::\n",
	})
	choices := agentUploadDocument(t, handler, issue.Key, "choices.md", ":::decision{#c1}\n"+choice+"\n:::\n")
	notes := uploadDocument(t, handler, owner, "notes.md", ":::decision{#n1}\nAlice decides the notes herself.\n:::\n")
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body":   "Change this decision.",
		"anchor": map[string]any{"artifact": "spec", "quote": specChoice},
	}, "alice")
	change := createThreadComment(t, handler, issue.Key, map[string]any{
		"body":   "Change this decision.",
		"anchor": map[string]any{"artifact": choices.Artifact.Slug, "quote": choice},
	}, "alice")
	// A message on the issue, so the messages part carries a thread rather than the empty list.
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "a message the landing carries"}, "alice")
	if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state",
		map[string]any{"pinned": true}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("pin issue: status=%d body=%s", response.Code, response.Body.String())
	}
	// One fault of each kind, in two projects, so the priority summary counts work on both sides
	// rather than answering the sentence a deployment with no priority answers: the in-flight work
	// under no priority is OTHER's, so a summary narrowed to the issue's own project would count
	// none of it and fail against the rail's read, which narrows to no project.
	createTestPriority(t, handler, map[string]any{"id": "landing-goal", "title": "Landing goal"}, "alice")
	seedPriorityIssue(t, handler, "OTHER", "Work in flight under no priority", "in_progress", "", nil)
	seedPriorityIssue(t, handler, "LAND", "Priority work parked", "backlog", "", []string{"landing-goal"})

	landing := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key)

	// The viewer: GET /auth/whoami is the routes package's row and is not mounted on this mux,
	// so its two stable fields are checked by value and the head is checked for the one property
	// the page needs of it, that it is an event id the feed can resume from.
	var viewer landingViewer
	if err := json.Unmarshal(landing.Viewer, &viewer); err != nil {
		t.Fatalf("decode the landing's viewer %s: %v", landing.Viewer, err)
	}
	if viewer.Kind != "user" || viewer.Login != "alice" {
		t.Errorf("the landing's viewer = %+v, want kind user and login alice", viewer)
	}
	if head, err := strconv.ParseInt(viewer.EventHead, 10, 64); err != nil || head < 0 {
		t.Errorf("the landing's event_head = %q, want the decimal id the event feed resumes from", viewer.EventHead)
	}
	// Its origins are the ones whoami names the same caller: a cold page reads its viewer here and
	// no whoami, and reads a dashboard link at any of them as a reference only once it holds them.
	// GET /api/v1/whoami names the list GET /auth/whoami names (Deps.WhoamiOrigins), which routes'
	// TestTheAPIWhoamiMatchesAuthWhoamiThroughTheRouter holds equal through the router, where
	// /auth/whoami is mounted. Both are read by key, so a viewer that leaves the key out fails
	// here by what it answers.
	type namedOrigins struct {
		Origins []string `json:"origins"`
	}
	var viewerOrigins namedOrigins
	if err := json.Unmarshal(landing.Viewer, &viewerOrigins); err != nil {
		t.Fatalf("decode the landing's viewer %s: %v", landing.Viewer, err)
	}
	whoami := decodeBody[namedOrigins](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, "alice"))
	if len(whoami.Origins) == 0 {
		t.Fatalf("GET /api/v1/whoami names no origins on a server with a served and a former address")
	}
	if !slices.Equal(viewerOrigins.Origins, whoami.Origins) {
		t.Errorf("the landing's viewer origins = %v, want %v, the origins whoami names alice", viewerOrigins.Origins, whoami.Origins)
	}

	page := landing.partOf(t, "issue")
	spec := documentOf(t, page)
	for _, part := range []struct {
		part  string
		body  json.RawMessage
		route string
	}{
		{"shell.inbox", landing.Shell["inbox"], "/api/v1/inbox"},
		{"shell.pinned_issues", landing.Shell["pinned_issues"], "/api/v1/issues?pinned=true"},
		{"shell.projects", landing.Shell["projects"], "/api/v1/projects"},
		{"shell.agent_states", landing.Shell["agent_states"], "/api/v1/me/agents/state"},
		// Null on both sides: newTestServer configures no broker. The list itself, read from a
		// broker, is TestLandingCredentialRequestsAreTheValuesTheRouteRelays' row.
		{"shell.credential_requests", landing.Shell["credential_requests"], "/api/v1/credential-requests?approver=me"},
		{"shell.priority_summary", landing.Shell["priority_summary"], "/api/v1/priorities?summary=true"},
		{"shell.agents", landing.Shell["agents"], "/api/v1/agents"},
		{"page.issue.issue", page["issue"], "/api/v1/issues/" + issue.Key},
		{"page.issue.user_state", page["user_state"], "/api/v1/me/state"},
		{"page.issue.comments", page["comments"], "/api/v1/issues/" + issue.Key + "/comments"},
		{"page.issue.messages", page["messages"], "/api/v1/issues/" + issue.Key + "/messages"},
		// With no thread: the reader the dashboard seeds this part for asks for none.
		{"page.issue.asks", page["asks"], "/api/v1/issues/" + issue.Key + "/asks?state=all"},
		{"page.issue.open_asks", page["open_asks"], "/api/v1/issues/" + issue.Key + "/asks?state=open"},
		{"page.issue.results", page["results"], "/api/v1/issues/" + issue.Key + "/results"},
		{"page.issue.subscribers", page["subscribers"], "/api/v1/issues/" + issue.Key + "/subscribers"},
		{"page.issue.decisions", page["decisions"], "/api/v1/issues/" + issue.Key + "/decisions"},
		{"page.issue.coverage", page["coverage"], "/api/v1/issues/" + issue.Key + "/coverage"},
		{"page.issue.architecture_sources", page["architecture_sources"], "/api/v1/projects/LAND/architecture-sources"},
		{"page.issue.document.artifact", spec["artifact"], "/api/v1/artifacts/" + issue.PrimaryArtifactID},
		{"page.issue.document.text", spec["text"], "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text"},
		{"page.issue.document.blocks", spec["blocks"], "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/blocks"},
		{"page.issue.document.read", spec["read"], "/api/v1/me/documents/" + issue.PrimaryArtifactID + "/read"},
	} {
		assertSameJSON(t, part.part, part.body, getBody(t, handler, part.route))
	}

	// The parts that name what the issue page draws by reference (landing_names.go), each entry
	// what its own route answers, held here before any write below moves what they read:
	// TestLandingCarriesWhatItsPagesNameAsTheirRoutesAnswer holds each to its route on a page whose
	// texts cite issues and documents; here they hold on this page's.
	cited, targets, threadReads := assertNamesAnswerTheirRoutes(t, handler, "issue", page)
	if !slices.ContainsFunc(cited.Issues, func(entry landingCitedEntry) bool { return entry.Key == issue.Key }) {
		t.Errorf("page.issue.cited.issues names %v, want the page's own issue %s, which its outline names", cited.Issues, issue.Key)
	}
	if !slices.ContainsFunc(targets, func(entry landingTargetsEntry) bool {
		return entry.Ref == "dispatch://"+issue.Key+"/comment/"+root.ID
	}) {
		t.Errorf("page.issue.reference_targets names no entry for alice's comment %s", root.ID)
	}
	if len(threadReads.Comments) != 1 {
		t.Errorf("page.issue.thread_reads.comments holds %d threads, want alice's one unread comment thread", len(threadReads.Comments))
	}

	// The results carry the check and its result, or the row above compares nothing.
	var results issueResults
	if err := json.Unmarshal(page["results"], &results); err != nil {
		t.Fatalf("decode the landing's page.issue.results %s: %v", page["results"], err)
	}
	if len(results.Checks) == 0 || len(results.Checks[0].Results) != 1 {
		t.Fatalf("the landing's page.issue.results = %s, want the check k1 and its one result", page["results"])
	}

	// The role documents' blocks: plan and Verification, in that order, each what its own blocks
	// route answers.
	var roleBlocks []struct {
		ArtifactID string          `json:"artifact_id"`
		Blocks     json.RawMessage `json:"blocks"`
	}
	if err := json.Unmarshal(page["document_blocks"], &roleBlocks); err != nil {
		t.Fatalf("decode the landing's page.issue.document_blocks %s: %v", page["document_blocks"], err)
	}
	wantRoles := []string{plan.Artifact.ID, verification.Artifact.ID}
	if len(roleBlocks) != len(wantRoles) {
		t.Fatalf("the landing's page.issue.document_blocks = %s, want the plan's and the Verification document's", page["document_blocks"])
	}
	for index, id := range wantRoles {
		if roleBlocks[index].ArtifactID != id {
			t.Errorf("page.issue.document_blocks[%d] is %s, want %s", index, roleBlocks[index].ArtifactID, id)
		}
		assertSameJSON(t, fmt.Sprintf("page.issue.document_blocks[%d].blocks", index), roleBlocks[index].Blocks,
			getBody(t, handler, "/api/v1/artifacts/"+id+"/blocks"))
	}

	// The comments of each document a decision the agent made stands in, the spec and choices.md,
	// each under its document and each what the comments route answers for that document; none of
	// notes.md, whose one decision is alice's own.
	var changes []struct {
		ArtifactID string          `json:"artifact_id"`
		Comments   json.RawMessage `json:"comments"`
	}
	if err := json.Unmarshal(page["decision_changes"], &changes); err != nil {
		t.Fatalf("decode the landing's page.issue.decision_changes %s: %v", page["decision_changes"], err)
	}
	changed := make([]string, len(changes))
	for index, document := range changes {
		changed[index] = document.ArtifactID
		part := fmt.Sprintf("page.issue.decision_changes[%d].comments", index)
		if string(document.Comments) == "[]" || string(document.Comments) == "null" {
			t.Errorf("%s = %s, want the Change asked of the decision in %s", part, document.Comments, document.ArtifactID)
		}
		assertSameJSON(t, part, document.Comments,
			getBody(t, handler, "/api/v1/issues/"+issue.Key+"/comments?artifact="+document.ArtifactID))
	}
	if want := []string{issue.PrimaryArtifactID, choices.Artifact.ID}; !slices.Equal(slices.Sorted(slices.Values(changed)), slices.Sorted(slices.Values(want))) {
		t.Errorf("page.issue.decision_changes names %v, want the spec %s and choices.md %s, the documents the agent's decisions stand in, and not notes.md %s",
			changed, issue.PrimaryArtifactID, choices.Artifact.ID, notes.Artifact.ID)
	}

	// The caller's unread threads of the issue: every field but as_of, the database time of the
	// snapshot each read took, which is a different moment on the two reads by design
	// (listMyReplies). The route's answer must hold the thread, or the comparison proves nothing.
	threads := getBody(t, handler, "/api/v1/me/replies?issue="+issue.Key+"&state=unread")
	var unreadThreads model.MyRepliesResponse
	if err := json.Unmarshal(threads, &unreadThreads); err != nil {
		t.Fatalf("decode GET /api/v1/me/replies?issue=%s&state=unread %s: %v", issue.Key, threads, err)
	}
	if len(unreadThreads.Rows) != 1 || unreadThreads.Rows[0].ThreadID != root.ID {
		t.Fatalf("GET /api/v1/me/replies?issue=%s&state=unread answered %s, want alice's one comment thread %s",
			issue.Key, threads, root.ID)
	}
	assertSameJSONExcept(t, "page.issue.threads", page["threads"], threads, "as_of")

	// The unread-reply count is one field of one route's answer, not a whole body: the landing
	// carries the total of a one-row read, which is the number the Inbox badge shows.
	unread := decodeBody[struct {
		Total int `json:"total"`
	}](t, dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&limit=1", nil, "alice"))
	var carried int
	if err := json.Unmarshal(landing.Shell["unread_replies"], &carried); err != nil {
		t.Fatalf("decode the landing's unread_replies %s: %v", landing.Shell["unread_replies"], err)
	}
	if carried != unread.Total {
		t.Errorf("the landing's unread_replies = %d, want the %d its route counts", carried, unread.Total)
	}

	// The tabs whose own reads a landing carries, each read at a landing of its own. The plan's
	// and the Verification document's reads are what the same four routes answer for that
	// document, as the primary document's are above, and its blocks are that part's alone: the
	// role documents' list leaves them out, as it leaves out the primary document's. A handoff is
	// recorded first, so the Conversation's handoffs part carries a row rather than the empty list.
	recordedHandoff(t, handler, issue.Key, "plan", `{"summary": "a handoff the landing carries"}`)
	for _, tab := range []struct{ name, document string }{
		{"plan", plan.Artifact.ID},
		{"verification", verification.Artifact.ID},
	} {
		tabPage := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key+"&tab="+tab.name).partOf(t, "issue")
		document := membersOf(t, "page.issue.tab_document", tabPage["tab_document"])
		for _, part := range []struct{ member, route string }{
			{"artifact", "/api/v1/artifacts/" + tab.document},
			{"text", "/api/v1/artifacts/" + tab.document + "/text"},
			{"blocks", "/api/v1/artifacts/" + tab.document + "/blocks"},
			{"read", "/api/v1/me/documents/" + tab.document + "/read"},
		} {
			assertSameJSON(t, fmt.Sprintf("page.issue.tab_document.%s (tab=%s)", part.member, tab.name),
				document[part.member], getBody(t, handler, part.route))
		}
		var listed []struct {
			ArtifactID string `json:"artifact_id"`
		}
		if err := json.Unmarshal(tabPage["document_blocks"], &listed); err != nil {
			t.Fatalf("decode the landing's page.issue.document_blocks (tab=%s) %s: %v", tab.name, tabPage["document_blocks"], err)
		}
		listedIDs := make([]string, len(listed))
		for index, blocks := range listed {
			listedIDs[index] = blocks.ArtifactID
		}
		if len(listedIDs) != len(wantRoles)-1 || slices.Contains(listedIDs, tab.document) {
			t.Errorf("page.issue.document_blocks (tab=%s) lists %v, want the other role document and not %s, whose blocks tab_document carries",
				tab.name, listedIDs, tab.document)
		}
		// The Conversation's parts are read for its own landing alone, and are null in every
		// other.
		for _, member := range []string{"ask_threads", "handoffs"} {
			if string(tabPage[member]) != "null" {
				t.Errorf("a landing at tab=%s carries page.issue.%s = %s, want null", tab.name, member, tabPage[member])
			}
		}
	}
	conversation := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key+"&tab=conversation").partOf(t, "issue")
	askThreads := getBody(t, handler, "/api/v1/issues/"+issue.Key+"/asks?state=all&thread=1")
	var threadedAsks []struct {
		Thread json.RawMessage `json:"thread"`
	}
	if err := json.Unmarshal(askThreads, &threadedAsks); err != nil {
		t.Fatalf("decode GET /api/v1/issues/%s/asks?state=all&thread=1 %s: %v", issue.Key, askThreads, err)
	}
	if len(threadedAsks) != 1 || len(threadedAsks[0].Thread) == 0 {
		t.Fatalf("GET /api/v1/issues/%s/asks?state=all&thread=1 answered %s, want the one ask with its thread", issue.Key, askThreads)
	}
	assertSameJSON(t, "page.issue.ask_threads", conversation["ask_threads"], askThreads)
	assertSameJSON(t, "page.issue.asks (tab=conversation)", conversation["asks"],
		getBody(t, handler, "/api/v1/issues/"+issue.Key+"/asks?state=all"))
	handoffs := getBody(t, handler, "/api/v1/issues/"+issue.Key+"/handoffs")
	var listedHandoffs []json.RawMessage
	if err := json.Unmarshal(handoffs, &listedHandoffs); err != nil || len(listedHandoffs) == 0 {
		t.Fatalf("GET /api/v1/issues/%s/handoffs answered %s, want the handoff recorded above (%v)", issue.Key, handoffs, err)
	}
	assertSameJSON(t, "page.issue.handoffs", conversation["handoffs"], handoffs)
	if string(conversation["tab_document"]) != "null" {
		t.Errorf("a landing at tab=conversation carries page.issue.tab_document = %s, want null", conversation["tab_document"])
	}
	// A landing that names no tab carries none of the tabs' parts.
	for _, member := range []string{"tab_document", "ask_threads", "handoffs"} {
		if string(page[member]) != "null" {
			t.Errorf("an issue landing with no tab carries page.issue.%s = %s, want null", member, page[member])
		}
	}

	// The three pages the issue landing does not answer are null, so a client reading the wrong
	// member finds nothing rather than another page's data.
	for _, member := range []string{"board", "inbox", "document"} {
		if answered, held := landing.Page[member]; held && string(answered) != "null" {
			t.Errorf("an issue landing's page.%s = %s, want null", member, answered)
		}
	}

	// The Inbox's landing carries what its reading column reads of the row it opens
	// (page.inbox.opened_reads): each field what its route answers, each id the one that route's
	// path names, and every field the row's column does not read null. Each row is opened by the
	// address's item, among every person's rows: a question written as a decision block of the
	// spec, which opens the spec; alice's comment anchored in choices.md, which opens that
	// document; her message on the issue; the thread of her ask on an issue bob holds; and
	// her message to ses-1. Somebody else writes in each thread after the issue's landing above,
	// which is what puts the thread in her Inbox. Her ask waits on bob, the issue's assignee, so
	// her Inbox lists its thread as one of hers: an ask that waited on her would be listed as
	// the ask itself. A question in no document reads nothing beyond its row.
	specBlocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(specBlocks) == 0 {
		t.Fatalf("the spec %s has no block to write a decision as", issue.PrimaryArtifactID)
	}
	decided := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Which block does the landing open?"}, "alice")
	if decided.Code != http.StatusCreated {
		t.Fatalf("create the decision's ask: status=%d body=%s", decided.Code, decided.Body.String())
	}
	decision := decodeBody[model.Ask](t, decided).ID
	// Tied to the spec's first block as TestLandingCarriesTheTextInTheFormItsRequestReads ties an
	// ask to its block: settlement, which indexes a document's ask blocks, never runs here.
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set block_id = $2, block_artifact_id = $3 where id = $1
	`, decision, specBlocks[0].ID, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("write the decision's ask as the spec's first block: %v", err)
	}
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "Changed as asked.", "reply_to": change.ID}, "bob")
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "a reply to alice's message", "in_reply_to": message.ID}, "bob")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "It carries the ask.", "ask_id": question}, "bob")
	// Bob reads his own replies once, which signs him in, so the issue can be assigned to him.
	getMyReplies(t, handler, "bob", "")
	bobs := createSpecIssue(t, handler, "LAND", "# Bob's\n\nAn issue bob holds.\n")
	assignIssue(t, handler, bobs.Key, "bob")
	handed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+bobs.Key+"/asks",
		map[string]any{"question": "Does the landing read this thread?"}, "alice")
	if handed.Code != http.StatusCreated {
		t.Fatalf("create the ask on bob's issue: status=%d body=%s", handed.Code, handed.Body.String())
	}
	threaded := decodeBody[model.Ask](t, handed).ID
	createThreadComment(t, handler, bobs.Key, map[string]any{"body": "Read it, please.", "ask_id": threaded}, "alice")
	createThreadComment(t, handler, bobs.Key, map[string]any{"body": "It reads it.", "ask_id": threaded}, "bob")
	sent := postAgentMessage(t, handler, "ses-1", map[string]any{"body": "Does the landing read this conversation?", "delivery": "btw"}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("message ses-1: status=%d body=%s", sent.Code, sent.Body.String())
	}
	direct := decodeBody[model.Message](t, sent).ID
	if replied := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+direct+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "ses-1"}, "attempt": 1, "body": "It does.",
	}); replied.Code != http.StatusCreated {
		t.Fatalf("ses-1 answers alice: status=%d body=%s", replied.Code, replied.Body.String())
	}
	issueRoute, specRoute := "/api/v1/issues/"+issue.Key, "/api/v1/artifacts/"+issue.PrimaryArtifactID
	choicesRoute := "/api/v1/artifacts/" + choices.Artifact.ID
	for _, opened := range []struct {
		name, item string
		// keys are the ids the part names, and routes the route each field it reads stands in
		// for; every other member of the part is null.
		keys, routes map[string]string
	}{
		{"a question written as a decision block", decision,
			map[string]string{"issue_key": issue.Key, "artifact_id": issue.PrimaryArtifactID},
			map[string]string{
				"issue": issueRoute, "artifact": specRoute, "text": specRoute + "/text", "blocks": specRoute + "/blocks",
				"asks": issueRoute + "/asks?state=all",
			}},
		{"a comment thread anchored in a document", "reply:" + change.ID,
			map[string]string{"issue_key": issue.Key, "artifact_id": choices.Artifact.ID},
			map[string]string{
				"issue": issueRoute, "artifact": choicesRoute, "text": choicesRoute + "/text", "blocks": choicesRoute + "/blocks",
				"asks": issueRoute + "/asks?state=all", "comments": issueRoute + "/comments",
			}},
		{"a message thread", "reply:" + message.ID,
			map[string]string{"issue_key": issue.Key},
			map[string]string{"issue": issueRoute, "messages": issueRoute + "/messages"}},
		{"an ask's thread", "reply:" + threaded, nil,
			map[string]string{"ask_thread": "/api/v1/asks/" + threaded}},
		{"an agent's thread", "agent:" + direct,
			map[string]string{"session_id": "ses-1"},
			map[string]string{"agent_messages": "/api/v1/agents/ses-1/messages"}},
	} {
		target := "/api/v1/landing?" + url.Values{"page": {landingPageInbox}, "assignee": {"everyone"}, "item": {opened.item}, "column": {"1"}}.Encode()
		inbox := readLanding(t, handler, target).partOf(t, "inbox")
		if want := strconv.Quote(opened.item); string(inbox["opened"]) != want {
			t.Fatalf("GET %s: page.inbox.opened = %s, want %s, %s", target, inbox["opened"], want, opened.name)
		}
		reads := membersOf(t, "page.inbox.opened_reads ("+opened.name+")", inbox["opened_reads"])
		for _, member := range slices.Concat(slices.Collect(maps.Keys(opened.keys)), slices.Collect(maps.Keys(opened.routes))) {
			if _, held := reads[member]; !held {
				t.Errorf("page.inbox.opened_reads (%s) holds no %s", opened.name, member)
			}
		}
		for _, member := range slices.Sorted(maps.Keys(reads)) {
			part := fmt.Sprintf("page.inbox.opened_reads.%s (%s)", member, opened.name)
			if key, named := opened.keys[member]; named {
				if string(reads[member]) != strconv.Quote(key) {
					t.Errorf("%s = %s, want %q", part, reads[member], key)
				}
				continue
			}
			if route, read := opened.routes[member]; read {
				assertSameJSON(t, part, reads[member], getBody(t, handler, route))
				continue
			}
			if string(reads[member]) != "null" {
				t.Errorf("%s = %s, want null: the column does not read it for this row", part, reads[member])
			}
		}
	}
	plain := "/api/v1/landing?" + url.Values{"page": {landingPageInbox}, "assignee": {"everyone"}, "item": {question}, "column": {"1"}}.Encode()
	if reads := readLanding(t, handler, plain).partOf(t, "inbox")["opened_reads"]; string(reads) != "null" {
		t.Errorf("GET %s: page.inbox.opened_reads = %s, want null: the column draws a question in no document from its row", plain, reads)
	}
	// Without column=1 the same decision-block address runs no pick and leaves both opened and
	// opened_reads null.
	noColumn := "/api/v1/landing?" + url.Values{"page": {landingPageInbox}, "assignee": {"everyone"}, "item": {decision}}.Encode()
	noColumnInbox := readLanding(t, handler, noColumn).partOf(t, "inbox")
	if string(noColumnInbox["opened"]) != "null" || string(noColumnInbox["opened_reads"]) != "null" {
		t.Errorf("GET %s: opened=%s opened_reads=%s, want both null without column=1",
			noColumn, noColumnInbox["opened"], noColumnInbox["opened_reads"])
	}
}

// agentUploadDocument uploads content as the issue's new document name through the agent's
// session, as agentUploadAs does, and answers what the upload made: a `decision` block the agent
// writes is a decision a Change can be asked of (landingChangeDocumentIDs), which one a person
// writes is not.
func agentUploadDocument(t *testing.T, handler http.Handler, issueKey, name, content string) uploadedArtifact {
	t.Helper()
	path := "/api/v1/issues/" + issueKey + "/artifacts"
	response := sessionRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": name, "content": content, "actor": sessionActor(),
		"precondition": uploadBaseNamed(t, handler, path, name),
	})
	requireAgentWrite(t, "the agent's "+name, response, http.StatusCreated)
	return decodeBody[uploadedArtifact](t, response)
}

// landingCitedEntry is one entry of a landing's cited part as a test reads it: the key or the
// project and slug it names, and the summary it carries.
type landingCitedEntry struct {
	Key     string          `json:"key"`
	Project string          `json:"project"`
	Slug    string          `json:"slug"`
	Summary json.RawMessage `json:"summary"`
}

// landingTargetsEntry is one entry of the issue page's reference_targets part as a test reads it.
type landingTargetsEntry struct {
	Ref     string          `json:"ref"`
	Targets json.RawMessage `json:"targets"`
}

// landingThreadReadsBody is the issue page's thread_reads part as a test reads it.
type landingThreadReadsBody struct {
	Asks     []json.RawMessage `json:"asks"`
	Comments []json.RawMessage `json:"comments"`
}

// assertNamesAnswerTheirRoutes fails for each entry of the names parts of the landing's page
// (members, the page's members) that is not what its own route answers, and answers the parts
// as read: each summary of cited is GET /api/v1/issues/{key}/summary or GET
// /api/v1/projects/{project}/artifacts/{slug}/summary at the key or the project and slug the entry
// names; on the issue page, each entry of reference_targets is GET
// /api/v1/reference-targets?ref=<ref>&cites=1 at the address it names, each thread of thread_reads
// is GET /api/v1/asks/{id} or GET /api/v1/comments/{id} at its own id, and each thread of messages
// is GET /api/v1/issues/{key}/messages/{id} at its root's, the by-id read the page seeds it under.
// It fails where cited is left out, and on the issue page where thread_reads is, so a page that
// carries none of them proves nothing here.
func assertNamesAnswerTheirRoutes(t *testing.T, handler http.Handler, page string, members map[string]json.RawMessage) (
	cited struct{ Issues, Documents []landingCitedEntry }, targets []landingTargetsEntry, threads landingThreadReadsBody,
) {
	t.Helper()
	if err := json.Unmarshal(members["cited"], &cited); err != nil || members["cited"] == nil {
		t.Fatalf("decode the landing's page.%s.cited %s: %v", page, members["cited"], err)
	}
	for index, entry := range cited.Issues {
		assertSameJSON(t, fmt.Sprintf("page.%s.cited.issues[%d] (%s)", page, index, entry.Key), entry.Summary,
			getBody(t, handler, "/api/v1/issues/"+entry.Key+"/summary"))
	}
	for index, entry := range cited.Documents {
		assertSameJSON(t, fmt.Sprintf("page.%s.cited.documents[%d] (%s/%s)", page, index, entry.Project, entry.Slug), entry.Summary,
			getBody(t, handler, "/api/v1/projects/"+entry.Project+"/artifacts/"+entry.Slug+"/summary"))
	}
	if page != "issue" {
		return cited, nil, threads
	}
	if raw := members["reference_targets"]; raw != nil {
		if err := json.Unmarshal(raw, &targets); err != nil {
			t.Fatalf("decode the landing's page.issue.reference_targets %s: %v", raw, err)
		}
	}
	for _, entry := range targets {
		route := "/api/v1/reference-targets?" + url.Values{"ref": {entry.Ref}, "cites": {"1"}}.Encode()
		assertSameJSON(t, "page.issue.reference_targets ("+entry.Ref+")",
			json.RawMessage(`{"targets":`+string(entry.Targets)+`}`), getBody(t, handler, route))
	}
	if err := json.Unmarshal(members["thread_reads"], &threads); err != nil || members["thread_reads"] == nil {
		t.Fatalf("decode the landing's page.issue.thread_reads %s: %v", members["thread_reads"], err)
	}
	for index, read := range threads.Asks {
		var thread struct {
			Ask struct {
				ID string `json:"id"`
			} `json:"ask"`
		}
		if err := json.Unmarshal(read, &thread); err != nil {
			t.Fatalf("decode page.issue.thread_reads.asks[%d] %s: %v", index, read, err)
		}
		assertSameJSON(t, fmt.Sprintf("page.issue.thread_reads.asks[%d]", index), read, getBody(t, handler, "/api/v1/asks/"+thread.Ask.ID))
	}
	for index, read := range threads.Comments {
		var thread struct {
			Comment struct {
				ID string `json:"id"`
			} `json:"comment"`
		}
		if err := json.Unmarshal(read, &thread); err != nil {
			t.Fatalf("decode page.issue.thread_reads.comments[%d] %s: %v", index, read, err)
		}
		assertSameJSON(t, fmt.Sprintf("page.issue.thread_reads.comments[%d]", index), read, getBody(t, handler, "/api/v1/comments/"+thread.Comment.ID))
	}
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(members["issue"], &issue); err != nil {
		t.Fatalf("decode the landing's page.issue.issue %s: %v", members["issue"], err)
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(members["messages"], &messages); err != nil {
		t.Fatalf("decode the landing's page.issue.messages %s: %v", members["messages"], err)
	}
	for index, read := range messages {
		var thread struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		if err := json.Unmarshal(read, &thread); err != nil {
			t.Fatalf("decode page.issue.messages[%d] %s: %v", index, read, err)
		}
		assertSameJSON(t, fmt.Sprintf("page.issue.messages[%d] as its own route", index), read,
			getBody(t, handler, "/api/v1/issues/"+issue.Key+"/messages/"+thread.Message.ID))
	}
	return cited, targets, threads
}

// What a page names by reference rides in its landing (landing_names.go), each entry what its own
// route answers. The issue page's spec cites a project document, a comment's reply and a message
// cite an issue by its key, a plan task's words cite that issue's spec, and an ask thread and a
// comment thread wait unread on alice; the document's own text cites the issue, and the issue's
// spec cites the document, so its page's Referenced by row does too; and alice's Inbox lists the
// comment thread whose reply cites the issue. So each page's cited part carries an issue and,
// where its texts cite one, a document; the issue page's reference_targets carries the plan task
// with the spec its words cite; and its thread_reads carries both threads.
func TestLandingCarriesWhatItsPagesNameAsTheirRoutesAnswer(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, handler, "LAND")
	cited := createSpecIssue(t, handler, "LAND", "# Cited\n\nThe issue the others cite.\n")
	rollout := createProjectDocument(t, handler, "LAND", "rollout.md", "# Rollout\n\nCut as "+cited.Key+" counts it.\n")
	rolloutRef := "dispatch://LAND/artifact/" + rollout.Slug
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nRead as "+rolloutRef+" says.\n\n"+twoRequirements)
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "plan.md", ":::plan_task{#t1}\nDone when dispatch://"+cited.Key+"/spec holds.\n:::\n")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Which issue counts the waves?"}, "alice")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "It is " + cited.Key + ".", "reply_to": root.ID}, "bob")
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "Measured in " + cited.Key + "."}, "alice")
	// Alice's ask waits on bob, the issue's assignee, so her threads list its thread as one of hers.
	getMyReplies(t, handler, "bob", "")
	assignIssue(t, handler, issue.Key, "bob")
	asked := dispatchRequest(t, handler, http.MethodPost, owner+"/asks", map[string]any{"question": "Does it count?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	question := decodeBody[model.Ask](t, asked).ID
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "It counts.", "ask_id": question}, "bob")

	page := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key).partOf(t, "issue")
	issueCited, targets, threads := assertNamesAnswerTheirRoutes(t, handler, "issue", page)
	keys := make([]string, len(issueCited.Issues))
	for index, entry := range issueCited.Issues {
		keys[index] = entry.Key
	}
	if !slices.Equal(keys, []string{issue.Key, cited.Key}) {
		t.Errorf("page.issue.cited.issues names %v, want the page's own issue %s and the issue its texts cite, %s", keys, issue.Key, cited.Key)
	}
	if len(issueCited.Documents) != 1 || issueCited.Documents[0].Slug != rollout.Slug {
		t.Errorf("page.issue.cited.documents = %+v, want rollout.md, which the spec cites", issueCited.Documents)
	}
	task := "dispatch://" + issue.Key + "/artifact/plan-md#b-t1"
	index := slices.IndexFunc(targets, func(entry landingTargetsEntry) bool { return entry.Ref == task })
	if index < 0 {
		t.Fatalf("page.issue.reference_targets names no entry for the plan task %s", task)
	}
	var members []model.ReferenceTarget
	if err := json.Unmarshal(targets[index].Targets, &members); err != nil {
		t.Fatalf("decode the plan task's entry %s: %v", targets[index].Targets, err)
	}
	if len(members) != 2 || members[1].Ref != "dispatch://"+cited.Key+"/spec" {
		t.Errorf("the plan task's entry = %s, want its member and the spec its words cite", targets[index].Targets)
	}
	if len(threads.Asks) != 1 || len(threads.Comments) != 1 {
		t.Errorf("page.issue.thread_reads = %d asks and %d comments, want alice's ask thread and her comment thread", len(threads.Asks), len(threads.Comments))
	}

	document := readLanding(t, handler, "/api/v1/landing?page=document&project=LAND&slug="+rollout.Slug).partOf(t, "document")
	documentCited, _, _ := assertNamesAnswerTheirRoutes(t, handler, "document", document)
	if len(documentCited.Issues) != 1 || documentCited.Issues[0].Key != cited.Key ||
		len(documentCited.Documents) != 1 || documentCited.Documents[0].Slug != rollout.Slug {
		t.Errorf("page.document.cited = %+v, want %s, which the text cites, and rollout.md, which its Referenced by row cites", documentCited, cited.Key)
	}

	inbox := readLanding(t, handler, "/api/v1/landing?page=inbox").partOf(t, "inbox")
	inboxCited, _, _ := assertNamesAnswerTheirRoutes(t, handler, "inbox", inbox)
	if !slices.ContainsFunc(inboxCited.Issues, func(entry landingCitedEntry) bool { return entry.Key == cited.Key }) {
		t.Errorf("page.inbox.cited.issues = %+v, want %s, which the newest reply of alice's comment thread cites", inboxCited.Issues, cited.Key)
	}
}

// An issue whose outline names a comment, a message and an ask but no block - its spec is prose
// alone, which holds no typed block, and it has no other document - lands whole, and each entry
// of its reference_targets part is what GET /api/v1/reference-targets?ref=<address>&cites=1
// answers. The members' read answers no whole texts where no address names a live block
// (readReferenceTargets), and the part once read each address's whole text off that answer by
// index, which panicked the server on the landing of every such issue.
func TestLandingOfAnIssueThatNamesNoBlockCarriesItsTargetsAsTheirRouteAnswers(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, handler, "LAND")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nA spec of prose alone.\n")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Which wave is this?"}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The second wave."}, "alice")
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Does it count?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	question := decodeBody[model.Ask](t, asked).ID

	page := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key).partOf(t, "issue")
	_, targets, _ := assertNamesAnswerTheirRoutes(t, handler, "issue", page)
	named := make([]string, len(targets))
	for index, entry := range targets {
		named[index] = entry.Ref
		var members []model.ReferenceTarget
		if err := json.Unmarshal(entry.Targets, &members); err != nil || len(members) == 0 {
			t.Fatalf("decode the entry of %s in page.issue.reference_targets %s: %v", entry.Ref, entry.Targets, err)
		}
		// A block among the addresses would read whole texts, and the row would prove nothing.
		if members[0].Kind == "block" {
			t.Errorf("page.issue.reference_targets names the block %s, want no block", entry.Ref)
		}
	}
	for _, address := range []string{
		"dispatch://" + issue.Key + "/ask/" + question,
		"dispatch://" + issue.Key + "/comment/" + comment.ID,
		"dispatch://" + issue.Key + "/message/" + message.ID,
	} {
		if !slices.Contains(named, address) {
			t.Errorf("page.issue.reference_targets names %v, want an entry for %s", named, address)
		}
	}
}

// A typed block whose id holds a byte text.EncodeBlockID encodes - the `_` of ship_it - is one the
// outline names under the address its blockFragment writes, `#b-ship%5Fit` (addDocumentBlocks in
// web/src/features/issue-page/tree-drafts.ts), so the issue page's reference_targets part carries
// its entry under that address, and the entry is what GET
// /api/v1/reference-targets?ref=<address>&cites=1 answers. The spec's callout and the plan's task
// are both such blocks, one of the page's own document and one of a document of document_blocks.
func TestLandingNamesABlockWhoseIDItEncodesByTheAddressThePageAsksFor(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, handler, "LAND")
	issue := createSpecIssue(t, handler, "LAND", shipIt("Ship it.")+"\n\nOther paragraph.\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", ":::plan_task{#ship_it}\nShip the plan.\n:::\n")

	page := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key).partOf(t, "issue")
	_, targets, _ := assertNamesAnswerTheirRoutes(t, handler, "issue", page)
	named := make([]string, len(targets))
	for index, entry := range targets {
		named[index] = entry.Ref
	}
	for _, slug := range []string{"spec", "plan-md"} {
		document := "dispatch://" + issue.Key + "/artifact/" + slug
		if unencoded := document + "#b-ship_it"; slices.Contains(named, unencoded) {
			t.Errorf("page.issue.reference_targets names %s, an address the page never asks for", unencoded)
		}
		encoded := document + "#b-ship%5Fit"
		index := slices.Index(named, encoded)
		if index < 0 {
			t.Errorf("page.issue.reference_targets names %v, want an entry for the block ship_it at %s", named, encoded)
			continue
		}
		var members []model.ReferenceTarget
		if err := json.Unmarshal(targets[index].Targets, &members); err != nil {
			t.Fatalf("decode the entry of %s %s: %v", encoded, targets[index].Targets, err)
		}
		// The route answers a gone member for an address that names no block too, so a gone member
		// here would prove nothing.
		if len(members) == 0 || members[0].Kind != "block" || members[0].Gone {
			t.Errorf("the entry of %s = %s, want the live block ship_it first", encoded, targets[index].Targets)
		}
	}
}

// A page's cited part reads every issue its texts cite in one read (loadIssueSummariesByKey) and
// carries each one's summary as GET /api/v1/issues/{key}/summary answers it, in the order the
// texts first cite them after the page's own issue, and leaves out a key no issue holds, which the
// route answers 404. The comment cites the issues in the reverse of the order they were filed in,
// and their documents were uploaded in turns, so a read that answered the issues, or gathered their
// documents, in the order the database holds them fails here.
func TestLandingCarriesTheIssuesItsTextsCiteInTheOrderTheyCiteThem(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, handler, "LAND")
	first := createSpecIssue(t, handler, "LAND", "# First\n\nFiled first.\n")
	second := createSpecIssue(t, handler, "LAND", "# Second\n\nFiled second.\n")
	uploadDocument(t, handler, "/api/v1/issues/"+second.Key, "notes.md", "# Notes\n\nOf the second.\n")
	uploadDocument(t, handler, "/api/v1/issues/"+first.Key, "notes.md", "# Notes\n\nOf the first.\n")
	uploadDocument(t, handler, "/api/v1/issues/"+second.Key, "rollout.md", "# Rollout\n\nOf the second.\n")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nThe page whose comment cites.\n")
	missing := "LAND-999"
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+missing+"/summary", nil, "alice"); response.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/issues/%s/summary: status=%d body=%s, want 404 for a key no issue holds", missing, response.Code, response.Body.String())
	}
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Read " + second.Key + ", then " + missing + ", then " + first.Key + ".",
	}, "alice")

	page := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key).partOf(t, "issue")
	cited, _, _ := assertNamesAnswerTheirRoutes(t, handler, "issue", page)
	keys := make([]string, len(cited.Issues))
	documents := map[string]int{}
	for index, entry := range cited.Issues {
		keys[index] = entry.Key
		var summary issueSummary
		if err := json.Unmarshal(entry.Summary, &summary); err != nil {
			t.Fatalf("decode page.issue.cited.issues[%d] %s: %v", index, entry.Summary, err)
		}
		documents[entry.Key] = len(summary.Documents)
	}
	if want := []string{issue.Key, second.Key, first.Key}; !slices.Equal(keys, want) {
		t.Errorf("page.issue.cited.issues names %v, want %v: the page's own issue, then the issues its comment cites in its order, %s left out", keys, want, missing)
	}
	if want := map[string]int{issue.Key: 1, second.Key: 3, first.Key: 2}; !maps.Equal(documents, want) {
		t.Errorf("page.issue.cited.issues carry %v documents by issue, want %v: each issue's spec and its own uploads", documents, want)
	}
}

// Every other page of the landing answers its own member and leaves the issue's null, and each
// member carries what that page's own routes answer. The fake listener holds one session's
// interest in every Dispatch topic, so the document page's subscribers are a list of one on both
// sides rather than the 503 a deployment with no listener gives. A second document's block cites
// the document, so its references carry that mention with its excerpt on both sides rather than
// the empty list of a document nothing cites.
func TestLandingBoardInboxAndDocumentPagesAnswerWhatTheirRoutesAnswer(t *testing.T) {
	t.Parallel()
	listenerURL, _ := newFakeListener(t,
		map[string][]string{"ses-1": {"notifications.dispatch.>"}},
		[]map[string]any{{"session_id": "ses-1", "title": "writer", "machine_id": "box-1", "last_seen": 100}})
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, envoyURL: listenerURL})
	createTestProject(t, handler, "LAND")
	addArchitectureSource(t, database, "LAND", "legion/land")
	// The board needs an open issue to list; nothing here reads the issue itself, and
	// createSpecIssue already fails this test where the create did not answer.
	createSpecIssue(t, handler, "LAND", "# Spec\n\nAn open issue for the board.\n")
	document := createProjectDocument(t, handler, "LAND", "rollout.md", "# Rollout\n\nThe document page reads this.\n")
	if document.ID == "" {
		t.Fatalf("the project document has no id: %+v", document)
	}
	// The address the document page's Referenced by panel reads (documentRoute in
	// web/src/features/refs/routes.ts).
	reference := "dispatch://LAND/artifact/" + document.Slug
	createProjectDocument(t, handler, "LAND", "notes.md", "# Notes\n\nThe rollout is written in "+reference+".\n")
	// pageOf reads the landing at target and answers its page's members, and fails unless the
	// landing left the issue's member null.
	pageOf := func(target, page string) map[string]json.RawMessage {
		t.Helper()
		landing := readLanding(t, handler, target)
		if issue := landing.Page["issue"]; string(issue) != "null" {
			t.Errorf("GET %s: page.issue = %s, want null", target, issue)
		}
		return landing.partOf(t, page)
	}

	board := pageOf("/api/v1/landing?page=board&project=LAND", "board")
	for _, part := range []struct {
		part  string
		body  json.RawMessage
		route string
	}{
		{"page.board.issues", board["issues"], "/api/v1/issues?project=LAND&open=true"},
		{"page.board.inbox", board["inbox"], "/api/v1/inbox?project=LAND"},
		{"page.board.user_state", board["user_state"], "/api/v1/me/state"},
		{"page.board.architecture_sources", board["architecture_sources"], "/api/v1/projects/LAND/architecture-sources"},
	} {
		assertSameJSON(t, part.part, part.body, getBody(t, handler, part.route))
	}

	inbox := pageOf("/api/v1/landing?page=inbox", "inbox")
	// Every field but as_of, which is the database time of the snapshot each read took and so is
	// a different moment on the two reads by design (listMyReplies).
	assertSameJSONExcept(t, "page.inbox.threads", inbox["threads"],
		getBody(t, handler, "/api/v1/me/replies?kind=reply,agent&state=inbox"), "as_of")
	for _, member := range []string{"dismissed", "opened", "opened_reads"} {
		if string(inbox[member]) != "null" {
			t.Errorf("GET /api/v1/landing?page=inbox: page.inbox.%s = %s, want null", member, inbox[member])
		}
	}
	page := pageOf("/api/v1/landing?page=document&project=LAND&slug="+document.Slug, "document")
	for _, part := range []struct {
		part  string
		body  json.RawMessage
		route string
	}{
		{"page.document.artifact", page["artifact"], "/api/v1/projects/LAND/artifacts/" + document.Slug},
		{"page.document.text", page["text"], "/api/v1/artifacts/" + document.ID + "/text"},
		{"page.document.blocks", page["blocks"], "/api/v1/artifacts/" + document.ID + "/blocks"},
		{"page.document.asks", page["asks"], "/api/v1/artifacts/" + document.ID + "/asks?state=all"},
		{"page.document.comments", page["comments"], "/api/v1/artifacts/" + document.ID + "/comments"},
		{"page.document.subscribers", page["subscribers"], "/api/v1/artifacts/" + document.ID + "/subscribers"},
		{"page.document.references", page["references"], "/api/v1/references?" + url.Values{"to": {reference}}.Encode()},
	} {
		assertSameJSON(t, part.part, part.body, getBody(t, handler, part.route))
	}
	var subscribers []subscriber
	if err := json.Unmarshal(page["subscribers"], &subscribers); err != nil || len(subscribers) != 1 {
		t.Errorf("page.document.subscribers = %s (%v), want the one session the listener holds an interest for", page["subscribers"], err)
	}
	// The references carry notes.md's mention with its excerpt, or the row above compares nothing.
	var references graphReferencesRead
	if err := json.Unmarshal(page["references"], &references); err != nil {
		t.Fatalf("decode the landing's page.document.references %s: %v", page["references"], err)
	}
	if references.Node.ID != document.ID || !slices.ContainsFunc(references.Edges, func(edge graphEdgeRead) bool {
		return edge.Kind == "mentions" && edge.Excerpt != nil && strings.Contains(edge.Excerpt.Text, reference)
	}) {
		t.Errorf("page.document.references = %s, want the document %s and notes.md's mention of it with its excerpt",
			page["references"], document.ID)
	}
}

// Under show=dismissed, the Inbox's landing carries the first page of the caller's dismissed
// threads (page.inbox.dismissed), read with the same kinds, page size and display trees as
// GET /api/v1/me/replies?kind=reply,agent&state=dismissed, and picks page.inbox.opened from it
// when column=1 is sent. Without column=1, the dismissed page is still carried while opened and
// opened_reads stay null; without show=dismissed, or under a narrowing that lists asks alone,
// dismissed is null.
func TestLandingInboxDismissedPageMatchesRepliesRoute(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "LAND")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nDismissed thread landing.\n")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Check the dismissed landing."}, "alice")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "Dismissing this thread.", "reply_to": root.ID}, "bob")
	rowID := "reply:" + root.ID
	if n := dismissRows(t, handler, database, "alice", rowID); n != 1 {
		t.Fatalf("dismiss %s = %d, want 1", rowID, n)
	}

	const repliesRoute = "/api/v1/me/replies?kind=reply,agent&state=dismissed"
	const withColumn = "/api/v1/landing?page=inbox&show=dismissed&column=1"
	const withoutColumn = "/api/v1/landing?page=inbox&show=dismissed"

	for _, withTrees := range []bool{false, true} {
		label := "without trees"
		if withTrees {
			label = "with trees"
		}
		t.Run(label, func(t *testing.T) {
			inbox := landingFrom(t, withColumn, treesRequest(t, handler, withColumn, withTrees)).partOf(t, "inbox")
			route := treesRequest(t, handler, repliesRoute, withTrees).Body.Bytes()
			assertSameJSONExcept(t, "page.inbox.dismissed ("+label+")", inbox["dismissed"], route, "as_of")
			var decoded struct {
				Rows []struct {
					ThreadID    string          `json:"thread_id"`
					SubjectTree json.RawMessage `json:"subject_tree"`
				} `json:"rows"`
			}
			if err := json.Unmarshal(inbox["dismissed"], &decoded); err != nil {
				t.Fatalf("decode page.inbox.dismissed: %v", err)
			}
			if len(decoded.Rows) != 1 || decoded.Rows[0].ThreadID != root.ID {
				t.Fatalf("page.inbox.dismissed rows = %+v, want the dismissed thread %s", decoded.Rows, root.ID)
			}
			if withTrees && (len(decoded.Rows[0].SubjectTree) == 0 || string(decoded.Rows[0].SubjectTree) == "null") {
				t.Errorf("page.inbox.dismissed row has no subject_tree under Dispatch-Trees: 1")
			}
			if want := strconv.Quote(rowID); string(inbox["opened"]) != want {
				t.Errorf("GET %s: page.inbox.opened = %s, want %s", withColumn, inbox["opened"], want)
			}
			if string(inbox["opened_reads"]) == "null" {
				t.Errorf("GET %s: page.inbox.opened_reads is null, want the dismissed comment thread's reads", withColumn)
			}

			narrow := landingFrom(t, withoutColumn, treesRequest(t, handler, withoutColumn, withTrees)).partOf(t, "inbox")
			assertSameJSONExcept(t, "page.inbox.dismissed without column ("+label+")", narrow["dismissed"], route, "as_of")
			if string(narrow["opened"]) != "null" || string(narrow["opened_reads"]) != "null" {
				t.Errorf("GET %s: opened=%s opened_reads=%s, want both null without column=1",
					withoutColumn, narrow["opened"], narrow["opened_reads"])
			}
		})
	}

	for _, target := range []string{
		"/api/v1/landing?page=inbox",
		"/api/v1/landing?page=inbox&column=1",
		"/api/v1/landing?page=inbox&show=dismissed&section=needs-you&column=1",
	} {
		if dismissed := readLanding(t, handler, target).partOf(t, "inbox")["dismissed"]; string(dismissed) != "null" {
			t.Errorf("GET %s: page.inbox.dismissed = %s, want null", target, dismissed)
		}
	}
}

// The landing reads the secrets broker's pending list through the same client as GET
// /api/v1/credential-requests?approver=me, but the two do not hand it on in the same way. The route
// relays the broker's bytes unparsed. The landing decodes them into wire.PendingResponse and
// encodes them again (landingCredentialRequests). That round trip keeps only the fields the type
// declares, and it writes each value in Go's own spelling. This row reads one list through both
// and holds the two to the same values. TestLandingAnswersWhatThePerResourceRoutesAnswer compares
// this part too, but on a server with no broker, where both sides are null.
//
// The list holds one row that is pending and one row that expired, and every field of both is
// set. Both rows are secret requests, because a machine login carries no approve_url and no
// session ids. Each row also names Dispatch scopes, which the broker sends for a Dispatch sign-in
// alone, so that the comparison reads that field too. The fake broker spells each time with three
// digits of milliseconds (`2026-11-24T09:30:15.120Z`), as the e2e fake broker
// (packages/dispatch/e2e/fake-broker.ts) serves the times that Date.toISOString wrote. Each time is
// at a millisecond that ends in zero, which Go spells shorter (`.12Z`). The route relays the
// broker's spelling unchanged and the landing writes Go's, so the row passes only because it
// compares each time as the moment it names.
//
// That the route's body is the broker's bytes as sent is the row of
// TestCredentialRouteForwardsBrokerSuccessBodyAndAuth, so what the route answers here is what the
// broker wrote.
func TestLandingCredentialRequestsAreTheValuesTheRouteRelays(t *testing.T) {
	t.Parallel()
	sent := wire.PendingResponse{Pending: []wire.PendingEntry{
		{
			RecordID:    "rec-pending",
			Kind:        "agent_secret",
			Identifiers: []string{"GITHUB_TOKEN", "NPM_TOKEN"},
			RequestedAt: time.Date(2026, 11, 24, 9, 30, 15, int(120*time.Millisecond), time.UTC),
			Session:     wire.RecordSessionResp{Request: new("ses-request-1"), Enrollment: new("ses-enrolled-1")},
			ApproveURL:  "https://secrets.example.com/approve/rec-pending",
			State:       "pending",
			ExpiresAt:   time.Date(2026, 11, 24, 9, 45, 15, int(120*time.Millisecond), time.UTC),
			// Set although a secret request carries none, so that the row compares the field.
			DispatchScopes: new([]string{"person"}),
			Reason:         "publish the release from the landing branch",
		},
		{
			RecordID:    "rec-expired",
			Kind:        "agent_secret",
			Identifiers: []string{"PYPI_TOKEN"},
			RequestedAt: time.Date(2026, 11, 23, 16, 2, 7, int(450*time.Millisecond), time.UTC),
			Session:     wire.RecordSessionResp{Request: new("ses-request-2"), Enrollment: new("ses-enrolled-2")},
			ApproveURL:  "https://secrets.example.com/approve/rec-expired",
			State:       "expired",
			ExpiresAt:   time.Date(2026, 11, 23, 16, 17, 7, int(450*time.Millisecond), time.UTC),
			// Set although a secret request carries none, so that the row compares the field.
			DispatchScopes: new([]string{"person", "results"}),
			Reason:         "install the packages the review job builds",
		},
	}}
	assertEveryFieldSet(t, "PendingResponse", reflect.ValueOf(sent))
	encoded, err := json.Marshal(sent)
	if err != nil {
		t.Fatalf("encode the broker's pending list: %v", err)
	}
	// The values of sent, with each RFC 3339 time that Go wrote spelled again with three digits of
	// milliseconds. A time of sent that the body does not hold so, or that Go spells the same way,
	// would leave the moment comparison below unexercised, so it fails here.
	const brokerTime = "2006-01-02T15:04:05.000Z07:00"
	body := regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z"`).ReplaceAllStringFunc(string(encoded),
		func(quoted string) string {
			at, err := time.Parse(time.RFC3339Nano, strings.Trim(quoted, `"`))
			if err != nil {
				t.Fatalf("read the time %s of the broker's pending list: %v", quoted, err)
			}
			return `"` + at.Format(brokerTime) + `"`
		})
	for _, entry := range sent.Pending {
		for _, at := range []time.Time{entry.RequestedAt, entry.ExpiresAt} {
			spelled := at.Format(brokerTime)
			if spelled == at.Format(time.RFC3339Nano) || !strings.Contains(body, `"`+spelled+`"`) {
				t.Fatalf("the broker's body must spell %s as %s, which Go spells shorter: %s",
					at.Format(time.RFC3339Nano), spelled, body)
			}
		}
	}

	// The query that cipher.Client.Pending sends for alice. Each read is held to it, so neither
	// side can agree with the other by a different read.
	const pendingQuery = "approver=alice&state=pending&state=expired"
	broker := newFakeBrokerRig(t)
	broker.bodyByRoute["GET /v1/pending"] = body
	handler := newCredentialTestHandler(t, broker.server.URL)

	// Any page does: the shell, which carries the list, is the same on each page.
	carried := readLanding(t, handler, "/api/v1/landing?page=inbox").Shell["credential_requests"]
	if string(carried) == "null" {
		t.Fatalf("the landing's shell.credential_requests is null: its read of the broker failed, or answered after %v",
			landingServiceBound)
	}
	if broker.lastQuery != pendingQuery {
		t.Fatalf("the landing asked the broker for ?%s, want ?%s", broker.lastQuery, pendingQuery)
	}
	relayed := getBody(t, handler, "/api/v1/credential-requests?approver=me")
	if broker.lastQuery != pendingQuery || broker.calls != 2 {
		t.Fatalf("the broker was asked %d times, the last for ?%s, want 2 reads of ?%s",
			broker.calls, broker.lastQuery, pendingQuery)
	}
	assertSameJSONMoments(t, "shell.credential_requests", carried, relayed)
}

// A page the route does not know is refused by name, and so is a page that needs a parameter the
// request did not carry: a landing answered empty would have the dashboard draw nothing, where a
// refusal has it read its page for itself. So is a tab the landing carries no reads of, a tab
// named with no value and a tab named on a page that has none: answered without the tab's parts,
// the page would wait a wave on reads it asked the landing for. A refusal of a tab's value names
// the three tabs the landing carries. The Inbox's address is refused the same way, on another
// page and with a value outside its name's words, each refusal naming the name and its words:
// answered as though it were the default, the landing would name a row the page does not open.
func TestLandingRefusesAPageItDoesNotKnow(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, refused := range []struct {
		name   string
		target string
		// names is what the refusal's reason must name, "" for nothing in particular.
		names string
	}{
		{"an unknown page", "/api/v1/landing?page=timeline", ""},
		{"no page at all", "/api/v1/landing", ""},
		{"an issue page with no key", "/api/v1/landing?page=issue", ""},
		{"a board with no project", "/api/v1/landing?page=board", ""},
		{"a document page with no slug", "/api/v1/landing?page=document&project=LAND", ""},
		{"a tab the landing carries no reads of", "/api/v1/landing?page=issue&key=LAND-1&tab=steps", landingTabList},
		{"a tab named with no value", "/api/v1/landing?page=issue&key=LAND-1&tab=", landingTabList},
		{"a tab of a page with no tabs", "/api/v1/landing?page=board&project=LAND&tab=plan", "page=issue"},
		{"the Inbox's address on another page", "/api/v1/landing?page=board&project=LAND&item=ask-1", "page=inbox"},
		{"an Inbox item with no value", "/api/v1/landing?page=inbox&item=", "item"},
		{"an Inbox assignee with no value", "/api/v1/landing?page=inbox&assignee=", "unassigned, or everyone"},
		{"an Inbox agent with no value", "/api/v1/landing?page=inbox&agent=", "agent"},
		{"a section the Inbox does not have", "/api/v1/landing?page=inbox&section=later", "needs-you"},
		{"a list the Inbox does not show", "/api/v1/landing?page=inbox&show=all", "inbox or dismissed"},
		{"an Inbox word with no value", "/api/v1/landing?page=inbox&word=", "word"},
		{"an order the Inbox does not have", "/api/v1/landing?page=inbox&sort=oldest", strings.Join(inboxSorts, ", ")},
		{"a banding the Inbox does not have", "/api/v1/landing?page=inbox&group=day", strings.Join(inboxGroupBys, ", ")},
		{"a filter of no field", "/api/v1/landing?page=inbox&filter=assignee:alice", "<field>:<value>"},
		{"a filter value outside its field's words", "/api/v1/landing?page=inbox&filter=priority:P4", "P0, P1, P2, P3 or none"},
		{"a filter with no value", "/api/v1/landing?page=inbox&filter=project:", "a project's key"},
		{"a fold with no login", "/api/v1/landing?page=inbox&fold=:later", "<login>:<band key>"},
		{"a fold with no colon after its login", "/api/v1/landing?page=inbox&fold=alice", "<login>:"},
		{"the Inbox's reading-column flag on another page", "/api/v1/landing?page=board&project=LAND&column=1", "page=inbox"},
		{"a reading-column flag with no value", "/api/v1/landing?page=inbox&column=", "column"},
		{"a reading-column flag with another value", "/api/v1/landing?page=inbox&column=0", "1"},
		{"a reading-column flag spelled true", "/api/v1/landing?page=inbox&column=true", "1"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, refused.target, nil, "alice")
			refusal := decodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "LANDING_INPUT" {
				t.Fatalf("GET %s = %d %s, want 400 LANDING_INPUT", refused.target, response.Code, response.Body.String())
			}
			if refusal.Error == "" {
				t.Errorf("GET %s refused with no reason to act on", refused.target)
			}
			if !strings.Contains(refusal.Error, refused.names) {
				t.Errorf("GET %s refused with %q, want a reason that names %s", refused.target, refusal.Error, refused.names)
			}
		})
	}
}

// A caller that asks for the display trees (`Dispatch-Trees: 1`, which the dashboard sends on
// every read) gets them in the coverage part as the coverage route gives them: each requirement
// registers its text with a reader of the coverage part's own, which the part resolves before it
// answers (landingIssuePage), as the route's reader does. A landing that read the coverage with no
// reader would answer every requirement with no text_tree, and the dashboard would draw it from
// its own parse.
func TestLandingCoverageCarriesTheTreesTheCoverageRouteAnswers(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LAND")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nThe landing reads this document.\n\n"+twoRequirements)

	target := "/api/v1/landing?page=issue&key=" + issue.Key
	landing := landingFrom(t, target, treesRequest(t, handler, target, true))
	route := treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/coverage", true).Body.Bytes()
	assertSameJSON(t, "page.issue.coverage", landing.partOf(t, "issue")["coverage"], route)

	var coverage struct {
		Requirements []struct {
			TextTree json.RawMessage `json:"text_tree"`
		} `json:"requirements"`
	}
	if err := json.Unmarshal(route, &coverage); err != nil {
		t.Fatalf("decode the coverage route's answer %s: %v", route, err)
	}
	if len(coverage.Requirements) != 2 {
		t.Fatalf("the coverage route answered %d requirements, want the spec's 2", len(coverage.Requirements))
	}
	for i, requirement := range coverage.Requirements {
		if len(requirement.TextTree) == 0 || string(requirement.TextTree) == "null" {
			t.Errorf("requirement %d of the coverage route has no text_tree, so the comparison above proves nothing", i)
		}
	}
}

// The dashboard reads the text routes with `Dispatch-Asks: 1` (readsAsks) and sends it on the
// landing too, so the text a page opens, which it seeds as the text route's answer, is in the form
// that route serves the same reader: markdown with none of an ask block's server-owned attributes
// for a request that sends the header, and the kept form for one that does not. Each landing
// names the header in Vary, as the text route does, since the header chooses its bytes. The
// document holds an answered ask, so the two forms differ and each comparison proves its form.
func TestLandingCarriesTheTextInTheFormItsRequestReads(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		t.Cleanup(func() { _ = documentService.Shutdown(context.Background()) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "LAND", "Two forms of the landing's text", "Before\n")
	const stripped = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Now.\n- Hold: Later.\n:::\n"
	if _, err := replaceDocumentText(database, documentService, issue.PrimaryArtifactID, stripped, model.Actor{Kind: "session", ID: "session-1"}); err != nil {
		t.Fatalf("write ask block: %v", err)
	}
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Ship it?", "options": []map[string]string{{"label": "Ship", "description": "Now."}, {"label": "Hold", "description": "Later."}},
		"actor": model.Actor{Kind: "session", ID: "session-1"},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create indexed ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := decodeBody[model.Ask](t, created).ID
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set block_id = 'ask-1', block_artifact_id = $2 where id = $1
	`, askID, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("attach indexed ask to block: %v", err)
	}
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": "Ship it now.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	target := "/api/v1/landing?page=issue&key=" + issue.Key
	for _, readsAsks := range []bool{true, false} {
		part := fmt.Sprintf("page.issue.document.text (Dispatch-Asks %t)", readsAsks)
		response := textRead(t, handler, target, readsAsks)
		if vary := response.Header().Values("Vary"); !slices.Contains(vary, contracts.DispatchAsksHeader) {
			t.Errorf("GET %s (Dispatch-Asks %t): Vary = %v, want %s named in it", target, readsAsks, vary, contracts.DispatchAsksHeader)
		}
		text := documentOf(t, landingFrom(t, target, response).partOf(t, "issue"))["text"]
		route := textRead(t, handler, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", readsAsks)
		if route.Code != http.StatusOK {
			t.Fatalf("GET the text route (Dispatch-Asks %t): status=%d body=%s", readsAsks, route.Code, route.Body.String())
		}
		assertSameJSON(t, part, text, route.Body.Bytes())
		var served struct {
			Markdown string `json:"markdown"`
		}
		if err := json.Unmarshal(text, &served); err != nil {
			t.Fatalf("decode the landing's %s %s: %v", part, text, err)
		}
		if (served.Markdown == stripped) != readsAsks {
			t.Errorf("the landing's %s holds\n%s\nwant the ask block with none of the server-owned attributes exactly where the request sent Dispatch-Asks: 1:\n%s", part, served.Markdown, stripped)
		}
	}
}

// An issue key that is no issue leaves the issue's own parts null rather than refusing the whole
// landing: the shell is still what every page draws, and the dashboard reads the issue itself,
// which answers the 404 it already draws. The decisions and threads parts are no exception to
// that rule: each one's own route answers an issue it has no row of with empty content rather
// than a refusal (getIssueDecisions, listMyReplies), and the landing carries exactly that. Nor
// are the Conversation's asks with their threads and its handoffs, whose routes answer the empty
// list for such a key (listIssueAsks, listHandoffs); a tab's document is the issue's, and is null.
func TestLandingLeavesAnUnknownIssueNullAndAnswersTheShell(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LAND")
	landing := readLanding(t, handler, "/api/v1/landing?page=issue&key=LAND-404")
	issue := landing.partOf(t, "issue")
	// The coverage and the sources are the issue's own: the coverage route answers 404 for a key
	// that is no issue, and the project whose sources the page draws is the one the issue names.
	for _, member := range []string{"issue", "document", "coverage", "architecture_sources"} {
		if string(issue[member]) != "null" {
			t.Errorf("an unknown issue's page.issue.%s = %s, want null", member, issue[member])
		}
	}
	assertSameJSON(t, "page.issue.decisions", issue["decisions"],
		getBody(t, handler, "/api/v1/issues/LAND-404/decisions"))
	assertSameJSONExcept(t, "page.issue.threads", issue["threads"],
		getBody(t, handler, "/api/v1/me/replies?issue=LAND-404&state=unread"), "as_of")
	assertSameJSON(t, "shell.projects", landing.Shell["projects"], getBody(t, handler, "/api/v1/projects"))

	plan := readLanding(t, handler, "/api/v1/landing?page=issue&key=LAND-404&tab=plan").partOf(t, "issue")
	if string(plan["tab_document"]) != "null" {
		t.Errorf("an unknown issue's page.issue.tab_document (tab=plan) = %s, want null", plan["tab_document"])
	}
	conversation := readLanding(t, handler, "/api/v1/landing?page=issue&key=LAND-404&tab=conversation").partOf(t, "issue")
	assertSameJSON(t, "page.issue.ask_threads", conversation["ask_threads"],
		getBody(t, handler, "/api/v1/issues/LAND-404/asks?state=all&thread=1"))
	assertSameJSON(t, "page.issue.handoffs", conversation["handoffs"],
		getBody(t, handler, "/api/v1/issues/LAND-404/handoffs"))
}

// A routed issue makes the database parts read the route roster from the listener: the inbox
// (an open ask on a routed issue, on every landing), the pinned issues, the board's issues and
// the issue's own detail. With the listener silent, a landing whose reads each waited the
// roster's shared fetch out would answer well past the bound the service parts keep, and hold
// every cold page behind it that long: with one open ask on a routed issue, every landing reads
// a routed issue's route.
func TestLandingDoesNotWaitOnASilentListenerForARoutedIssue(t *testing.T) {
	// Not parallel: it holds each landing to a wall-clock bound, landingServiceSpecBound plus
	// landingServiceTestMargin, and a landing read under the load of the package's parallel tests
	// could miss that bound.
	listenerURL, _ := silentService(t)
	brokerURL, _ := silentService(t)
	githubURL, _ := silentService(t)
	handler := newLandingServicesHandler(t, listenerURL, brokerURL, githubURL)
	createTestProject(t, handler, "LAND")
	issueTitled := func(title string) model.Issue {
		t.Helper()
		response := createIssueRequest(t, handler, map[string]any{"project": "LAND", "title": title, "spec": "# Spec\n\n" + title + ".\n"})
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	routed := issueTitled("Routed reviewer handoff")
	plain := issueTitled("Unrouted gardening notes")
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+routed.Key,
		map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("route %s: status=%d body=%s", routed.Key, patched.Code, patched.Body.String())
	}
	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+routed.Key+"/asks",
		map[string]any{"question": "Is the routed issue ready?", "actor": sessionActor()})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on %s: status=%d body=%s", routed.Key, asked.Code, asked.Body.String())
	}
	for _, target := range []string{
		"/api/v1/landing?page=board&project=LAND",
		"/api/v1/landing?page=issue&key=" + plain.Key,
		"/api/v1/landing?page=issue&key=" + routed.Key,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), landingServiceTestLimit)
		started := time.Now()
		response := serveLanding(ctx, handler, target)
		took := time.Since(started)
		cancel()
		t.Logf("GET %s answered %d in %v", target, response.Code, took.Round(time.Millisecond))
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d, want 200", target, response.Code)
		}
		if took > landingServiceSpecBound+landingServiceTestMargin {
			t.Errorf("GET %s answered after %v, want within %v: a routed issue's roster read waits on the silent listener outside the bound",
				target, took.Round(time.Millisecond), landingServiceSpecBound+landingServiceTestMargin)
		}
	}
}

// landingServiceSpecBound is the most a silent service may cost a landing: one second. It is
// written out here rather than read from landingServiceBound, the constant under test, so a bound
// raised past that second fails these tests on a landing's time.
const landingServiceSpecBound = time.Second

// landingServiceTestLimit is where a test ends the request of a landing it holds to
// landingServiceSpecBound. It is below the listener's and the broker's own five-second windows, so
// a landing that waits on a silent service fails its test on time rather than reaching the
// client's window, or hanging the package where a client honoured no window at all.
const landingServiceTestLimit = 4 * time.Second

// landingServiceTestMargin is how far past landingServiceSpecBound a landing may answer and still
// pass: the database parts it reads beside the silent ones, and the document page's own document,
// which the page reads before it can ask the listener for that document's subscribers. It is
// under the second by which routeRosterTimeout outlasts the bound, so a landing whose agents part
// waited the roster's shared fetch out rather than the bound still fails here.
const landingServiceTestMargin = 500 * time.Millisecond

// The two lines the landing writes for a part it left out, written out here rather than taken
// from the code under test: a part whose read failed, and a part whose service did not answer
// within landingServiceBound.
const (
	landingPartWarning = "dispatch: the landing left a part out"
	landingLateWarning = "dispatch: the landing left a part out: its service did not answer within the bound"
)

// A cold page draws nothing but its skeleton until the landing answers, so a service outside the
// database that accepts the connection and never answers must cost the landing no more than
// landingServiceBound. The part that service answers is left null, which the page reads from its
// own route once it has drawn, and every database part is answered beside it. The stand-ins here -
// the listener, the broker and GitHub - hold every request for as long as the test runs, so a
// landing that waited on any of them for the client's own window would answer far past the
// bound; the request itself ends at landingServiceTestLimit, so such a landing fails here on its
// time rather than hanging. GitHub is reached by the issue page's check results: the issue holds a
// Verification document and its project a default repository, so the results read asks GitHub
// for that repository's default branch, which an issue with neither never asks.
//
// Each part left null is named in the log exactly once, so an operator sees which service is slow,
// and the broker's part, the subscribers and the check results are named as late. The agents part
// is held only to being named once: the roster's shared fetch stores the listener's silence once
// its own bound (routeRosterTimeout) passes, and a landing that starts after that reads the stored
// silence as the failure it is rather than waiting out landingServiceBound.
func TestLandingDoesNotWaitOnASilentListenerOrBroker(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) and holds each landing to a
	// wall-clock bound, landingServiceSpecBound plus landingServiceTestMargin.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	listenerURL, _ := silentService(t)
	brokerURL, _ := silentService(t)
	githubURL, github := silentService(t)
	handler := newLandingServicesHandler(t, listenerURL, brokerURL, githubURL)
	createTestProject(t, handler, "LAND")
	setDefaultRepository(t, handler, "LAND", "acme/widgets")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nThe landing reads this document.\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	document := createProjectDocument(t, handler, "LAND", "rollout.md", "# Rollout\n\nThe document page reads this.\n")

	// readSilently reads one landing and holds it to the bound, to the shell's two silent parts,
	// to one warning for each silent part (silent names the page's own, none for a page with
	// none), and to the shell's database parts.
	readSilently := func(t *testing.T, target string, silent ...string) landingBody {
		t.Helper()
		mark := len(records.Records())
		ctx, cancel := context.WithTimeout(t.Context(), landingServiceTestLimit)
		defer cancel()
		started := time.Now()
		response := serveLanding(ctx, handler, target)
		took := time.Since(started)
		landing := landingFrom(t, target, response)
		t.Logf("GET %s answered in %v", target, took.Round(time.Millisecond))
		if took > landingServiceSpecBound+landingServiceTestMargin {
			t.Errorf("GET %s answered after %v, want within %v: R5's bound of %v and a margin of %v",
				target, took.Round(time.Millisecond), landingServiceSpecBound+landingServiceTestMargin,
				landingServiceSpecBound, landingServiceTestMargin)
		}
		for _, part := range []struct {
			part string
			body json.RawMessage
		}{
			{"shell.agents", landing.Shell["agents"]},
			{"shell.credential_requests", landing.Shell["credential_requests"]},
		} {
			if string(part.body) != "null" {
				t.Errorf("GET %s: %s = %s, want null from a service that never answered", target, part.part, part.body)
			}
		}
		named, late := landingWarnings(records.Records()[mark:])
		want := map[string]int{"shell.agents": 1, "shell.credential_requests": 1}
		for _, part := range silent {
			want[part] = 1
		}
		if !maps.Equal(named, want) {
			t.Errorf("GET %s: the warnings name %v, want each silent part once and no database part: %v", target, named, want)
		}
		for part := range want {
			if part != "shell.agents" && late[part] != 1 {
				t.Errorf("GET %s: %s is named late %d times, want once", target, part, late[part])
			}
		}
		for _, part := range []struct {
			part  string
			body  json.RawMessage
			route string
		}{
			{"shell.inbox", landing.Shell["inbox"], "/api/v1/inbox"},
			{"shell.projects", landing.Shell["projects"], "/api/v1/projects"},
			{"shell.priority_summary", landing.Shell["priority_summary"], "/api/v1/priorities?summary=true"},
		} {
			assertSameJSON(t, part.part, part.body, getBody(t, handler, part.route))
		}
		return landing
	}

	t.Run("the issue page", func(t *testing.T) {
		// Whatever reached GitHub before this landing - the seed's own writes - is no read of it.
		for len(github) > 0 {
			<-github
		}
		page := readSilently(t, "/api/v1/landing?page=issue&key="+issue.Key, "issue.subscribers", "issue.results").
			partOf(t, "issue")
		if string(page["subscribers"]) != "null" {
			t.Errorf("page.issue.subscribers = %s, want null from a listener that never answered", page["subscribers"])
		}
		if string(page["results"]) != "null" {
			t.Errorf("page.results = %s, want null from a GitHub that never answered", page["results"])
		}
		select {
		case path := <-github:
			t.Logf("the issue landing's results read asked GitHub for %s, which never answered", path)
		default:
			t.Errorf("the issue landing asked GitHub nothing, so its results part was held to no silent service")
		}
		spec := documentOf(t, page)
		for _, part := range []struct {
			part  string
			body  json.RawMessage
			route string
		}{
			{"page.issue.issue", page["issue"], "/api/v1/issues/" + issue.Key},
			{"page.issue.comments", page["comments"], "/api/v1/issues/" + issue.Key + "/comments"},
			{"page.issue.decisions", page["decisions"], "/api/v1/issues/" + issue.Key + "/decisions"},
			{"page.issue.document.text", spec["text"], "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text"},
		} {
			assertSameJSON(t, part.part, part.body, getBody(t, handler, part.route))
		}
	})

	t.Run("the document page", func(t *testing.T) {
		page := readSilently(t, "/api/v1/landing?page=document&project=LAND&slug="+document.Slug, "document.subscribers").
			partOf(t, "document")
		if string(page["subscribers"]) != "null" {
			t.Errorf("page.document.subscribers = %s, want null from a listener that never answered", page["subscribers"])
		}
		for _, part := range []struct {
			part  string
			body  json.RawMessage
			route string
		}{
			{"page.document.artifact", page["artifact"], "/api/v1/projects/LAND/artifacts/" + document.Slug},
			{"page.document.text", page["text"], "/api/v1/artifacts/" + document.ID + "/text"},
			{"page.document.blocks", page["blocks"], "/api/v1/artifacts/" + document.ID + "/blocks"},
			{"page.document.asks", page["asks"], "/api/v1/artifacts/" + document.ID + "/asks?state=all"},
			{"page.document.comments", page["comments"], "/api/v1/artifacts/" + document.ID + "/comments"},
		} {
			assertSameJSON(t, part.part, part.body, getBody(t, handler, part.route))
		}
	})

	t.Run("the shell alone", func(t *testing.T) {
		inbox := readSilently(t, "/api/v1/landing?page=inbox").partOf(t, "inbox")
		assertSameJSONExcept(t, "page.inbox.threads", inbox["threads"],
			getBody(t, handler, "/api/v1/me/replies?kind=reply,agent&state=inbox"), "as_of")
	})
}

// A part whose route would answer a not-found - an issue key that is no issue, a slug that is no
// document of the project, a filename two documents of the project share, a slug that names a
// file, which has no text and no blocks, a document the row the Inbox opens names that is gone -
// is left null and written to no log: the routes the landing stands in for answer each of these as
// the caller's own miss and log none of them, and a warn line an operator reads must be a read
// that failed. A part that did fail is still named, which the last case proves with a listener
// that refuses its interests list.
func TestLandingWarnsOfNoPartANotFoundAnswerLeftOut(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	listenerURL, listener := newFakeListener(t, nil, nil)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listenerURL})
	createTestProject(t, handler, "LAND")
	uploaded := multipartRequest(t, handler, "/api/v1/projects/LAND/artifacts", map[string]string{"name": "diagram.png"},
		"diagram.png", "image/png", pngBytes("diagram"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload project image: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	image := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	// A second document named notes.md is written straight to the table, as
	// TestDocumentRoutesRejectAmbiguousFilenameWithSlugChoices writes one: an upload under a name
	// the project already has is that document's next version, so no route makes two. The route
	// the document part stands in for must refuse the name as ambiguous, or the case below could
	// pass on some other answer.
	shared := createProjectDocument(t, handler, "LAND", "notes.md", "# Notes\n")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values (null, $1, $2, $3, 'doc', false, '{"kind":"user","id":"alice"}'::jsonb)
	`, "LAND", shared.Slug+"-2", shared.Name); err != nil {
		t.Fatalf("insert a second document named %s: %v", shared.Name, err)
	}
	ambiguous := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LAND/artifacts/"+shared.Name, nil, "alice")
	if refusal := decodeBody[struct {
		Code string `json:"code"`
	}](t, ambiguous); ambiguous.Code != http.StatusBadRequest || refusal.Code != "ARTIFACT_REFERENCE_AMBIGUOUS" {
		t.Fatalf("GET /api/v1/projects/LAND/artifacts/%s: status=%d body=%s, want 400 ARTIFACT_REFERENCE_AMBIGUOUS",
			shared.Name, ambiguous.Code, ambiguous.Body.String())
	}

	for _, landing := range []struct {
		name   string
		target string
		page   string
		// null is the page's members the not-found leaves null.
		null []string
	}{
		{"an issue key that is no issue", "/api/v1/landing?page=issue&key=LAND-404", "issue", []string{"issue"}},
		{"an issue key that is no issue, at its Plan tab", "/api/v1/landing?page=issue&key=LAND-404&tab=plan", "issue", []string{"issue", "tab_document"}},
		{"an issue key that is no issue, at its Conversation", "/api/v1/landing?page=issue&key=LAND-404&tab=conversation", "issue", []string{"issue"}},
		{"a slug that is no document", "/api/v1/landing?page=document&project=LAND&slug=no-such-document", "document", []string{"artifact", "references"}},
		{"a filename two documents share", "/api/v1/landing?page=document&project=LAND&slug=" + shared.Name, "document",
			[]string{"artifact", "text", "blocks", "asks", "subscribers", "comments", "references"}},
		{"a slug that names a file", "/api/v1/landing?page=document&project=LAND&slug=" + image.Slug, "document", []string{"text", "blocks"}},
	} {
		t.Run(landing.name, func(t *testing.T) {
			mark := len(records.Records())
			page := readLanding(t, handler, landing.target).partOf(t, landing.page)
			for _, member := range landing.null {
				if string(page[member]) != "null" {
					t.Errorf("GET %s: page.%s.%s = %s, want null", landing.target, landing.page, member, page[member])
				}
			}
			if named, _ := landingWarnings(records.Records()[mark:]); len(named) > 0 {
				t.Errorf("GET %s warned of %v, want no warning: the route behind each such part answers its not-found and logs nothing",
					landing.target, named)
			}
		})
	}

	t.Run("a document the Inbox's open row names that is gone", func(t *testing.T) {
		issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nA document that goes away.\n")
		root := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Look here.", "anchor": map[string]any{"artifact": "spec", "quote": "A document that goes away."},
		}, "alice")
		createThreadComment(t, handler, issue.Key, map[string]any{"body": "Looked.", "reply_to": root.ID}, "bob")
		// The anchor is pointed at a document no artifact is, as one deleted since: no route
		// deletes a document a comment is anchored in, so the row is written straight.
		const gone = "00000000-0000-4000-8000-000000000404"
		if _, err := database.Pool.Exec(context.Background(), `
			update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1
		`, root.ID, gone); err != nil {
			t.Fatalf("point the anchor at a gone document: %v", err)
		}
		mark := len(records.Records())
		target := "/api/v1/landing?" + url.Values{"page": {landingPageInbox}, "item": {"reply:" + root.ID}, "column": {"1"}}.Encode()
		inbox := readLanding(t, handler, target).partOf(t, "inbox")
		reads := membersOf(t, "page.inbox.opened_reads", inbox["opened_reads"])
		if string(reads["artifact_id"]) != strconv.Quote(gone) {
			t.Fatalf("GET %s: page.inbox.opened_reads.artifact_id = %s, want the gone document %s", target, reads["artifact_id"], gone)
		}
		for _, member := range []string{"artifact", "text", "blocks"} {
			if string(reads[member]) != "null" {
				t.Errorf("GET %s: page.inbox.opened_reads.%s = %s, want null", target, member, reads[member])
			}
		}
		// The thread's issue and its comments are read all the same.
		for _, member := range []string{"issue", "comments"} {
			if string(reads[member]) == "null" {
				t.Errorf("GET %s: page.inbox.opened_reads.%s is null, want what its route answers", target, member)
			}
		}
		if named, _ := landingWarnings(records.Records()[mark:]); len(named) > 0 {
			t.Errorf("GET %s warned of %v, want no warning: the artifact route answers a gone document 404 and logs nothing", target, named)
		}
	})

	t.Run("a listener that refuses", func(t *testing.T) {
		listener.mu.Lock()
		listener.refuseList = func(w http.ResponseWriter, _ string) bool {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		listener.mu.Unlock()
		mark := len(records.Records())
		page := readLanding(t, handler, "/api/v1/landing?page=issue&key=LAND-404").partOf(t, "issue")
		if string(page["subscribers"]) != "null" {
			t.Errorf("page.issue.subscribers = %s, want null from a listener that refused", page["subscribers"])
		}
		if named, _ := landingWarnings(records.Records()[mark:]); named["issue.subscribers"] != 1 {
			t.Errorf("the warnings name %v, want issue.subscribers once: a refused read is a failure the operator must see", named)
		}
	})
}

// A landing whose own request ends - the page navigated away, the tab closed - leaves every part it
// had not read null and writes no warning for any of them: nothing failed but the caller's wait,
// the head read above the parts already skips a request that ended (getLanding), and so do the
// routes the parts stand in for. The listener here holds every read, and the request is cancelled
// the moment a read reaches it, so every part read after that meets the request's end.
func TestLandingWarnsOfNoPartACancelledRequestLeftOut(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	listenerURL, reached := silentService(t)
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listenerURL})
	createTestProject(t, handler, "LAND")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nA landing nobody waits for.\n")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// cancelled closes before the cancel, so a landing that ended on the cancel always finds it
	// closed, and one that ended without a read reaching the listener never does.
	cancelled := make(chan struct{})
	go func() {
		select {
		case <-reached:
			close(cancelled)
			cancel()
		case <-ctx.Done():
		}
	}()
	mark := len(records.Records())
	target := "/api/v1/landing?page=issue&key=" + issue.Key
	response := serveLanding(ctx, handler, target)
	select {
	case <-cancelled:
	default:
		t.Fatalf("GET %s never reached the listener, so its request was never cancelled: status=%d", target, response.Code)
	}
	landingFrom(t, target, response)
	if named, _ := landingWarnings(records.Records()[mark:]); len(named) > 0 {
		t.Errorf("GET %s, cancelled while it read, warned of %v, want no warning", target, named)
	}
}

// A writer's issue landing whose bound ends its results part while GitHub has not answered the
// repository's default branch leaves the process nothing the results route answers from. Kept
// as the App's answer, that cut read would hold the repository unreadable for
// delivery.BranchCommitStaleAfter, and the page's own read of GET /api/v1/issues/{key}/results,
// as every other results read of the repository on the process, would answer each check from it.
// So the route's read after the landing asks GitHub for the default branch again, and its
// pre-merge check, which no pull request heads, compares with nothing because there is nothing
// to compare with and not because the repository cannot be read.
func TestLandingCutAtTheDefaultBranchReadLeavesTheResultsRouteToAskGitHubAgain(t *testing.T) {
	// Not parallel: the bound must end the landing's results part at the default-branch read and
	// not before it, which a landing read under the load of the package's parallel tests could
	// miss.
	var holding atomic.Bool
	var held, answered atomic.Int64
	// The default-branch read of acme/widgets, held until its caller gives up on it while holding
	// is set, and answered as resultsGitHubOptions answers it otherwise.
	defaultBranch := gitHubRoute{pattern: "GET /repos/acme/widgets", handler: func(w http.ResponseWriter, r *http.Request) {
		if holding.Load() {
			held.Add(1)
			<-r.Context().Done()
			return
		}
		answered.Add(1)
		fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
	}}
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil, defaultBranch)
	options.settle = time.Hour
	handler, _, _ := newTestServer(t, options)
	createTestProject(t, handler, "LAND")
	setDefaultRepository(t, handler, "LAND", "acme/widgets")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nThe landing reads this issue's results.\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	holding.Store(true)
	page := readLanding(t, handler, "/api/v1/landing?page=issue&key="+issue.Key).partOf(t, "issue")
	holding.Store(false)
	if string(page["results"]) != "null" {
		t.Fatalf("page.issue.results = %s, want null from a default-branch read the bound ended", page["results"])
	}
	if reads := held.Load(); reads != 1 {
		t.Fatalf("the landing's results part asked GitHub for the default branch %d times, want once, held until the bound", reads)
	}

	before := answered.Load()
	k1 := checkOf(t, readResults(t, handler, issue.Key), "k1")
	if reads := answered.Load() - before; reads != 1 {
		t.Fatalf("the results route asked GitHub for the default branch %d times after the landing, want once: it answered from what the landing's cut read left", reads)
	}
	if k1.ComparedNothing != model.ReasonNoPullRequestOrBranch {
		t.Fatalf("k1 compares with nothing for %q, want %q: GitHub answered the repository's default branch",
			k1.ComparedNothing, model.ReasonNoPullRequestOrBranch)
	}
}

// silentService stands in for a listener or a broker that accepts every connection and never
// answers: each request is held until its caller gives up on it or the test ends. It answers its
// URL and a channel that receives the path of each request it holds, for a test that acts the
// moment a read reaches the service; a test that does not read it loses nothing.
func silentService(t *testing.T) (string, <-chan string) {
	t.Helper()
	reached := make(chan string, 64)
	ended := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case reached <- r.URL.Path:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-ended:
		}
	}))
	t.Cleanup(server.Close)
	// Registered after Close, so it runs before it: Close waits out every request it holds.
	t.Cleanup(func() { close(ended) })
	return server.URL, reached
}

// newLandingServicesHandler mounts the real routes with the listener client pointed at listenerURL,
// the secrets broker's at brokerURL and the GitHub App's at githubURL, each at the client's own
// window: a test server with the relay beside the listener (testServerOptions.agentSecretsURL) and
// the App key the test servers share (fixtureAppPEM), as the results tests' servers hold it
// (resultsGitHubOptions). The documents never settle during the test, so every version it reads is
// one its own requests wrote.
func newLandingServicesHandler(t *testing.T, listenerURL, brokerURL, githubURL string) http.Handler {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{
		settle: time.Hour, envoyURL: listenerURL, agentSecretsURL: brokerURL,
		app: &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}, githubAPIBase: githubURL,
	})
	return handler
}

// landingWarnings counts the parts the landing's warnings in records name: named counts every
// warning of a part left out, and late those among them that name a service that did not answer
// within landingServiceBound.
func landingWarnings(records []slog.Record) (named, late map[string]int) {
	named, late = map[string]int{}, map[string]int{}
	for _, record := range records {
		if record.Message != landingPartWarning && record.Message != landingLateWarning {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "part" {
				named[attr.Value.String()]++
				if record.Message == landingLateWarning {
					late[attr.Value.String()]++
				}
			}
			return true
		})
	}
	return named, late
}

// addArchitectureSource makes repo a source of project's architecture model, as GET
// /api/v1/projects/{key}/architecture-sources answers it and the landing carries it.
//
// The row is written straight to the table rather than through the route that saves one: that
// route checks the branch against the GitHub App before it writes, and these tests run against
// no GitHub. What they must prove is only that the landing carries the row the read route
// answers, and both read the same row however it was written.
func addArchitectureSource(t *testing.T, database *store.Store, project, repo string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ($1, $2, 'main', 1, '{"kind":"user","id":"alice"}'::jsonb)
	`, project, repo); err != nil {
		t.Fatalf("make %s a source of %s: %v", repo, project, err)
	}
}

// landingBody is one landing answer read as the JSON it is, so each part is compared against its
// route's own bytes rather than through a Go type that could hide a difference in either.
type landingBody struct {
	Viewer json.RawMessage            `json:"viewer"`
	Shell  map[string]json.RawMessage `json:"shell"`
	Page   map[string]json.RawMessage `json:"page"`
}

// partOf is one page's members, and fails when the landing answered that page null or left it
// out.
func (b landingBody) partOf(t *testing.T, page string) map[string]json.RawMessage {
	t.Helper()
	return membersOf(t, "page."+page, b.Page[page])
}

// documentOf is the members of the document an issue page's members carry, and fails when that
// document is null.
func documentOf(t *testing.T, issuePage map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	return membersOf(t, "page.issue.document", issuePage["document"])
}

// membersOf is the members of the landing's object at path, and fails unless value is an object:
// a null decodes into a map as no members at all and no error, so it is refused by name first.
func membersOf(t *testing.T, path string, value json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	if string(value) == "null" {
		t.Fatalf("the landing's %s is null", path)
	}
	members := map[string]json.RawMessage{}
	if err := json.Unmarshal(value, &members); err != nil {
		t.Fatalf("decode the landing's %s %s: %v", path, value, err)
	}
	return members
}

// readLanding reads one landing as alice and fails unless it answered 200.
func readLanding(t *testing.T, handler http.Handler, target string) landingBody {
	t.Helper()
	return landingFrom(t, target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
}

// serveLanding reads one landing as alice under ctx, for a test that ends the request itself.
func serveLanding(ctx context.Context, handler http.Handler, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// landingFrom is the landing response answered, decoded, and fails unless it is a 200.
func landingFrom(t *testing.T, target string, response *httptest.ResponseRecorder) landingBody {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return decodeBody[landingBody](t, response)
}

// assertSameJSON fails when a part of the landing is not the JSON value its route answered. The
// two are compared as decoded values, so a difference in whitespace or in the order the two
// encoders wrote the same object is no failure and a difference in the data always is.
func assertSameJSON(t *testing.T, part string, landing json.RawMessage, route []byte) {
	t.Helper()
	assertSameJSONExcept(t, part, landing, route)
}

// assertSameJSONExcept is assertSameJSON over every member but the named ones, which it takes
// out of both objects first. It is for a field whose value is the moment of its own read - the
// database time of a snapshot - which two reads cannot carry the same value of and which says
// nothing about whether the landing composed the right answer.
func assertSameJSONExcept(t *testing.T, part string, landing json.RawMessage, route []byte, ignored ...string) {
	t.Helper()
	carried, answered := decodeLandingPart(t, part, landing, route)
	for _, member := range ignored {
		for _, value := range []any{carried, answered} {
			object, isObject := value.(map[string]any)
			if !isObject {
				t.Fatalf("%s: %q is no member of a JSON object", part, member)
			}
			delete(object, member)
		}
	}
	if !reflect.DeepEqual(carried, answered) {
		t.Errorf("the landing's %s is not what its route answers:\nlanding: %s\n  route: %s", part, landing, route)
	}
}

// assertSameJSONMoments is assertSameJSON for a part that the landing decodes into a Go type and
// encodes again, where its route relays the bytes of another service as that service wrote them.
// Go writes a time in its own spelling, which can differ from the relayed spelling of the same
// moment. Thus a string that reads as an RFC 3339 time on both sides is compared as the moment it
// names. Every other value is compared exactly, and a key on one side must be on the other side.
// Each difference is named by its path in the part, so a failure says which key or value differs.
func assertSameJSONMoments(t *testing.T, part string, landing json.RawMessage, route []byte) {
	t.Helper()
	carried, answered := decodeLandingPart(t, part, landing, route)
	assertSameJSONValue(t, part, carried, answered)
}

// decodeLandingPart is a part of the landing and the body of its route, each decoded as JSON, and
// fails when either is not.
func decodeLandingPart(t *testing.T, part string, landing json.RawMessage, route []byte) (carried, answered any) {
	t.Helper()
	if err := json.Unmarshal(landing, &carried); err != nil {
		t.Fatalf("decode the landing's %s %s: %v", part, landing, err)
	}
	if err := json.Unmarshal(route, &answered); err != nil {
		t.Fatalf("decode the route behind %s %s: %v", part, route, err)
	}
	return carried, answered
}

// assertSameJSONValue is assertSameJSONMoments for one decoded value at path, and for each value
// that it holds.
func assertSameJSONValue(t *testing.T, path string, carried, answered any) {
	t.Helper()
	differs := func() {
		t.Errorf("%s: the landing carries %s, the route answers %s", path, asJSON(t, carried), asJSON(t, answered))
	}
	switch answer := answered.(type) {
	case map[string]any:
		object, isObject := carried.(map[string]any)
		if !isObject {
			differs()
			return
		}
		for _, key := range slices.Sorted(maps.Keys(answer)) {
			if _, held := object[key]; !held {
				t.Errorf("%s.%s: the route answers %s, and the landing has no such key", path, key, asJSON(t, answer[key]))
				continue
			}
			assertSameJSONValue(t, path+"."+key, object[key], answer[key])
		}
		for _, key := range slices.Sorted(maps.Keys(object)) {
			if _, held := answer[key]; !held {
				t.Errorf("%s.%s: the landing carries %s, and the route has no such key", path, key, asJSON(t, object[key]))
			}
		}
	case []any:
		list, isList := carried.([]any)
		if !isList || len(list) != len(answer) {
			differs()
			return
		}
		for i := range answer {
			assertSameJSONValue(t, fmt.Sprintf("%s[%d]", path, i), list[i], answer[i])
		}
	case string:
		if text, isText := carried.(string); !isText || (text != answer && !sameMoment(text, answer)) {
			differs()
		}
	default:
		// A number, a boolean or null.
		if !reflect.DeepEqual(carried, answered) {
			differs()
		}
	}
}

// sameMoment reports whether both texts are RFC 3339 times that name the same moment.
func sameMoment(first, second string) bool {
	firstTime, err := time.Parse(time.RFC3339Nano, first)
	if err != nil {
		return false
	}
	secondTime, err := time.Parse(time.RFC3339Nano, second)
	return err == nil && firstTime.Equal(secondTime)
}

// assertEveryFieldSet fails for each field of value, and of each struct, pointer and list that
// value holds, that is the zero value of its type. A row that compares two encodings of one value
// holds only the fields that value sets: a zero field is the same zero on both sides, or is
// omitted on both, whatever either side does with it. The fields are read from the type, not from
// a list that this file keeps, so a field that the type gets later fails here until the row sets
// it. A time is one value, not a struct of parts, so it is not walked into.
func assertEveryFieldSet(t *testing.T, path string, value reflect.Value) {
	t.Helper()
	if value.IsZero() {
		t.Errorf("%s is the zero value of its type: set it, so that the row compares it", path)
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		assertEveryFieldSet(t, path, value.Elem())
	case reflect.Struct:
		if value.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range value.NumField() {
			assertEveryFieldSet(t, path+"."+value.Type().Field(i).Name, value.Field(i))
		}
	case reflect.Slice:
		if value.Len() == 0 {
			t.Errorf("%s is empty: give it an element, so that the row compares one", path)
		}
		for i := range value.Len() {
			assertEveryFieldSet(t, fmt.Sprintf("%s[%d]", path, i), value.Index(i))
		}
	}
}
