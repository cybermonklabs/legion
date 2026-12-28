package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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

const asOfCallerRow = "GET /api/v1/whoami"

const asOfCallerV2Row = "GET /api/v2/me"

func asOfCallerRows(name string) bool {
	return name == asOfCallerRow || name == asOfCallerV2Row
}

const asOfMemberReadsRow = "GET /api/v1/reference-reads"
const asOfMemberReadsV2Row = "GET /api/v2/reference-reads"

func asOfMemberReadsRows(name string) bool {
	return name == asOfMemberReadsRow || name == asOfMemberReadsV2Row
}

func callerIntrospectionRoutes(name string) bool {
	switch name {
	case "GET " + OpenAPIV2Path, "POST /api/v2/me/capability-checks", "GET /api/v2/me/invocations/{id}":
		return true
	}
	return false
}

type Read struct {
	Writes         ReadWrites
	RefuseReadOnly bool
	WriteNote      string
	AsOf           AsOfKind
	AtACut         string
}

const docsCompactionNote = "Writes nothing itself. A cold read of a document whose stored history holds more than one doc_updates row queues the document on the document service's compaction queue (noteStoredUpdates), and the queue's worker compacts it later on its own context: it updates and deletes doc_updates and deletes doc_compaction_owed, as the hourly sweep does for every due document, whoever reads it. A compaction changes nothing a reader reads."

const issueContinuationWriteNote = "A first page sent with continuation=true, where rows stay after the page, keeps its whole list as a continuation: one statement (issueContinuationWrite) inserts the list's row into issue_continuations and its key rows into issue_continuation_keys, in the request's own transaction, the one that reads the page (answerContinuedIssueListV2), whatever the credential, a read-only token's included. A page without continuation=true, a first page whose list fits it and a later page read by page_token keep nothing. Only the list's later pages read the rows, and the maintenance pass deletes them once they expire (sweepIssueContinuations)."

