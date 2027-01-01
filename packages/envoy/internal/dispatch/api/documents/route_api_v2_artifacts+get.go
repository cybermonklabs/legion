package documents

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type artifactsV2Query struct {
	core.AsOfQuery      `dispatch:"private"`
	artifactListInclude `dispatch:"private"`
	artifactListPage    `dispatch:"private"`
	Issue               string   `query:"issue"`
	Project             string   `query:"project"`
	Agent               string   `query:"agent"`
	IDs                 []string `query:"ids,comma"`
	IssueSpecs          bool     `query:"issue_specs" default:"true"`
	Slug                string   `query:"slug"`
	Reference           *string  `query:"reference"`
	IncludeDeleted      bool     `query:"include_deleted"`
}

var artifactListBounds = core.ListBoundsForAPI{Default: core.DefaultListLimit, Max: core.MaxListLimitForAPI, Counts: true}

var artifactListOwners = []string{"issue", "project", "agent", "ids"}

func pickArtifactList(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
	if sent.Text("issue") == core.QueryNone {
		if !sent.Has("project") || sent.Has("agent") || sent.Has("ids") {
			return "", sent.Refuse("issue", "issue=none goes with project alone: it keeps the artifacts of the project that no issue holds")
		}
		return "project", nil
	}
	named := slices.DeleteFunc(slices.Clone(artifactListOwners), func(owner string) bool { return !sent.Has(owner) })
	switch len(named) {
	case 0:
		return "", core.RefuseNoCase(sent, artifactListOwners)
	case 1:
		return named[0], nil
	}
	return "", sent.Refuse(named[1], "a request names one of %s, and this one names %s", strings.Join(artifactListOwners, ", "), strings.Join(named, " and "))
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	least, fallback, most := artifactListBounds.Limits()
	documents := &Server{Server: s}
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts", Versions: core.OnlyV2ForAPI,
		Description: "List documents, files and images, one page of them, of exactly one of issue=<key>, project=<key>, agent=<session id> and ids=<id>,<id>. " +
			"issue= lists those of an issue, its spec among them. project= lists those of a project and of its issues, the issues' specs " +
			"among them: issue_specs=false leaves those specs out, and issue=none beside project= keeps the artifacts that no issue holds. " +
			"agent= lists the files and images of an agent's conversation, and at a past time reads one of them, which slug= names. " +
			fmt.Sprintf("ids= lists the artifacts that it names, at most %d: an id that names none, or one that the caller may not see, is left out of items "+
				"and of total, and a retired document is listed. ", namedArtifactsMax) +
			ArtifactRowText + " " + artifactSlugText + " slug= goes with issue=, project= and agent=, where a conversation holds no document and so no file name is matched. " +
			"reference=<text>, with project= alone, keeps standing artifacts of any kind whose id, slug or file name equals the text. " +
			ArtifactIncludeText + " A document whose text cannot be read fails the whole read, and is never listed without its markdown. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and " +
			"deleted_by and neither text nor blocks, whatever include= asks. agent= takes neither include= nor include_deleted=. " +
			fmt.Sprintf("Answers {items, total, next}: items holds limit artifacts, %d to %d (default %d), or %s, and total counts the whole list; limit=0 answers that count alone. "+
				"sort=created_at, the default, lists the oldest first and sort=-created_at the newest: an artifact that the query matches, and that the caller may see, from the first page to the last comes exactly once. "+
				"next is the address of the next page, to be sent as it stands, and null on the last page. Its page_token takes another limit, and with another owner, filter, include or sort it is 400 PAGE_TOKEN_FILTERS. ",
				least, most, fallback, core.IncludedPageText(artifactListBounds, []string{"text", "blocks"})) +
			"404 ISSUE_NOT_FOUND for an issue and 404 PROJECT_NOT_FOUND for a project that does not exist or that the caller may not see. A session that Dispatch holds no file of, or whose conversation the " +
			"caller may not read, answers the empty list, and the list of a conversation without slug= needs the person scope.",
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       artifactsV2Query{},
		List:        artifactListBounds,
		Orders:      artifactListOrders,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: ArtifactsV2{}},
		RefusalForm: core.RefusalProblem,
		By:          core.CaseChoice{Fields: artifactListOwners, Names: artifactListOwners, Pick: pickArtifactList},
		Cases: core.Cases{
			"issue":   {Entry: documents.issueListRow(), Path: map[string]string{"key": "issue"}},
			"project": {Entry: documents.projectListRow(), Path: map[string]string{"key": "project"}},
			"agent":   {Entry: documents.agentListRow(), Path: map[string]string{"session_id": "agent"}},
			"ids":     {Entry: documents.namedListRow()},
		},
	}
})

