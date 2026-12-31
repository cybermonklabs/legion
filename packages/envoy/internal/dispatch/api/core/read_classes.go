package core

import (

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)











const DocsCompactionNote = "Writes nothing itself. A cold read of a document whose stored history holds more than one doc_updates row queues the document on the document service's compaction queue (noteStoredUpdates), and the queue's worker compacts it later on its own context: it updates and deletes doc_updates and deletes doc_compaction_owed, as the hourly sweep does for every due document, whoever reads it. A compaction changes nothing a reader reads."

const IssueContinuationWriteNote = "A first page sent with continuation=true, where rows stay after the page, keeps its whole list as a continuation: one statement (issueContinuationWrite) inserts the list's row into issue_continuations and its key rows into issue_continuation_keys, in the request's own transaction, the one that reads the page (answerContinuedIssueListV2), whatever the credential, a read-only token's included. A page without continuation=true, a first page whose list fits it and a later page read by page_token keep nothing. Only the list's later pages read the rows, and the maintenance pass deletes them once they expire (sweepIssueContinuations)."















const AsOfEventLogAtACut = "A post deleted after the cut answers its own events with no body, as it does now. " +
	"A preview of it that another post's event holds keeps its text."

const (
	AsOfDeletedCommentAtACut = "A comment deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
)

const asOfRemovedDocumentAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one that an earlier build removed, which kept no row of it; " +
	"a document deleted at the cut is 410 ARTIFACT_DELETED, naming who deleted it and when, and one deleted after the cut, or restored by then, reads as it stood."

const AsOfRemovedDocumentNotListed = "A document deleted at the cut is not listed, and one deleted after the cut, or restored by then, is listed as it stood; " +
	"a document that an earlier build removed kept no row and is not listed."

const AsOfDocumentAtACut = "At a cut the route reads the document as it stood at the cut: its name, its versions made by then, its approval at the cut, and " +
	contracts.DispatchDocumentRetiredHeader + " only where it was retired by then. " + asOfRemovedDocumentAtACut

const DocumentRetiredText = "A retired document answers as any other, with " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + " beside the same body, read from its retirement record: no list of its owner's documents names it, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

const AsOfTypelessVersionAtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v1/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNAVAILABLE where no file store is configured."

const AsOfBlocksAtACut = "At a cut the route answers the blocks of the document's newest version at the cut. " + AsOfTypelessVersionAtACut

const AsOfCommentListAtACut = "At a cut the route lists the comments that existed then, each with its body, its edited_at and its resolution at the cut. " +
	"The answer goes out under an ETag over the cut and its own bytes. " + AsOfDeletedCommentAtACut

// present only, and refuseThreadPageAtCut refuses it at a cut before the list reads anything.
const AsOfThreadPageAtACut = "At a cut, from as_of or from a token, order is 400 " + contracts.DispatchAsOfNotServed + " whatever its value, because a page of threads is answered at the present only."

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,

var ReadNoHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}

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

// (refuseLimitedToken). The decoder still refuses as_of with 400 QUERY_KEY_UNKNOWN on a route
func v2AsOf(entry routing.Read) routing.Read {
	if entry.AsOf != routing.AsOfCaller && entry.AsOf != routing.AsOfMemberReads {
		entry.AsOf, entry.AtACut = routing.AsOfNoHistory, ""
	}
	return entry
}
