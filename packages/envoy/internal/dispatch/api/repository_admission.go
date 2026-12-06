package api

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const repositoryAdmissionDescription = " On a closing or private project, a named repository requires a fresh GitHub name/id read and an admission of that exact pair, or a matching join confirmed by every current repository-scoped stopper. The membership write consumes a ready join in its own transaction. Otherwise it is 409 REPOSITORY_JOIN_NOT_READY, naming the join route; an unanswered identity read is 503 REPOSITORY_ID_UNAVAILABLE. Public writes read no GitHub id."

var (
	repositoryJoinNotReadyRefusal  = apicode.Refusal{Condition: apicode.RepositoryJoinProofMissing, Code: apicode.RepositoryJoinNotReady}
	repositoryIDUnavailableRefusal = apicode.Refusal{Condition: apicode.RepositoryIdentityMissing, Code: apicode.RepositoryIDUnavailable}
)

func (s *server) repositoryStopperNames() []string {
	if s.repositoryStopper("ci-exchange") && len(s.deps.RepositoryStoppers) > 0 {
		for _, name := range s.deps.RepositoryStoppers {
			if name == "ci-exchange" {
				return s.deps.RepositoryStoppers
			}
		}
	}
	return append([]string{"ci-exchange"}, s.deps.RepositoryStoppers...)
}

func (s *server) verifiedRepositoryID(ctx context.Context, name string) (int64, error) {
	owner, repository, _ := strings.Cut(name, "/")
	id, err := s.deps.GitHub.RepositoryID(ctx, owner, repository)
	if err == nil {
		return id, nil
	}
	if errors.Is(err, githubapp.ErrRepositoryUnverified) {
		return 0, errorf(apicode.RepositoryIDUnverified, "GitHub did not verify repository %s", name)
	}
	return 0, errorf(apicode.RepositoryIDUnavailable, "GitHub did not answer the identity of repository %s", name)
}

// No network call runs inside a transaction or lock. If a public project closes
// after this read, the locked check refuses the missing proof rather than guessing.
func (s *server) repositoryWriteID(ctx context.Context, key string, repository *string) (int64, error) {
	if repository == nil {
		return 0, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return 0, err
	}
	closed, err := access.ProjectClosed(ctx, pool, key)
	if err != nil {
		return 0, privacyProjectError(key, err)
	}
	if !closed {
		return 0, nil
	}
	id, err := s.verifiedRepositoryID(ctx, *repository)
	var refusal *apiError
	if errors.As(err, &refusal) && refusal.code == apicode.RepositoryIDUnverified {
		return 0, nil
	}
	return id, err
}

func (s *server) admitRepositoryWrite(ctx context.Context, tx pgx.Tx, key string, repository *string, id int64) error {
	if repository == nil {
		return nil
	}
	closed, err := access.ProjectClosed(ctx, tx, key)
	if err != nil {
		return privacyProjectError(key, err)
	}
	if !closed {
		return nil
	}
	return repositoryJoinNotReady(access.UseRepositoryJoin(ctx, tx, key, *repository, id, s.repositoryStopperNames()))
}

func repositoryJoinNotReady(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, access.ErrRepositoryJoinNotReady) {
		return errorf(apicode.RepositoryJoinNotReady, "%s", err)
	}
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "RJ409" {
		return errorf(apicode.RepositoryJoinNotReady, "%s; request a join at POST /api/v2/projects/<KEY>/privacy/repository-joins", constraint.Message)
	}
	return err
}
