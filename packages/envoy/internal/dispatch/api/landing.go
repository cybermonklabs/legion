// landing.go is the one read a cold dashboard page makes: GET /api/v1/landing answers who the
// caller is, what every page of the dashboard draws whatever its route, and what the page the
// caller opened draws before it can paint. Read route by route, a landing of the issue page is a
// chain of waves (packages/dispatch/e2e/landing-reads.e2e.ts measures them), because each wave
// must be answered before the next one knows what to ask for: the shell waits on whoami, the
// issue's documents on the issue, and the document's text and blocks on the document. This route
// knows all of that on the server, where each step costs a query rather than a round trip over
// the network.
//
// Nothing here reads the database itself. Each part calls the function the route it stands in
// for calls, so there is one query behind each part and the landing cannot answer something the
// route would not. A part that a reader must change belongs to that route's own file, never to
// this one.
//
// The database parts run one after another, never together. A request holds one pooled
// connection at a time (store.ErrNestedAcquire, which register's mark enforces), and two parts
// reading at once would take two; the reads are also short, and the waves this route removes are
// the cost that was paid in network round trips, not in query time.
//
// The parts a service outside the database answers are the exception: the agents and the
// subscribers, which the Envoy listener answers, the credential requests, which the secrets
// broker answers, and the issue's check results, whose read reads GitHub. Each starts before the
// first database part, runs beside them on a goroutine and a connection mark of its own, and is
// left null when its service has not answered within landingServiceBound (landingServicePart).
// Read in line with the rest, a listener, a broker or GitHub that accepted the connection and
// never answered held the whole landing for each client's own window in turn, and with it the
// first paint of every cold page.
//
// The listener answers the route roster too, which the agents and every database part that shows
// a route read: the landing reads it once, under the same bound, for all of them
// (startLandingRoster).
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The four pages a landing answers, by the ?page= value that names each. A value that is none of
// them is refused rather than answered with an empty page: a dashboard that asked for a landing
// this server does not know must read its page for itself, and a silently empty answer would
// have it draw nothing instead.
const (
	landingPageIssue    = "issue"
	landingPageBoard    = "board"
	landingPageInbox    = "inbox"
	landingPageDocument = "document"
)

// landingPageList is those four as a LANDING_INPUT refusal names them, in that order.
var landingPageList = strings.Join([]string{landingPageIssue, landingPageBoard, landingPageInbox, landingPageDocument}, ", ")

// The tabs of the issue page whose own reads a landing carries, by the ?tab= value that names
// each, beside the parts every issue landing holds: the Plan and Verification tabs each draw a
// document of their own, and the Conversation draws nothing until its asks and its handoffs have
// answered. Every other tab reads what it draws beyond those parts from its own routes, so no
// other value is taken: one that is none of these is refused, as an unknown page is, rather than
// answered without the parts the caller asked for.
const (
	landingTabPlan         = "plan"
	landingTabVerification = "verification"
	landingTabConversation = "conversation"
)

// landingTabs are those three in the order a LANDING_INPUT refusal names them, and landingTabList
// is that list joined for those refusals.
var (
	landingTabs    = []string{landingTabPlan, landingTabVerification, landingTabConversation}
	landingTabList = strings.Join(landingTabs, ", ")
)

// landingServiceBound is how long the landing waits on a service outside the database - the Envoy
// listener behind the agents, the subscribers and the route roster, the secrets broker behind the
// credential requests, GitHub behind the issue's check results - before it leaves that service's
// part null, or, for the roster, reads every route the landing shows as unknown.
//
// The dashboard draws nothing but its skeleton until the landing answers, so the bound is what one
// silent service costs every cold page, and the roster's bound is paid once however many parts
// show a route (startLandingRoster). A part left null costs far less: the page reads it from the
// route it stands in for once it has drawn, and that read waits on the service under the client's
// own window - envoy.CallWindow for the listener and cipher.CallTimeout for the broker, five
// seconds each, and for the results read githubapp.RequestTimeout, twenty seconds, for each
// comparison call it sends GitHub and ciReadDeadline, ten seconds, for all of its check-run
// reads together - while it holds what that part draws and nothing else. A route read unknown is
// what the route's own read answers for a listener silent past routeRosterTimeout, two seconds.
// A listener that answers between one and two seconds is the case the bound trades away: the
// landing seeds the route chips as unknown where the route's own read would have shown the
// route, and the page shows them unknown until those keys go stale (the client's 30,000 ms
// staleTime) and a later read of them answers. So the bound trades a late page against a late
// or an unknown chip, and it is short. Read in line with the database parts, a listener and a
// broker that accept a connection and never answer held the landing for the broker's window,
// then the roster fetch's (routeRosterTimeout, two seconds), then the listener's window again
// for the subscribers, and a GitHub that never answers held it for the results read's windows:
// RequestTimeout on each comparison call and ciReadDeadline on its check-run reads. One second is
// below routeRosterTimeout, so the landing's roster read never waits a roster fetch out. It is no
// shorter because the bound must be one a healthy service does not meet: a part a healthy
// service misses is null on every landing, which buys back the read the landing exists to save
// and writes a warning about a service that was answering.
const landingServiceBound = time.Second

// landingResponse is the body GET /api/v1/landing answers: the viewer, the shell every page
// draws, and the page the caller opened.
//
// Every part but the viewer is answered null when it could not be read - an issue key that is
// no issue, a slug that is no document, a listener, a broker or GitHub that did not answer
// within landingServiceBound, a read that failed - rather than refusing the whole landing. No
// GET route of this server is project-scoped (project_scope.go), so no null here says anything
// about what the caller may see. The dashboard reads anything the landing left
// null from the per-resource route it stands in for, so a null costs the page one wave and never
// draws a wrong page. The viewer is the one part that is not optional: a caller with no identity
// is answered the 401 the `me` routes answer, which the dashboard already reads as signed out,
// and a head the server cannot prove is a 503, since the event feed resumes from that id and a
// page that started its feed at an unproven head would miss the events committed under it.
type landingResponse struct {
	Viewer landingViewer `json:"viewer"`
	Shell  landingShell  `json:"shell"`
	Page   landingPage   `json:"page"`
}

// landingViewer is what GET /auth/whoami answers, at the same keys: the id at or below which
// every event is final, the kind of caller, their login, and the server's origins.
type landingViewer struct {
	// EventHead is the decimal id the page resumes its first events subscription from.
	EventHead string `json:"event_head"`
	// Kind is "user": this route resolves a person, as the `me` routes do.
	Kind string `json:"kind"`
	// Login is that person's canonical (lowercase) email.
	Login string `json:"login"`
	// Origins is the server's origins as GET /auth/whoami names them (Deps.WhoamiOrigins), absent
	// where it names none: a cold page reads its viewer here and not from whoami, and reads a
	// dashboard link at any of them as the reference its path names.
	Origins []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}

// landingShell is what every page of the dashboard reads whatever its route. Each field names
// the route it stands in for, so a reader can compare the two.
type landingShell struct {
	// Inbox is GET /api/v1/inbox with no filter: the open asks waiting on somebody.
	Inbox []inboxAsk `json:"inbox"`
	// PinnedIssues is GET /api/v1/issues?pinned=true: the caller's own pinned issues.
	PinnedIssues []model.IssueSummary `json:"pinned_issues"`
	// Projects is GET /api/v1/projects.
	Projects []model.Project `json:"projects"`
	// AgentStates is GET /api/v1/me/agents/state: the caller's state per agent conversation.
	AgentStates userAgentStates `json:"agent_states"`
	// UnreadReplies is the `total` of GET /api/v1/me/replies?kind=reply,agent&limit=1, which is
	// the number the Inbox badge shows; null when that read failed.
	UnreadReplies *int `json:"unread_replies"`
	// CredentialRequests is GET /api/v1/credential-requests?approver=me. It is null both when a
	// deployment has no secrets broker, which is that route's own answer, and when the read
	// failed or the broker did not answer within landingServiceBound: the page draws no
	// Needs-you badge either way.
	CredentialRequests *wire.PendingResponse `json:"credential_requests"`
	// PrioritySummary is GET /api/v1/priorities?summary=true with no project: the two fault
	// counts the navigation rail's Priorities entry adds, and no row of either list.
	PrioritySummary *model.Priorities `json:"priority_summary"`
	// Agents is GET /api/v1/agents: the live sessions, null when the listener did not answer
	// within landingServiceBound or the read failed.
	Agents []agentResponse `json:"agents"`
}

