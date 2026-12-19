package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// readWrites is what one GET row of the table writes when it serves a request: whether it is a
// read, which a read-only token may call, or a GET that writes, which the limited-token gate
// refuses to that token unless marked for caller introspection. A read-only token is any
// credential that holds read: a token the secrets broker minted from a read entry or narrowed on
// request, and a personal token minted with read.
type readWrites int

const (
	// readWritesUnset is the zero value: an entry that decides nothing. It is never a class, so
	// an entry that leaves Writes unset is a row nobody has read yet.
	readWritesUnset readWrites = iota
	// readWritesNothing is a read. Wherever its writes run, on the request's own context or on
	// the server's context in work the request starts or waits on, such a route writes nothing
	// but these caches and proofs:
	//
	//   - the insert into dpop_proofs that spends a broker token's proof;
	//   - the update of a personal token's last_used_at;
	//   - the insert into text_trees that a read with Dispatch-Trees: 1 makes;
	//   - the upsert of a stale route_roster;
	//   - the event horizon's observer persisting event_horizon;
	//   - a project's term statistics refresh, in search_term_stats, search_term_totals and
	//     search_term_queue;
	//   - the GitHub client recording GitHub's rate limit in github_rate_limits;
	//   - GitHub snippet bytes, ref resolutions, visibility decisions, reader proofs and read claims,
	//     in github_snippet_files, github_snippet_refs, github_repository_visibility,
	//     github_reader_proofs, github_repository_generations and github_read_claims;
	//   - the refresh of a linked GitHub account's expired access token, in github_connections
	//     (store.GitHubConnections.Refresh): its claim of the connection, and then the rotated
	//     sealed token pair, reconnect_required with both tokens removed, or the claim's release
	//     where GitHub spent nothing. Only a verified browser person's read reaches it
	//     (snippetReader), never a read-only token's;
	//   - a compaction's rewrite and delete in doc_updates and doc_compaction_owed;
	//   - a search's record, the insert into search_records each search the search routes serve
	//     makes once it has answered (storeSearchRecord), so a read-only token still searches.
	//
	// A read that writes any of them on the server's context carries a WriteNote saying so. Every
	// other GET route is a GET that writes (readWritesState); only the caller-introspection mark
	// admits a read-only credential on such a route.
	readWritesNothing
	// readWritesState is a GET that writes: anything a read may not, wherever it runs. Its
	// WriteNote names what it writes.
	readWritesState
)

// asOfKind is how one GET row of the table answers a read at a past time, the cut: a request's
// as_of query parameter, or the cut a read-only token carries (model.Credential.Cut).
type asOfKind int

const (
	// asOfUnset is the zero value: an entry that decides nothing. It is never a kind, so an
	// entry that leaves AsOf unset is a row nobody has decided for as_of yet.
	asOfUnset asOfKind = iota
	// asOfAnswers is a row that answers what existed at the cut, from the records Dispatch
	// keeps (package asof): the cut of an as_of, or the cut of a read-only token, which wins
	// over any as_of the request sends (asOfGate). The read class's table of these rows is the
	// plan's table "Routes and their kinds" (INFRA-4620), and for /api/v2 each row that a /api/v1
	// row of that table names as its successor (applyAsOfPolicy).
	asOfAnswers
	// asOfNoHistory is a row that holds no history: it answers the present only, refuses every
	// as_of 400 AS_OF_NOT_SERVED (asOfGate), or 400 QUERY_KEY_UNKNOWN on a row whose query the
	// decoder reads, which declares no as_of (asOfGate, apiRoute.decoded). On a read of this
	// kind, refuseLimitedToken refuses a read-only token that carries a cut with 403
	// AS_OF_TOKEN_NOT_SERVED, unless the route is marked for caller introspection.
	asOfNoHistory
	// asOfCaller is GET /api/v1/whoami and its /api/v2 successor GET /api/v2/me alone
	// (asOfCallerRows): each describes the caller now, the cut its token carries included, and
	// refuses as_of as a row that holds no history does. readClassRefusals refuses it on every
	// other row. The limited-token gate lets a token that carries a cut reach such a row
	// (refuseLimitedToken), and the as_of gate runs the row with no cut on its reads (asOfGate),
	// so the row would answer that token with the present.
	asOfCaller
	// asOfMemberReads is a row that runs other rows' single reads (asOfMemberReadsRows). It
	// keeps no history of its own and answers no as_of. The limited-token gate lets a read-only
	// token that carries a cut reach it, and the as_of gate runs it with no cut on its context.
	// Each single read then answers that token through its own layers: at its cut where that
	// route answers as_of, otherwise 403 AS_OF_TOKEN_NOT_SERVED in that member's body.
	asOfMemberReads
)

// asOfCallerRow is the /api/v1 row of kind asOfCaller.
const asOfCallerRow = "GET /api/v1/whoami"

// asOfCallerV2Row is the /api/v2 row of kind asOfCaller, GET /api/v1/whoami's successor, which
// names the cut its token carries as whoami does (getMeV2).
const asOfCallerV2Row = "GET /api/v2/me"

// asOfCallerRows reports whether name, "<method> <pattern>", is a row that may be of kind
// asOfCaller: GET /api/v1/whoami and GET /api/v2/me.
func asOfCallerRows(name string) bool {
	return name == asOfCallerRow || name == asOfCallerV2Row
}