func AsOfDescription(read Read, absent []asof.AbsentField) string {
	switch read.AsOf {
	case AsOfAnswers:
		return " " + strings.Join([]string{read.AtACut, asOfAnswersDescription, asOfAbsentDescription(absent), asOfCutErrorDescription}, " ")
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

func asOfAbsentDescription(absent []asof.AbsentField) string {
	if len(absent) == 0 {
		return "At a cut the answer leaves out no member."
	}
	pointers := make([]string, len(absent))
	for index, field := range absent {
		pointers[index] = field.Pointer
	}
	return "At a cut the answer can leave out these members, because the records at the cut do not give them: " +
		strings.Join(pointers, ", ") + ". The answer names each member that it leaves out in the " + contracts.DispatchAsOfAbsentHeader +
		" header, as RFC 6901 JSON Pointers in which * stands for each member of an array. It never writes such a member as null."
}

// read-only token that carries a cut (asOfGate, refuseLimitedToken).
const asOfCallerDescription = "This route describes the caller now and keeps no history. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", except from a read-only token that carries a cut, whose as_of Dispatch does not read. " +
	"It answers a read-only token that carries a cut, and its cut member names that cut. " +
	"A route that answers as_of answers such a token as of its cut. " +
	"GET /api/v1/whoami and GET /api/v2/me both report the caller's current identity for this token. " +
	"The reads of several records pass that token to each single read named. " +
	"Other GET reads that hold no history, except caller-introspection routes, refuse it with 403 " + contracts.DispatchAsOfTokenNotServed + ". " +
	"GET /ws/live and GET /ws/doc/{room} also return that refusal."

const asOfMemberReadsDescription = "This route keeps no history of its own and answers no as_of; it refuses as_of with 400 QUERY_KEY_UNKNOWN. " +
	"A read-only token that carries a cut reaches each single read named, which answers it as its own route answers that token: " +
	"at the cut where that route answers as_of, otherwise 403 " + contracts.DispatchAsOfTokenNotServed + " in that member's body."

// refuseLimitedToken).
const asOfNoHistoryDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", and a read-only token that carries a cut with 403 " +
	contracts.DispatchAsOfTokenNotServed + "."

// history (asOfNoHistory), says of as_of and of a read-only token (asOfGate, refuseLimitedToken).
const asOfNoHistoryWriteDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ". " +
	"As a GET that writes, it refuses every read-only token with 403 " + contracts.DispatchReadOnlyToken + ", a token that carries a cut too."

const asOfSearchAtACut = "At a cut the search reads the text that each item had at the cut: the keyword legs read the keyword table of past text, " +
	"and the document keyword leg reads each document's newest version at the cut. " +
	"A search at a past time finds comments and documents by their words alone. " +
	"Their hits have no own-window meaning score and no block_id. " +
	"A search at a cut of only comments, documents or both takes no meaning slot and makes no embedding call. " +
	"Its keyword answer has no degraded marker, even with no configured embedder. " +
	"Issues, asks and messages still match by words and meaning. " +
	"Their meaning legs use an item's window only when the item did not change after the cut. " +
	"The window must have been embedded by then with the query's model. " +
	"A post deleted after the cut gives no hit and no snippet. " +
	"Its keyword legs match what websearch_to_tsquery matches, so a keyword hit holds each plain word of a query that writes no OR, and its meaning legs hold their hits to none of the query's words; total counts every match, with no cap and no total_capped. " +
	"Until the fill of the keyword table reaches the cut, a search at the cut is 409 " + contracts.DispatchAsOfSearchNotFilled + ". " +
	"Its " + contracts.DispatchAsOfFilledThroughHeader + " header names the time that the fill reached, where the fill reached a time."

const asOfEventLogAtACut = "A post deleted after the cut answers its own events with no body, as it does now. " +
	"A preview of it that another post's event holds keeps its text."

const (
	asOfDeletedCommentAtACut = "A comment deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
	asOfDeletedMessageAtACut = "A message deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
)

const asOfRemovedDocumentAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one that an earlier build removed, which kept no row of it; " +
	"a document deleted at the cut is 410 ARTIFACT_DELETED, naming who deleted it and when, and one deleted after the cut, or restored by then, reads as it stood."

const asOfRemovedDocumentNotListed = "A document deleted at the cut is not listed, and one deleted after the cut, or restored by then, is listed as it stood; " +
	"a document that an earlier build removed kept no row and is not listed."

const asOfDocumentAtACut = "At a cut the route reads the document as it stood at the cut: its name, its versions made by then, its approval at the cut, and " +
	contracts.DispatchDocumentRetiredHeader + " only where it was retired by then. " + asOfRemovedDocumentAtACut

const documentRetiredText = "A retired document answers as any other, with " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + " beside the same body, read from its retirement record: no list of its owner's documents names it, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

const asOfTypelessVersionAtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v1/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNAVAILABLE where no file store is configured."

const asOfBlocksAtACut = "At a cut the route answers the blocks of the document's newest version at the cut. " + asOfTypelessVersionAtACut

func asOfPostHistoryAtACut(post string) string {
	return "At a cut the route answers only the entries that the " + post + "'s edits and deletes at or before the cut wrote, newest first, paged by ?before= as now. " +
		"deleted_at and deleted_by are the " + post + "'s present values, so a " + post + " deleted after the cut answers as a deleted " + post + " answers now."
}

const asOfCommentListAtACut = "At a cut the route lists the comments that existed then, each with its body, its edited_at and its resolution at the cut. " +
	"The answer goes out under an ETag over the cut and its own bytes. " + asOfDeletedCommentAtACut

// present only, and refuseThreadPageAtCut refuses it at a cut before the list reads anything.
const asOfThreadPageAtACut = "At a cut, from as_of or from a token, order is 400 " + contracts.DispatchAsOfNotServed + " whatever its value, because a page of threads is answered at the present only."

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,

var readNoHistory = readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory}

func readNoHistoryNoted(note string) readEntry {
	return readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: note}
}

func (s *server) declaredRead(name string) readEntry {
	var entry readEntry
	if s.deps.Reads != nil {
		entry = s.deps.Reads(name)
	} else if route, declared := declaredRoute(name); declared {
		entry = route.Read
	}
	if entry == (readEntry{}) {
		return entry
	}
	return v2AsOf(entry)
}

// (refuseLimitedToken). The decoder still refuses as_of with 400 QUERY_KEY_UNKNOWN on a route
func v2AsOf(entry readEntry) readEntry {
	if entry.AsOf != asOfCaller && entry.AsOf != asOfMemberReads {
		entry.AsOf, entry.AtACut = asOfNoHistory, ""
	}
	return entry
}