// landingPage holds the one page the caller asked for; the other three are null. It is one
// object with four members rather than one member whose shape depends on ?page= so that a reader
// of the generated types reads each page's parts under its own name.
type landingPage struct {
	Issue    *landingIssuePage    `json:"issue"`
	Board    *landingBoardPage    `json:"board"`
	Inbox    *landingInboxPage    `json:"inbox"`
	Document *landingDocumentPage `json:"document"`
}

// landingIssuePage is what the issue page draws before it paints, each field naming its route.
type landingIssuePage struct {
	// Issue is GET /api/v1/issues/{key}; null for a key that is no issue, or a read that failed.
	Issue *issueDetail `json:"issue"`
	// UserState is GET /api/v1/me/state.
	UserState userState `json:"user_state"`
	// Comments is GET /api/v1/issues/{key}/comments.
	Comments []shapedComment `json:"comments"`
	// Messages is GET /api/v1/issues/{key}/messages with no page: every message thread of the
	// issue. The new issue page's outline holds its one batched read of the names its nodes cite
	// until this list has answered, since each message is a node, so with it in the landing that
	// read waits on no other answer.
	Messages []messageRead `json:"messages"`
	// Asks is GET /api/v1/issues/{key}/asks?state=all, with no thread: every ask of the issue
	// with its newest reply. The page seeds this part for the reader that draws the asks
	// themselves (listIssueAsks in web/src/api/client.ts, which ProofDocument reads), and that
	// reader asks for no thread: the list is unpaged, so only a reader that draws the threads asks
	// for them (listIssueAskThreads), and AskThreads carries that read for the one tab that does.
	Asks []issueAskRow `json:"asks"`
	// OpenAsks is GET /api/v1/issues/{key}/asks?state=open, with no thread: the open asks the new
	// issue page's Dashboard, its header's count and its Details read under a key of their own
	// (openAsksQuery in web/src/api/queries.ts). Dashboard holds its one batched read of the names
	// its items cite until this list has answered, so with it in the landing that read waits on no
	// other answer.
	OpenAsks []issueAskRow `json:"open_asks"`
	// Threads is GET /api/v1/me/replies?issue={key}&state=unread: every thread of the issue
	// somebody else has written in since the caller read it. The new issue page's Dashboard reads
	// each of them by its thread's own route as it mounts, so with these rows in the landing those
	// reads wait on no other answer.
	Threads *model.MyRepliesResponse `json:"threads"`
	// Subscribers is GET /api/v1/issues/{key}/subscribers; null when the listener did not answer
	// within landingServiceBound.
	Subscribers []subscriber `json:"subscribers"`
	// Decisions is GET /api/v1/issues/{key}/decisions.
	Decisions *issueDecisions `json:"decisions"`
	// DecisionChanges is GET /api/v1/issues/{key}/comments?artifact=<id> for the issue's decisions
	// document: the comments anchored in it, which hold the Changes a person asked of its
	// decisions. The new issue page draws no decision of that document as waiting until this list
	// has answered, so with it in the landing Dashboard's names read waits on no other answer. It
	// is null where the issue holds no decisions document, which reads no such list.
	DecisionChanges *landingDecisionChanges `json:"decision_changes"`
	// Results is GET /api/v1/issues/{key}/results with no commit named: the checks of the issue's
	// Verification document with their results. The new issue page's outline names every address
	// its nodes cite in one batched read, and a check's words and a result's cite addresses no
	// other read of the page holds, so read from the route this answer would ask that read again
	// once it lands. Its read reads GitHub, so it is a service part (landingIssueResults), null
	// when GitHub did not answer within landingServiceBound, and for a key that is no issue, the
	// 404 that route answers for one.
	Results *issueCheckResults `json:"results"`
	// Coverage is GET /api/v1/issues/{key}/coverage: what each requirement of the issue's spec
	// lacks, which the Spec tab draws beside the requirement. It is null for a key that is no
	// issue, which is the 404 that route answers for one.
	Coverage *model.IssueCoverage `json:"coverage"`
	// ArchitectureSources is GET /api/v1/projects/{key}/architecture-sources for the issue's own
	// project, which the components line reads to learn whether the project has a model at all.
	// The project is the one the issue above names, so a caller asking for this landing names
	// only the issue; an issue that could not be read carries no project and leaves this null.
	ArchitectureSources []model.ArchitectureSource `json:"architecture_sources"`
	// Document is the issue's primary document - the artifact of its own `artifacts` whose id is
	// its `primary_artifact_id`, which is how the dashboard picks it (web/src/api/issue-cache.ts)
	// - with the three reads the Spec tab makes of it. It is null for an issue that has no
	// primary document, which is no failure: the page simply draws no spec.
	Document *landingIssueDocument `json:"document"`
	// TabDocument is the document of the tab ?tab= names, with the reads Document carries of the
	// primary one: the issue's plan (plan_artifact_id) for tab=plan and its Verification document
	// (verification_artifact_id) for tab=verification, which is how the dashboard picks each
	// (roleDocument in web/src/api/issue-cache.ts). The tab's editor names what the document's
	// text cites from the text this part seeds, so with it in the landing those names wait on no
	// other answer. It is null for every other tab, and for an issue that names no such document.
	TabDocument *landingIssueDocument `json:"tab_document"`
	// DocumentBlocks is GET /api/v1/artifacts/{id}/blocks of each of the issue's plan,
	// Verification and decisions documents (plan_artifact_id, verification_artifact_id and
	// decisions_artifact_id), once each and in that order, leaving out the primary document,
	// whose blocks Document carries, and the tab's document, whose blocks TabDocument carries.
	// The new issue page's outline holds its one batched read of the names its nodes cite until
	// these blocks have answered (treeDocumentIds in
	// web/src/features/issue-page/useIssueTree.ts), so with them in the landing that read waits
	// on no other answer. It is null for an issue that could not be read.
	DocumentBlocks []landingDocumentBlocks `json:"document_blocks"`
	// AskThreads is GET /api/v1/issues/{key}/asks?state=all&thread=1 for tab=conversation: every
	// ask of the issue with its newest reply and its thread, which the Conversation draws a card
	// of each from. It is null for every other tab.
	AskThreads []issueAskRow `json:"ask_threads"`
	// Handoffs is GET /api/v1/issues/{key}/handoffs for tab=conversation: every handoff of the
	// issue without its body, newest first, which the Conversation draws a card of each from. It
	// is null for every other tab.
	Handoffs []model.HandoffSummary `json:"handoffs"`
}

// landingDecisionChanges is the comments of the issue's decisions document, as the decisions
// document's Changes are read.
type landingDecisionChanges struct {
	// ArtifactID is the decisions document: the artifact of the issue's own `artifacts` that the
	// decisions part's `document` names, which is how the dashboard finds it
	// (web/src/features/decision-card/change-anchor.ts, decisionsDocumentId).
	ArtifactID string `json:"artifact_id"`
	// Comments is GET /api/v1/issues/{key}/comments?artifact=<artifact_id>.
	Comments []shapedComment `json:"comments"`
}

// landingDocumentBlocks carries a document's id beside its blocks because the list it stands in
// (landingIssuePage.DocumentBlocks) leaves out the primary document, the tab's document, each
// role the issue names no document for, and a document a role before it named, so a reader finds
// a document by its id, never by its place in the list.
type landingDocumentBlocks struct {
	ArtifactID string `json:"artifact_id"`
	// Blocks is GET /api/v1/artifacts/{artifact_id}/blocks; null where that read failed, or for
	// an artifact that is a file, which that route refuses NOT_DOCUMENT.
	Blocks []model.ArtifactBlock `json:"blocks"`
}

// landingIssueDocument is one of the issue's documents as its tab reads it: the primary document
// as the Spec tab does, and the plan or the Verification document as its own tab does.
type landingIssueDocument struct {
	// Artifact is GET /api/v1/artifacts/{id}.
	Artifact *artifactRead `json:"artifact"`
	// Text is GET /api/v1/artifacts/{id}/text.
	Text *artifactText `json:"text"`
	// Blocks is GET /api/v1/artifacts/{id}/blocks.
	Blocks []model.ArtifactBlock `json:"blocks"`
	// Read is GET /api/v1/me/documents/{id}/read: the version the caller last read, which the
	// tab marks the changed blocks from.
	Read *model.DocumentRead `json:"read"`
}

// landingBoardPage is what a project's board draws before it paints.
type landingBoardPage struct {
	// Issues is GET /api/v1/issues?project=<project>&open=true.
	Issues []model.IssueSummary `json:"issues"`
	// Inbox is GET /api/v1/inbox?project=<project>.
	Inbox []inboxAsk `json:"inbox"`
	// UserState is GET /api/v1/me/state.
	UserState userState `json:"user_state"`
	// ArchitectureSources is GET /api/v1/projects/{project}/architecture-sources, which the
	// project page reads to decide which tab it opens on.
	ArchitectureSources []model.ArchitectureSource `json:"architecture_sources"`
}