// asOfMemberReadsRow and asOfMemberReadsV2Row are the two mounts of the read of several records.
const asOfMemberReadsRow = "GET /api/v1/reference-reads"
const asOfMemberReadsV2Row = "GET /api/v2/reference-reads"

// asOfMemberReadsRows reports whether name, "<method> <pattern>", may run other rows' single
// reads under their own layers, leaving each to answer a read-only token's cut.
func asOfMemberReadsRows(name string) bool {
	return name == asOfMemberReadsRow || name == asOfMemberReadsV2Row
}

// callerIntrospectionRoutes reports whether the route name, "<method> <pattern>" as mounted, may
// state CallerIntrospection (readClassRefusals): only the routes that tell a caller what its own
// credential may do, which every credential class must reach. They are the OpenAPI document,
// the capability checks and the invocation read; a route of the three that is not mounted yet
// is no fault.
func callerIntrospectionRoutes(name string) bool {
	switch name {
	case "GET " + OpenAPIV2Path, "POST /api/v2/me/capability-checks", "GET /api/v2/me/invocations/{id}":
		return true
	}
	return false
}

// readEntry is the read class of one GET row of the table: what the row writes, the note that
// says so where the class alone does not, how the row answers a read at a past time, and, for a
// row that answers one, what it answers at a cut and which elements of its query it refuses at a
// cut.
type readEntry struct {
	// Writes is the row's class: readWritesNothing or readWritesState, never readWritesUnset.
	Writes readWrites
	// RefuseReadOnly preserves the live socket's credential boundary for conversation reads.
	RefuseReadOnly bool
	// WriteNote names what the row writes, and the statement or the function that writes it. A
	// readWritesState row always carries one. A readWritesNothing row carries one when its
	// handler makes the server write on its own context, or when its class differs from what a
	// first reading of its handler suggests, and then it says why.
	WriteNote string
	// AsOf is the row's as_of kind: asOfAnswers, asOfNoHistory, asOfCaller or asOfMemberReads,
	// never asOfUnset.
	AsOf asOfKind
	// AtACut is what a row of kind answers (asOfAnswers) answers at a past time, the cut. routes()
	// puts it in the row's description before the sentences that every such row shares
	// (asOfDescription). Every row of kind answers carries one, and no other row does
	// (readClassRefusals).
	AtACut string
	// Refuses is, on a /api/v2 row of kind answers whose query the decoder reads
	// (apiRoute.decoded), each element of its query that answers a cut 400 AS_OF_NOT_SERVED, as
	// cutElement writes one: a form that only /api/v1 rows that hold no history name, a value no
	// /api/v1 row names, and a key whose /api/v1 counterpart refuses a cut or that has none.
	// routes() holds the elements of the keys the /api/v1 rows name the row with to what those
	// rows give it (applyAsOfPolicy), the layer behind the
	// decoder answers each (refuseCutElements), and readClassRefusals refuses them on every
	// other row, and an element the row's query does not take.
	Refuses []string
}

// unset reports whether entry states nothing, as the read class of a route that is not a GET.
func (entry readEntry) unset() bool {
	return reflect.ValueOf(entry).IsZero()
}

// docsCompactionNote is the WriteNote of every read that reads a document's live text through
// the document service (docs.Service's Text, TextWithBlocks, TextWithToken,
// TextWithTokenAndBlocks, Blocks and BlockPath, each through its readDocument).
const docsCompactionNote = "Writes nothing itself. A cold read of a document whose stored history holds more than one doc_updates row queues the document on the document service's compaction queue (noteStoredUpdates), and the queue's worker compacts it later on its own context: it updates and deletes doc_updates and deletes doc_compaction_owed, as the hourly sweep does for every due document, whoever reads it. A compaction changes nothing a reader reads."

// asOfDescription is the paragraph that routes() adds to the description of each GET row whose
// query the as_of gate reads (one that is not apiRoute.decoded) and of each row of kind answers,
// from the row's read class (routeDecl.Read): how the row answers as_of and a read-only token that
// carries a cut. It is written once here for every row of a kind, so the route index, the OpenAPI
// document and each client generated from it say the same of each such row. The members that the
// answer of a row can leave out at a cut are read from asof.AbsentFields, the table that the
// answer's Dispatch-As-Of-Absent is held to (asof.WriteHeaders), so the description cannot name
// another list. What a row of kind answers answers at a cut is the row's own sentence
// (readEntry.AtACut), and so are the elements of its query it refuses at a cut (readEntry.Refuses).
// No row of kind asOfMemberReads reaches it: both mounts of the read of several records decode
// their query, and their row's own description carries asOfMemberReadsDescription.
func asOfDescription(name string, entry readEntry) string {
	switch entry.AsOf {
	case asOfAnswers:
		parts := []string{entry.AtACut}
		if len(entry.Refuses) > 0 {
			parts = append(parts, "At a cut a query that names "+strings.Join(entry.Refuses, ", or ")+" is 400 "+
				contracts.DispatchAsOfNotServed+": the records at the cut do not give its answer.")
		}
		parts = append(parts, asOfAnswersDescription, asOfAbsentDescription(name), asOfCutErrorDescription)
		return " " + strings.Join(parts, " ")
	case asOfCaller:
		return " " + asOfCallerDescription
	case asOfNoHistory:
		if entry.Writes == readWritesState {
			return " " + asOfNoHistoryWriteDescription
		}
		return " " + asOfNoHistoryDescription
	}
	return ""
}

