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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	resource "github.com/sjawhar/envoy/internal/dispatch/platform/pagedstand"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ArtifactOperations binds the operations of the artifacts to handlers that run on the server that
// server answers.
func ArtifactOperations(server func() *core.Server) []routing.Binding {
	handle := artifactHandlers{server}
	return []routing.Binding{routing.BindPlain(artifacts.List, handle.list, routing.Hooks{})}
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
	page, err := artifacts.Pages.Open(in.TokenPage, in.Include...)
	if err != nil {
		return nil, err
	}
	filters.page.Limit = page.Limit
	filters.note(ctx)
	owner, err := s.ownerOf(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := refuseUnfitFilter(owner.key, in.Address().Query()); err != nil {
		return nil, err
	}
	if err := refuseOwnerAtCut(ctx, owner.key, filters); err != nil {
		return nil, err
	}
	if owner.key == ownedByAgent && filters.slug == "" {
		if _, err := in.Callers().Person(); err != nil {
			return nil, err
		}
	}
	list, err := artifactsOf(owner, in.IDs, filters)
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	listed, err := s.listedArtifacts(ctx, request.Headers, list, artifactWindow{
		order: page.Order.Terms(), behind: page.Behind, fetch: page.Fetch(),
		cut: func(rows []model.Artifact) ([]model.Artifact, *string) {
			return resource.Cut(page, rows, placeOfArtifact)
		},
	}, in.Include)
	if err != nil {
		return nil, s.unreadArtifact(ctx, err)
	}
	return &artifacts.ListOutput{Body: listed}, nil
}

func placeOfArtifact(artifact model.Artifact) keyset.Place {
	return artifacts.Place(artifact.CreatedAt, uuid.MustParse(artifact.ID))
}

const (
	ownedByIssue   = "issue"
	ownedByProject = "project"
	ownedByAgent   = "agent"
	namedByIDs     = "ids"
)

type decidedOwner struct{ key, id string }

func (s *Server) ownerOf(ctx context.Context, in *artifacts.ListInput) (decidedOwner, error) {
	owner, err := namedOwner(in.Address().Query())
	if err != nil {
		return decidedOwner{}, err
	}
	switch owner.key {
	case ownedByIssue:
		err = s.RefuseMissingIssueV2(ctx, owner.id)
	case ownedByProject:
		_, err = s.LoadProject(ctx, s.Deps.Store.Pool, owner.id)
	case ownedByAgent:
		var viewer any
		if viewer, err = in.Callers().Viewer(ctx); err == nil {
			err = core.FullMemberRefusal("a restricted member reads no agent's conversation", viewer.(model.Viewer))
		}
	}
	return owner, err
}

func namedOwner(sent url.Values) (decidedOwner, error) {
	var owner decidedOwner
	for _, key := range []string{ownedByIssue, ownedByProject, ownedByAgent, namedByIDs} {
		values := sent[key]
		switch {
		case len(values) == 0 || key == ownedByIssue && slices.Equal(values, []string{routing.QueryNone}):
			continue
		case len(values) > 1:
			return decidedOwner{}, core.InputErrorf(key, apicode.InvalidInput, "%s is sent more than once, and a request names one owner once", key)
		case values[0] == "":
			return decidedOwner{}, core.InputErrorf(key, apicode.InvalidInput, "%s has no value: give it one, or leave it out", key)
		case owner.key != "":
			return decidedOwner{}, core.InputErrorf(key, apicode.InvalidInput,
				"a request names exactly one of issue, project, agent and ids, and this one names %s and %s", owner.key, key)
		}
		owner = decidedOwner{key: key, id: values[0]}
	}
	if owner.key == "" {
		return decidedOwner{}, core.InputErrorf(ownedByIssue, apicode.InvalidInput,
			"a request names exactly one of issue, project, agent and ids, and this one names none")
	}
	return owner, nil
}

var filterOwners = []struct {
	key    string
	owners []string
}{
	{"issue", []string{ownedByIssue, ownedByProject}},
	{"issue_specs", []string{ownedByProject}},
	{"reference", []string{ownedByProject}},
	{"slug", []string{ownedByIssue, ownedByProject, ownedByAgent}},
	{"include", []string{ownedByIssue, ownedByProject, namedByIDs}},
	{"include_deleted", []string{ownedByIssue, ownedByProject, namedByIDs}},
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
	if owner == ownedByAgent {
		return refuseListWithoutSlugAtCut(ctx, filters.slug)
	}
	return nil
}

func artifactsOf(owner decidedOwner, named []string, filters artifactFilters) (ArtifactList, error) {
	switch owner.key {
	case ownedByIssue:
		return artifactsOfIssue(owner.id, filters), nil
	case ownedByProject:
		return artifactsOfProject(owner.id, filters), nil
	case ownedByAgent:
		return artifactsOfAgent(owner.id, filters), nil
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
