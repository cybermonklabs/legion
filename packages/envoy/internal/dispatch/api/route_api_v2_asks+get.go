package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read: core.AnswersAtACut(core.ReadNoHistory, "At a cut the list holds the asks that were open then, of one project (one project=) or of one session "+
			"(author_session=), each at its newest state event at or before the cut, with its newest reply then; include=thread gives each thread as it stood at the cut. "+
			"total, count, waiting_on_human and waiting_on_agent count the asks open then, and as_of is the cut. sort=created_at is the one order: "+
			"every other sort, the default among them, is 400 "+contracts.DispatchAsOfNotServed+", and so are waiting_on, source, from, to, a state other than open, "+
			"and a request that names neither a project nor a session, both, or more than one project."),
		Description: "The asks of every project, filtered; with no filter, every open ask of every project the caller reads, " +
			"whoever it waits on. state=open (the default; an open ask on an open issue or a project document), answered, " +
			"resolved or all. An open ask that state=open lists although its stored author cannot be read has the author " +
			"{kind: system, id: unknown}, and one whose stored anchor, answer or rewording cannot be read has none; Dispatch logs " +
			"each. " +
			"project=<key>, repeatable, keeps those projects' asks. waiting_on=me (the person scope) or " +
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
			"INVALID_QUERY). " + core.AskRowText + " sort=priority (the default: the issue's priority, unset last, then whose " +
			"turn it is, the person's before the agent's, then the latest activity, newest first) or created_at (oldest " +
			"first), each reversed after a -. " + core.IncludedPageLimitText(core.V2AskList, askroutes.AskListV2Query{}) + " {items, total, limit, offset, count, " +
			"waiting_on_human, waiting_on_agent, as_of}: count the rows the filters keep, as total does (under source=, " +
			"one per question block, so an ask two blocks hold counts twice), waiting_on_human and waiting_on_agent " +
			"count the rows among " +
			"them whose state is open by whose turn it is (under state=open, the open asks on open " +
			"issues and project documents; under another state, every ask of state open it keeps, one on a closed issue " +
			"among them), and as_of the database time the read was made at, or the past time that it answers. Dispatch-As-Of gives " +
			"that time too, so as_of= with the time of the first page reads the other pages of a list that a past time serves as the list stood then.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().ListV2(w, r, core.V2Query[askroutes.AskListV2Query](r))
		},
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		TimeFields:   []string{"created_at"},
		CrossProject: true,
		Query:        askroutes.AskListV2Query{},
		List:         core.V2AskList,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: askroutes.AskListV2{},
			NoETag: "At the present its as_of is the read's statement_timestamp() (asking.Asks.List).",
		},
		AbsentFields: askroutes.LeftOutV2("/items/*"),
		Authorities:  []core.AuthorityRuleForAPI{askWaitingOnMeAuthority, core.AskMarkAuthority},
		Refusals: core.ListRefusals(
			core.ActingSessionMismatchRefusal, core.AssigneeNotSignedInRefusal, core.RefPrefixAmbiguousRefusal, core.DocumentDeletedRefusal,
			core.FormNotServedAtACutRefusal,
			apicode.Refusal{Condition: apicode.QuestionSourceWithoutDocument, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.AskListSourceMalformed, Code: apicode.InvalidQuery},
		),
	}
})