// asOfAnswersDescription is what every row of kind answers says of as_of and of a read-only token
// that carries a cut (asOfGate, serveAtCut).
const asOfAnswersDescription = "as_of is an RFC 3339 time with an offset, which Dispatch rounds down to the microsecond: the cut. " +
	"A malformed as_of, a cut later than the database's present time, and a second as_of are 400 " + contracts.DispatchInvalidAsOf + ". " +
	"A read-only token that carries a cut reads at its own cut, and Dispatch then reads no as_of of the request. " +
	"An answer at a cut names the cut in the " + contracts.DispatchAsOfHeader + " header, in UTC with six fractional digits."

// asOfCutErrorDescription is the error of every cut: a row at a cut reads each record by the time
// its transaction began (events.created_at is the transaction's now()), and nothing records when
// a transaction committed. Its figures are production's, measured on 2026-11-19: the longest
// write request in a sample of the access log, and the largest gap between the id order of the
// event log and its created_at order.
const asOfCutErrorDescription = "Dispatch dates each write by the start of its transaction, and records no time at which a write committed. " +
	"So a write that began before the cut and committed after it reads as made at its start. " +
	"In a sample of production's access log, the write requests of 2026-11-16 to 2026-11-19, the longest took 47 s. " +
	"Production's event log held an event 249 s older than an event with a lower id."