// landingInboxPage is what the Inbox page draws before it paints.
type landingInboxPage struct {
	// Threads is GET /api/v1/me/replies?kind=reply,agent&state=inbox.
	Threads *model.MyRepliesResponse `json:"threads"`
	// Dismissed is the first page of GET /api/v1/me/replies?kind=reply,agent&state=dismissed
	// when the Inbox's address asks for show=dismissed (unless narrowed to asks alone by agent or
	// section=needs-you), and null otherwise or when that read failed.
	Dismissed *model.MyRepliesResponse `json:"dismissed"`
	// Opened is the id of the row the Inbox opens in its reading column at the address the query
	// names, for this reader (inboxOpenRow), when the query asks for column=1: an ask's id, or
	// reply:<thread id> or agent:<thread id>. It is null where column=1 is absent, where the
	// Inbox opens none there, and where the landing could not read the rows the Inbox draws that
	// row from.
	Opened *string `json:"opened" description:"The id of the row the Inbox opens in its reading column at the address this query names, for this reader, when column=1 is sent: an ask's id, or reply:<thread id> or agent:<thread id>, the value of that address's ?item=. Null where column=1 is absent, where the Inbox opens none there, and where the landing could not read the rows it draws: the shell's inbox, or the reader's threads of the list the address shows."`
	// OpenedReads is what the reading column reads of the row Opened names as it draws it
	// (landingInboxOpenedReads). It is null where column=1 is absent, where the Inbox opens no
	// row, and for a row the column draws from the row alone: a question in no document. An
	// approval request is no row of this part either: its column reads the document's latest
	// version and what changed since its last approval (ApprovalBody in
	// web/src/features/inbox/ReadingPane.tsx), reads this part does not carry, so the page reads
	// them for itself.
	OpenedReads *landingInboxOpenedReads `json:"opened_reads"`
}

// landingInboxOpenedReads is what the Inbox's reading column reads of the row it opens as it draws
// that row, each read as the route it stands in for reads it, so the column draws from the landing
// and what it still reads - the editor's own admission read of a document's text, which no host's
// read may stand for, and the names a body cites - goes out with the page's first reads instead of
// a wave after these. The page seeds each field under its route's key, which the three ids name, so
// it finds them without finding the row.
//
// Which fields a row reads is the column's own choice (ReadingPane.tsx, PaneDocument.tsx,
// ThreadPane.tsx and ThreadBody.tsx in web/src/features/inbox): a question written as a decision
// block opens the document holding it, and so does an ask's thread whose ask is one; a comment
// thread reads its owner's comments, and opens the document its anchor names where the anchor
// names a block it can place; a thread in a project document that names no anchor finds that
// document by its address; a message thread reads its issue's messages, an ask's thread its ask,
// and an Agent row its session's conversations. A field the row does not read is null, and so is
// one whose read failed or answered not-found (landingPart), which the column then reads from its
// route.
type landingInboxOpenedReads struct {
	// IssueKey is the issue the column reads for the row - a decision block's question's, a comment
	// or message thread's, or the issue of an ask's thread whose ask is a decision block - which
	// Issue, Asks and Messages are read for, and Comments where it is set; null where it reads
	// none.
	IssueKey *string `json:"issue_key"`
	// ArtifactID is the document the row is in: the document the column opens, the one a comment's
	// anchor names where it cannot place it, or the project document a thread that names no anchor
	// was written in, whose comments Comments reads where IssueKey is null; null for a row in no
	// document.
	ArtifactID *string `json:"artifact_id"`
	// SessionID is the session an Agent row's thread was sent to; null for every other row.
	SessionID *string `json:"session_id"`
	// Issue is GET /api/v1/issues/{issue_key}.
	Issue *issueDetail `json:"issue"`
	// Artifact is GET /api/v1/artifacts/{artifact_id}, for a document the column opens and for a
	// project document a thread in it that names no anchor is found by, whose own address, GET
	// /api/v1/projects/{project}/artifacts/{slug}, answers the same body.
	Artifact *artifactRead `json:"artifact"`
	// Text is GET /api/v1/artifacts/{artifact_id}/text of the document the column opens.
	Text *artifactText `json:"text"`
	// Blocks is GET /api/v1/artifacts/{artifact_id}/blocks of the document the column opens.
	Blocks []model.ArtifactBlock `json:"blocks"`
	// Asks is GET /api/v1/issues/{issue_key}/asks?state=all, with no thread, where the document
	// the column opens is the issue's: the asks its decision blocks are drawn from.
	Asks []issueAskRow `json:"asks"`
	// DocumentAsks is GET /api/v1/artifacts/{artifact_id}/asks?state=all, where the document the
	// column opens is a project's: the asks its decision blocks are drawn from.
	DocumentAsks []shapedAsk `json:"document_asks"`
	// Comments is a comment thread's owner's comments: GET /api/v1/issues/{issue_key}/comments,
	// or GET /api/v1/artifacts/{artifact_id}/comments for a thread on no issue.
	Comments []shapedComment `json:"comments"`
	// Messages is GET /api/v1/issues/{issue_key}/messages with no page, for a message thread.
	Messages []messageRead `json:"messages"`
	// AskThread is GET /api/v1/asks/{id} for an ask's thread, whose id is the ask's.
	AskThread *askRead `json:"ask_thread"`
	// AgentMessages is GET /api/v1/agents/{session_id}/messages, for an Agent row.
	AgentMessages []messageRead `json:"agent_messages"`
}

// landingDocumentPage is what a project document's page draws before it paints.
type landingDocumentPage struct {
	// Artifact is GET /api/v1/projects/{project}/artifacts/{slug}; null for a slug that is no
	// document of that project, and with it every part below, which that document names.
	Artifact *artifactRead `json:"artifact"`
	// Text is GET /api/v1/artifacts/{id}/text.
	Text *artifactText `json:"text"`
	// Blocks is GET /api/v1/artifacts/{id}/blocks.
	Blocks []model.ArtifactBlock `json:"blocks"`
	// Asks is GET /api/v1/artifacts/{id}/asks?state=all.
	Asks []shapedAsk `json:"asks"`
	// Subscribers is GET /api/v1/artifacts/{id}/subscribers; null when the listener did not
	// answer within landingServiceBound.
	Subscribers []subscriber `json:"subscribers"`
	// Comments is GET /api/v1/artifacts/{id}/comments.
	Comments []shapedComment `json:"comments"`
	// References is GET /api/v1/references?to=<the document's address>, with no kind and no
	// since: the Referenced by panel's read, at the address the page writes for the document
	// (artifactReference).
	References *graphReferencesRead `json:"references"`
}

// landingRequest is one landing as its query asks for it: the page, the parameters that page
// needs, the issue page's tab where the caller named one, and the Inbox's address where the
// page is the Inbox. parseLandingRequest refuses anything else, so the reads below run only for
// a request that names a page this server can answer.
type landingRequest struct {
	page    string
	key     string
	project string
	slug    string
	// tab is the issue page's tab whose own reads the landing carries (landingTabList); "" for
	// none.
	tab string
	// inbox is the Inbox's address, read with page=inbox alone; the Inbox as it opens for every
	// other page.
	inbox inboxNarrowing
}

// landingInboxNames are the query names of the Inbox's address and reading-column flag as a
// landing carries them (landingQuery's Item to Column), which page=inbox alone takes.
var landingInboxNames = []string{"item", "assignee", "agent", "section", "show", "word", "sort", "group", "filter", "fold", "column"}

// inboxFilterUsage describes the filter words parseLandingInbox accepts, built from
// inboxFilterValues so the refusal cannot drift from the accepted values.
var inboxFilterUsage = fmt.Sprintf(
	"priority %s, urgency %s, type %s, or project a project's key or %s",
	joinOr(inboxFilterValues["priority"]),
	joinOr(inboxFilterValues["urgency"]),
	joinOr(inboxFilterValues["type"]),
	inboxNoValue,
)

// joinOr joins words as prose ("a, b or c").
func joinOr(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	default:
		return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
	}
}

