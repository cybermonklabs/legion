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
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	// DecisionChanges is GET /api/v1/issues/{key}/comments?artifact=<id> for each document a
	// Change of one of the issue's decisions can be anchored in (landingChangeDocumentIDs): the
	// comments anchored in it, which hold the Changes a person asked of its decisions. The new
	// issue page draws no decision as waiting until every one of these lists has answered, so with
	// them in the landing Dashboard's names read waits on no other answer. It is null where no
	// decision of the issue stands in such a document, which reads no such list.
	DecisionChanges []landingDecisionChanges `json:"decision_changes"`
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
	// DocumentBlocks is GET /api/v1/artifacts/{id}/blocks of each of the issue's plan and
	// Verification documents (plan_artifact_id and verification_artifact_id), once each and in
	// that order, leaving out the primary document, whose blocks Document carries, and the tab's
	// document, whose blocks TabDocument carries. The new issue page's outline holds its one
	// batched read of the names its nodes cite until these blocks have answered (treeDocumentIds in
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
	// ThreadReads is each of Threads' ask and comment threads read through its own route, GET
	// /api/v1/asks/{id} and GET /api/v1/comments/{id} (landingThreadReads), the newest
	// landingThreadReadsMax of them: the new issue page's Dashboard draws each thread it lists from
	// its own route's read, so with these in the landing it sends none. A message thread's read is
	// the entry of Messages its root names. Left out where Threads is null.
	ThreadReads *landingThreadReads `json:"thread_reads,omitzero"`
	// Cited is the summaries of the issue page's own issue and of what its texts cite
	// (landingCited): the comments, messages, asks and their threads, the threads its Dashboard
	// reads, the decisions and their changes, the checks and their results, and the text of its
	// spec and of its tab's document. Left out where those citations could not be read.
	Cited *landingCited `json:"cited,omitzero"`
	// ReferenceTargets is what GET /api/v1/reference-targets?ref=<address>&cites=1 answers for
	// each address the new issue page's outline and Dashboard name in their batched names reads of
	// what this page holds (landingTreeAddresses), at most landingReferenceTargetsMax of them, so
	// those reads send no request for an address carried here. Left out where it names no address
	// or its read failed.
	ReferenceTargets []landingReferenceTargets `json:"reference_targets,omitzero"`
}

