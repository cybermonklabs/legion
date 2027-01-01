package asks

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks", Versions: routing.OnlyV2,
		Description: "List asks: those on an issue (issue=<key>), those about a document (artifact=<id>), or those of every project " +
			"that the caller reads. A request that names an issue, a document, ids or a source gets the asks of every state, and any " +
			"other the open ones: open themselves and on an open issue or a project document. state=open, answered, resolved or all says otherwise. " +
			"Of a project's document the list holds the asks that stand on it. Of an issue's document it holds those of its blocks, those " +
			"anchored in it and the sources of the asks copied into it, and include=issue_open adds the issue's other open asks, each once. " +
			"participant=<login or session id>, with issue alone, keeps the asks in whose thread they wrote: the ask, a reply, its answer " +
			"or its resolution. " +
			"Without issue and artifact these filters hold together. project=<key>, repeatable, keeps those projects' asks. " +
			"agent=<session id> keeps those that the session asked. kind=question or kind=approval keeps the questions or the requests " +
			"for an approval, across projects alone: with issue or artifact it is 400 INVALID_QUERY, and at a past time 400 AS_OF_NOT_SERVED. ids=<id>,<id>... keeps those asks, and an id that no ask has keeps none; it goes with no source. " +
			"waiting_on=me (the person scope) or <email> keeps the asks waiting on that person, resolved as each ask is read: the person named " +
			"at creation or handed to later, then the issue's assignee, then the project's default assignee (an email nobody has " +
			"signed in with is 400 ASSIGNEE_NOT_ALLOWED), and waiting_on=none the asks no step names anybody for. " +
			"from and to (RFC3339) window created_at, from inclusive and to exclusive. source=<kind>:<id> (kind artifact, " +
			"ask, comment or message; id a whole uuid or a unique prefix of 8 characters or more) reads the question map of " +
			"the document that source's text belongs to: one row for each `:::ask{#id}` block the document's latest version " +
			"declares with the ask settlement made for it, question_block_id naming the block a #id in the source's text " +
			"names; the document's id is beside the page as document, a source on " +
			"no document is 404 NOT_FOUND and a prefix two sources carry 409 ID_AMBIGUOUS (any other source is 400 " +
			"INVALID_QUERY). " + conversationkit.AskRowText + " sort=created_at (the default, oldest first, then id) is a fixed order: nothing " +
			"changes its values, so its pages hold each ask once. Two orders move as the asks do. sort=priority goes by resolved_priority, " +
			"unset last, then as created_at; the asks on an issue or a document all have one priority, so there it is the order by age. " +
			"sort=last_activity_at, which needs issue or artifact, goes by the last activity in the thread (the ask, its newest reply, " +
			"its answer, its resolution), which each row then carries as last_activity_at. A - before the name reverses an order. " +
			core.IncludedPageLimitText(conversationkit.V2Asks, askroutes.AskListV2Query{}) + " limit=0 gives the counts alone. " +
			"{items, total, limit, offset, waiting_on_human, waiting_on_agent, as_of}: total counts the rows the filters keep (under source=, " +
			"one per question block, so an ask two blocks hold counts twice), and waiting_on_human and waiting_on_agent the open ones among " +
			"them by whose turn it is. With waiting_on=me, waiting_on_human leaves out the asks that the caller put off to a later time, which " +
			"total counts. as_of is the database time the read was made at, or the past time that it answers. Dispatch-As-Of gives " +
			"that time too, so as_of= with the time of the first page reads the other pages of a list that a past time serves as the list stood then. " +
			"The ETag leaves as_of out, so If-None-Match answers 304 while the rows and the counts stay as they are. " +
			"404 ISSUE_NOT_FOUND or ARTIFACT_NOT_FOUND; a file of an agent's conversation and an empty participant are 400 INVALID_INPUT.",
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		TimeFields:   []string{"created_at"},
		CrossProject: true,
		Query:        askroutes.AsksV2Query{},
		List:         conversationkit.V2Asks,
		Shape:        askListShape,
		Refusals:     append(acrossRefusals(), documentkit.IssueMissingRefusal, core.DocumentMissingRefusal, valueInvalidRefusal),
		By:           core.CaseChoice{Sent: []string{"issue", "artifact"}, None: "all"},
		Cases: core.Cases{
			"all":      {Entry: listedAsksEntry(s)},
			"issue":    {Entry: issueListedAsksEntry(s), Path: map[string]string{"key": "issue"}},
			"artifact": {Entry: documentListedAsksEntry(s), Path: map[string]string{"id": "artifact"}},
		},
	}
})

var askListShape = core.RouteShape{
	Status: http.StatusOK, Response: askroutes.AskListV2{},
}

