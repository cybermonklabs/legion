package documents

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ArtifactOperations binds the operations of the artifacts to handlers that run on the server that
// server answers.
func ArtifactOperations(server func() *core.Server) []routing.Binding {
	handle := artifactHandlers{server}
	return []routing.Binding{routing.Bind(artifacts.List, handle.list, routing.Hooks{})}
}

type artifactHandlers struct{ server func() *core.Server }

func (h artifactHandlers) list(ctx context.Context, in *artifacts.ListInput) (*artifacts.ListOutput, error) {
	s := &Server{Server: h.server()}
	filters := artifactFilters{
		include: in.Include, includeDeleted: in.IncludeDeleted.Value, slug: in.Slug.Value,
		issue:        routing.QueryFilter[string]{Set: in.Issue.Set, None: in.Issue.Value == routing.QueryNone},
		noIssueSpecs: in.IssueSpecs.Set && !in.IssueSpecs.Value,
	}
	if in.Reference.Set {
		filters.reference = &in.Reference.Value
	}
	questions := slices.Contains(in.Include, "questions")
	page, err := artifacts.Pages.Open(in.Address(), in.Limit, slices.DeleteFunc(slices.Clone(in.Include), func(member string) bool { return member == "questions" })...)
	if err != nil {
		return nil, err
	}
	filters.page.Limit = page.Limit
	filters.note(ctx)
	owner := in.Owner()
	if err := refuseUnfitFilter(owner.Key, in.Address().Query()); err != nil {
		return nil, err
	}
	if err := refuseOwnerAtCut(ctx, owner.Key, filters); err != nil {
		return nil, err
	}
	if questions && owner.Key != namedBySource {
		return nil, core.InputErrorf("include", apicode.InvalidInput, "include=questions does not go with %s: it goes with source", owner.Key)
	}
	if err := s.refuseOwnerAfterCut(ctx, owner); err != nil {
		return nil, err
	}
	if owner.Key == ownedByAgent && filters.slug == "" {
		if _, err := in.Callers().Person(); err != nil {
			return nil, err
		}
	}
	if owner.Key == namedBySource {
		return s.artifactsOfTexts(ctx, in, page.Page, filters, questions)
	}
	list, err := artifactsOf(ctx, owner, in.IDs, filters)
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	listed, err := s.listedArtifacts(ctx, request.Headers, list, artifactWindow{
		order: page.Order.Terms(), behind: page.Behind, fetch: page.Fetch(),
		cut: func(rows []model.Artifact) ([]model.Artifact, *string) {
			return keyset.Cut(page.Page, rows, placeOfArtifact)
		},
	}, in.Include)
	if err != nil {
		return nil, s.unreadArtifact(ctx, err)
	}
	return &artifacts.ListOutput{Body: artifacts.ListedArtifacts{List: dispatchwire.List[artifacts.ListedArtifact]{
		Items: listedArtifactsOf(listed.Items), Total: listed.Total, Next: listed.Next,
	}}}, nil
}

func listedArtifactsOf(rows []documentkit.ArtifactV2) []artifacts.ListedArtifact {
	items := make([]artifacts.ListedArtifact, len(rows))
	for index, row := range rows {
		items[index].ArtifactV2 = row
	}
	return items
}

func placeOfArtifact(artifact model.Artifact) keyset.Place {
	return artifacts.Place(artifact.CreatedAt, uuid.MustParse(artifact.ID))
}

const (
	ownedByIssue   = "issue"
	ownedByProject = "project"
	ownedByAgent   = "agent"
	namedByIDs     = "ids"
	namedBySource  = "source"
)

// refuseOwnerAfterCut refuses an issue or a project that was made after the request's past time.
func (s *Server) refuseOwnerAfterCut(ctx context.Context, owner routing.DecidedOwner) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	pool := s.StoreOf(ctx).Pool
	switch owner.Key {
	case ownedByIssue:
		if held, err := core.IssueHeld(ctx, pool, owner.ID); err != nil || held {
			return err
		}
		return core.IssueNotFoundV2(owner.ID)
	case ownedByProject:
		_, err := s.LoadProject(ctx, pool, owner.ID)
		return err
	}
	return nil
}

var filterOwners = []struct {
	key    string
	owners []string
}{
	{"issue", []string{ownedByIssue, ownedByProject}},
	{"issue_specs", []string{ownedByProject}},
	{"reference", []string{ownedByProject}},
	{"slug", []string{ownedByIssue, ownedByProject, ownedByAgent}},
	{"include", []string{ownedByIssue, ownedByProject, namedByIDs, namedBySource}},
	{"include_deleted", []string{ownedByIssue, ownedByProject, namedByIDs, namedBySource}},
}

func refuseUnfitFilter(owner string, sent url.Values) error {
	for _, filter := range filterOwners {
		if sent.Has(filter.key) && !slices.Contains(filter.owners, owner) {
			return core.InputErrorf(filter.key, apicode.InvalidInput, "%s does not go with %s: it goes with %s",
				filter.key, owner, strings.Join(filter.owners, ", "))
		}
	}
	return nil
}

func refuseOwnerAtCut(ctx context.Context, owner string, filters artifactFilters) error {
	if err := refuseListTextAtCut(ctx, filters.include); err != nil {
		return err
	}
	if err := refuseListReferenceAtCut(ctx, filters.reference); err != nil {
		return err
	}
	if err := apiform.RefuseFormAtCut(ctx, owner == namedBySource, "source",
		"the document of a text is answered at the present only, and ids= lists documents at a past time"); err != nil {
		return err
	}
	if err := apiform.RefuseFormAtCut(ctx, slices.Contains(filters.include, "questions"), "include=questions",
		"the questions of a text are answered at the present only"); err != nil {
		return err
	}
	if owner == ownedByAgent {
		return refuseListWithoutSlugAtCut(ctx, filters.slug)
	}
	return nil
}

func artifactsOf(ctx context.Context, owner routing.DecidedOwner, named []string, filters artifactFilters) (ArtifactList, error) {
	switch owner.Key {
	case ownedByIssue:
		return artifactsOfIssue(ctx, owner.ID, filters), nil
	case ownedByProject:
		return artifactsOfProject(owner.ID, filters), nil
	case ownedByAgent:
		return artifactsOfAgent(owner.ID, filters), nil
	}
	ids, err := namedArtifactIDs(named)
	if err != nil {
		return ArtifactList{}, err
	}
	return artifactsNamed(ids, filters), nil
}

func (s *Server) unreadArtifact(ctx context.Context, err error) error {
	outside, ok := errors.AsType[*core.OutsideSchemaDocument](err)
	if !ok {
		return err
	}
	body, err := s.outsideSchemaText(ctx, outside)
	if err != nil {
		return err
	}
	body.Code = apicode.DocSchema.Name()
	s.LogHandlerError((&http.Request{}).WithContext(ctx), slog.LevelWarn, "dispatch: API document outside Proof schema", outside.Cause)
	return routing.NewProblem(apicode.DocSchema.Status(), body.Code, body.Error, body, nil)
}
