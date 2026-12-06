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
// The database parts run beside each other, at most landingPartsAtOnce at once
// (landingDatabaseParts), which holds a landing to fewer of the shared pool's connections than a
// cold page took that read the same parts from their routes. Read one after another they answered
// in the sum of their times: an issue landing at tab=conversation, on an issue of a
// production-sized copy, took 150.8 ms over 23 parts whose slowest took 26.4 ms, where a page that
// read the same routes from the browser side by side answered in about the time of its slowest
// read. Beside each other they answer in about the time of their slowest group. Each part reads on
// a goroutine and a connection mark of its own (store.ForConcurrentRead), as the service parts
// below do: the request's own mark takes one pooled connection at a time (store.ErrNestedAcquire,
// which register's mark enforces), so two parts reading on it would refuse each other, where on a
// mark of its own each part takes one connection and the pool still refuses it a second.
//
// A part that needs another part's answer starts once that answer is in: the issue's documents,
// its documents' blocks, its coverage, its project's architecture sources and its decision changes
// once the issue is read, and the decision changes once its decisions are too; the row the Inbox
// opens once the inbox and the threads it is picked from are, and each of that row's reads once
// what names it is (landingInboxOpenedReads); and the rest of a project document's page once its
// document is. The parts that need nothing of each other start at once, so they all share the
// bound, and take their places in the order they started (landingDatabaseParts): first the part a
// page's longest chain waits on - the issue, the Inbox's threads beside the shell's inbox, a
// project document - then the shell's, then the rest of the page's (getLanding says why). A part's
// texts register with the page's display tree reader on the request's goroutine, once the part
// has answered, because a reader takes its registrations on one goroutine (displayTreeReader); the
// coverage, whose read registers its texts as it reads, reads over a reader of its own. The
// landing waits for every part it started before it writes its answer, a cancelled request's
// included, and again as it returns, a panic's included, so no part outlives the response.
//
// The parts a service outside the database answers run beside the database parts too, but
// outside landingPartsAtOnce and under a bound of their own: the agents and the subscribers,
// which the Envoy listener answers, the credential requests, which the secrets broker answers,
// and the issue's check results, whose read reads GitHub. Each starts before the first database
// part, on a goroutine and a connection mark of its own, and is left null when its service has
// not answered within landingServiceBound (landingServicePart). Read in line with the rest, a
// listener, a broker or GitHub that accepted the connection and never answered held the whole
// landing for each client's own window in turn, and with it the first paint of every cold page.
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
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// landingPartsAtOnce is how many of a landing's database parts read at once
// (landingDatabaseParts).
//
// Each part that reads holds one connection of the shared pool, whose store.sharedPoolSize - 64,
// set in internal/dispatch/store/pool.go and made the pool's MaxConns by store.Open - serves every
// request the process takes. A cold page that reads these parts from their routes instead, as the
// dashboard does where it reads no landing, sends each wave's reads side by side, each a request
// that holds a connection while it reads, so a landing that holds four holds fewer than that page
// does. Unbounded, one landing would hold a connection for every part it can start at once -
// fifteen for an issue landing at tab=conversation before its issue has answered - and a few cold
// pages together would hold most of the pool from every other request. Four at a time, the parts
// still answer in about the time of their slowest group rather than in their sum.
const landingPartsAtOnce = 4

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
	// (artifactReference).
	References *graphReferencesRead `json:"references"`
	// Cited is the summaries of what the page's texts cite (landingCited): its text, its asks,
	// its comments and the excerpts of its Referenced by rows. Left out for a slug that is no
	// document, and where those citations could not be read.
	Cited *landingCited `json:"cited,omitzero"`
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