// landingDecisionChanges is the comments of one document a Change of the issue's decisions can be
// anchored in, as Dashboard reads that document's Changes (decisionChangesQuery in
// web/src/api/queries.ts).
type landingDecisionChanges struct {
	// ArtifactID is the document: the one a decision an agent made stands in, as the decisions
	// part's entry for that decision names it (changeDocumentIds in
	// web/src/features/issue-page/decision-review.ts).
	ArtifactID string `json:"artifact_id"`
	// Comments is GET /api/v1/issues/{key}/comments?artifact=<artifact_id>; null where that read
	// failed.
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
	// Cited is the summaries of what the Inbox's texts cite (landingCited): the asks of the
	// shell's inbox and their threads, the rows of its threads, and what OpenedReads carries.
	// Left out where those citations could not be read.
	Cited *landingCited `json:"cited,omitzero"`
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
	AgentMessages []agentConversationRead `json:"agent_messages"`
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
	// (refs.ArtifactRef).
	References *graphReferencesRead `json:"references"`
	// Cited is the summaries of what the page's texts cite (landingCited): its text, its asks,
	// its comments and the excerpts of its Referenced by rows. Left out for a slug that is no
	// document, and where those citations could not be read.
	Cited *landingCited `json:"cited,omitzero"`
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
	// database part starts. The service parts are taken after the last database part, so a slow
	// listener, broker or GitHub costs them landingServiceBound beside the database parts; the
	// roster's bound is paid once, however many parts show a route (startLandingRoster).
	ctx := s.startLandingRoster(r.Context())
	services := s.startLandingServices(ctx, caller, read, trees)
	parts := s.newLandingDatabaseParts(ctx)
	// Joined on the way out as well as before the answer, so a panic on this goroutine, which
	// net/http recovers, still waits for every part it started.
	defer parts.join()
	// The parts take their places in the order they start (landingDatabaseParts), and a page's
	// longest chain runs through the parts that start only once another part has answered. So the
	// part that chain waits on starts first, and is among the first landingPartsAtOnce to read,
	// rather than behind the shell's six parts, whose answers nothing but the response waits on: the
	// issue page's issue, which its coverage, its project's architecture sources, its documents and
	// their blocks and its decision changes wait on; the Inbox's threads, which with the shell's
	// inbox, the shell's first part, the row the Inbox opens and that row's reads wait on; and a
	// project document's page's document, which every other part of that page waits on. The
	// shell's parts start next, and then the rest of the page's: each page starts every part of its
	// own that needs nothing of another before it waits on any, so all of them share
	// landingPartsAtOnce.
	var issue *landingDatabasePart[*issueDetail]
	var threads landingInboxThreads
	var document *landingDatabasePart[*model.Artifact]
	switch read.page {
	case landingPageIssue:
		issue = startLandingDatabasePart(parts, "issue.detail", func(ctx context.Context) (*issueDetail, error) {
			return landingAddressed(s.loadIssueDetail(ctx, caller, read.key, trees))
		})
	case landingPageInbox:
		threads = s.startLandingInboxThreads(parts, caller, read.inbox, trees)
	case landingPageDocument:
		document = startLandingDatabasePart(parts, "document.artifact", func(ctx context.Context) (*model.Artifact, error) {
			target := artifactTarget{Project: read.project}
			return landingAddressed(s.loadArtifactByDocumentReference(ctx, s.deps.Store.Pool, target, read.slug))
		})
	}
	shell := s.startLandingShell(parts, caller, trees)
	answer := landingResponse{
		Viewer: landingViewer{EventHead: strconv.FormatInt(head, 10), Kind: "user", Login: caller.ID, Origins: s.deps.WhoamiOrigins},
	}
	switch read.page {
	case landingPageIssue:
		page := s.landingIssuePage(parts, caller, issue, read.key, read.tab, kept, trees)
		answer.Page.Issue = page
		page.Results = services.issueResults.wait()
		// What the page's texts cite and what its outline and Dashboard name, read once every
		// part holding those texts and addresses has answered, the results' among them
		// (landing_names.go), beside the subscribers, which the listener answers. The names read
		// starts first: parts take their places in the order they start, and it reads nothing the
		// summaries read, so it waits behind none of them.
		citations := s.newLandingCitations()
		citations.issuePage(read.key, page)
		targets := s.startLandingReferenceTargets(parts, caller, landingTreeAddresses(read.key, page, citations), trees)
		cited := s.startLandingCited(parts, "issue", citations)
		page.Subscribers = services.issueSubscribers.wait()
		page.Cited = cited.wait()
		page.ReferenceTargets = targets.wait()
	case landingPageBoard:
		answer.Page.Board = s.landingBoardPage(parts, caller, read.project, trees)
	case landingPageInbox:
		answer.Page.Inbox = s.landingInboxPage(parts, caller, shell.inbox, threads, read.inbox, kept, trees)
	case landingPageDocument:
		answer.Page.Document = s.landingDocumentPage(parts, caller, document, kept, trees)
	}
	answer.Shell = shell.wait()
	answer.Shell.Agents = services.agents.wait()
	answer.Shell.CredentialRequests = services.credentialRequests.wait()
	// Every part a page waited on has answered by now; join waits for any part none waited on, so
	// no part's goroutine is still reading once the answer is written.
	parts.join()
	WriteJSON(w, http.StatusOK, answer)
}

// landingShellParts is what every page draws from the database, each part on its way
// (startLandingShell).
type landingShellParts struct {
	inbox           *landingDatabasePart[[]inboxAsk]
	pinnedIssues    *landingDatabasePart[[]model.IssueSummary]
	projects        *landingDatabasePart[[]model.Project]
	agentStates     *landingDatabasePart[userAgentStates]
	unreadReplies   *landingDatabasePart[*int]
	prioritySummary *landingDatabasePart[*model.Priorities]
}