// asOfAbsentDescription names the members that the answer of the route named name can leave out
// at a cut, in the order of asof.AbsentFields.
func asOfAbsentDescription(name string) string {
	fields := asof.AbsentFields[name]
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

// asOfCallerDescription is what the two reads of kind asOfCaller say of as_of and of a
// read-only token that carries a cut (asOfGate, refuseLimitedToken).
const asOfCallerDescription = "This route describes the caller now and keeps no history. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", except from a read-only token that carries a cut, whose as_of Dispatch does not read. " +
	"It answers a read-only token that carries a cut, and its cut member names that cut. " +
	"A route that answers as_of answers such a token as of its cut. " +
	"GET /api/v1/whoami and GET /api/v2/me both report the caller's current identity for this token. " +
	"The reads of several records pass that token to each single read named. " +
	"Other GET reads that hold no history, except caller-introspection routes, refuse it with 403 " + contracts.DispatchAsOfTokenNotServed + ". " +
	"GET /ws/live also returns that refusal."

// asOfMemberReadsDescription is what the reads of several records say of as_of and of a
// read-only token that carries a cut. Both mounts decode the query, so both refuse as_of as an
// undeclared key (apiRoute.decoded).
const asOfMemberReadsDescription = "This route keeps no history of its own and answers no as_of; it refuses as_of with 400 QUERY_KEY_UNKNOWN. " +
	"A read-only token that carries a cut reaches each single read named, which answers it as its own route answers that token: " +
	"at the cut where that route answers as_of, otherwise 403 " + contracts.DispatchAsOfTokenNotServed + " in that member's body."

// asOfNoHistoryDescription is what a read (readWritesNothing) that holds no history
// (asOfNoHistory) says of as_of and of a read-only token that carries a cut (asOfGate,
// refuseLimitedToken).
const asOfNoHistoryDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", and a read-only token that carries a cut with 403 " +
	contracts.DispatchAsOfTokenNotServed + "."

// asOfNoHistoryWriteDescription is what a GET that writes (readWritesState), which holds no
// history (asOfNoHistory), says of as_of and of a read-only token (asOfGate, refuseLimitedToken).
const asOfNoHistoryWriteDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ". " +
	"As a GET that writes, it refuses every read-only token with 403 " + contracts.DispatchReadOnlyToken + ", a token that carries a cut too."

// asOfSearchAtACut is what both search rows answer at a cut (search.go, the past-time legs), and
// asOfSearchV2AtACut what GET /api/v2/search-results answers at a cut (searchResultsV2,
// readSearchCut): the same search, of one project or of every project. asOfSearchTextAtACut is
// the text both say of what a search reads at a cut.
const (
	asOfSearchAtACut   = "At a cut the search reads the text that each item had at the cut: " + asOfSearchTextAtACut
	asOfSearchV2AtACut = "At a cut the route searches one project, or every project where it names none, " +
		"in the text that each item had at the cut: " + asOfSearchTextAtACut
	asOfSearchTextAtACut = "the keyword legs read the keyword table of past text, " +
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
)

// asOfEventLogAtACut is what the three event logs answer at a cut beside their own sentence.
const asOfEventLogAtACut = "A post deleted after the cut answers its own events with no body, as it does now. " +
	"A preview of it that another post's event holds keeps its text."

// asOfDeletedCommentAtACut and asOfDeletedMessageAtACut are what a thread read answers at a cut
// for a post that its author deleted after the cut: the post reads as deleted, as the present
// read gives it, and the body that the present read gives empty is left out and named absent.
const (
	asOfDeletedCommentAtACut = "A comment deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
	asOfDeletedMessageAtACut = "A message deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
)

// asOfRemovedDocumentAtACut is what a read of one document or file answers at a cut for one that
// did not exist then, or stood deleted then: the mark is read as of the cut (the artifacts
// shadow), so a document deleted after the cut reads as it stood.
const asOfRemovedDocumentAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one that an earlier build removed, which kept no row of it; " +
	"a document deleted at the cut is 410 ARTIFACT_DELETED, naming who deleted it and when, and one deleted after the cut, or restored by then, reads as it stood."

// asOfDocumentRecordAtACut is what a read of a document's own events, comments or asks answers
// at a cut: those reads answer a deleted document as a live one, so its mark gives no 410.
const asOfDocumentRecordAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one that an earlier build removed, which kept no row of it; " +
	"a document deleted at the cut answers as a live one does."

// asOfRemovedDocumentNotListed is what a list of documents answers at a cut for one deleted then,
// or removed by an earlier build.
const asOfRemovedDocumentNotListed = "A document deleted at the cut is not listed unless the list asks include_deleted=true, " +
	"which lists it with its mark at the cut; one deleted after the cut, or restored by then, is listed as it stood; " +
	"a document that an earlier build removed kept no row and is not listed."

// asOfDocumentAtACut is what a read of one document answers at a cut.
const asOfDocumentAtACut = "At a cut the route reads the document as it stood at the cut: its name, its versions made by then, its approval at the cut, and " +
	contracts.DispatchDocumentRetiredHeader + " only where it was retired by then. " + asOfRemovedDocumentAtACut

// documentRetiredText is what a read of one document answers for a retired one (getArtifact), on
// each route that reads one document.
const documentRetiredText = "A retired document answers as any other, with " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + " beside the same body, read from its retirement record: no list of its owner's documents names it, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

// asOfTypelessVersionAtACut is the published text of versionAtTheCut's refusal.
const asOfTypelessVersionAtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v1/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNAVAILABLE where no file store is configured."

// asOfTypelessVersionV2AtACut is the same refusal as the /api/v2 reads that read a document's
// version at a cut publish it, in the /api/v2 codes (bytelessVersionRefusal).
const asOfTypelessVersionV2AtACut = "A newest version at the cut that stores no markdown, no bytes and no hash is refused as GET /api/v2/artifacts/{id}/versions/{number} refuses it: " +
	"500 FILE_MISSING, or 503 FILE_STORE_UNCONFIGURED where no file store is configured."

// asOfBlocksAtACut is what both block routes answer at a cut.
const asOfBlocksAtACut = "At a cut the route answers the blocks of the document's newest version at the cut. " + asOfTypelessVersionAtACut

// asOfDocumentListV2AtACut is what the /api/v2 lists of an issue's and a project's documents
// answer at a cut (answerArtifactList) after what each says it lists: a page of what their /api/v1
// lists answer at a cut, and with include=blocks the blocks the /api/v1 block routes answer at a
// cut (asOfBlocksAtACut).
const asOfDocumentListV2AtACut = "Each artifact has its name, its versions made by then, which latest_version and version_count count, " +
	"and a document's approval at the cut, paged by limit and offset as now, and include=blocks gives each document " +
	"the blocks of its newest version at the cut. " + asOfTypelessVersionV2AtACut + " " + asOfRemovedDocumentNotListed

// asOfPostHistoryAtACut is what the history route of a post of kind post ("comment" or
// "message") answers at a cut.
func asOfPostHistoryAtACut(post string) string {
	return "At a cut the route answers only the entries that the " + post + "'s edits and deletes at or before the cut wrote, newest first, paged by ?before= as now. " +
		"deleted_at and deleted_by are the " + post + "'s present values, so a " + post + " deleted after the cut answers as a deleted " + post + " answers now."
}

// asOfPostCorrectionsAtACut is what the /api/v2 corrections route of a post of kind post
// ("comment" or "message") answers at a cut: the read of the post's history route at the cut
// (postHistory), paged by after and before.
func asOfPostCorrectionsAtACut(post string) string {
	return "At a cut the route lists only the corrections that the " + post + "'s edits and deletes at or before the cut wrote, paged and counted as now. " +
		"deleted_at and deleted_by are the " + post + "'s present values, so a " + post + " deleted after the cut answers as a deleted " + post + " answers now."
}

// asOfVersionAtACut is what GET /api/v2/artifacts/{id}/versions/{number} answers at a cut: the
// read of the /api/v1 version routes (serveArtifactVersion) of the document as it stood at the cut.
const asOfVersionAtACut = "At a cut the route answers a version the document had at the cut: a version made after the cut is 404 VERSION_NOT_FOUND, as JSON, as a download and with include=blocks. " +
	asOfRemovedDocumentAtACut

// asOfCommentListAtACut is what both comment lists answer at a cut (answerCommentList,
// writePastListAnswer).
const asOfCommentListAtACut = "At a cut the route lists the comments that existed then, each with its body, its edited_at and its resolution at the cut. " +
	"The answer goes out under an ETag over the cut and the bytes it sends. " + asOfDeletedCommentAtACut

// asOfCommentListV2AtACut is what both /api/v2 comment lists answer at a cut (answerCommentPageV2,
// writePastListAnswer): a page of what /api/v1's comment lists answer at a cut
// (asOfCommentListAtACut).
const asOfCommentListV2AtACut = "At a cut the route lists the comments that existed then, each with its body, its edited_at and its resolution at the cut, " +
	"paged by limit and offset as now. The answer goes out under an ETag over the cut and the bytes it sends. " + asOfDeletedCommentAtACut

// asOfThreadPageAtACut is what the three issue thread lists (GET /api/v1/issues/{key}/asks,
// /comments and /messages) say of ?order=activity at a cut: a page of threads is answered at the
// present only, and refuseThreadPageAtCut refuses it at a cut before the list reads anything.
const asOfThreadPageAtACut = "At a cut, from as_of or from a token, order is 400 " + contracts.DispatchAsOfNotServed + " whatever its value, because a page of threads is answered at the present only."

// read_classes.go holds what a read class is: the two classes, what each means, and the note a
// class carries, and the as_of kinds, with what each says in a GET route's description
// (asOfDescription). Which class and which kind a route has is the route's own declaration: a
// route file's routeDecl.Read, which v1Route copies into the routeRow it builds, or a GET routeRow's
// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
// asOfGate). The routes of the plan's table "Routes and their kinds" (INFRA-4620) answer as_of
// (asOfAnswers), and so does each /api/v2 GET row that a /api/v1 row of that kind names as the
// route that answers it, or answers for its deletion (applyAsOfPolicy); GET /api/v1/whoami and its
// /api/v2 successor GET /api/v2/me describe the caller now (asOfCaller), the reads of several
// records run each single read's own layers (asOfMemberReads), and every other GET route holds no
// history (asOfNoHistory). Each route of kind answers also says what it answers at a cut (AtACut),
// and a /api/v2 one which elements of its query it refuses at a cut (Refuses). register refuses to
// mount a table whose GET routes are not all classed with a kind, or whose write states a class
// (readClassRefusals, routes_table.go), so a GET route added later is served to no read-only
// credential and answers no as_of until someone has read its handler and classed it.

// readNoHistory is the read class of a GET row that writes nothing and holds no history, and
// readNoHistoryNoted that class with the note that says what its read touches.
var readNoHistory = readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory}

