package legionkit

import (
	"context"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) PrepareOpeningImport(ctx context.Context, project, parent string, repository *string, externalRepo, externalNumber string, explicitPull bool) (*model.OpeningGitHubReference, error) {
	if externalRepo == "" {
		return nil, nil
	}
	number, err := strconv.ParseUint(externalNumber, 10, 31)
	if err != nil || number == 0 {
		return nil, nil
	}
	opening := &model.OpeningGitHubReference{Repository: externalRepo, Number: int(number)}
	if s.Deps.GitHub == nil {
		if explicitPull {
			return nil, nil
		}
		return opening, nil
	}
	pool := s.Deps.Store.Pool
	if repository == nil && parent != "" {
		var parentProject string
		if err := pool.QueryRow(ctx, `select coalesce((select project_key from issues where key = $1), '')`, parent).Scan(&parentProject); err != nil {
			return nil, err
		}
		if parentProject == project {
			repository, err = refs.IssueRepository(ctx, pool, parent)
			if err != nil {
				return nil, err
			}
		}
	}
	if repository == nil {
		if err := pool.QueryRow(ctx, `select default_repo from projects where key = $1`, project).Scan(&repository); err != nil {
			return nil, err
		}
	}
	if err := s.readOpeningImport(ctx, repository, opening, explicitPull); err != nil {
		return nil, err
	}
	if explicitPull && (opening.RepositoryID == 0 || opening.PullID == 0) {
		return nil, nil
	}
	return opening, nil
}

func (s *Server) RetryOpeningImport(ctx context.Context, issue, externalRepo, externalNumber string, explicitPull bool) (*model.OpeningGitHubReference, error) {
	if s.Deps.GitHub == nil {
		return nil, nil
	}
	pool := s.Deps.Store.Pool
	repository, err := refs.IssueRepository(ctx, pool, issue)
	if err != nil {
		return nil, err
	}
	opening, err := workflowstore.ReadOpeningGitHubReference(ctx, pool, issue, repository)
	if err != nil {
		return nil, err
	}
	if opening == nil || opening.Kind == "issue" || opening.RepositoryID != 0 || opening.PullID != 0 ||
		!strings.EqualFold(opening.Repository, externalRepo) || strconv.Itoa(opening.Number) != externalNumber {
		return nil, nil
	}
	if err := s.readOpeningImport(ctx, repository, opening, explicitPull || opening.Kind == "pull_request"); err != nil {
		return nil, err
	}
	if opening.Kind == "" || opening.Kind == "pull_request" && (opening.RepositoryID == 0 || opening.PullID == 0) {
		return nil, nil
	}
	return opening, nil
}

func (s *Server) readOpeningImport(ctx context.Context, repository *string, opening *model.OpeningGitHubReference, explicitPull bool) error {
	if repository == nil || !strings.EqualFold(opening.Repository, *repository) {
		return nil
	}
	if viewer, limited := core.RestrictedPersonViewer(ctx); limited {
		stop := core.AuthTimeOf(ctx).Span()
		isDefault, err := issues.ProjectsDefaultToRepository(ctx, s.Deps.Store.Pool, viewer.Sees, *repository)
		stop()
		if err != nil || !isDefault {
			return err
		}
	}
	kind := "pull_request"
	if !explicitPull {
		var err error
		kind, err = s.Deps.Attributor.ReadOpeningGitHubKind(ctx, s.Deps.GitHub, opening.Repository, opening.Number)
		if err != nil {
			return nil
		}
	}
	if kind == "pull_request" {
		pull, err := s.Deps.Attributor.ReadOriginalTaskPull(ctx, s.Deps.Store.Pool, s.Deps.GitHub, opening.Repository, opening.Number, s.Clock().Now())
		if err != nil || !strings.EqualFold(opening.Repository, pull.VerifiedHeadRepository) {
			return nil
		}
		if pull.PullRepositoryID > 0 && pull.PullRequestID > 0 {
			opening.RepositoryID, opening.PullID = pull.PullRepositoryID, pull.PullRequestID
		}
	}
	opening.Kind = kind
	return nil
}