// startLandingShell starts the reads of what every page draws from the database, each a part that
// needs nothing of the others. The agents and the credential requests, which a service answers,
// are startLandingServices' to read.
func (s *server) startLandingShell(parts *landingDatabaseParts, caller model.Actor, trees bool) landingShellParts {
	return landingShellParts{
		// The inbox as the dashboard reads it on every page: no project and no assignee narrowing.
		inbox: startLandingDatabasePart(parts, "shell.inbox", func(ctx context.Context) ([]inboxAsk, error) {
			return s.loadInbox(ctx, caller, "", "", "", trees)
		}),
		// The pinned issues as GET /api/v1/issues?pinned=true binds them, unpaged.
		pinnedIssues: startLandingDatabasePart(parts, "shell.pinned_issues", func(ctx context.Context) ([]model.IssueSummary, error) {
			read := issueListRead{pinnedBy: caller.ID}
			pinned, _, err := s.loadIssueListing(ctx, s.issueListStatement(ctx, read), read.arguments(), false)
			return pinned, err
		}),
		projects: startLandingDatabasePart(parts, "shell.projects", s.loadProjects),
		agentStates: startLandingDatabasePart(parts, "shell.agent_states", func(ctx context.Context) (userAgentStates, error) {
			return s.loadUserAgentStates(ctx, caller.ID, nil)
		}),
		// The badge's own read: one row of the unread state, whose total is every unread thread of
		// both kinds. The row itself is thrown away, as the page throws it away.
		unreadReplies: startLandingDatabasePart(parts, "shell.unread_replies", func(ctx context.Context) (*int, error) {
			one := 1
			replies, err := s.readMyReplies(ctx, caller, myRepliesRead{
				reply: true, agent: true, state: myRepliesStateUnread, limit: &one,
			})
			return &replies.Total, err
		}),
		// The rail's own read: the two fault counts over every project, as the rail asks for them.
		// The narrowing is the empty list rather than nil, as the route passes it: a nil slice is
		// sent as NULL, which the project filter reads as no project at all rather than every one.
		prioritySummary: startLandingDatabasePart(parts, "shell.priority_summary", func(ctx context.Context) (*model.Priorities, error) {
			priorities, _, err := s.readPriorities(ctx, []string{}, true)
			return &priorities, err
		}),
	}
}

// wait answers the shell once each of its parts has answered.
func (shell landingShellParts) wait() landingShell {
	return landingShell{
		Inbox:           shell.inbox.wait(),
		PinnedIssues:    shell.pinnedIssues.wait(),
		Projects:        shell.projects.wait(),
		AgentStates:     shell.agentStates.wait(),
		UnreadReplies:   shell.unreadReplies.wait(),
		PrioritySummary: shell.prioritySummary.wait(),
	}
}

// landingBoardPage reads what a project's board draws, each part a database part of its own that
// needs nothing of the others.
func (s *server) landingBoardPage(parts *landingDatabaseParts, caller model.Actor, project string, trees bool) *landingBoardPage {
	// The project's open issues as GET /api/v1/issues?project=&open=true binds them, unpaged.
	issues := startLandingDatabasePart(parts, "board.issues", func(ctx context.Context) ([]model.IssueSummary, error) {
		read := issueListRead{project: project, open: true}
		issues, _, err := s.loadIssueListing(ctx, s.issueListStatement(ctx, read), read.arguments(), false)
		return issues, err
	})
	inbox := startLandingDatabasePart(parts, "board.inbox", func(ctx context.Context) ([]inboxAsk, error) {
		return s.loadInbox(ctx, caller, project, "", "", trees)
	})
	userState := startLandingDatabasePart(parts, "board.user_state", func(ctx context.Context) (userState, error) {
		return s.loadUserState(ctx, caller.ID)
	})
	sources := startLandingDatabasePart(parts, "board.architecture_sources", func(ctx context.Context) ([]model.ArchitectureSource, error) {
		return s.loadProjectArchitectureSources(ctx, project)
	})
	return &landingBoardPage{
		Issues:              issues.wait(),
		Inbox:               inbox.wait(),
		UserState:           userState.wait(),
		ArchitectureSources: sources.wait(),
	}
}