// parseLandingRequest reads ?page=, the parameters that page needs, the issue page's ?tab= and
// the Inbox's address, and writes the refusal itself when it cannot. Every refusal is 400
// LANDING_INPUT and names what the route takes: a landing answered empty instead would have the
// dashboard draw nothing, where a refusal has it read its page from the routes it already knows.
func parseLandingRequest(w http.ResponseWriter, r *http.Request) (landingRequest, bool) {
	query := r.URL.Query()
	read := landingRequest{
		page:    strings.TrimSpace(query.Get("page")),
		key:     strings.TrimSpace(query.Get("key")),
		project: strings.TrimSpace(query.Get("project")),
		slug:    strings.TrimSpace(query.Get("slug")),
		tab:     strings.TrimSpace(query.Get("tab")),
	}
	switch read.page {
	case "":
		writeError(w, r, apicode.LandingInput, fmt.Sprintf("page is required: it is %s", landingPageList))
		return landingRequest{}, false
	case landingPageIssue:
		if read.key == "" {
			writeError(w, r, apicode.LandingInput, "page=issue needs key, the issue's key")
			return landingRequest{}, false
		}
	case landingPageBoard:
		if read.project == "" {
			writeError(w, r, apicode.LandingInput, "page=board needs project, the project's key")
			return landingRequest{}, false
		}
	case landingPageDocument:
		if read.project == "" || read.slug == "" {
			writeError(w, r, apicode.LandingInput,
				"page=document needs project and slug, the project's key and the document's slug")
			return landingRequest{}, false
		}
	case landingPageInbox:
		// The Inbox is the caller's own; it needs nothing of the query.
	default:
		writeError(w, r, apicode.LandingInput,
			fmt.Sprintf("page %q is no landing of this dashboard: it is %s", read.page, landingPageList))
		return landingRequest{}, false
	}
	// A tab named with no value is refused with any other value the route does not know: it is
	// something the caller wrote, and answering it as no tab would leave out the parts it asked
	// for without saying so.
	if query.Has("tab") {
		if read.page != landingPageIssue {
			writeError(w, r, apicode.LandingInput,
				fmt.Sprintf("tab names a tab of page=issue, the one page with tabs, not of page=%s", read.page))
			return landingRequest{}, false
		}
		if !slices.Contains(landingTabs, read.tab) {
			writeError(w, r, apicode.LandingInput,
				fmt.Sprintf("tab %q is no tab whose reads the landing carries: it is %s", read.tab, landingTabList))
			return landingRequest{}, false
		}
	}
	if read.page != landingPageInbox {
		// The Inbox's address and reading-column flag answer nothing of another page, and a caller
		// that sent them would read an answer that left them out without saying so.
		for _, name := range landingInboxNames {
			if query.Has(name) {
				writeError(w, r, apicode.LandingInput,
					fmt.Sprintf("%s names the Inbox's address or reading column, which page=inbox alone takes, not page=%s", name, read.page))
				return landingRequest{}, false
			}
		}
		return read, true
	}
	inbox, refusal := parseLandingInbox(query)
	if refusal != "" {
		writeError(w, r, apicode.LandingInput, refusal)
		return landingRequest{}, false
	}
	read.inbox = inbox
	return read, true
}

// parseLandingInbox reads the Inbox's address and reading-column flag off a landing's query
// (landingQuery's Item to Column) and answers the refusal of the first value that is none of its
// name's words, "" where every one reads. The values are the page's own reading of its address,
// so each is taken as it is sent: a name the address leaves at its default is not sent at all,
// and one sent empty is refused, since no row, person, session or word is the empty one.
func parseLandingInbox(query url.Values) (inboxNarrowing, string) {
	var narrowing inboxNarrowing
	if query.Has("item") {
		if narrowing.item = query.Get("item"); narrowing.item == "" {
			return inboxNarrowing{}, "item is the row the Inbox's address names: an ask's id, or reply:<thread id> or agent:<thread id>"
		}
	}
	if query.Has("assignee") {
		// Named at all, the selection replaces the default, the reader alone. everyone is the
		// cleared selection, which keeps every row, and beside a person it adds nobody, as the
		// page reads its own address.
		narrowing.assignees = []string{}
		for _, assignee := range query["assignee"] {
			switch assignee {
			case "":
				return inboxNarrowing{}, "assignee is a person's login, unassigned, or everyone for every person"
			case inboxEveryone:
			default:
				narrowing.assignees = append(narrowing.assignees, assignee)
			}
		}
	}
	if query.Has("agent") {
		if narrowing.agent = query.Get("agent"); narrowing.agent == "" {
			return inboxNarrowing{}, "agent is the id of the session whose asks alone the Inbox lists"
		}
	}
	if query.Has("section") {
		if section := query.Get("section"); section != "needs-you" {
			return inboxNarrowing{}, fmt.Sprintf("section %q is no section of the Inbox: it is needs-you", section)
		}
		narrowing.needsYou = true
	}
	if query.Has("show") {
		switch show := query.Get("show"); show {
		case "inbox":
		case "dismissed":
			narrowing.dismissed = true
		default:
			return inboxNarrowing{}, fmt.Sprintf("show %q is no list of the Inbox: it is inbox or dismissed", show)
		}
	}
	if narrowing.words = query["word"]; slices.Contains(narrowing.words, "") {
		return inboxNarrowing{}, "word is one word of the Inbox's search, lowercased"
	}
	if query.Has("sort") {
		if narrowing.sort = query.Get("sort"); !slices.Contains(inboxSorts, narrowing.sort) {
			return inboxNarrowing{}, fmt.Sprintf("sort %q is no order of the Inbox: it is %s", narrowing.sort, strings.Join(inboxSorts, ", "))
		}
	}
	if query.Has("group") {
		if narrowing.group = query.Get("group"); !slices.Contains(inboxGroupBys, narrowing.group) {
			return inboxNarrowing{}, fmt.Sprintf("group %q is no banding of the Inbox: it is %s", narrowing.group, strings.Join(inboxGroupBys, ", "))
		}
	}
	for _, chosen := range query["filter"] {
		field, value, _ := strings.Cut(chosen, ":")
		at := slices.Index(inboxFilterFields[:], field)
		values, closed := inboxFilterValues[field]
		if at < 0 || value == "" || (closed && !slices.Contains(values, value)) {
			return inboxNarrowing{}, fmt.Sprintf("filter %q is no filter of the Inbox: it is <field>:<value>, %s", chosen, inboxFilterUsage)
		}
		narrowing.filters[at] = append(narrowing.filters[at], value)
	}
	for _, fold := range query["fold"] {
		// A login holds no colon, so the first one ends it.
		login, band, found := strings.Cut(fold, ":")
		if !found || login == "" {
			return inboxNarrowing{}, fmt.Sprintf("fold %q is no fold: it is <login>:<band key>, or <login>: for a login that folded none", fold)
		}
		if narrowing.folds == nil {
			narrowing.folds = map[string][]string{}
		}
		bands := narrowing.folds[login]
		if band != "" {
			bands = append(bands, band)
		} else if bands == nil {
			bands = []string{}
		}
		narrowing.folds[login] = bands
	}
	if query.Has("column") {
		if column := query.Get("column"); column != "1" {
			return inboxNarrowing{}, fmt.Sprintf("column %q is no value of column: it is 1", column)
		}
		narrowing.column = true
	}
	return narrowing, ""
}

