package api

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ReadWrites is routing.ReadWrites: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type ReadWrites = routing.ReadWrites

// ReadWritesUnset is routing.ReadWritesUnset: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ReadWritesUnset = routing.ReadWritesUnset

// ReadWritesNothing is routing.ReadWritesNothing: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ReadWritesNothing = routing.ReadWritesNothing

// ReadWritesState is routing.ReadWritesState: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ReadWritesState = routing.ReadWritesState

// AsOfKind is routing.AsOfKind: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type AsOfKind = routing.AsOfKind

// AsOfUnset is routing.AsOfUnset: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const AsOfUnset = routing.AsOfUnset

// AsOfAnswers is routing.AsOfAnswers: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const AsOfAnswers = routing.AsOfAnswers

// AsOfNoHistory is routing.AsOfNoHistory: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const AsOfNoHistory = routing.AsOfNoHistory

// AsOfCaller is routing.AsOfCaller: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const AsOfCaller = routing.AsOfCaller

// AsOfMemberReads is routing.AsOfMemberReads: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const AsOfMemberReads = routing.AsOfMemberReads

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

// Read is routing.Read: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type Read = routing.Read

const docsCompactionNote = "Writes nothing itself. A cold read of a document whose stored history holds more than one doc_updates row queues the document on the document service's compaction queue (noteStoredUpdates), and the queue's worker compacts it later on its own context: it updates and deletes doc_updates and deletes doc_compaction_owed, as the hourly sweep does for every due document, whoever reads it. A compaction changes nothing a reader reads."

// AsOfDescription is routing.AsOfDescription: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func AsOfDescription(read Read, fields []absent.Field) string {
	return routing.AsOfDescription(read, fields)
}

const asOfMemberReadsDescription = "This route keeps no history of its own and answers no as_of; it refuses as_of with 400 QUERY_KEY_UNKNOWN. " +
	"A read-only token that carries a cut reaches each single read named, which answers it as its own route answers that token: " +
	"at the cut where that route answers as_of, otherwise 403 " + contracts.DispatchAsOfTokenNotServed + " in that member's body."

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