// landingAddressed answers the address of value with err as they came: a part whose field holds a
// pointer reads through a loader that answers a value, and passes that loader's answer here
// whole. A failed read's value is the address of its zero value, which landingPart drops for the
// nil it answers on any error.
func landingAddressed[T any](value T, err error) (*T, error) {
	return &value, err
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

// landingDatabaseParts is one landing's database parts on their way. Each part reads on a
// goroutine of its own once it holds one of landingPartsAtOnce places, and gives its place back
// once its read has answered (startLandingDatabasePart). request is the landing's context, the
// request's with the landing's roster read (startLandingRoster): every part's context derives from
// it, so the request's end ends every part, and a part that shows a route takes that roster read.
//
// The places go in the order the parts were started, which getLanding chooses (it says why). Were
// every part's goroutine to ask for a place as it ran, the parts would take the places in the
// order the scheduler runs their goroutines, which is no order the start sets: a part started
// later - one of the shell's - could read before the issue the issue page's longest chain waits
// on, and hold that chain back by its read. So a part asks for a place only once the part started
// before it has taken one, or has stopped waiting for one because the request ended: one part at a
// time asks, in the order they started, and the request's goroutine, which starts them all, waits
// on none of it.
type landingDatabaseParts struct {
	request context.Context
	// watch is the server's landingPartWatch, nil outside tests.
	watch landingPartWatch
	// places holds one value for each part reading now: a part sends one before its read and
	// takes it back after, so a part past landingPartsAtOnce waits for a place.
	places chan struct{}
	// last closes once the part started last has taken its place, or has stopped waiting for one
	// because the request ended, and the part started next asks for a place only then. The
	// request's goroutine, which starts every part, is the only one that reads or writes it.
	last chan struct{}
	// running counts the parts started and not yet ended, which join waits for.
	running sync.WaitGroup
}

// newLandingDatabaseParts is the database parts of the landing whose context is ctx, none started,
// each shown to the server's landingPartWatch as it reads.
func (s *server) newLandingDatabaseParts(ctx context.Context) *landingDatabaseParts {
	// No part is started before the first, which asks for its place at once.
	first := make(chan struct{})
	close(first)
	return &landingDatabaseParts{
		request: ctx,
		watch:   s.landingPartWatch,
		places:  make(chan struct{}, landingPartsAtOnce),
		last:    first,
	}
}

// join waits until every part started on parts has ended. getLanding calls it before it writes its
// answer, whether or not its request has ended, and defers it too, so a panic on the request's
// goroutine waits for them as well: no part's goroutine outlives the response. A part whose
// request ended stops waiting for its place and reads nothing, and a read under way fails on its
// ended context.
func (parts *landingDatabaseParts) join() {
	parts.running.Wait()
}

// place waits for turn, which closes once the part started before this one holds its place, and
// then for a place, and answers whether the part holds one: it holds none where ctx, the part's,
// ended first.
func (parts *landingDatabaseParts) place(ctx context.Context, turn <-chan struct{}) bool {
	select {
	case <-turn:
	case <-ctx.Done():
		return false
	}
	select {
	case parts.places <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// landingDatabasePart is one database part of a landing, read beside the others
// (startLandingDatabasePart). A part never started - one its page does not read, or reads only
// for an answer it did not get - is nil, and wait answers null at once.
type landingDatabasePart[T any] struct {
	// done closes once the part has ended, and value then holds what landingPart kept of its read.
	done  chan struct{}
	value T
}

// startLandingDatabasePart starts read as the part called name, one of parts, and answers the part
// wait takes its answer from. read runs on a goroutine of its own, on the landing's context with a
// connection mark of its own (store.ForConcurrentRead), once it holds one of landingPartsAtOnce
// places, which it asks for once every part started before it has taken one (landingDatabaseParts),
// and calls the function its route calls: it reads nothing of another part and registers no text
// with the page's reader, which its caller does on the request's goroutine once the part has
// answered (displayTreeReader). Its answer goes through landingPart as it ends, so a read that
// failed is logged once, however many wait on it.
//
// It is called on the request's goroutine, which holds no pooled connection then: the landing reads
// nothing of the database on that goroutine but the page's display trees, which it resolves once
// it has started its last part. A request that held one would be refused the part's mark, which is
// a bug, and the part is left out and logged as any read that failed. It is a function rather than
// a method of parts because a method cannot take a type parameter of its own.
func startLandingDatabasePart[T any](parts *landingDatabaseParts, name string, read func(context.Context) (T, error)) *landingDatabasePart[T] {
	part := &landingDatabasePart[T]{done: make(chan struct{})}
	marked, err := store.ForConcurrentRead(parts.request)
	if err != nil {
		part.value = landingPart(parts.request, name, part.value, err)
		close(part.done)
		return part
	}
	turn, placed := parts.last, make(chan struct{})
	parts.last = placed
	parts.running.Go(func() {
		defer close(part.done)
		held := parts.place(marked, turn)
		// The part started next asks for its place now.
		close(placed)
		var value T
		var err error
		if held {
			// The server's watch, where it has one, is called before the read and what it answers
			// after, before the part gives its place back.
			ended := func() {}
			if parts.watch != nil {
				ended = parts.watch(marked, name)
			}
			value, err = read(marked)
			ended()
			<-parts.places
		} else {
			// The request ended before the part had a place: it reads nothing, and fails as a read
			// on the ended context would, which landingPart does not log.
			err = marked.Err()
		}
		part.value = landingPart(parts.request, name, value, err)
	})
	return part
}

// wait answers the part once it has ended: what its read answered, or null for a read that failed
// or a request that ended first (landingPart). Any number of callers may wait on one part.
func (part *landingDatabasePart[T]) wait() T {
	if part == nil {
		var none T
		return none
	}
	<-part.done
	return part.value
}

// landingPartWatch sees one database part of a landing as it reads: it is called on the part's
// goroutine once the part holds its place, before the part's read, with the part's context and
// name, and what it answers is called once that read has answered, before the part gives its place
// back. A watch that waits before it answers holds the part's read and its place for that long
// (TestLandingReadsItsDatabasePartsBesideEachOtherAtMostFourAtOnce). The server holds it
// (server.landingPartWatch), nil but on a test's own server, rather than the package, because the
// package's tests run beside each other, and a watch every landing of the process read would hold
// every other test's landings too.
type landingPartWatch func(ctx context.Context, name string) (ended func())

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

// landingIssuePage reads what the issue page draws, each part a database part of its own
// (startLandingDatabasePart), so a read that failed leaves that part null and no other. A key
// that is no issue leaves the issue null and with it the parts read through it - its document, its
// tab's document, its coverage, its project's architecture sources, its decisions document's
// comments and its role documents' blocks; every other part is read by the key alone and is
// answered as its own route answers that key (landing_test.go,
// TestLandingLeavesAnUnknownIssueNullAndAnswersTheShell). tab is the tab whose own reads the
// caller asked for (landingRequest.tab), "" for none. Its subscribers, which the listener answers,
// and its check results, which read GitHub, are read beside it (startLandingServices) and set into
// it by getLanding.
//
// detail is the issue's own read (issue.detail), which getLanding starts before the shell's parts,
// since every part read through the issue waits on it. The other parts the key alone names start
// at once, the decisions first, since the decision changes wait on them too. The parts read
// through the issue start once it has answered, and the decision changes once the decisions have
// too. The comments, the page's own and the decision changes', are shaped over the page's reader
// on this goroutine once they have answered, and that reader resolves them once, after the last
// part has started, so the page reads their stored trees in one query.
func (s *server) landingIssuePage(parts *landingDatabaseParts, caller model.Actor, detail *landingDatabasePart[*issueDetail], key, tab string, kept, trees bool) *landingIssuePage {
	pool := s.deps.Store.Pool
	decisions := startLandingDatabasePart(parts, "issue.decisions", func(ctx context.Context) (*issueDecisions, error) {
		return landingAddressed(s.loadIssueDecisions(ctx, caller, key, trees))
	})
	userState := startLandingDatabasePart(parts, "issue.user_state", func(ctx context.Context) (userState, error) {
		return s.loadUserState(ctx, caller.ID)
	})
	// Read as everyReader, as the comments route reads them (getLanding says why).
	comments := startLandingDatabasePart(parts, "issue.comments", func(ctx context.Context) ([]model.Comment, error) {
		return s.loadOwnerComments(ctx, pool, everyReader, issueOwner(key), "")
	})
	var asks, askThreads *landingDatabasePart[[]issueAskRow]
	var handoffs *landingDatabasePart[[]model.HandoffSummary]
	if tab == landingTabConversation {
		// Read once with threads, as the Conversation asks for them; Asks is derived from them.
		askThreads = startLandingDatabasePart(parts, "issue.ask_threads", func(ctx context.Context) ([]issueAskRow, error) {
			return s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", true, trees)
		})
		// The Conversation draws none of its list until its asks and its handoffs have answered,
		// so its cards' own reads - the names their words cite, the caller's unread threads -
		// start only once they have: read here, those wait on no other answer.
		handoffs = startLandingDatabasePart(parts, "issue.handoffs", func(ctx context.Context) ([]model.HandoffSummary, error) {
			return s.loadHandoffs(ctx, key)
		})
	} else {
		// With no thread, as the reader the page seeds this part for asks for it: the list is
		// unpaged, so a thread read here is read for every ask of the issue and drawn by no one.
		asks = startLandingDatabasePart(parts, "issue.asks", func(ctx context.Context) ([]issueAskRow, error) {
			return s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", false, trees)
		})
	}
	// As GET /api/v1/issues/{key}/asks?state=open reads them, with no thread, for the caller.
	openAsks := startLandingDatabasePart(parts, "issue.open_asks", func(ctx context.Context) ([]issueAskRow, error) {
		return s.loadIssueAskRows(ctx, caller, issueOwner(key), "open", false, trees)
	})
	// As GET /api/v1/issues/{key}/messages reads it with no page, for the caller.
	messages := startLandingDatabasePart(parts, "issue.messages", func(ctx context.Context) ([]messageRead, error) {
		return s.loadIssueMessages(ctx, caller, key, trees)
	})
	// As GET /api/v1/me/replies reads ?issue=<key>&state=unread with no ?kind=: the Reply rows of
	// that one issue, unpaged, each with its subject's tree where the request asked for trees.
	threads := startLandingDatabasePart(parts, "issue.threads", func(ctx context.Context) (*model.MyRepliesResponse, error) {
		return landingAddressed(s.readMyReplies(ctx, caller, myRepliesRead{
			reply: true, state: myRepliesStateUnread, issue: key, trees: trees,
		}))
	})

	page := &landingIssuePage{Issue: detail.wait()}
	var coverage *landingDatabasePart[*model.IssueCoverage]
	var sources *landingDatabasePart[[]model.ArchitectureSource]
	var document, tabDocument *landingIssueDocumentParts
	var documentBlocks []landingDocumentBlocksPart
	if page.Issue != nil {
		// The coverage route answers 404 for an issue nobody has, so the landing reads it only
		// for an issue it has already read; a key that is no issue leaves this part null and the
		// page reads that 404 from the route itself. Each requirement registers its tree as the
		// coverage is read (issueCoverage), so on the part's goroutine, and so with a reader of
		// the part's own, which resolves them as the route's own reader does: the page's reader
		// takes registrations on this goroutine alone.
		coverage = startLandingDatabasePart(parts, "issue.coverage", func(ctx context.Context) (*model.IssueCoverage, error) {
			reader := s.readDisplayTrees(ctx, trees)
			coverage, err := s.issueCoverage(ctx, pool, caller, key, reader)
			if err != nil {
				return nil, err
			}
			reader.resolve()
			return &coverage, nil
		})
		// The sources of the issue's own project. The project is in the issue read above, so the
		// landing takes it from there rather than having the caller name it: a caller who named
		// it could name a project that is not this issue's, and the page would seed the
		// components line with another project's model.
		project := page.Issue.Project
		sources = startLandingDatabasePart(parts, "issue.architecture_sources", func(ctx context.Context) ([]model.ArchitectureSource, error) {
			return s.loadProjectArchitectureSources(ctx, project)
		})
		document = s.startLandingIssueDocument(parts, caller, page.Issue, page.Issue.PrimaryArtifactID, "issue.document", kept, trees)
		tabDocumentID := landingTabDocumentID(page.Issue, tab)
		tabDocument = s.startLandingIssueDocument(parts, caller, page.Issue, tabDocumentID, "issue.tab_document", kept, trees)
		documentBlocks = s.startLandingIssueDocumentBlocks(parts, page.Issue, tabDocumentID)
	}
	page.Decisions = decisions.wait()
	var decisionChanges *landingDecisionChangesPart
	if page.Issue != nil && page.Decisions != nil {
		decisionChanges = s.startLandingDecisionChanges(parts, key, page.Issue, page.Decisions)
	}

	reader := s.readDisplayTrees(parts.request, trees)
	page.UserState = userState.wait()
	page.Comments = shapedComments(comments.wait(), reader)
	if tab == landingTabConversation {
		// Asks are threadless copies of the threaded rows rather than a second read of the
		// issue's asks: Thread is omitempty, so each copy answers as GET
		// /api/v1/issues/{key}/asks?state=all does.
		page.AskThreads = askThreads.wait()
		if page.AskThreads != nil {
			threadless := make([]issueAskRow, len(page.AskThreads))
			for index, row := range page.AskThreads {
				row.Thread = nil
				threadless[index] = row
			}
			page.Asks = threadless
		}
		page.Handoffs = handoffs.wait()
	} else {
		page.Asks = asks.wait()
	}
	page.OpenAsks = openAsks.wait()
	page.Messages = messages.wait()
	page.Threads = threads.wait()
	// Each unread thread Dashboard reads by its own route, once the rows that name them are in.
	threadReads := s.startLandingThreadReads(parts, caller, page.Threads, trees)
	if page.Issue != nil {
		page.Coverage = coverage.wait()
		page.ArchitectureSources = sources.wait()
		page.Document = document.wait()
		page.TabDocument = tabDocument.wait()
		page.DocumentBlocks = landingDocumentBlocksOf(documentBlocks)
		page.DecisionChanges = decisionChanges.wait(reader)
	}
	reader.resolve()
	page.ThreadReads = threadReads.wait()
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

// landingIssueDocumentParts is one of the issue's documents with its three reads on their way
// (startLandingIssueDocument). A document the issue does not have is nil, and wait answers null.
type landingIssueDocumentParts struct {
	artifact *artifactRead
	text     *landingDatabasePart[*artifactText]
	blocks   *landingDatabasePart[[]model.ArtifactBlock]
	read     *landingDatabasePart[*model.DocumentRead]
}

// startLandingIssueDocument starts the reads of one of the issue's documents as its tab reads it,
// each a part of its own: the artifact of the issue's own `artifacts` whose id is id. For the Spec
// tab that is its `primary_artifact_id`, which is the document the dashboard's own primarySpec
// picks, and for the Plan and Verification tabs the role document landingTabDocumentID names,
// which is the one roleDocument picks, so neither can open a document the dashboard would not. An
// empty id, which names no document, and an id of no artifact the issue holds have no document
// part at all. name is the part the document stands in, `issue.document` or `issue.tab_document`,
// which a warning about one of its reads names (landingPart).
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
func (s *server) startLandingIssueDocument(parts *landingDatabaseParts, caller model.Actor, issue *issueDetail, id, name string, kept, trees bool) *landingIssueDocumentParts {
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
	return &landingIssueDocumentParts{
		artifact: artifact,
		// No blocks beside the text: the document's blocks are a part of their own.
		text: startLandingDatabasePart(parts, name+".text", func(ctx context.Context) (*artifactText, error) {
			return landingAddressed(s.loadArtifactText(ctx, artifact.Artifact, false, kept, trees))
		}),
		blocks: startLandingDatabasePart(parts, name+".blocks", func(ctx context.Context) ([]model.ArtifactBlock, error) {
			return s.loadArtifactBlocks(ctx, artifact.Artifact)
		}),
		read: startLandingDatabasePart(parts, name+".read", func(ctx context.Context) (*model.DocumentRead, error) {
			return landingAddressed(s.loadDocumentRead(ctx, caller.ID, artifact.ID))
		}),
	}
}

// wait answers the document once its three reads have answered.
func (document *landingIssueDocumentParts) wait() *landingIssueDocument {
	if document == nil {
		return nil
	}
	return &landingIssueDocument{
		Artifact: document.artifact,
		Text:     document.text.wait(),
		Blocks:   document.blocks.wait(),
		Read:     document.read.wait(),
	}
}

// landingDocumentBlocksPart is the blocks of one of the issue's role documents on their way
// (startLandingIssueDocumentBlocks).
type landingDocumentBlocksPart struct {
	artifactID string
	blocks     *landingDatabasePart[[]model.ArtifactBlock]
}

// startLandingIssueDocumentBlocks starts the reads of the blocks of the issue's plan, Verification
// and decisions documents, each a part of its own - the artifacts of its own `artifacts` whose ids
// it names in plan_artifact_id, verification_artifact_id and decisions_artifact_id, which is how
// the dashboard picks them (roleDocument in web/src/api/issue-cache.ts) - each once and in that
// order, leaving out the primary document and tabDocument, the tab's document ("" for none), whose
// blocks startLandingIssueDocument reads. Each is read as GET /api/v1/artifacts/{id}/blocks reads
// it (loadArtifactBlocks), and one whose read fails carries null blocks and leaves the others as
// they are; an artifact that is a file is that route's NOT_DOCUMENT, the caller's own miss, which
// writes no warning.
func (s *server) startLandingIssueDocumentBlocks(parts *landingDatabaseParts, issue *issueDetail, tabDocument string) []landingDocumentBlocksPart {
	var started []landingDocumentBlocksPart
	read := []string{issue.PrimaryArtifactID, tabDocument}
	for _, role := range landingRoleDocuments(issue) {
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
		row := issue.Artifacts[index].Artifact
		started = append(started, landingDocumentBlocksPart{
			artifactID: role.id,
			blocks: startLandingDatabasePart(parts, "issue.document_blocks."+role.name, func(ctx context.Context) ([]model.ArtifactBlock, error) {
				return s.loadArtifactBlocks(ctx, row)
			}),
		})
	}
	return started
}

// landingRole is one of the parts a document of the issue plays, by the name a warning about its
// blocks' read names it by, and the id of the document the issue names in it ("" for none).
type landingRole struct{ name, id string }

// landingRoleDocuments is the issue's plan, Verification and decisions documents, in that order,
// as the issue names them in plan_artifact_id, verification_artifact_id and decisions_artifact_id,
// which is how the dashboard picks them (roleDocument in web/src/api/issue-cache.ts): the one rule
// the issue page's role documents' blocks (startLandingIssueDocumentBlocks) and the outline's
// addresses (landingTreeAddresses) both read, beside the issue's spec, so the server keeps one
// rule for the documents the new issue page's outline draws (treeDocumentIds in
// web/src/features/issue-page/useIssueTree.ts).
func landingRoleDocuments(issue *issueDetail) []landingRole {
	return []landingRole{
		{"plan", issue.PlanArtifactID},
		{"verification", issue.VerificationArtifactID},
		{"decisions", issue.DecisionsArtifactID},
	}
}

// landingDocumentBlocksOf answers the role documents' blocks once each read of started has
// answered, in the order they were started, and the empty list where none was.
func landingDocumentBlocksOf(started []landingDocumentBlocksPart) []landingDocumentBlocks {
	documents := make([]landingDocumentBlocks, 0, len(started))
	for _, part := range started {
		documents = append(documents, landingDocumentBlocks{ArtifactID: part.artifactID, Blocks: part.blocks.wait()})
	}
	return documents
}

// landingDecisionChangesPart is the issue's decision changes on their way
// (startLandingDecisionChanges): the decisions document's id and the read of its comments. An
// issue that reads no such list has none, and wait answers nil.
type landingDecisionChangesPart struct {
	artifactID string
	comments   *landingDatabasePart[[]model.Comment]
}

// startLandingDecisionChanges starts the read of the comments of the issue's decisions document as
// GET /api/v1/issues/{key}/comments?artifact=<id> reads them: every comment of the issue anchored
// in that document, oldest first, read as everyReader (getLanding says why). The document is the
// artifact of the issue's own `artifacts` whose address is the one decisions names, which is the
// artifact the dashboard finds by that address's slug (decisionsDocumentId in
// web/src/features/decision-card/change-anchor.ts); an issue whose decisions name none, or name
// one the issue does not hold, reads no such list and answers nil.
func (s *server) startLandingDecisionChanges(parts *landingDatabaseParts, key string, issue *issueDetail, decisions *issueDecisions) *landingDecisionChangesPart {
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
	return &landingDecisionChangesPart{
		artifactID: id,
		comments: startLandingDatabasePart(parts, "issue.decision_changes", func(ctx context.Context) ([]model.Comment, error) {
			return s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, issueOwner(key), id)
		}),
	}
}

// wait answers the decision changes once their read has answered, shaped over reader, the page's,
// on the request's goroutine; nil where that read failed.
func (changes *landingDecisionChangesPart) wait(reader *displayTreeReader) *landingDecisionChanges {
	if changes == nil {
		return nil
	}
	comments := changes.comments.wait()
	if comments == nil {
		return nil
	}
	return &landingDecisionChanges{ArtifactID: changes.artifactID, Comments: shapedComments(comments, reader)}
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

// landingInboxThreads is the Inbox page's threads on their way (startLandingInboxThreads): every
// thread of its two kinds, and under show=dismissed the first page of the dismissed ones, nil where
// the page reads none.
type landingInboxThreads struct {
	threads, dismissed *landingDatabasePart[*model.MyRepliesResponse]
}

// startLandingInboxThreads starts the Inbox page's reads of the caller's threads, which getLanding
// starts before the shell's parts, since the row the Inbox opens is picked from them: every thread
// of its two kinds, unpaged, as the page itself asks for them, each row carrying its subject's
// tree where the request asked for trees, as the route's rows do; and under show=dismissed (unless
// narrowed to asks alone), the first page of the caller's dismissed threads, read with the same
// kinds, page size and trees as the page's own first dismissed read.
func (s *server) startLandingInboxThreads(parts *landingDatabaseParts, caller model.Actor, narrowing inboxNarrowing, trees bool) landingInboxThreads {
	started := landingInboxThreads{
		threads: startLandingDatabasePart(parts, "inbox.threads", func(ctx context.Context) (*model.MyRepliesResponse, error) {
			return landingAddressed(s.readMyReplies(ctx, caller, myRepliesRead{
				reply: true, agent: true, state: myRepliesStateInbox, trees: trees,
			}))
		}),
	}
	if narrowing.dismissed && !narrowing.asksOnly() {
		started.dismissed = startLandingDatabasePart(parts, "inbox.dismissed", func(ctx context.Context) (*model.MyRepliesResponse, error) {
			limit := myRepliesDismissedPage
			return landingAddressed(s.readMyReplies(ctx, caller, myRepliesRead{
				reply: true, agent: true, state: myRepliesStateDismissed, limit: &limit, trees: trees,
			}))
		})
	}
	return started
}

// landingInboxPage reads what the Inbox page draws: the caller's threads, which getLanding started
// (startLandingInboxThreads), and when narrowing.column is set, the row the Inbox at narrowing
// opens, picked from inbox (the shell's inbox part, whose answer is nil where it was left out) and
// those threads once they have answered, together with what the reading column reads of that
// row, in the form and with the trees the request asked for (kept and trees, getLanding).
func (s *server) landingInboxPage(parts *landingDatabaseParts, caller model.Actor, inbox *landingDatabasePart[[]inboxAsk], started landingInboxThreads, narrowing inboxNarrowing, kept, trees bool) *landingInboxPage {
	page := &landingInboxPage{Threads: started.threads.wait(), Dismissed: started.dismissed.wait()}
	if narrowing.column {
		if opened := s.landingInboxOpened(caller.ID, inbox.wait(), page.Threads, page.Dismissed, narrowing); opened.id != "" {
			page.Opened = &opened.id
			page.OpenedReads = s.landingInboxOpenedReads(parts, caller, opened, kept, trees)
		}
	}
	// What the Inbox's texts cite, once every part holding them has answered (landingCited).
	citations := s.newLandingCitations()
	citations.inboxPage(inbox.wait(), page)
	page.Cited = s.startLandingCited(parts, "inbox", citations).wait()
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
// of the route it stands in for and a database part of its own (startLandingDatabasePart), so a
// read that failed leaves that field null and no other. An issue, a document or an ask gone since
// the list read the row answers the not-found its route answers, which leaves its field null and
// warns of nothing. kept and trees are the form and the trees the request asked for (getLanding).
// It answers nil for a row the column draws from the row alone, a question in no document, and for
// an approval request, whose column's reads this part does not carry.
//
// Each read starts as soon as what names it is in. An ask's thread names its document and its
// issue only once its own read has answered. A thread in a project document that names no anchor
// names that document only once the document's read has, and with it the owner of its comments
// where the thread is on no issue. The document the column opens is the row the issue's read
// carries where it is one of the issue's (landingInboxOpenedDocument), so the document waits on the
// issue's read, and its text and its blocks wait on the document.
//
// The artifact, the document's own asks and the comments are shaped over one reader, as the
// document page shapes its own (landingDocumentPage), so they are one read of the stored trees.
func (s *server) landingInboxOpenedReads(parts *landingDatabaseParts, caller model.Actor, row inboxPickRow, kept, trees bool) *landingInboxOpenedReads {
	pool := s.deps.Store.Pool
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
		session := thread.Session.ID
		reads.SessionID = &session
		reads.AgentMessages = startLandingDatabasePart(parts, "inbox.opened_reads.agent_messages", func(ctx context.Context) ([]agentConversationRead, error) {
			return s.loadAgentMessages(ctx, caller, session, trees)
		}).wait()
		return reads
	case thread.Kind == "message":
		// The column reads a message thread by its issue, and draws nothing of a row on none.
		if thread.Issue == nil {
			return nil
		}
		reads.IssueKey = &thread.Issue.Key
	case thread.Kind == "ask":
		id := thread.ThreadID
		reads.AskThread = startLandingDatabasePart(parts, "inbox.opened_reads.ask_thread", func(ctx context.Context) (*askRead, error) {
			return landingAddressed(s.loadAskRead(ctx, caller, id, trees))
		}).wait()
		// An ask written as a decision block opens the document holding it, as the question does
		// (AskThreadPane in ThreadPane.tsx). The column learns that from this read, so a read
		// that failed opens no document here either.
		if read := reads.AskThread; read != nil && isDecisionBlock(&read.Ask.Ask) {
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

	var issue *landingDatabasePart[*issueDetail]
	if reads.IssueKey != nil {
		key := *reads.IssueKey
		issue = startLandingDatabasePart(parts, "inbox.opened_reads.issue", func(ctx context.Context) (*issueDetail, error) {
			return landingAddressed(s.loadIssueDetail(ctx, caller, key, trees))
		})
	}
	var asks *landingDatabasePart[[]issueAskRow]
	var documentAsks *landingDatabasePart[[]model.Ask]
	var found *landingDatabasePart[*model.Artifact]
	if opens != "" {
		reads.ArtifactID = &opens
		// The asks of the document's owner, as the column names it: the issue reads names where
		// it names one, and the document itself where it names none.
		if reads.IssueKey != nil {
			key := *reads.IssueKey
			asks = startLandingDatabasePart(parts, "inbox.opened_reads.asks", func(ctx context.Context) ([]issueAskRow, error) {
				// With no thread, as the document reads its owner's asks.
				return s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", false, trees)
			})
		} else {
			documentAsks = startLandingDatabasePart(parts, "inbox.opened_reads.document_asks", func(ctx context.Context) ([]model.Ask, error) {
				asks, _, err := s.queryOwnerAsks(ctx, pool, caller, documentOwner(opens), "all")
				return asks, err
			})
		}
	} else if thread != nil && thread.Document != nil && thread.Anchor == nil {
		// A thread in a project document that names no anchor: the column finds the document by
		// its address (useProjectArtifact in ThreadBody.tsx), and reads the thread's comments, or
		// for an ask's thread its unread set, under the id that read answers.
		target, slug := artifactTarget{Project: thread.Document.Project}, thread.Document.Slug
		found = startLandingDatabasePart(parts, "inbox.opened_reads.artifact", func(ctx context.Context) (*model.Artifact, error) {
			return landingAddressed(s.loadArtifactByDocumentReference(ctx, pool, target, slug))
		})
	}
	// The owner's whole list, read as everyReader, as the comments routes read it (getLanding
	// says why): the issue's where the thread is on one, else its document's.
	startComments := func() *landingDatabasePart[[]model.Comment] {
		owner := documentOwner(deref(reads.ArtifactID))
		if reads.IssueKey != nil {
			owner = issueOwner(*reads.IssueKey)
		}
		return startLandingDatabasePart(parts, "inbox.opened_reads.comments", func(ctx context.Context) ([]model.Comment, error) {
			return s.loadOwnerComments(ctx, pool, everyReader, owner, "")
		})
	}
	var messages *landingDatabasePart[[]messageRead]
	var comments *landingDatabasePart[[]model.Comment]
	switch {
	case thread == nil:
	case thread.Kind == "message":
		key := *reads.IssueKey
		messages = startLandingDatabasePart(parts, "inbox.opened_reads.messages", func(ctx context.Context) ([]messageRead, error) {
			return s.loadIssueMessages(ctx, caller, key, trees)
		})
	case thread.Kind == "comment" && (reads.IssueKey != nil || reads.ArtifactID != nil):
		comments = startComments()
	}

	reader := s.readDisplayTrees(parts.request, trees)
	reads.Issue = issue.wait()
	if opens != "" {
		s.landingInboxOpenedDocument(parts, reads, opens, reader, kept, trees)
	} else if artifact := found.wait(); artifact != nil {
		reads.ArtifactID = &artifact.ID
		reads.Artifact = &artifactRead{Artifact: *artifact}
		reads.Artifact.shape(reader)
		// A comment thread on no issue, whose comments are its document's: the read above named
		// that document.
		if thread.Kind == "comment" && comments == nil {
			comments = startComments()
		}
	}
	reads.Asks = asks.wait()
	reads.DocumentAsks = shapedAsks(documentAsks.wait(), reader)
	reads.Messages = messages.wait()
	reads.Comments = shapedComments(comments.wait(), reader)
	reader.resolve()
	return reads
}

// landingInboxOpenedDocument reads into reads the document id the reading column opens a row in,
// as the column reads it (useDocumentAtBlock in web/src/features/inbox/PaneDocument.tsx): the
// artifact, then its text and its blocks; landingInboxOpenedReads reads the asks of its owner
// beside them. The artifact is the row the issue read already carries where the document is one of
// the issue's, the same row GET /api/v1/artifacts/{id} reads (startLandingIssueDocument says why),
// so reads.Issue is the issue's answer, nil where reads names no issue or its read failed; it is
// its route's own read otherwise, and a document that could not be read reads no text and no
// blocks. reader is the part's, which an artifact read here is shaped over.
func (s *server) landingInboxOpenedDocument(parts *landingDatabaseParts, reads *landingInboxOpenedReads, id string, reader *displayTreeReader, kept, trees bool) {
	if reads.Issue != nil {
		if index := slices.IndexFunc(reads.Issue.Artifacts, func(artifact artifactRead) bool {
			return artifact.ID == id
		}); index >= 0 {
			reads.Artifact = &reads.Issue.Artifacts[index]
		}
	}
	if reads.Artifact == nil {
		artifact := startLandingDatabasePart(parts, "inbox.opened_reads.artifact", func(ctx context.Context) (*model.Artifact, error) {
			return landingAddressed(s.loadArtifact(ctx, s.deps.Store.Pool, id))
		}).wait()
		if artifact == nil {
			return
		}
		reads.Artifact = &artifactRead{Artifact: *artifact}
		reads.Artifact.shape(reader)
	}
	artifact := reads.Artifact.Artifact
	// No blocks beside the text: the document's blocks are a field of their own.
	text := startLandingDatabasePart(parts, "inbox.opened_reads.text", func(ctx context.Context) (*artifactText, error) {
		return landingAddressed(s.loadArtifactText(ctx, artifact, false, kept, trees))
	})
	blocks := startLandingDatabasePart(parts, "inbox.opened_reads.blocks", func(ctx context.Context) ([]model.ArtifactBlock, error) {
		return s.loadArtifactBlocks(ctx, artifact)
	})
	reads.Text = text.wait()
	reads.Blocks = blocks.wait()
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
// artifactReference writes from the same row by the same rule (refs.ArtifactRef): a project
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
		query, ref, unknownKinds, err := referencesQueryFor(artifactReference(artifact), "", "", s.deps.Origins)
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