const (
	orderAtACut  = " created_at, the oldest first, is the one order: every other sort is 400 " + contracts.DispatchAsOfNotServed
	threadAtCut  = "include=thread gives each thread as it stood at the cut. "
	acrossAtACut = "At a cut the list holds the asks that were open then, of one project (one project=) or of one agent " +
		"(agent=), each at its newest state event at or before the cut, with its newest reply then; " + threadAtCut +
		"total, waiting_on_human and waiting_on_agent count the asks open then, and as_of is the cut." + orderAtACut +
		", and so are waiting_on, kind, source, ids, from, to, a state other than open, " +
		"and a request that names neither a project nor an agent, both, or more than one project."
	issueAtACut = "At a cut the list holds the issue's asks that existed then, each at its newest state event at or before the cut, " +
		"with its newest reply then; state keeps those in the state then, and total counts them. " + threadAtCut +
		"An issue made after the cut is 404 ISSUE_NOT_FOUND." + orderAtACut + ", and so is participant."
	documentAtACut = "At a cut the list holds the project document's asks that existed then, " +
		"each at its newest state event at or before the cut, with its newest reply at the cut, and total counts them. " +
		threadAtCut + "An issue's document is 400 " + contracts.DispatchAsOfNotServed + " at a cut: issue= lists every ask of the issue, " +
		"each naming its document in block_artifact.id, else in anchor.artifact_id. So is include=mark." + orderAtACut + "."
)

var valueInvalidRefusal = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}

func acrossRefusals() []apicode.Refusal {
	return core.ListRefusals(
		core.ActingSessionMismatchRefusal, core.AssigneeNotSignedInRefusal, core.RefPrefixAmbiguousRefusal, core.DocumentDeletedRefusal,
		core.FormNotServedAtACutRefusal,
		apicode.Refusal{Condition: apicode.QuestionSourceWithoutDocument, Code: apicode.NotFound},
		apicode.Refusal{Condition: apicode.AskListSourceMalformed, Code: apicode.InvalidQuery},
	)
}

func listedAsksEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/listed-asks", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightOpenOnly,
		Read:  core.AnswersAtACut(core.ReadNoHistory, acrossAtACut),
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().ListV2(w, r, core.V2Query[askroutes.AskListV2Query](r))
		},
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}",
		TimeFields:   []string{"created_at"},
		CrossProject: true,
		Query:        askroutes.AskListV2Query{},
		List:         conversationkit.V2Asks,
		Shape:        askListShape,
		AbsentFields: askroutes.LeftOutV2("/items/*"),
		Authorities:  []routing.AuthorityRule{askWaitingOnMeAuthority, conversationkit.AskMarkAuthority},
		Refusals:     acrossRefusals(),
	}
}

func issueListedAsksEntry(s *core.Server) core.RouteRow {
	return placedAsksEntry(core.RouteRow{
		Pattern: "/issues/{key}/listed-asks",
		Read:    core.AnswersAtACut(core.ReadNoHistory, issueAtACut),
		Handler: func(w http.ResponseWriter, r *http.Request) {
			key := r.PathValue("key")
			if access.HidesIssue(r.Context(), key) {
				s.WriteHandlerError(w, r, core.IssueNotFoundV2(key))
				return
			}
			(&Server{Server: s}).AskRoutes().ListOnIssueV2(w, r, key, seen(r, routing.ProjectPathIssue, core.IssueNotFoundV2(key)), core.V2Query[askroutes.AsksOnIssueV2Query](r))
		},
		Query:        askroutes.AsksOnIssueV2Query{},
		AbsentFields: askroutes.LeftOutV2("/items/*"),
		Refusals:     core.ListRefusals(documentkit.IssueMissingRefusal, valueInvalidRefusal, core.ActingSessionMismatchRefusal, core.FormNotServedAtACutRefusal),
	})
}

func documentListedAsksEntry(s *core.Server) core.RouteRow {
	return placedAsksEntry(core.RouteRow{
		Pattern: "/artifacts/{id}/listed-asks",
		Read:    core.AnswersAtACut(core.ReadNoHistory, documentAtACut),
		Handler: func(w http.ResponseWriter, r *http.Request) {
			id, err := core.SeenArtifactID(r.Context(), r.PathValue("id"))
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			(&Server{Server: s}).AskRoutes().ListAboutDocumentV2(w, r, id, seen(r, routing.ProjectPathArtifact, core.ArtifactNotFound()), holdsAsks, core.V2Query[askroutes.AsksAboutDocumentV2Query](r))
		},
		Query:        askroutes.AsksAboutDocumentV2Query{},
		IDs:          documentkit.V2DocumentIDs(),
		AbsentFields: askroutes.UnmarkedLeftOutV2("/items/*"),
		Refusals: core.ListRefusals(core.DocumentMissingRefusal, valueInvalidRefusal, core.ActingSessionMismatchRefusal,
			core.FormNotServedAtACutRefusal),
	})
}

func placedAsksEntry(row core.RouteRow) core.RouteRow {
	row.Method, row.Caller, row.Sight = http.MethodGet, routing.Caller{Kind: routing.CallerSignedIn}, routing.SightPath
	row.Resource, row.Kind, row.Key = "asks", routing.KindCollection, "{id}"
	row.List, row.Shape = conversationkit.V2Asks, askListShape
	row.Authorities = []routing.AuthorityRule{conversationkit.AskMarkAuthority}
	return row
}

func seen(r *http.Request, of routing.ProjectPath, missing error) asking.Held {
	return func(b *pgx.Batch, seen func(model.Viewer)) error {
		return apiaccess.QueueSeen(r.Context(), b, of, r, missing, seen)
	}
}

func holdsAsks(placed asks.Placed) error {
	if placed.Session != nil {
		return apicode.Refuse(apicode.InvalidInput,
			"artifact belongs to agent %s's conversation, which holds files and images only: it has no comments, asks, events or subscribers, which belong to an issue's or a project's documents",
			*placed.Session)
	}
	return nil
}