// getLanding answers one page's whole cold read. The caller is resolved as the `me` routes
// resolve one, so a browser with no cookie reads the same 401 it reads from whoami.
//
// The dashboard asks every read for the display trees of the stored texts it answers
// (`Dispatch-Trees: 1`, wantsDisplayTrees), this one included, and each part is read with what
// this request asked for, so a part carries exactly the trees the route it stands in for would.
// So with the form of a document's markdown: the dashboard reads the text routes with
// `Dispatch-Asks: 1` (readsAsks), and sends it here too, so the text a page opens is read in the
// form its text route serves that reader (loadArtifactText), and a request without it reads the
// kept form that route serves one. The answer depends on that header, so it names it in Vary.
//
// Each part that reads the node and tuple store reads it for the reader its route reads it for,
// so a node reserved for its author is in the part exactly when it is in the route's answer. For
// every route but the comment lists that reader is the caller: the inbox's route names it with
// actingPerson as this one does, the others with actingReader, and the two prove one author for
// every credential that holds the person scope this route requires - the cookie its login, a
// personal or broker-issued token the person it names (graphstore's provedAuthor) - which is the
// author an author-private read compares. The comment lists are read as everyReader, as their
// route reads them (answerCommentList), since that route keeps its answer for every reader of
// the owner: read for the caller, the landing would seed the block a reply answers where the
// route leaves it null, and the page would drop it at its first refetch.
func (s *server) getLanding(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", contracts.DispatchAsksHeader)
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	read, ok := parseLandingRequest(w, r)
	if !ok {
		return
	}
	head, err := s.eventFeedHead(r.Context())
	if err != nil {
		// A read the page's own leaving cut short says nothing of the database.
		if r.Context().Err() == nil {
			slog.Warn("dispatch: the landing could not read the event log's head", "error", err)
		}
		// The two refusals GET /auth/whoami answers, by the same codes: the page asks again for
		// as long as EVENT_HEAD_UNAVAILABLE lasts, since it ends on its own, and shows
		// EVENT_HEAD_READ_FAILED as an error after a few tries.
		if errors.Is(err, ErrEventHeadUnproven) {
			writeError(w, r, apicode.EventHeadUnavailable, "no event id is proven final yet; ask again")
			return
		}
		writeError(w, r, apicode.EventHeadReadFailed, "the event log's head could not be read")
		return
	}
	trees := wantsDisplayTrees(r)
	// kept for one release: stored-ask-state
	kept := !readsAsks(r)
	// The landing's roster read and the parts a service answers are on their way before the first
	// database part is read. The service parts are taken after the last database part, so a slow
	// listener, broker or GitHub costs them landingServiceBound beside the database reads; the
	// roster's bound is paid once, by the first part that shows a route, however many do
	// (startLandingRoster).
	ctx := s.startLandingRoster(r.Context())
	services := s.startLandingServices(ctx, caller, read, trees)
	answer := landingResponse{
		Viewer: landingViewer{EventHead: strconv.FormatInt(head, 10), Kind: "user", Login: caller.ID, Origins: s.deps.WhoamiOrigins},
		Shell:  s.landingShell(ctx, caller, trees),
	}
	switch read.page {
	case landingPageIssue:
		answer.Page.Issue = s.landingIssuePage(ctx, caller, read.key, read.tab, kept, trees)
		answer.Page.Issue.Subscribers = services.issueSubscribers.wait()
		answer.Page.Issue.Results = services.issueResults.wait()
	case landingPageBoard:
		answer.Page.Board = s.landingBoardPage(ctx, caller, read.project, trees)
	case landingPageInbox:
		answer.Page.Inbox = s.landingInboxPage(ctx, caller, answer.Shell.Inbox, read.inbox, kept, trees)
	case landingPageDocument:
		answer.Page.Document = s.landingDocumentPage(ctx, caller, read.project, read.slug, kept, trees)
	}
	answer.Shell.Agents = services.agents.wait()
	answer.Shell.CredentialRequests = services.credentialRequests.wait()
	WriteJSON(w, http.StatusOK, answer)
}

// landingPart keeps one part's failure out of the rest of the answer: the part is left at its
// zero value, which the response encodes as null, and the dashboard reads that part from the
// route it stands in for.
//
// A failure is logged with the part's name, so an operator reading the log sees which read failed
// on a landing that answered 200. Two kinds of null are no failure and are not logged, since the
// routes the landing stands in for log neither, and a warn line an operator reads must be a read
// that went wrong:
//
//   - A not-found (landingNotFound): an issue key that is no issue, a slug that is no document of
//     the project, a filename two documents of the project share, a slug that names a file,
//     which has no text and no blocks. Each is the caller's own miss, which the route answers
//     404, 400 NOT_DOCUMENT or 400 ARTIFACT_REFERENCE_AMBIGUOUS and writes no line for; logged,
//     every visit to an issue that was never filed or a document since renamed would write one.
//   - A part read once the request's own context had ended (ctx is the request's): the page went
//     away, and every part not yet read fails on that alone. The head read above the parts skips
//     such a request for the same reason (getLanding). Logged, one closed tab would write a line
//     for each part the landing had not reached, as many as the landing's timing left unread,
//     which TestLandingWarnsOfNoPartACancelledRequestLeftOut refuses for an issue landing
//     cancelled at its first listener read.
//
// Every other failure is logged: a service's refusal, a query that failed, a broker answer that
// did not decode. A part whose service did not answer within landingServiceBound is logged once,
// as late, by landingServicePart.wait rather than here, so a slow service reads as slow.
//
// Every name below is prefixed with the arm of the answer it belongs to - `shell.`, `issue.`,
// `board.`, `inbox.`, and `document.` for a project document's page - and nothing else is. The
// issue page's own primary document and the project document page both read a document, and
// without the prefix both would log `document.artifact`, `document.text` and `document.blocks`,
// so an operator could not tell which of the two pages had failed. One prefix per arm answers
// that for every part at once - the issue page's document is `issue.document.artifact` - rather
// than renaming the three colliding names and leaving the next pair to collide.
//
// The value is returned as it was read, so a part is the same whether it is logged or not. The
// zero value a failure returns is the nil the response encodes as null, which is why each caller
// assigns what this answers straight into its field: on an error the field is set to the nil it
// already held.
func landingPart[T any](ctx context.Context, name string, value T, err error) T {
	if err == nil {
		return value
	}
	if ctx.Err() == nil && !landingNotFound(err) {
		slog.Warn("dispatch: the landing left a part out", "part", name, "error", err)
	}
	var none T
	return none
}

// landingNotFound is whether err is a part's not-found: what the route the part stands in for
// answers 404, 400 NOT_DOCUMENT or 400 ARTIFACT_REFERENCE_AMBIGUOUS for, which no route logs
// (writeHandlerError logs an apiError only when it is a 500). The loaders report one in four
// ways, and each is taken here: readIssue answers pgx.ErrNoRows for an issue key that is no
// issue, which writeHandlerError answers 404 NOT_FOUND; loadArtifactByDocumentReference answers a
// 404 ARTIFACT_NOT_FOUND apiError for a slug that is no document, and a 400
// ARTIFACT_REFERENCE_AMBIGUOUS apiError for a filename two documents of the project share, which
// the caller must name by one of the slugs that refusal lists; and loadArtifactText and
// loadArtifactBlocks answer a 400 NOT_DOCUMENT apiError for an artifact that is a file. An
// apiError whose code /api/v1 answers 404 is taken whatever the code, since the code only names
// what was missing: the landing is a /api/v1 route.
func landingNotFound(err error) bool {
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	var refused *apiError
	if !errors.As(err, &refused) {
		return false
	}
	return refused.code.V1Status() == http.StatusNotFound || refused.code == apicode.NotDocument ||
		refused.code == apicode.ArtifactReferenceAmbiguous
}

// landingShell reads what every page draws from the database. The agents and the credential
// requests, which a service answers, are startLandingServices' to read.
func (s *server) landingShell(ctx context.Context, caller model.Actor, trees bool) landingShell {
	var shell landingShell

	// The inbox as the dashboard reads it on every page: no project and no assignee narrowing.
	inbox, err := s.loadInbox(ctx, caller, "", "", "", trees)
	shell.Inbox = landingPart(ctx, "shell.inbox", inbox, err)

	// The pinned issues as GET /api/v1/issues?pinned=true binds them, unpaged.
	pinnedRead := issueListRead{pinnedBy: caller.ID}
	pinned, _, err := s.loadIssueListing(ctx, s.issueListStatement(ctx, pinnedRead), pinnedRead.arguments(), false)
	shell.PinnedIssues = landingPart(ctx, "shell.pinned_issues", pinned, err)

	projects, err := s.loadProjects(ctx)
	shell.Projects = landingPart(ctx, "shell.projects", projects, err)

	states, err := s.loadUserAgentStates(ctx, caller.ID, nil)
	shell.AgentStates = landingPart(ctx, "shell.agent_states", states, err)

	// The badge's own read: one row of the unread state, whose total is every unread thread of
	// both kinds. The row itself is thrown away, as the page throws it away.
	one := 1
	replies, err := s.readMyReplies(ctx, caller, myRepliesRead{
		reply: true, agent: true, state: myRepliesStateUnread, limit: &one,
	})
	shell.UnreadReplies = landingPart(ctx, "shell.unread_replies", &replies.Total, err)

	// The rail's own read: the two fault counts over every project, as the rail asks for them.
	// The narrowing is the empty list rather than nil, as the route passes it: a nil slice is
	// sent as NULL, which the project filter reads as no project at all rather than every one.
	priorities, _, err := s.readPriorities(ctx, []string{}, true)
	shell.PrioritySummary = landingPart(ctx, "shell.priority_summary", &priorities, err)
	return shell
}