func readNoHistoryNoted(note string) readEntry {
	return readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: note}
}

// declaredRead is the read class the route file of name declares, by "<method> <pattern>", as a
// routeRow that shares that route's core takes it (routeRow.Read): the route's class and note, and
// its as_of kind where that is asOfCaller (GET /api/v2/me names the cut its token carries, as GET
// /api/v1/whoami does), and asOfNoHistory for every other. A /api/v2 row that answers at a cut says
// so itself (answersAtACut), with what it answers at a cut in its own words and the elements of its
// own query it refuses, and routes() refuses a row whose kind differs from what the /api/v1 rows
// give it (applyAsOfPolicy). A /api/v2 read of kind asOfNoHistory refuses a read-only token that
// carries a cut 403 AS_OF_TOKEN_NOT_SERVED unless it states CallerIntrospection, in which case it
// answers with no cut (refuseLimitedToken). It is the zero entry, which classes nothing, where no
// route file declares name: a routeRow that names a route nobody declares is then a GET with no
// class, which register refuses (readClassRefusals).
func declaredRead(name string) readEntry {
	route, declared := declaredRoute(name)
	if !declared {
		return readEntry{}
	}
	return v2AsOf(route.Read)
}

// v2AsOf is entry, a /api/v1 route's read class, with the as_of kind the /api/v2 row that shares
// its core takes. A route that describes the caller now (asOfCaller, GET /api/v1/whoami) keeps it:
// its successor GET /api/v2/me names the cut a token carries as whoami does. A row that runs other
// rows' single reads (asOfMemberReads) also keeps its kind, so each single read answers the token
// as its own route does. Every other kind holds no history at /api/v2 (asOfNoHistory) and says
// nothing of a cut: a /api/v2 row that answers at a cut says so itself (answersAtACut).
func v2AsOf(entry readEntry) readEntry {
	if entry.AsOf != asOfCaller && entry.AsOf != asOfMemberReads {
		entry.AsOf, entry.AtACut, entry.Refuses = asOfNoHistory, "", nil
	}
	return entry
}

// answersAtACut is entry, the read class of a /api/v2 GET row, of kind answers: the row answers a
// read at a cut, atACut says what it answers then, and refuses names each element of its query that
// answers a cut 400 AS_OF_NOT_SERVED (readEntry.Refuses).
func answersAtACut(entry readEntry, atACut string, refuses ...string) readEntry {
	entry.AsOf, entry.AtACut, entry.Refuses = asOfAnswers, atACut, refuses
	return entry
}

// cutElement is one element of the query of a /api/v2 row of kind answers that its read class
// refuses at a cut (readEntry.Refuses), compiled against the row's query (compileCutElement). Its
// text is written one of these ways:
//
//   - "<key>": the query names the key, with any value (to, at);
//   - "<key>=<value>": the key's decoded value, its default applied, is that value: a member of
//     the key's enum, of its comma list among them (state=answered, include=legion), or none of a
//     filter (issue=none);
//   - "<key>=<value>" with the placeholder <value> itself: a filter that names a value, not none
//     (issue=<value>);
//   - "<key> twice": the query names a key that repeats (a list that is no comma list) twice or
//     more (project twice);
//   - "no <key>, <key>...": the query names none of the keys, the bare form of a row that its
//     /api/v1 rows name with a query (no slug).
type cutElement struct {
	text  string
	form  cutElementForm
	field queryField
	value string
	// keys are the keys of the bare form.
	keys []string
}

