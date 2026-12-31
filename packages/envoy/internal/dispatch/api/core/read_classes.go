package core

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
)

type ReadWrites int

const (
	ReadWritesUnset ReadWrites = iota
	ReadWritesNothing
	ReadWritesState
)

type AsOfKind int

const (
	AsOfUnset AsOfKind = iota
	AsOfAnswers
	// kind, refuseLimitedToken refuses a read-only token that carries a cut with 403
	AsOfNoHistory
	// (refuseLimitedToken), and the as_of gate runs the row with no cut on its reads (asOfGate),
	AsOfCaller
	AsOfMemberReads
)

type Read struct {
	Writes         ReadWrites
	RefuseReadOnly bool
	WriteNote      string
	AsOf           AsOfKind
	AtACut         string
}

const DocsCompactionNote = "Writes nothing itself. A cold read of a document whose stored history holds more than one doc_updates row queues the document on the document service's compaction queue (noteStoredUpdates), and the queue's worker compacts it later on its own context: it updates and deletes doc_updates and deletes doc_compaction_owed, as the hourly sweep does for every due document, whoever reads it. A compaction changes nothing a reader reads."

var IssueResultsWriteNote = "A read-only caller's read may ask GitHub for comparison facts and stores nothing. A writer's read stores the pull request heads of a result's commit (pull_request_heads), with the branch commits (branch_commits) and attribution events (events) that come with them. It appends pull_request.finalized for an attributed pull request once for each final state and again when its protected value changes. " +
	"When a writer's read learns the default branch from GitHub, it stores the answer in repository_default_branches and appends a correction for each previously finalized pull request whose protected value changes, among the first 500 of the repository's finished pull requests. The pass that refreshes the default branches appends the rest. " +
	"The write keeps the issue of a completely attributed head on the pull request's delivery row (delivery_pull_requests, followHeadIssue), the linked read a stored open or merged head makes due (pull_request_link_reads, unparkLinkedRead), and the bounds of the open lifetime. Closing without a merge or reopening removes former heads whose push is no later than the bound of the lifetime it ends (pull_request_former_heads, endHeadLifetime). A merge keeps former heads for result carries. " +
	"In legacy mode, at each open pull request's current head where GitHub lists a GitHub Actions run of a check CI proves whose check suite holds no run in the listener's CI record, a writer's read also sets that pull request's pull_request_heads.ci_read_whole_sha to the head, every such head of the read in one conditional statement (delivery.RequestCIWholeReads), which asks the CI reconcile for a whole read of each; the merge gate's one read at a head lists no check run, so it asks none, and the read writes nothing into the CI record itself. " +
	"In event mode the read reads Dispatch's CI record without asking GitHub for CI or writing into the record. " +
	"It also records, for every Dispatch process, each claim on a result commit's pull requests that it completed or settled (delivery.RecordCommitPullAnswered): it inserts or updates the pair's commit_pull_reads row, then deletes the rows whose hold has ended and that no other transaction holds. Each head it stores deletes the commit_pull_reads rows of the commit that head is at, in the head's own transaction (delivery.UpsertPullRequestHead). " +
	"Two of its writes run on a context the request's end does not cancel, so they go on after the caller has left: each record the walk makes, for up to " + CountInWords(WholeDurationUnits(RecordAnsweredBound, time.Second), "second") + " (recordAnsweredBound), and the keep pass of a read cut short (keepFetched), which for up to " + CountInWords(WholeDurationUnits(KeepFetchedBound, time.Second), "second") + " (keepFetchedBound) stores the answers its speculative reads had received whole, with their pull_request_heads, branch_commits, events, delivery_pull_requests, pull_request_link_reads, pull_request_former_heads and commit_pull_reads rows, under claims of its own; each record that pass makes runs on its bound, not on a bound of its own. " +
	"Like every reader of GitHub, the GitHub client may record GitHub's rate limit in github_rate_limits on a detached context, and the check blocks are read through the document service, whose cold read may queue a compaction (docsCompactionNote)."