// landingIssuePage reads what the issue page draws, each part through landingPart of its own,
// so a read that failed leaves that part null and no other. A key that is no issue leaves the
// issue null and with it the parts read through it - its document, its tab's document, its
// coverage, its project's architecture sources, its decisions document's comments and its role
// documents' blocks; every other part is read by the key alone and is answered as its own route
// answers that key (landing_test.go, TestLandingLeavesAnUnknownIssueNullAndAnswersTheShell). tab
// is the tab whose own reads the caller asked for (landingRequest.tab), "" for none. Its
// subscribers, which the listener answers, and its check results, which read GitHub, are read
// beside it (startLandingServices) and set into it by getLanding.
func (s *server) landingIssuePage(ctx context.Context, caller model.Actor, key, tab string, kept, trees bool) *landingIssuePage {
	page := &landingIssuePage{}

	read, err := s.loadIssueDetail(ctx, caller, key, trees)
	page.Issue = landingPart(ctx, "issue.detail", &read, err)

	state, err := s.loadUserState(ctx, caller.ID)
	page.UserState = landingPart(ctx, "issue.user_state", state, err)

	// Shaped as the comments route shapes them, over the page's reader, which the coverage part
	// below registers with too and which resolves at the end, so the page reads the stored trees
	// once for both. Read as everyReader, as that route reads them (getLanding says why).
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, issueOwner(key), "")
	reader := s.readDisplayTrees(ctx, trees)
	page.Comments = shapedComments(landingPart(ctx, "issue.comments", comments, err), reader)

	if tab == landingTabConversation {
		// Read once with threads, as the Conversation asks for them, and derive Asks as threadless
		// copies rather than reading the issue's asks a second time: Thread is omitempty, so each
		// copy answers as GET /api/v1/issues/{key}/asks?state=all does.
		askThreads, err := s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", true, trees)
		page.AskThreads = landingPart(ctx, "issue.ask_threads", askThreads, err)
		if page.AskThreads != nil {
			asks := make([]issueAskRow, len(page.AskThreads))
			for index, row := range page.AskThreads {
				row.Thread = nil
				asks[index] = row
			}
			page.Asks = asks
		}
	} else {
		// With no thread, as the reader the page seeds this part for asks for it: the list is
		// unpaged, so a thread read here is read for every ask of the issue and drawn by no one.
		asks, err := s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", false, trees)
		page.Asks = landingPart(ctx, "issue.asks", asks, err)
	}

	// As GET /api/v1/issues/{key}/asks?state=open reads them, with no thread, for the caller.
	open, err := s.loadIssueAskRows(ctx, caller, issueOwner(key), "open", false, trees)
	page.OpenAsks = landingPart(ctx, "issue.open_asks", open, err)

	// As GET /api/v1/issues/{key}/messages reads it with no page, for the caller.
	messages, err := s.loadIssueMessages(ctx, caller, key, trees)
	page.Messages = landingPart(ctx, "issue.messages", messages, err)

	// As GET /api/v1/me/replies reads ?issue=<key>&state=unread with no ?kind=: the Reply rows of
	// that one issue, unpaged, each with its subject's tree where the request asked for trees.
	threads, err := s.readMyReplies(ctx, caller, myRepliesRead{
		reply: true, state: myRepliesStateUnread, issue: key, trees: trees,
	})
	page.Threads = landingPart(ctx, "issue.threads", &threads, err)

	decisions, err := s.loadIssueDecisions(ctx, caller, key, trees)
	page.Decisions = landingPart(ctx, "issue.decisions", &decisions, err)

	// The Conversation draws none of its list until its asks and its handoffs have answered, so
	// its cards' own reads - the names their words cite, the caller's unread threads - start only
	// once they have: read here, those wait on no other answer.
	if tab == landingTabConversation {
		handoffs, err := s.loadHandoffs(ctx, key)
		page.Handoffs = landingPart(ctx, "issue.handoffs", handoffs, err)
	}

	if page.Issue != nil {
		// The coverage route answers 404 for an issue nobody has, so the landing reads it only
		// for an issue it has already read; a key that is no issue leaves this part null and the
		// page reads that 404 from the route itself. Each requirement registers its tree with the
		// page's reader, as the route's do with the route's (issueCoverage).
		coverage, err := s.issueCoverage(ctx, s.deps.Store.Pool, caller, key, reader)
		page.Coverage = landingPart(ctx, "issue.coverage", &coverage, err)

		// The sources of the issue's own project. The project is in the issue read above, so the
		// landing takes it from there rather than having the caller name it: a caller who named
		// it could name a project that is not this issue's, and the page would seed the
		// components line with another project's model.
		sources, err := s.loadProjectArchitectureSources(ctx, page.Issue.Project)
		page.ArchitectureSources = landingPart(ctx, "issue.architecture_sources", sources, err)

		page.Document = s.landingIssueDocument(ctx, caller, page.Issue, page.Issue.PrimaryArtifactID, "issue.document", kept, trees)
		tabDocument := landingTabDocumentID(page.Issue, tab)
		page.TabDocument = s.landingIssueDocument(ctx, caller, page.Issue, tabDocument, "issue.tab_document", kept, trees)
		page.DocumentBlocks = s.landingIssueDocumentBlocks(ctx, page.Issue, tabDocument)
		if page.Decisions != nil {
			page.DecisionChanges = s.landingDecisionChanges(ctx, key, page.Issue, page.Decisions, reader)
		}
	}
	reader.resolve()
	return page
}

// landingTabDocumentID is the id of the document tab draws: the issue's plan for the Plan tab and
// its Verification document for the Verification tab, by the role the issue names each in, which
// is how the dashboard picks them (roleDocument in web/src/api/issue-cache.ts); "" for every other
// tab, and for a role the issue names no document for.
func landingTabDocumentID(issue *issueDetail, tab string) string {
	switch tab {
	case landingTabPlan:
		return issue.PlanArtifactID
	case landingTabVerification:
		return issue.VerificationArtifactID
	}
	return ""
}

// landingIssueDocument reads one of the issue's documents as its tab reads it: the artifact of the
// issue's own `artifacts` whose id is id. For the Spec tab that is its `primary_artifact_id`,
// which is the document the dashboard's own primarySpec picks, and for the Plan and Verification
// tabs the role document landingTabDocumentID names, which is the one roleDocument picks, so
// neither can open a document the dashboard would not. An empty id, which names no document, and
// an id of no artifact the issue holds have no document part at all. name is the part the
// document stands in, `issue.document` or `issue.tab_document`, which a warning about one of its
// reads names (landingPart).
//
// The artifact itself is the row the issue read already carries, and is not read a second time.
// The two rows are the same row by construction, not by luck: readIssue selects the issue's
// artifacts with issueArtifactsStatement and builds each through collectArtifacts ->
// scanArtifact, queueing the detail batch queueArtifactDetails fills, while loadArtifact selects
// one row and builds it through the same scanArtifact and then loadArtifactDetails - the same
// columns, the same scan and the same details either way. So a second read would answer what
// this function is already holding, which is what its first sentence says it answers.
//
// The issue arrives by pointer because this reads its artifacts and the detail behind them is the
// whole issue: its labels and its relations too. Taken by value it would all be copied to read a
// list. Its artifacts are already shaped as the artifact route shapes one (readIssue), so the
// document part carries the same trees that route would. kept and trees are the form and the
// trees the request asked for (getLanding), which the text is read with.
func (s *server) landingIssueDocument(ctx context.Context, caller model.Actor, issue *issueDetail, id, name string, kept, trees bool) *landingIssueDocument {
	if id == "" {
		return nil
	}
	index := slices.IndexFunc(issue.Artifacts, func(artifact artifactRead) bool {
		return artifact.ID == id
	})
	if index < 0 {
		return nil
	}
	// Into the issue's own slice, which the answer carries anyway, so the artifact is encoded
	// twice and copied never.
	artifact := &issue.Artifacts[index]
	document := &landingIssueDocument{Artifact: artifact}

	// No blocks beside the text: the document's blocks are a part of their own, below.
	text, err := s.loadArtifactText(ctx, artifact.Artifact, false, kept, trees)
	document.Text = landingPart(ctx, name+".text", &text, err)

	blocks, err := s.loadArtifactBlocks(ctx, artifact.Artifact)
	document.Blocks = landingPart(ctx, name+".blocks", blocks, err)

	mark, err := s.loadDocumentRead(ctx, caller.ID, artifact.ID)
	document.Read = landingPart(ctx, name+".read", &mark, err)
	return document
}