// cutElementForm is which of the ways of cutElement an element is written.
type cutElementForm int

const (
	cutFormKey cutElementForm = iota
	cutFormValue
	cutFormFilterValue
	cutFormRepeated
	cutFormBare
)

// cutAnyValue is the placeholder of a filter's element that names a value, not none.
const cutAnyValue = "<value>"

// cutElementKey is the key text, an element as cutElement writes one, names and the way it is
// written, as far as the text alone tells: cutFormBare for "no <key>, <key>...", key the keys as
// written; cutFormRepeated for "<key> twice"; and cutFormKey for "<key>" and "<key>=<value>"
// alike, key the text before any "=", whose form compileCutElement reads off the row's query.
func cutElementKey(text string) (key string, form cutElementForm) {
	if rest, bare := strings.CutPrefix(text, "no "); bare {
		return rest, cutFormBare
	}
	if key, repeated := strings.CutSuffix(text, " twice"); repeated {
		return key, cutFormRepeated
	}
	key, _, _ = strings.Cut(text, "=")
	return key, cutFormKey
}

// takesEnumValues reports whether the key's elements are the values of its enum (cutElement): a
// key with an enum that is no sort.
func (field queryField) takesEnumValues() bool {
	return len(field.enum) > 0 && field.kind != querySortValue
}

// compileCutElement reads text, an element as cutElement writes one, against schema, the row's
// query, and refuses one the query does not take.
func compileCutElement(schema v2QuerySchema, text string) (cutElement, error) {
	element := cutElement{text: text}
	key, form := cutElementKey(text)
	switch form {
	case cutFormBare:
		element.form, element.keys = cutFormBare, strings.Split(key, ", ")
		for _, key := range element.keys {
			if _, declared := schema.field(key); !declared {
				return cutElement{}, fmt.Errorf("%q names the key %q, which the query does not declare", text, key)
			}
		}
		return element, nil
	case cutFormRepeated:
		field, declared := schema.field(key)
		if !declared || field.kind != queryList || field.comma {
			return cutElement{}, fmt.Errorf("%q names %q, which is no key the query repeats (a list that is no comma list)", text, key)
		}
		element.form, element.field = cutFormRepeated, field
		return element, nil
	}
	_, value, valued := strings.Cut(text, "=")
	field, declared := schema.field(key)
	takesValues := field.kind == queryFilterValue || field.takesEnumValues()
	switch {
	case !declared:
		return cutElement{}, fmt.Errorf("%q names the key %q, which the query does not declare", text, key)
	case key == asOfParameter:
		return cutElement{}, fmt.Errorf("%q names as_of, which is the cut itself", text)
	case !valued && takesValues:
		return cutElement{}, fmt.Errorf("%q names a key that takes values; name the value it refuses", text)
	case !valued:
		element.form = cutFormKey
	case field.kind == queryFilterValue && (value == queryNone || value == cutAnyValue):
		element.form = cutFormFilterValue
	case takesValues && field.kind != queryFilterValue && slices.Contains(field.enum, value):
		element.form = cutFormValue
	default:
		return cutElement{}, fmt.Errorf("%q names a value %s does not take", text, key)
	}
	element.field, element.value = field, value
	return element, nil
}

// compileCutElements is compileCutElement of each of texts, refusing the first the query does not
// take.
func compileCutElements(schema v2QuerySchema, texts []string) ([]cutElement, error) {
	elements := make([]cutElement, 0, len(texts))
	for _, text := range texts {
		element, err := compileCutElement(schema, text)
		if err != nil {
			return nil, err
		}
		elements = append(elements, element)
	}
	return elements, nil
}

// holds reports whether decoded, the request the decoder read, holds the element: the keys it
// named (v2Request.values), and for a value, the decoded query's value, its default applied.
func (element cutElement) holds(decoded *v2Request) bool {
	switch element.form {
	case cutFormBare:
		for _, key := range element.keys {
			if _, named := decoded.values[key]; named {
				return false
			}
		}
		return true
	case cutFormKey:
		_, named := decoded.values[element.field.key]
		return named
	case cutFormRepeated:
		return len(decoded.values[element.field.key]) > 1
	case cutFormFilterValue:
		values, named := decoded.values[element.field.key]
		return named && (soleValue(values) == queryNone) == (element.value == queryNone)
	}
	value := reflect.ValueOf(decoded.query).FieldByIndex(element.field.index)
	switch value.Kind() {
	case reflect.Pointer:
		return !value.IsNil() && value.Elem().String() == element.value
	case reflect.Slice:
		for index := range value.Len() {
			if value.Index(index).String() == element.value {
				return true
			}
		}
		return false
	}
	return value.String() == element.value
}

