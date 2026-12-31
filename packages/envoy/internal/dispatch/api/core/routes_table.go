package core

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

type WriteScope string

const (
	ScopeProject    WriteScope = "project"
	ScopeSession    WriteScope = "session"
	ScopeDeployment WriteScope = "deployment"
	// withinProjectScope passes the row through by this class rather than by a name it compares.
	ScopeProjectInBody WriteScope = "project-in-body"
	// answer belongs to, so the project check passes it through (withinProjectScope) and this
	ScopeNoWrite WriteScope = "no-write"
)

type IDRoute struct {
	Kind            string
	OrDefinition    bool
	WithinIssue     bool
	Blocks          bool
	NotFound        apicode.Code
	NotFoundMessage string
	NoNotFound      bool
	BlockNotFound   apicode.Code
	Reason          string
	Opaque          bool
}

func Resolves(route IDRoute) bool { return route.Kind != "" || route.Blocks }

type Scopes []string

var (
	V2PersonScope  = RouteScopeSet{model.ScopePerson}
	V2SettlesScope = RouteScopeSet{model.ScopePerson, model.ScopeApprove}
	SettingsScope  = RouteScopeSet{model.ScopeSettings}
)

// ScopeRule is the rule that admits a credential lacking the scopes of a route's caller kind: none
// (NoScopeRule), where the scopes alone decide, or the rule of a project's registered Legion
// controller (ControllerRule, controller_rule.go).
type ScopeRule uint8

const (
	NoScopeRule ScopeRule = iota
	ControllerRule
)

func (rule ScopeRule) String() string {
	if rule == ControllerRule {
		return "controller"
	}
	return ""
}

type RouteDecl struct {
	Method      string
	Pattern     string
	Sight       SightClassForAPI
	OwnerRules  []store.OwnerRule
	Description string
	Describe    func(*Server) string
	Handler     func(*Server, http.ResponseWriter, *http.Request)

	VariesOnAsks bool

	Caller CallerRule

	Successor Successor

	TestHook TestHookMark

	WriteClass writeScope

	WritesContent bool

	ID *IdRoute

	HidesRow func(id string) error

	ResolvesQueryIDPrefix bool

	Read ReadEntry

	ResultsScope bool
	Judge        *JudgeAdmission

	DeploysScope bool

	ProjectOf        ProjectPathForAPI
	TargetsPathIssue bool
	SendsOnLaterPost bool

	CreatesCredential bool

	ApproveOnly         bool
	ApproveApprovalAsks bool

	Delegation     DelegationWriteForAPI
	DelegationRead bool

	Shape RouteShape

	HandlerKey HandlerKey

	BodyLimit         RouteBodyLimit
	Replay            func(*Server) KeyedReplay
	Resumes           bool
	RefuseKey         func(s *Server, w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage)
	Reread            keyedReread
	AnswerHoldsSecret bool

	AuthorizeStoredSuccess func(*Server, http.ResponseWriter, *http.Request, []byte) bool

	StatusChangeForm   bool
	RefusesClosedOwner bool
	AbsentFields       []asof.AbsentField
	Freshness          Freshness
	Deadline           Deadline
	GoingExempt        string
}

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

var declaredRoutesByName = sync.OnceValue(func() map[string]*RouteDecl {
	return indexRouteDeclarations(PackageRegistries().declarations())
})

func indexRouteDeclarations(routes []RouteDecl) map[string]*RouteDecl {
	index := make(map[string]*RouteDecl, len(routes))
	for i := range routes {
		route := &routes[i]
		name := route.Method + " " + route.Pattern
		if _, exists := index[name]; !exists {
			index[name] = route
		}
	}
	return index
}

func declaredRoute(name string) (RouteDecl, bool) {
	if route := declaredRoutesByName()[name]; route != nil {
		return *route, true
	}
	return RouteDecl{}, false
}

type RouteIndexEntry struct {
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Auth        string   `json:"auth"`
	Scopes      []string `json:"scopes,omitempty"`
	Description string   `json:"description"`
}