// landingIssueDocumentBlocks reads the blocks of the issue's plan, Verification and decisions
// documents - the artifacts of its own `artifacts` whose ids it names in plan_artifact_id,
// verification_artifact_id and decisions_artifact_id, which is how the dashboard picks them
// (roleDocument in web/src/api/issue-cache.ts) - each once and in that order, leaving out the
// primary document and tabDocument, the tab's document ("" for none), whose blocks
// landingIssueDocument reads. Each is read as GET /api/v1/artifacts/{id}/blocks reads it
// (loadArtifactBlocks), and one whose read fails carries null blocks and leaves the others as
// they are; an artifact that is a file is that route's NOT_DOCUMENT, the caller's own miss, which
// writes no warning.
func (s *server) landingIssueDocumentBlocks(ctx context.Context, issue *issueDetail, tabDocument string) []landingDocumentBlocks {
	documents := []landingDocumentBlocks{}
	read := []string{issue.PrimaryArtifactID, tabDocument}
	for _, role := range []struct{ name, id string }{
		{"plan", issue.PlanArtifactID},
		{"verification", issue.VerificationArtifactID},
		{"decisions", issue.DecisionsArtifactID},
	} {
		if role.id == "" || slices.Contains(read, role.id) {
			continue
		}
		index := slices.IndexFunc(issue.Artifacts, func(artifact artifactRead) bool {
			return artifact.ID == role.id
		})
		if index < 0 {
			continue
		}
		read = append(read, role.id)
		blocks, err := s.loadArtifactBlocks(ctx, issue.Artifacts[index].Artifact)
		documents = append(documents, landingDocumentBlocks{
			ArtifactID: role.id,
			Blocks:     landingPart(ctx, "issue.document_blocks."+role.name, blocks, err),
		})
	}
	return documents
}

// landingDecisionChanges reads the comments of the issue's decisions document as GET
// /api/v1/issues/{key}/comments?artifact=<id> reads them: every comment of the issue anchored in
// that document, oldest first, read as everyReader (getLanding says why) and shaped over the
// page's reader. The document is the artifact of the issue's own `artifacts` whose address is the
// one decisions names, which is the artifact the dashboard finds by that address's slug
// (decisionsDocumentId in web/src/features/decision-card/change-anchor.ts); an issue whose
// decisions name none, or name one the issue does not hold, reads no such list and answers nil.
func (s *server) landingDecisionChanges(ctx context.Context, key string, issue *issueDetail, decisions *issueDecisions, reader *displayTreeReader) *landingDecisionChanges {
	if decisions.Document == nil {
		return nil
	}
	index := slices.IndexFunc(issue.Artifacts, func(artifact artifactRead) bool {
		return artifactReference(artifact.Artifact) == *decisions.Document
	})
	if index < 0 {
		return nil
	}
	id := issue.Artifacts[index].ID
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, issueOwner(key), id)
	if landingPart(ctx, "issue.decision_changes", comments, err) == nil {
		return nil
	}
	return &landingDecisionChanges{ArtifactID: id, Comments: shapedComments(comments, reader)}
}

// landingBoardPage reads what a project's board draws.
func (s *server) landingBoardPage(ctx context.Context, caller model.Actor, project string, trees bool) *landingBoardPage {
	page := &landingBoardPage{}

	// The project's open issues as GET /api/v1/issues?project=&open=true binds them, unpaged.
	issuesRead := issueListRead{project: project, open: true}
	issues, _, err := s.loadIssueListing(ctx, s.issueListStatement(ctx, issuesRead), issuesRead.arguments(), false)
	page.Issues = landingPart(ctx, "board.issues", issues, err)

	inbox, err := s.loadInbox(ctx, caller, project, "", "", trees)
	page.Inbox = landingPart(ctx, "board.inbox", inbox, err)

	state, err := s.loadUserState(ctx, caller.ID)
	page.UserState = landingPart(ctx, "board.user_state", state, err)

	sources, err := s.loadProjectArchitectureSources(ctx, project)
	page.ArchitectureSources = landingPart(ctx, "board.architecture_sources", sources, err)
	return page
}

// landingInboxPage reads what the Inbox page draws: every thread of its two kinds, unpaged, as
// the page itself asks for them, each row carrying its subject's tree where the request asked for
// trees, as the route's rows do; under show=dismissed (unless narrowed to asks alone), the first
// page of the caller's dismissed threads, read with the same kinds, page size and trees as the
// page's own first dismissed read; and when narrowing.column is set, the row the Inbox at
// narrowing opens, picked from inbox (the shell's inbox, nil where that part was left out) and
// those threads, together with what the reading column reads of that row, in the form and with
// the trees the request asked for (kept and trees, getLanding).
func (s *server) landingInboxPage(ctx context.Context, caller model.Actor, inbox []inboxAsk, narrowing inboxNarrowing, kept, trees bool) *landingInboxPage {
	threads, err := s.readMyReplies(ctx, caller, myRepliesRead{
		reply: true, agent: true, state: myRepliesStateInbox, trees: trees,
	})
	page := &landingInboxPage{}
	page.Threads = landingPart(ctx, "inbox.threads", &threads, err)
	if narrowing.dismissed && !narrowing.asksOnly() {
		limit := myRepliesDismissedPage
		dismissed, err := s.readMyReplies(ctx, caller, myRepliesRead{
			reply: true, agent: true, state: myRepliesStateDismissed, limit: &limit, trees: trees,
		})
		page.Dismissed = landingPart(ctx, "inbox.dismissed", &dismissed, err)
	}
	if !narrowing.column {
		return page
	}
	if opened := s.landingInboxOpened(caller.ID, inbox, page.Threads, page.Dismissed, narrowing); opened.id != "" {
		page.Opened = &opened.id
		page.OpenedReads = s.landingInboxOpenedReads(ctx, caller, opened, kept, trees)
	}
	return page
}

// landingInboxOpened is the row the Inbox at narrowing opens (inboxOpenRow), picked from the rows
// the page draws it from: the asks of the shell's inbox, and the threads of the list narrowing
// shows (none for a list of asks alone, dismissed under show=dismissed, and else threads). It is
// no row, its id "", where one of those reads was left out: the page reads that part for itself,
// and what it lists then is no read the landing made.
func (s *server) landingInboxOpened(viewer string, inbox []inboxAsk, threads, dismissed *model.MyRepliesResponse, narrowing inboxNarrowing) inboxPickRow {
	if inbox == nil {
		return inboxPickRow{}
	}
	var rows []model.MyReplyRow
	switch {
	case narrowing.asksOnly():
	case narrowing.dismissed:
		if dismissed == nil {
			return inboxPickRow{}
		}
		rows = dismissed.Rows
	case threads == nil:
		return inboxPickRow{}
	default:
		rows = threads.Rows
	}
	return inboxOpenRow(viewer, s.clock().Now(), inbox, rows, narrowing)
}

// landingInboxOpenedReads reads what the reading column reads of row as it draws it (the type
// landingInboxOpenedReads says which reads each kind of row makes), each field through the loader
// of the route it stands in for and through landingPart of its own, so a read that failed leaves
// that field null and no other. An issue, a document or an ask gone since the list read the row
// answers the not-found its route answers, which leaves its field null and warns of nothing. kept
// and trees are the form and the trees the request asked for (getLanding). It answers nil for a
// row the column draws from the row alone, a question in no document, and for an approval request,
// whose column's reads this part does not carry.
//
// The artifact, the document's own asks and the comments are shaped over one reader, as the
// document page shapes its own (landingDocumentPage), so they are one read of the stored trees.
func (s *server) landingInboxOpenedReads(ctx context.Context, caller model.Actor, row inboxPickRow, kept, trees bool) *landingInboxOpenedReads {
	reads := &landingInboxOpenedReads{}
	// The document the column opens the row in, "" where it opens none.
	var opens string
	thread := row.thread
	switch {
	case row.ask != nil:
		// The column's own order (subjectOf in ReadingPane.tsx): an approval request is drawn as
		// one whatever block it names, and a question that names no block, or no document for
		// its block, is the card it draws from the row.
		ask := row.ask
		if (ask.Kind == "approval" && ask.Approval != nil) || !isDecisionBlock(&ask.Ask) {
			return nil
		}
		reads.IssueKey, opens = ask.IssueKey, ask.BlockArtifact.ID
	case thread.Kind == myReplyKindAgent:
		if thread.Session == nil {
			return nil
		}
		reads.SessionID = &thread.Session.ID
		messages, err := s.loadAgentMessages(ctx, caller, thread.Session.ID, trees)
		reads.AgentMessages = landingPart(ctx, "inbox.opened_reads.agent_messages", messages, err)
		return reads
	case thread.Kind == "message":
		// The column reads a message thread by its issue, and draws nothing of a row on none.
		if thread.Issue == nil {
			return nil
		}
		reads.IssueKey = &thread.Issue.Key
	case thread.Kind == "ask":
		read, err := s.loadAskRead(ctx, caller, thread.ThreadID, trees)
		reads.AskThread = landingPart(ctx, "inbox.opened_reads.ask_thread", &read, err)
		// An ask written as a decision block opens the document holding it, as the question does
		// (AskThreadPane in ThreadPane.tsx). The column learns that from this read, so a read
		// that failed opens no document here either.
		if reads.AskThread != nil && isDecisionBlock(&read.Ask.Ask) {
			reads.IssueKey, opens = read.Ask.IssueKey, read.Ask.BlockArtifact.ID
		}
	case thread.Kind == "comment":
		if thread.Issue != nil {
			reads.IssueKey = &thread.Issue.Key
		}
		if anchor := thread.Anchor; anchor != nil && anchor.ArtifactID != "" {
			reads.ArtifactID = &anchor.ArtifactID
			// The column opens the document only at a block it can place the thread under: an
			// orphaned anchor, and one that names no block, is the thread alone with its quote.
			if !anchor.Orphaned && anchor.BlockID != nil {
				opens = anchor.ArtifactID
			}
		}
	default:
		return nil
	}

	reader := s.readDisplayTrees(ctx, trees)
	if reads.IssueKey != nil {
		issue, err := s.loadIssueDetail(ctx, caller, *reads.IssueKey, trees)
		reads.Issue = landingPart(ctx, "inbox.opened_reads.issue", &issue, err)
	}
	if opens != "" {
		reads.ArtifactID = &opens
		s.landingInboxOpenedDocument(ctx, caller, reads, opens, reader, kept, trees)
	} else if thread != nil && thread.Document != nil && thread.Anchor == nil {
		// A thread in a project document that names no anchor: the column finds the document by
		// its address (useProjectArtifact in ThreadBody.tsx), and reads the thread's comments, or
		// for an ask's thread its unread set, under the id that read answers.
		artifact, err := s.loadArtifactByDocumentReference(ctx, s.deps.Store.Pool, artifactTarget{Project: thread.Document.Project}, thread.Document.Slug)
		if landingPart(ctx, "inbox.opened_reads.artifact", &artifact, err) != nil {
			reads.ArtifactID = &artifact.ID
			reads.Artifact = &artifactRead{Artifact: artifact}
			reads.Artifact.shape(reader)
		}
	}
	switch {
	case thread == nil:
	case thread.Kind == "message":
		messages, err := s.loadIssueMessages(ctx, caller, *reads.IssueKey, trees)
		reads.Messages = landingPart(ctx, "inbox.opened_reads.messages", messages, err)
	case thread.Kind == "comment" && (reads.IssueKey != nil || reads.ArtifactID != nil):
		// The owner's whole list, read as everyReader, as the comments routes read it (getLanding
		// says why): the issue's where the thread is on one, else its document's.
		commentOwner := documentOwner(deref(reads.ArtifactID))
		if reads.IssueKey != nil {
			commentOwner = issueOwner(*reads.IssueKey)
		}
		comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, commentOwner, "")
		reads.Comments = shapedComments(landingPart(ctx, "inbox.opened_reads.comments", comments, err), reader)
	}
	reader.resolve()
	return reads
}

