package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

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

var ReadNoHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}

// AnswersAtACut is read for an /api/v2 row that answers a past time, and atACut is what the row
// answers then.
func AnswersAtACut(read routing.Read, atACut string) routing.Read {
	read.AsOf, read.AtACut = routing.AsOfAnswers, atACut
	return read
}

func ReadNoHistoryNoted(note string) routing.Read {
	return routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: note}
}

func (s *Server) DeclaredRead(name string) routing.Read {
	var entry routing.Read
	if s.Deps.Reads != nil {
		entry = s.Deps.Reads(name)
	} else if route, declared := declaredRoute(name); declared {
		entry = route.Read
	}
	if entry == (routing.Read{}) {
		return entry
	}
	return v2AsOf(entry)
}

func v2AsOf(entry routing.Read) routing.Read {
	if entry.AsOf != routing.AsOfCaller && entry.AsOf != routing.AsOfMemberReads {
		entry.AsOf, entry.AtACut = routing.AsOfNoHistory, ""
	}
	return entry
}
