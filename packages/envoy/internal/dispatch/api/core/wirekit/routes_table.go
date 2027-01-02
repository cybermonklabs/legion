package wirekit

import (
	"cmp"
	"fmt"

	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

func Resolves(route routing.IDRoute) bool { return route.Kind != "" || route.Blocks }

var (
	V2PersonScope  = routing.Scopes{model.ScopePerson}
	V2SettlesScope = routing.Scopes{model.ScopePerson, model.ScopeApprove}
	SettingsScope  = routing.Scopes{model.ScopeSettings}
)

var RouteDescriptionNumbers = message.NewPrinter(language.English)

func WholeDurationUnits(d, unit time.Duration) int {
	if d%unit != 0 {
		panic(fmt.Sprintf("route description: %s is not a whole number of %s units", d, unit))
	}
	return int(d / unit)
}

func CountInWords(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return CountWord(n) + " " + unit
}

func CountWord(n int) string {
	words := [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return strconv.Itoa(n)
}

type RouteIndexEntry struct {
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Auth        string   `json:"auth"`
	Scopes      []string `json:"scopes,omitempty"`
	Description string   `json:"description"`
}

const SearchVectorArmsLead = "In a meaning search of the present, a comment or a document must share a word with the query, its meaning can change its rank, and neither kind marks the answer, whether the server runs the meaning vector arms (DISPATCH_MEANING_VECTOR_ARMS) or not. Only a request with the header Dispatch-Meaning-Vector-Arms: all also finds comments and documents by meaning, a comment or a document that shares no word with the query among them, in each searched project, and names the block of the nearest window (block_id): it reads a small project's windows exactly, and a large project's through its meaning vector graph once that graph is read into the database's shared buffers. Where a large project's graph is not ready yet (after a server or database restart, or a rebuild of the graph), it finds that project's comments and documents by their words alone and marks the answer degraded: meaning_partial."

const RelatedVectorArmsLead = "The related-item check finds comments and documents by their words alone."

func SearchUnindexedSlotDescription(kind string) string {
	return "A search of the present whose " + kind + " names only comments, documents or both takes a meaning slot only if one is free, and with none answers by keywords alone, unmarked unless a search index is still being built; with the header Dispatch-Meaning-Vector-Arms: all it waits for a slot as any other search does."
}

const BlockRangeAnchorDescription = "A comment may set anchor.block_range to a block ID, an exact range within that block, and the quote at that range. If the live document no longer holds that quote at that range in that block, the server refuses the comment with 409 ANCHOR_ORPHANED. "

const CommentPartiesDescription = "A comment delivers dispatch://agent/<session id> and dispatch://role/<token> references in parsed prose or table cells outside blockquotes, code, and footnote definitions to the named sessions and roles. References in blockquotes are citations. " +
	"Delivery is btw, aside or steer (the default). An inline [@Name](dispatch://person/<login>) link in the same eligible text or an explicit person:<login> target adds the thread to the named person's Inbox if they can read its project and did not write the comment. " +
	"A person citation without @ does not notify anyone. The response's people field lists the people reached. People do not count toward the limit of 10 session and role targets. A malformed target or an explicit person target whose login has never signed in is refused with 400 MENTION_INPUT."

func ReplyQuoteDescription(field, code string) string {
	return fmt.Sprintf("Beside %[1]s, quote and occurrence name the words of that block the reply quotes: quote is a run of characters of the block's plain text, its text runs joined with no markdown marks and no heading marker, and occurrence is which match of quote in that one block it is, counted from 0 with overlapping matches counted (0 where none is sent and the block holds quote once); the reply stores both. An occurrence without quote, a quote without %[1]s, an empty quote and an occurrence below 0 are each 400 %[2]s, naming the field. A quote the block's text does not hold, or an occurrence past its last match, is 404 TARGET_NOT_FOUND, and a quote it holds more than once with no occurrence is 409 TARGET_AMBIGUOUS.",
		field, code)
}

func CommentQuoteDescription() string {
	return ReplyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A quote of a block of a generated status comment that names an issue the writer may not see is 400 INVALID_COMMENT."
}

func BlockIndexOwedDescription(what, naming string) string {
	return fmt.Sprintf("%s of a document whose block index is owed - its newest version is not indexed - is 409 BLOCK_INDEX_OWED with Retry-After: %d, naming %s",
		what, BlockIndexOwedRetryAfter, naming)
}

const BlockIndexOwedResolved = "the document and that version, but for a decision or a reading whose node the store holds, not gone, and the caller may see, which answers that node: a write that leaves its blocks to be indexed later states one for each decision and reading its version holds. A block the caller may not see, of a document the caller may see, is that 409, as a block the document does not hold is, and once the document is indexed both answer as a block nobody holds"

func ThreadPageDescription(entries, filters string) string {
	return fmt.Sprintf("?order=activity answers one page of the issue's threads in place of the list, {threads, before, remaining}: the thread with the newest last activity first, and of two with the same last activity the one with the larger id first. %[3]s A row's last_activity_at is the newest time an entry of the thread was written, cut to whole microseconds and written in UTC with six fractional digits; a deleted entry counts and an edit does not. ?limit= is how many threads a page holds at most, an integer from 1 to %[1]d, and %[2]d without it. before is the position of the page's last thread, <last_activity_at>,<id>, and null when no thread follows; ?before= with that value answers the threads that follow the position, in the same order, and a thread written in during a walk moves above it. remaining is the exact number of threads that follow the page under the same filters, counted in the same read, and is 0 only when before is null. ?author= keeps the threads that hold an entry that actor wrote: a person's login, matched with no regard to case, or a session id, matched exactly; remaining counts under it. %[4]s Without ?order= the route answers its list. Each refusal is 400 INVALID_QUERY, names the parameter and the values it takes, and answers no thread: ?limit=, ?before=, ?author= or ?person= without ?order=activity, an order other than activity, a limit that is not an integer from 1 to %[1]d, a before that is not a position this API wrote, an empty author, a person value the route does not take, and any of order, limit, before, author and person given twice.",
		contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit, entries, filters)
}

func PatternThenMethod(leftPattern, leftMethod, rightPattern, rightMethod string) int {
	return cmp.Or(strings.Compare(leftPattern, rightPattern), strings.Compare(leftMethod, rightMethod))
}

var PointerIndexOwedDescription = fmt.Sprintf("Dispatch can index the blocks of a new document version later than it "+
	"writes that version. If a write adds a pointer, such as serves, to a block that this index does not hold yet, or "+
	"holds with an older type that the pointer cannot name, the route returns 409 BLOCK_INDEX_OWED. A pointer that no "+
	"later index can make valid is 400 instead. The 409 names the document, its version and the block, and it has Retry-After: %d. "+
	"The route writes nothing. After that time, send the write again as a new request.", BlockIndexOwedRetryAfter)
