package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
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

const asOfTypelessVersionV2AtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v2/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNCONFIGURED where no file store is configured."

const asOfRoleDocumentKindAtACut = "An issue's plan.md or verification.md that was a file or an image then, and that a Markdown upload made a document later, has its present kind and role."

const AsOfDocumentV2AtACut = "At a cut the route reads the artifact as it stood at the cut: its name, its versions made by then, which latest_version and version_count count, " +
	"and a document's approval at the cut. " + asOfRoleDocumentKindAtACut + " include=text answers the markdown and the token of the document's newest version at the cut, and include=blocks the blocks of that version. " +
	asOfTypelessVersionV2AtACut + " " + asOfRemovedDocumentAtACut

const AsOfDocumentListV2AtACut = "Each artifact has its name, its versions made by then, which latest_version and version_count count, and a document's approval at the cut, " +
	"and include=blocks gives each document the blocks of its newest version at the cut. " + asOfRoleDocumentKindAtACut + " " +
	asOfTypelessVersionV2AtACut + " " + AsOfRemovedDocumentNotListed +
	" At a cut include=text is 400 " + contracts.DispatchAsOfNotServed + ": GET /api/v2/artifacts/{id} answers one document's text then."

const AsOfVersionsV2AtACut = "At a cut the route lists the versions made by then, and total counts them. " + asOfRemovedDocumentAtACut

const AsOfVersionV2AtACut = "At a cut a version made after the cut is 404 VERSION_NOT_FOUND, as JSON and as a download. " + asOfRemovedDocumentAtACut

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