// landingInboxOpenedDocument reads into reads the document id the reading column opens a row in,
// as the column reads it (useDocumentAtBlock in web/src/features/inbox/PaneDocument.tsx): the
// artifact, its text, its blocks, and the asks of its owner, which is the issue reads names where
// it names one and the document itself where it names none, as the column names it. The artifact
// is the row the issue read already carries where the document is one of the issue's, the same row
// GET /api/v1/artifacts/{id} reads (landingIssueDocument says why), and its route's own read
// otherwise; a document that could not be read reads no text and no blocks. reader is the part's,
// which the artifact and the document's own asks are shaped over.
func (s *server) landingInboxOpenedDocument(ctx context.Context, caller model.Actor, reads *landingInboxOpenedReads, id string, reader *displayTreeReader, kept, trees bool) {
	if reads.Issue != nil {
		if index := slices.IndexFunc(reads.Issue.Artifacts, func(artifact artifactRead) bool {
			return artifact.ID == id
		}); index >= 0 {
			reads.Artifact = &reads.Issue.Artifacts[index]
		}
	}
	if reads.Artifact == nil {
		artifact, err := s.loadArtifact(ctx, s.deps.Store.Pool, id)
		if landingPart(ctx, "inbox.opened_reads.artifact", &artifact, err) != nil {
			reads.Artifact = &artifactRead{Artifact: artifact}
			reads.Artifact.shape(reader)
		}
	}
	if reads.Artifact != nil {
		// No blocks beside the text: the document's blocks are a field of their own, below.
		text, err := s.loadArtifactText(ctx, reads.Artifact.Artifact, false, kept, trees)
		reads.Text = landingPart(ctx, "inbox.opened_reads.text", &text, err)
		blocks, err := s.loadArtifactBlocks(ctx, reads.Artifact.Artifact)
		reads.Blocks = landingPart(ctx, "inbox.opened_reads.blocks", blocks, err)
	}
	if reads.IssueKey != nil {
		// With no thread, as the document reads its owner's asks.
		asks, err := s.loadIssueAskRows(ctx, caller, issueOwner(*reads.IssueKey), "all", false, trees)
		reads.Asks = landingPart(ctx, "inbox.opened_reads.asks", asks, err)
		return
	}
	asks, _, err := s.queryOwnerAsks(ctx, s.deps.Store.Pool, caller, documentOwner(id), "all")
	reads.DocumentAsks = shapedAsks(landingPart(ctx, "inbox.opened_reads.document_asks", asks, err), reader)
}

// landingDocumentPage reads what a project document's page draws. The document is the part every
// other part names, so a slug that is no document of the project leaves them all null and the
// page reads the document itself, which is the refusal it already draws.
//
// The document, its asks and its comments are shaped as their own routes shape them, over one
// reader for the page, so the three are one read of the stored trees. The subscribers, which the
// listener answers, are read beside the database parts (landingServicePart), started here rather
// than with the shell's because they name the document this reads first.
//
// The references are the Referenced by panel's read, and the page names the documents its rows
// cite only once that read has answered, so a page that read it for itself would read those
// names a wave later. The panel reads the address the page writes for the document it draws
// (buildDispatchReference(documentRoute(artifact)) in web/src/features/refs/routes.ts), which
// artifactReference writes from the same row by the same rule (refs.ArtifactRef): a project
// document's `dispatch://<project>/artifact/<slug>`, the only kind of document a project's slug
// names (loadArtifactByDocumentReference reads ref_key `<project>/<slug>`, or a project document
// by its filename). The read is the references route's own (loadReferences) over a reader of its
// own, as that route shapes its answer.
func (s *server) landingDocumentPage(ctx context.Context, caller model.Actor, project, slug string, kept, trees bool) *landingDocumentPage {
	page := &landingDocumentPage{}

	artifact, err := s.loadArtifactByDocumentReference(ctx, s.deps.Store.Pool, artifactTarget{Project: project}, slug)
	if landingPart(ctx, "document.artifact", &artifact, err) == nil {
		return page
	}
	// Guarded as the issue page's subscribers are, for the reason given there
	// (startLandingServices): a deployment with no listener has nothing to answer this part with,
	// and reading it anyway would write a warn line on every document landing.
	var subscribers *landingServicePart[[]subscriber]
	if s.deps.Envoy != nil {
		subscribers = startLandingServicePart(ctx, s, "document.subscribers", func(ctx context.Context) ([]subscriber, error) {
			return s.loadSubscribers(ctx, documentSubscriberBase(artifact.Project, artifact.Slug))
		})
	}
	reader := s.readDisplayTrees(ctx, trees)
	page.Artifact = &artifactRead{Artifact: artifact}
	page.Artifact.shape(reader)

	// No blocks beside the text: the page's blocks are a part of their own, below.
	text, err := s.loadArtifactText(ctx, artifact, false, kept, trees)
	page.Text = landingPart(ctx, "document.text", &text, err)

	blocks, err := s.loadArtifactBlocks(ctx, artifact)
	page.Blocks = landingPart(ctx, "document.blocks", blocks, err)

	asks, _, err := s.queryOwnerAsks(ctx, s.deps.Store.Pool, caller, documentOwner(artifact.ID), "all")
	page.Asks = shapedAsks(landingPart(ctx, "document.asks", asks, err), reader)

	// Read as everyReader, as the comments route reads them (getLanding says why).
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, documentOwner(artifact.ID), "")
	page.Comments = shapedComments(landingPart(ctx, "document.comments", comments, err), reader)
	reader.resolve()

	// The caller is a person (getLanding's actingPerson), and human decides nothing a part
	// carries: only the first lines the refusal of an ambiguous prefix lists, and a refusal
	// leaves the part null.
	var references graphReferencesRead
	query, ref, unknownKinds, err := referencesQueryFor(artifactReference(artifact), "", "", s.deps.Origins)
	if err == nil {
		references, err = s.loadReferences(ctx, caller, query, ref, unknownKinds, true, trees)
	}
	page.References = landingPart(ctx, "document.references", &references, err)
	page.Subscribers = subscribers.wait()
	return page
}