func SearchOwnWindowBudgetDescription(lead string) string {
	return lead + fmt.Sprintf(" Where it finds them by their words, it takes the comments and documents its keyword arms keep in keyword order, each kind apart, and ranks each whose windows the reader may see, with every earlier one's of its kind, fit within its kind's budget - %d document windows, %d comment windows - with the cosine of its own nearest window the reader may see, and its hit names that window's block (block_id); the first of a kind that does not fit, and every later one of the same kind, ranks on its words alone and names none, whatever the offset and limit are, so a document that does not fit stops no comment's term. A window over a block the reader may not see counts for nothing.",
		searchOwnWindowDocumentWindows, searchOwnWindowCommentWindows)
}

const SearchVectorArmsLead = "Where the server runs the meaning vector arms (DISPATCH_MEANING_VECTOR_ARMS on), a meaning search of the present finds comments and documents by meaning, a comment or a document that shares no word with the query among them, in each searched project, and names the block of the nearest window (block_id): it reads a small project's windows exactly, and a large project's through its meaning vector graph once that graph is read into the database's shared buffers. Where a large project's graph is not ready yet (after a server or database restart, or a rebuild of the graph), it finds that project's comments and documents by their words alone and marks the answer degraded: meaning_partial. With the arms off, a comment or a document must share a word with the query, its meaning can change its rank, and nothing is marked."

const RelatedVectorArmsLead = "The related-item check finds comments and documents by their words alone."

func SearchUnindexedSlotDescription(kind string) string {
	return "A search of the present whose " + kind + " names only comments, documents or both waits for a meaning slot as any other search does where the server runs the meaning vector arms (DISPATCH_MEANING_VECTOR_ARMS on); with them off it takes a meaning slot only if one is free, and with none answers by keywords alone, unmarked unless a search index is still being built."
}

const CommentPartiesDescription = "A comment delivers dispatch://agent/<session id> and dispatch://role/<token> references outside code to the named sessions and roles. Delivery is btw, aside or steer (the default). An inline [@Name](dispatch://person/<login>) link outside code or a person:<login> target adds the thread to the named person's Inbox if they can read its project and did not write the comment. A person citation without @ does not notify anyone. The response's people field lists the people reached. People do not count toward the limit of 10 session and role targets. A malformed target or an explicit person target whose login has never signed in is refused with 400 MENTION_INPUT."

const UnsettledText = "unsettled is true when the markdown answered equals no stored version's markdown: the " +
	"document holds edits no version holds yet, or its newest version was rendered by an older build; version is " +
	"then the newest version, not the version of this text"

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

type RegisteredDecl struct {
	Decl RouteDecl `json:"-" dispatch:"private"`
	Ref  RouteRef  `json:"-" dispatch:"private"`
}

type RegisteredRow struct {
	Row RouteRow `json:"-" dispatch:"private"`
	Ref RouteRef `json:"-" dispatch:"private"`
}

func (pair RouteRegistries) SortedDeclarations() []RegisteredDecl {
	var declared []RegisteredDecl
	for _, registry := range []*routeRegistry{pair.Api, pair.V1Legacy} {
		for index, decl := range registry.declarations() {
			declared = append(declared, RegisteredDecl{Decl: decl, Ref: RouteRef{Module: registry.Module, Index: index}})
		}
	}
	slices.SortFunc(declared, func(left, right RegisteredDecl) int { return byPatternThenMethod(left.Decl, right.Decl) })
	return declared
}

func patternThenMethod(leftPattern, leftMethod, rightPattern, rightMethod string) int {
	return cmp.Or(strings.Compare(leftPattern, rightPattern), strings.Compare(leftMethod, rightMethod))
}

func byPatternThenMethod(left, right RouteDecl) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

func ByRowPatternThenMethod(left, right RouteRow) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

var PointerIndexOwedDescription = fmt.Sprintf("Dispatch can index the blocks of a new document version later than it "+
	"writes that version. If a write adds a pointer, such as serves, to a block that this index does not hold yet, or "+
	"holds with an older type that the pointer cannot name, the route returns 409 BLOCK_INDEX_OWED. A pointer that no "+
	"later index can make valid is 400 instead. The 409 names the document, its version and the block, and it has Retry-After: %d. "+
	"The route writes nothing. After that time, send the write again as a new request.", BlockIndexOwedRetryAfter)

func (s *Server) bound(handler func(*Server, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { handler(s, w, r) }
}