// cutMembersAnsweredBy names, for an element of a /api/v2 row's form that answers at a cut though
// no /api/v1 row of kind answers names it as its successor, the /api/v1 row of kind answers that
// answers the same members at a cut: the element answers
// a cut as that row does. The thread of an ask is what GET /api/v1/asks/{id} answers at a cut
// (its replies, edits, answers and followers), the blocks of a document's newest version what GET
// /api/v1/artifacts/{id}/text?blocks=true answers, and each member the include of an issue's read
// adds what GET /api/v1/issues/{key} answers with the issue.
var cutMembersAnsweredBy = map[string]map[string]string{
	"GET /asks/{id}":      {"include=thread": "GET /api/v1/asks/{id}"},
	"GET /artifacts/{id}": {"include=blocks": "GET /api/v1/artifacts/{id}/text"},
	"GET /issues/{key}": {
		"include=blocks": "GET /api/v1/issues/{key}", "include=comment_count": "GET /api/v1/issues/{key}",
		"include=open_asks": "GET /api/v1/issues/{key}", "include=children": "GET /api/v1/issues/{key}",
		"include=progress": "GET /api/v1/issues/{key}", "include=design_gates": "GET /api/v1/issues/{key}",
		"include=reach": "GET /api/v1/issues/{key}", "include=referenced_by_count": "GET /api/v1/issues/{key}",
	},
}

// v2Cut is what the /api/v1 rows give one /api/v2 GET row at a cut (deriveV2Cuts): the /api/v1
// rows of kind answers that name it as their successor, which make it answer at a cut; the keys of
// the queries the /api/v1 rows name it with, its form keys; and, of the elements of those keys and
// of its bare form, each that answers a cut 400 AS_OF_NOT_SERVED, sorted.
type v2Cut struct {
	answers  []string
	formKeys []string
	refuses  []string
}

// cutNamer is one /api/v1 route file's successor as deriveV2Cuts reads it: the route file, whether
// it is of kind answers, and the query it names its successor with.
type cutNamer struct {
	name    string
	answers bool
	query   string
}

// deriveV2Cuts is what the /api/v1 route files declared give each /api/v2 GET row of rows, by
// "<method> <pattern>" with the row's own pattern, where a /api/v1 route file of kind answers names
// it as its Successor or as the route that answers for its deletion; a row none names is no key of
// the answer. Of such a row, an element
// of a form key answers at a cut where a /api/v1 row of kind answers names it, or answers its
// members (cutMembersAnsweredBy), and answers a cut 400 otherwise: one that only rows that hold no
// history name, and one that no row names. The bare form answers a cut 400 where the rows that
// name it all hold no history; a row no /api/v1 row names bare reads its handler's own form, as GET
// /api/v2/asks with no state reads the open asks (state=open, which rows of kind answers name). It
// also answers each fault of the declarations it reads: a successor's query that names what the
// row's query does not take, and a member that cutMembersAnsweredBy answers by a row that is not of
// kind answers or for a row or an element that is none.
func deriveV2Cuts(declared []routeDecl, rows []routeRow) (map[string]v2Cut, []string) {
	kinds := map[string]asOfKind{}
	namers := map[string][]cutNamer{}
	for _, declaration := range declared {
		name := declaration.Method + " " + declaration.Pattern
		kinds[name] = declaration.Read.AsOf
		next := declaration.Successor
		if declaration.TestHook || declaration.Method != http.MethodGet || next.Method != http.MethodGet {
			continue
		}
		namers[next.Method+" "+next.Pattern] = append(namers[next.Method+" "+next.Pattern],
			cutNamer{name: name, answers: declaration.Read.AsOf == asOfAnswers, query: next.Query})
	}
	cuts := map[string]v2Cut{}
	var faults []string
	elementsOf := map[string][]string{}
	for _, row := range rows {
		name := row.Method + " " + row.Pattern
		var cut v2Cut
		for _, namer := range namers[name] {
			if namer.answers {
				cut.answers = append(cut.answers, namer.name)
			}
		}
		if row.Method != http.MethodGet || len(cut.answers) == 0 {
			continue
		}
		schema, err := compileV2Query(row.Query)
		if err != nil {
			faults = append(faults, name+": its query does not compile: "+err.Error())
			continue
		}
		answered, named := map[string]bool{}, map[string]bool{}
		for _, namer := range namers[name] {
			keys, elements, err := successorElements(schema, namer.query)
			if err != nil {
				faults = append(faults, namer.name+" names "+name+" with ?"+namer.query+": "+err.Error())
				continue
			}
			for _, key := range keys {
				if !slices.Contains(cut.formKeys, key) {
					cut.formKeys = append(cut.formKeys, key)
				}
			}
			if len(elements) == 0 {
				elements = []string{""}
			}
			for _, element := range elements {
				named[element] = true
				answered[element] = answered[element] || namer.answers
			}
		}
		slices.Sort(cut.formKeys)
		for _, key := range cut.formKeys {
			field, _ := schema.field(key)
			for _, element := range fieldElements(field) {
				elementsOf[name] = append(elementsOf[name], element)
				members, byMembers := cutMembersAnsweredBy[name][element]
				if byMembers && kinds[members] != asOfAnswers {
					faults = append(faults, row.Method+" "+versionPrefix(apiV2)+row.Pattern+": "+element+" answers at a cut as "+members+
						" answers its members (cutMembersAnsweredBy), and "+members+" is not of kind asOfAnswers")
				}
				if !answered[element] && !(byMembers && kinds[members] == asOfAnswers) {
					cut.refuses = append(cut.refuses, element)
				}
			}
		}
		if len(cut.formKeys) > 0 && named[""] && !answered[""] {
			cut.refuses = append(cut.refuses, "no "+strings.Join(cut.formKeys, ", "))
		}
		slices.Sort(cut.refuses)
		cuts[name] = cut
	}
	for _, name := range slices.Sorted(maps.Keys(cutMembersAnsweredBy)) {
		for _, element := range slices.Sorted(maps.Keys(cutMembersAnsweredBy[name])) {
			if !slices.Contains(elementsOf[name], element) {
				method, pattern, _ := strings.Cut(name, " ")
				faults = append(faults, method+" "+versionPrefix(apiV2)+pattern+": cutMembersAnsweredBy answers "+element+
					" at a cut, which is no element of a form key of the row, or the row does not answer at a cut")
			}
		}
	}
	return cuts, faults
}