const IssueContinuationWriteNote = "A first page sent with continuation=true, where rows stay after the page, keeps its whole list as a continuation: one statement (issueContinuationWrite) inserts the list's row into issue_continuations and its key rows into issue_continuation_keys, in the request's own transaction, the one that reads the page (answerContinuedIssueListV2), whatever the credential, a read-only token's included. A page without continuation=true, a first page whose list fits it and a later page read by page_token keep nothing. Only the list's later pages read the rows, and the maintenance pass deletes them once they expire (sweepIssueContinuations)."

func AsOfDescription(read Read, fields []absent.Field) string {
	switch read.AsOf {
	case AsOfAnswers:
		return " " + strings.Join([]string{read.AtACut, asOfAnswersDescription, asOfAbsentDescription(fields), asOfCutErrorDescription}, " ")
	case AsOfCaller:
		return " " + asOfCallerDescription
	case AsOfNoHistory:
		if read.Writes == ReadWritesState {
			return " " + asOfNoHistoryWriteDescription
		}
		return " " + asOfNoHistoryDescription
	}
	return ""
}

const asOfAnswersDescription = "as_of is an RFC 3339 time with an offset, which Dispatch rounds down to the microsecond: the cut. " +
	"A malformed as_of, a cut later than the database's present time, and a second as_of are 400 " + contracts.DispatchInvalidAsOf + ". " +
	"A read-only token that carries a cut reads at its own cut, and Dispatch then reads no as_of of the request. " +
	"An answer at a cut names the cut in the " + contracts.DispatchAsOfHeader + " header, in UTC with six fractional digits."

const asOfCutErrorDescription = "Dispatch dates each write by the start of its transaction, and records no time at which a write committed. " +
	"So a write that began before the cut and committed after it reads as made at its start. " +
	"In a sample of production's access log, the write requests of 2026-11-16 to 2026-11-19, the longest took 47 s. " +
	"Production's event log held an event 249 s older than an event with a lower id."

func asOfAbsentDescription(fields []absent.Field) string {
	if len(fields) == 0 {
		return "At a cut the answer leaves out no member."
	}
	pointers := make([]string, len(fields))
	for index, field := range fields {
		pointers[index] = field.Pointer
	}
	return "At a cut the answer can leave out these members, because the records at the cut do not give them: " +
		strings.Join(pointers, ", ") + ". The answer names each member that it leaves out in the " + contracts.DispatchAsOfAbsentHeader +
		" header, as RFC 6901 JSON Pointers in which * stands for each member of an array. It never writes such a member as null."
}

const asOfCallerDescription = "This route describes the caller now and keeps no history. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", except from a read-only token that carries a cut, whose as_of Dispatch does not read. " +
	"It answers a read-only token that carries a cut, and its cut member names that cut. " +
	"A route that answers as_of answers such a token as of its cut. " +
	"GET /api/v1/whoami and GET /api/v2/me both report the caller's current identity for this token. " +
	"The reads of several records pass that token to each single read named. " +
	"Other GET reads that hold no history, except caller-introspection routes, refuse it with 403 " + contracts.DispatchAsOfTokenNotServed + ". " +
	"GET /ws/live and GET /ws/doc/{room} also return that refusal."

const asOfNoHistoryDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", and a read-only token that carries a cut with 403 " +
	contracts.DispatchAsOfTokenNotServed + "."

const asOfNoHistoryWriteDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ". " +
	"As a GET that writes, it refuses every read-only token with 403 " + contracts.DispatchReadOnlyToken + ", a token that carries a cut too."

const AsOfEventLogAtACut = "A post deleted after the cut answers its own events with no body, as it does now. " +
	"A preview of it that another post's event holds keeps its text."

const (
	AsOfDeletedCommentAtACut = "A comment deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
)

const AsOfRemovedDocumentAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one whose delete kept no row of it, as the delete of a document that nobody wrote in does; " +
	"a document deleted at the cut is 410 ARTIFACT_DELETED, naming who deleted it and when, and one deleted after the cut, or restored by then, reads as it stood."

const AsOfRemovedDocumentNotListed = "A document deleted at the cut is listed only with include_deleted=true, with its deleted_at, and one deleted after the cut, or restored by then, is listed as it stood; " +
	"a document whose delete kept no row of it, as the delete of a document that nobody wrote in does, is not listed."