func artifactListRow(pattern string) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: pattern, Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		List:        artifactListBounds,
		Orders:      artifactListOrders,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: ArtifactsV2{}},
		RefusalForm: core.RefusalProblem,
	}
}

var artifactPageRefusals = []apicode.Refusal{
	{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
	{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
}

func artifactListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return documentAtACutRefusals(slices.Concat(more, artifactPageRefusals, []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.FormNotServedAtACutRefusal})...)
}

func listedArtifactAbsentFields() []asof.AbsentField {
	return slices.Concat(asof.DocumentFields("/items/*"), asof.BlockFields("/items/*/blocks/*"))
}

func (s *Server) issueListRow() core.RouteRow {
	row := artifactListRow("/issues/{key}/listed-artifacts")
	row.Description = "List an issue's documents, files and images, its spec among them, oldest first."
	row.Handler, row.Query = s.listArtifactsOfIssue, issueListedArtifactsQuery{}
	row.Sight, row.DocumentOwner = core.SightPathForAPI, core.DocumentOwnerIssueForAPI
	row.Read = core.AnswersAtACut(ArtifactIncludeRead, "At a cut the route lists the documents, files and images that the issue held then, and slug= those at that slug or of that file name then. "+
		documentListAtACut+" An issue made after the cut is 404 ISSUE_NOT_FOUND.")
	row.Judge, row.VariesOnAsks = &core.JudgeAdmission{Queries: []url.Values{{"include": {"text"}, "slug": {"spec"}}}}, true
	row.AbsentFields, row.Refusals = listedArtifactAbsentFields(), artifactListRefusals(documentkit.IssueMissingRefusal)
	return row
}

func (s *Server) projectListRow() core.RouteRow {
	row := artifactListRow("/projects/{key}/listed-artifacts")
	row.Description = "List a project's documents, files and images, its own and its issues', oldest first."
	row.Handler, row.Query = s.listArtifactsOfProject, projectListedArtifactsQuery{}
	row.Sight, row.DocumentOwner = core.SightPathForAPI, core.DocumentOwnerProjectForAPI
	row.Read = core.AnswersAtACut(ArtifactIncludeRead, "At a cut the route lists the documents, files and images that the project held then, its own and its issues', "+
		"issue_specs=false all but the issues' specs, issue=none its own, and slug= those at that slug or of that file name then. "+documentListAtACut+
		" reference= is 400 AS_OF_NOT_SERVED too. A project made after the cut is 404 PROJECT_NOT_FOUND.")
	row.VariesOnAsks = true
	row.AbsentFields, row.Refusals = listedArtifactAbsentFields(), artifactListRefusals(core.ProjectMissingRefusal)
	return row
}

func (s *Server) agentListRow() core.RouteRow {
	row := artifactListRow("/agents/{session_id}/listed-artifacts")
	row.Description = "List the files and images of an agent's conversation, oldest first."
	row.Handler, row.Query = s.listArtifactsOfAgent, agentListedArtifactsQuery{}
	row.Sight = core.SightOpenOnlyForAPI
	row.Read = core.AnswersAtACut(core.ReadNoHistory, "At a cut slug=<slug> reads the conversation's file or image as it stood then: its name, "+
		"and its versions made by then, which latest_version and version_count count. One made after the cut is not listed, "+
		"nor is one removed since, whose removal deleted its row. At a cut a list with no slug is 400 "+contracts.DispatchAsOfNotServed+".")
	row.AbsentFields = []asof.AbsentField{}
	row.Authorities = []core.AuthorityRuleForAPI{agentArtifactListAuthority}
	row.Refusals = slices.Concat(artifactPageRefusals, []apicode.Refusal{
		core.UndeclaredKeyRefusal, core.LimitRefusal, core.SessionIDMalformedRefusal, core.ActingSessionMismatchRefusal,
		core.FormNotServedAtACutRefusal,
		{Condition: apicode.AgentArtifactListWithoutPersonScope, Code: apicode.OAuthScopeRequired},
	})
	return row
}

func (s *Server) namedListRow() core.RouteRow {
	row := artifactListRow("/listed-artifacts")
	row.Description = "List the documents, files and images that ids names, oldest first."
	row.Handler, row.Query = s.listArtifactsNamed, namedArtifactsQuery{}
	row.Sight = core.SightFilteredForAPI
	row.Read = core.AnswersAtACut(ArtifactIncludeRead, "At a cut the route lists those of the named documents, files and images that stood then. "+documentListAtACut)
	row.VariesOnAsks = true
	row.AbsentFields, row.Refusals = listedArtifactAbsentFields(), artifactListRefusals(core.ValuePastBoundRefusal,
		apicode.Refusal{Condition: apicode.NamedArtifactEmpty, Code: apicode.InvalidQuery})
	return row
}