// successorElements are the keys of query, the query a /api/v1 route file names its successor
// with, and the elements it names (cutElement), read against schema, the successor's query: each
// value of a key that takes an enum, none of a filter or the placeholder of one that names a value,
// and the key itself for every other key. A `{name}` value is filled from the /api/v1 request, so
// it names any value.
func successorElements(schema v2QuerySchema, query string) ([]string, []string, error) {
	if query == "" {
		return nil, nil, nil
	}
	var keys, elements []string
	for pair := range strings.SplitSeq(query, "&") {
		key, value, _ := strings.Cut(pair, "=")
		field, declared := schema.field(key)
		if !declared {
			return nil, nil, fmt.Errorf("its query does not declare %s", key)
		}
		keys = append(keys, key)
		switch {
		case field.kind == queryFilterValue && value == queryNone:
			elements = append(elements, key+"="+queryNone)
		case field.kind == queryFilterValue:
			elements = append(elements, key+"="+cutAnyValue)
		case field.takesEnumValues():
			for member := range strings.SplitSeq(value, ",") {
				if !slices.Contains(field.enum, member) {
					return nil, nil, fmt.Errorf("%s takes no value %q", key, member)
				}
				elements = append(elements, key+"="+member)
			}
		default:
			elements = append(elements, key)
		}
	}
	return keys, elements, nil
}

// fieldElements are the elements of one form key of a row's query, as successorElements writes
// them: each value of its enum, none and a value of a filter, and the key itself for every other.
func fieldElements(field queryField) []string {
	switch {
	case field.kind == queryFilterValue:
		return []string{field.key + "=" + queryNone, field.key + "=" + cutAnyValue}
	case field.takesEnumValues():
		elements := make([]string, len(field.enum))
		for index, value := range field.enum {
			elements[index] = field.key + "=" + value
		}
		return elements
	}
	return []string{field.key}
}

// applyAsOfPolicy holds each /api/v2 GET row of table to what the /api/v1 route files declared
// give it at a cut (deriveV2Cuts): a row that a /api/v1 row of kind answers names as its successor
// declares itself of kind answers (answersAtACut), and no other /api/v2 row does; and of the
// elements of its form keys and its bare form, an answering row refuses at a cut (Refuses) exactly
// those the derivation refuses. The elements of its other keys are the row's own to decide, since no
// /api/v1 row names its successor with them. It answers each fault, which names the /api/v2 row, and
// routes() refuses a table it names any of: so a row set back to asOfNoHistory, or a refusal of an
// element a /api/v1 row answers, fails the table rather than mount it.
func applyAsOfPolicy(table []apiRoute, declared []routeDecl) []string {
	var rows []routeRow
	for _, route := range table {
		if route.Version != apiV2 || !route.columns || route.Method != http.MethodGet {
			continue
		}
		row := route.routeRow
		row.Pattern = strings.TrimPrefix(route.Pattern, versionPrefix(apiV2))
		rows = append(rows, row)
	}
	cuts, faults := deriveV2Cuts(declared, rows)
	for _, row := range rows {
		mounted := row.Method + " " + versionPrefix(apiV2) + row.Pattern
		cut, answers := cuts[row.Method+" "+row.Pattern]
		switch {
		case answers && row.Read.AsOf != asOfAnswers:
			faults = append(faults, mounted+": "+strings.Join(cut.answers, ", ")+", of kind asOfAnswers, name it as the route that answers them, "+
				"so it answers at a cut, and its row declares another kind (answersAtACut)")
			continue
		case !answers && row.Read.AsOf == asOfAnswers:
			faults = append(faults, mounted+": its row declares asOfAnswers, and no /api/v1 row of kind asOfAnswers names it as the route that answers it")
			continue
		case !answers:
			continue
		}
		var refused []string
		for _, element := range row.Read.Refuses {
			key, form := cutElementKey(element)
			if form == cutFormBare || (form != cutFormRepeated && slices.Contains(cut.formKeys, key)) {
				refused = append(refused, element)
			}
		}
		slices.Sort(refused)
		for _, element := range cut.refuses {
			if !slices.Contains(refused, element) {
				faults = append(faults, mounted+": at a cut "+element+" answers 400 "+contracts.DispatchAsOfNotServed+
					", since no /api/v1 row of kind asOfAnswers names it, and its row does not refuse it (Refuses)")
			}
		}
		for _, element := range refused {
			if !slices.Contains(cut.refuses, element) {
				faults = append(faults, mounted+": its row refuses "+element+" at a cut (Refuses), and a /api/v1 row of kind asOfAnswers names it, "+
					"or answers its members (cutMembersAnsweredBy), or it is no element of the keys the /api/v1 rows name the row with")
			}
		}
	}
	slices.Sort(faults)
	return faults
}