const AsOfDocumentAtACut = "At a cut the route reads the document as it stood at the cut: its name, its versions made by then, its approval at the cut, and " +
	contracts.DispatchDocumentRetiredHeader + " only where it was retired by then. " + AsOfRemovedDocumentAtACut

const DocumentRetiredText = "A retired document answers as any other, with " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + " beside the same body, read from its retirement record: no list of its owner's documents names it, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

const AsOfTypelessVersionAtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v1/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNAVAILABLE where no file store is configured."

const AsOfBlocksAtACut = "At a cut the route answers the blocks of the document's newest version at the cut. " + AsOfTypelessVersionAtACut

const AsOfCommentListAtACut = "At a cut the route lists the comments that existed then, each with its body, its edited_at and its resolution at the cut. " +
	"The answer goes out under an ETag over the cut and its own bytes. " + AsOfDeletedCommentAtACut

const AsOfThreadPageAtACut = "At a cut, from as_of or from a token, order is 400 " + contracts.DispatchAsOfNotServed + " whatever its value, because a page of threads is answered at the present only."

var ReadNoHistory = ReadEntry{Writes: ReadWritesNothingForAPI, AsOf: AsOfNoHistoryForAPI}

// AnswersAtACut is read for an /api/v2 row that answers a past time, and atACut is what the row
// answers then.
func AnswersAtACut(read ReadEntry, atACut string) ReadEntry {
	read.AsOf, read.AtACut = AsOfAnswersForAPI, atACut
	return read
}

// SharedWithInboxRow is the StillRequired of a member of a schema that the Inbox's answer holds too.
const SharedWithInboxRow = "GET /api/v2/me/inbox answers this same schema, and packages/envoy-client reads each ask of the Inbox as an InboxRow of packages/contracts, whose type requires this member."

// InboxAskFields are the members that an answer at a cut can leave out of the ask at prefix and of its thread, with
// why as the StillRequired of each that the type of an Inbox row requires.
func InboxAskFields(why, prefix string) []asof.AbsentField {
	thread := prefix + "/thread"
	return slices.Concat(
		stillRequiringUnder(prefix, why, asof.AskFields(prefix),
			"/approval/documents", "/anchor/block_id", "/question", "/options", "/multiple", "/urgency"),
		stillRequiringUnder(thread, why, asof.RouteReachFields(thread), "/route_status", "/route_holder", "/route_status_reason"),
		InboxCommentFields(why, thread+"/replies/*"),
	)
}

// InboxCommentFields are the members that an answer at a cut can leave out of the comment at prefix, with why as the
// StillRequired of each that the type of an Inbox row requires.
func InboxCommentFields(why, prefix string) []asof.AbsentField {
	return stillRequiringUnder(prefix, why, asof.CommentFields(prefix),
		"/body", "/reply_block/text", "/reply_block/removed", "/anchor/orphaned", "/anchor/block_id",
		"/deliveries/*/state", "/deliveries/*/reply_id", "/deliveries/*/envelope_id", "/deliveries/*/resolve_error",
		"/deliveries/*/created_at", "/deliveries/*/delivery", "/deliveries/*/session_id",
	)
}

func stillRequiringUnder(prefix, why string, fields []asof.AbsentField, members ...string) []asof.AbsentField {
	pointers := make([]string, len(members))
	for index, member := range members {
		pointers[index] = prefix + member
	}
	return asof.StillRequiring(why, fields, pointers...)
}

func ReadNoHistoryNoted(note string) ReadEntry {
	return ReadEntry{Writes: ReadWritesNothingForAPI, AsOf: AsOfNoHistoryForAPI, WriteNote: note}
}

func (s *Server) DeclaredRead(name string) ReadEntry {
	var entry ReadEntry
	if s.Deps.Reads != nil {
		entry = s.Deps.Reads(name)
	} else if route, declared := declaredRoute(name); declared {
		entry = route.Read
	}
	if entry == (ReadEntry{}) {
		return entry
	}
	return v2AsOf(entry)
}

func v2AsOf(entry ReadEntry) ReadEntry {
	if entry.AsOf != AsOfCallerForAPI && entry.AsOf != AsOfMemberReadsForAPI {
		entry.AsOf, entry.AtACut = AsOfNoHistoryForAPI, ""
	}
	return entry
}