// landingDocumentPage reads what a project document's page draws. The document (document.artifact)
// is the part every other part names, so getLanding starts it before the shell's parts; a slug
// that is no document of the project leaves them all null and the page reads the document itself,
// which is the refusal it already draws; every other part starts together once the document has
// answered.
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
// refs.ArtifactRef writes from the same row by the same rule: a project
// document's `dispatch://<project>/artifact/<slug>`, the only kind of document a project's slug
// names (loadArtifactByDocumentReference reads ref_key `<project>/<slug>`, or a project document
// by its filename). The read is the references route's own (loadReferences) over a reader of its
// own, as that route shapes its answer.
func (s *server) landingDocumentPage(parts *landingDatabaseParts, caller model.Actor, document *landingDatabasePart[*model.Artifact], kept, trees bool) *landingDocumentPage {
	pool := s.deps.Store.Pool
	page := &landingDocumentPage{}
	found := document.wait()
	if found == nil {
		return page
	}
	artifact := *found
	// Guarded as the issue page's subscribers are, for the reason given there
	// (startLandingServices): a deployment with no listener has nothing to answer this part with,
	// and reading it anyway would write a warn line on every document landing.
	var subscribers *landingServicePart[[]subscriber]
	if s.deps.Envoy != nil {
		subscribers = startLandingServicePart(parts.request, s, "document.subscribers", func(ctx context.Context) ([]subscriber, error) {
			return s.loadSubscribers(ctx, documentSubscriberBase(artifact.Project, artifact.Slug))
		})
	}
	// No blocks beside the text: the page's blocks are a part of their own.
	text := startLandingDatabasePart(parts, "document.text", func(ctx context.Context) (*artifactText, error) {
		return landingAddressed(s.loadArtifactText(ctx, artifact, false, kept, trees))
	})
	blocks := startLandingDatabasePart(parts, "document.blocks", func(ctx context.Context) ([]model.ArtifactBlock, error) {
		return s.loadArtifactBlocks(ctx, artifact)
	})
	asks := startLandingDatabasePart(parts, "document.asks", func(ctx context.Context) ([]model.Ask, error) {
		asks, _, err := s.queryOwnerAsks(ctx, pool, caller, documentOwner(artifact.ID), "all")
		return asks, err
	})
	// Read as everyReader, as the comments route reads them (getLanding says why).
	comments := startLandingDatabasePart(parts, "document.comments", func(ctx context.Context) ([]model.Comment, error) {
		return s.loadOwnerComments(ctx, pool, everyReader, documentOwner(artifact.ID), "")
	})
	// The caller is a person (getLanding's actingPerson), and human decides nothing a part
	// carries: only the first lines the refusal of an ambiguous prefix lists, and a refusal
	// leaves the part null.
	references := startLandingDatabasePart(parts, "document.references", func(ctx context.Context) (*graphReferencesRead, error) {
		var references graphReferencesRead
		address := refs.ArtifactRef(artifact.IssueKey, artifact.Project, artifact.SessionID, artifact.Slug, artifact.Kind, artifact.Primary)
		query, ref, unknownKinds, err := referencesQueryFor(address, "", "", s.deps.Origins)
		if err == nil {
			references, err = s.loadReferences(ctx, caller, query, ref, unknownKinds, true, trees)
		}
		return &references, err
	})

	reader := s.readDisplayTrees(parts.request, trees)
	page.Artifact = &artifactRead{Artifact: artifact}
	page.Artifact.shape(reader)
	page.Text = text.wait()
	page.Blocks = blocks.wait()
	page.Asks = shapedAsks(asks.wait(), reader)
	page.Comments = shapedComments(comments.wait(), reader)
	reader.resolve()
	page.References = references.wait()
	// What the page's texts cite, read once every part holding them has answered (landingCited),
	// beside the subscribers, which the listener answers.
	citations := s.newLandingCitations()
	citations.documentPage(page)
	cited := s.startLandingCited(parts, "document", citations)
	page.Subscribers = subscribers.wait()
	page.Cited = cited.wait()
	return page
}
