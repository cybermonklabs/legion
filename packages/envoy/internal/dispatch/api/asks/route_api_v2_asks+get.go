package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "The asks of every project, filtered; with no filter, every open ask of every project the caller reads, " +
			"whoever it waits on. state=open (the default; an open ask on an open issue or a project document), answered, " +
			"resolved or all. An open ask that state=open lists although its stored author cannot be read has the author " +
			"{kind: system, id: unknown}, and one whose stored anchor, answer or rewording cannot be read has none; Dispatch logs " +
			"each. project=<key>, repeatable, keeps those projects' asks. waiting_on=me (the person scope) or " +
			"<email> keeps the asks waiting on that person, resolved as each ask is read: the person named " +
			"at creation or handed to later, then the issue's assignee, then the project's default assignee (an email nobody has " +
			"signed in with is 400 ASSIGNEE_NOT_ALLOWED), and waiting_on=none the asks no step names anybody for. " +
			"author_session=<session> keeps one session's own asks. " +
			"from and to (RFC3339) window created_at, from inclusive and to exclusive. source=<kind>:<id> (kind artifact, " +
			"ask, comment or message; id a whole uuid or a unique prefix of 8 characters or more) reads the question map of " +
			"the document that source's text belongs to: one row for each `:::ask{#id}` block the document's latest version " +
			"declares with the ask settlement made for it, question_block_id naming the block a #id in the source's text " +
			"names, of every state where no state is given; the document's id is beside the page as document, a source on " +
			"no document is 404 NOT_FOUND and a prefix two sources carry 409 ID_AMBIGUOUS (any other source is 400 " +
			"INVALID_QUERY). " + conversationkit.AskRowText + " sort=priority (the default: the issue's priority, unset last, then whose " +
			"turn it is, the person's before the agent's, then the latest activity, newest first) or created_at (oldest " +
			"first), each reversed after a -. " + core.IncludedPageLimitText(conversationkit.V2AskList, askroutes.AskListV2Query{}) + " {items, total, limit, offset, count, " +
			"waiting_on_human, waiting_on_agent, as_of}: count the rows the filters keep, as total does (under source=, " +
			"one per question block, so an ask two blocks hold counts twice), waiting_on_human and waiting_on_agent " +
			"count the rows among " +
			"them whose state is open by whose turn it is (under state=open, the open asks on open " +
			"issues and project documents; under another state, every ask of state open it keeps, one on a closed issue " +
			"among them), and as_of the database time the read was made at.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().ListV2(w, r, core.V2Query[askroutes.AskListV2Query](r))
		},
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		TimeFields:   []string{"created_at"},
		CrossProject: true,
		Query:        askroutes.AskListV2Query{},
		List:         conversationkit.V2AskList,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: askroutes.AskListV2{},
			NoETag: "Its as_of is the read's statement_timestamp() (asking.Asks.List).",
		},
		Authorities: []routing.AuthorityRule{askWaitingOnMeAuthority, conversationkit.AskMarkAuthority},
		Refusals: core.ListRefusals(
			core.ActingSessionMismatchRefusal, core.AssigneeNotSignedInRefusal, core.RefPrefixAmbiguousRefusal, core.DocumentDeletedRefusal,
			apicode.Refusal{Condition: apicode.QuestionSourceWithoutDocument, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.AskListSourceMalformed, Code: apicode.InvalidQuery},
		),
	}
})
