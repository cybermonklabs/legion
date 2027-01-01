package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

const DocsCompactionNote = "Writes nothing itself. A cold read of a document whose stored history holds more than one doc_updates row queues the document on the document service's compaction queue (noteStoredUpdates), and the queue's worker compacts it later on its own context: it updates and deletes doc_updates and deletes doc_compaction_owed, as the hourly sweep does for every due document, whoever reads it. A compaction changes nothing a reader reads."

const AsOfEventLogAtACut = "A post deleted after the cut answers its own events with no body, as it does now. " +
	"A preview of it that another post's event holds keeps its text."

const (
	AsOfDeletedCommentAtACut = "A comment deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
)

const AsOfRemovedDocumentAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one whose delete kept no row of it, as the delete of a document that nobody wrote in does; " +
	"a document deleted at the cut is 410 ARTIFACT_DELETED, naming who deleted it and when, and one deleted after the cut, or restored by then, reads as it stood."

const AsOfTypelessVersionAtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v1/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNAVAILABLE where no file store is configured."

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
