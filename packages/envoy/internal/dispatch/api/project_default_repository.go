package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A project's default repository is the `owner/name` an issue of the project resolves to when
// neither the issue nor an issue above it names a repository of its own (refs.IssueRepoResolved,
// over projects.default_repo). A project has one or none.
//
// The write belongs to the deployment and to no person, so its route is scopeDeployment and
// declares no personal scope (its route file). The default decides the repository of every issue
// of the project that names none, so a credential that names one project is refused it by name,
// the project its path names included. The credential the deployment configured writes it, and
// so does a person. PATCH /api/v2/projects/{key} writes it as its default_repository member
// (patchProjectV2), by the same rule and through the same write.
//
// A set of the default repository also records GitHub's ids of it and of its owner, read through
// the App before the write (defaultRepositoryIDs), as the project's row of project_default_repo_ids.
// The results route holds a CI job's GitHub Actions token to them (recordActionsTokenResult), so
// once they are recorded a repository another account registers under the same `owner/name` writes
// no result. Where GitHub does not answer, the default is set all the same: a new repository gets
// no row, which the results route fills from the App's first read at its first write
// (fillDefaultRepositoryIDs), so a takeover of the name before that read would be recorded as the
// repository; a set of the repository the project holds already keeps the row it holds. A set of
// the same repository while GitHub answers records ids by hand, for a project whose fill failed:
//
//	dispatch api --method PUT --path /api/v1/projects/<KEY>/default-repository --body '{"repo":"<owner>/<name>"}'

// projectDefaultRepository is what the route answers: the project, and the default it holds now,
// null for none.
type projectDefaultRepository struct {
	Project string  `json:"project"`
	Repo    *string `json:"repo"`
}

// projectDefaultRepositoryInput is the body PUT /api/v1/projects/{key}/default-repository takes.
// Repo is held as its bytes because it has three states: a string sets the default, null clears
// it, and a body without it is refused (400 INVALID_PROJECT) rather than read as a clear, so a
// malformed write cannot remove a project's default.
type projectDefaultRepositoryInput struct {
	Repo  json.RawMessage `json:"repo" required:"true"`
	Actor *model.Actor    `json:"actor"`
}

// putProjectDefaultRepository sets or clears a project's default repository. The value is read by
// the rule an issue's own repository is read by (parseIssueRepo), so the column holds only an
// `owner/name` GitHub could hold, in lower case and with no `.git`.
func (s *server) putProjectDefaultRepository(w http.ResponseWriter, r *http.Request) {
	var input projectDefaultRepositoryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	repo, provided, err := parseIssueRepo(input.Repo, "repo", apicode.InvalidProject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !provided {
		writeError(w, r, apicode.InvalidProject,
			`repo is required: the project's default repository as "owner/name", or null for none`)
		return
	}

	ids := s.defaultRepositoryIDs(r.Context(), repo)
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, event, err := s.writeProjectDefaultRepository(r.Context(), tx, actor, r.PathValue("key"), repo, ids)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A set of the repository the row holds already appends no event, but may still record the
	// repository's ids, so the transaction commits either way.
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(r.Context(), *event)
	}
	WriteJSON(w, http.StatusOK, projectDefaultRepository{Project: project.Key, Repo: project.DefaultRepo})
}

// defaultRepositoryIDs is GitHub's ids of repo and of its owner, read through the App with the
// repository's installation token, or nil for a clear, where Dispatch has no App, or where GitHub
// does not answer (writeProjectDefaultRepository).
func (s *server) defaultRepositoryIDs(ctx context.Context, repo *string) *githubapp.RepositoryIDs {
	if repo == nil || s.deps.GitHub == nil {
		return nil
	}
	ids, err := s.readRepositoryIDs(ctx, *repo)
	if err != nil {
		s.log().Warn("dispatch: the default repository's GitHub ids were not read; the results route reads them through the App at its first write",
			"repository", *repo, "error", err)
		return nil
	}
	return &ids
}

// readRepositoryIDs is GitHub's ids of repo, "owner/name", and of its owner, read through
// Dispatch's own GitHub App with the repository's installation token: the identity Dispatch reads
// pull requests with (githubapp.Client.PullRequestCommitMessages), which no CI job's token speaks
// for.
func (s *server) readRepositoryIDs(ctx context.Context, repo string) (githubapp.RepositoryIDs, error) {
	owner, name, _ := strings.Cut(repo, "/")
	token, err := s.deps.GitHub.RepositoryToken(ctx, owner, name)
	if err != nil {
		return githubapp.RepositoryIDs{}, err
	}
	return s.deps.GitHub.RepositoryIDs(ctx, token, owner, name)
}

// fillDefaultRepositoryIDs records, once, the ids of project's default repository, repo, and of
// its owner, read through the App (readRepositoryIDs), for a project that holds none, and answers
// the ids the project holds after the write (specresults.FillDefaultRepositoryIDs, under the
// project's owner lock a set takes too). The read comes before that lock is taken, so no lock is
// held across a call to GitHub.
//
// Its refusals: a Dispatch with no GitHub App, which can read no ids, so it writes no result of a
// GitHub Actions token, is 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED saying so; GitHub refusing the
// App the read for good (its 403 or 404, a repository the App is not installed on, or a suspended
// installation) is the same 409, naming the set that records the ids by hand once GitHub answers;
// any other failure of the read is GitHub not answering, 503 REPOSITORY_IDS_UNREADABLE, which asks
// for the write again, as every other unanswered read of the route does (githubUnanswered), and the
// next write reads again; and a project that no longer defaults to repo is the 409 naming the set.
func (s *server) fillDefaultRepositoryIDs(ctx context.Context, project, repo string) (*githubapp.RepositoryIDs, error) {
	byHand := fmt.Sprintf(`record them by hand with a set of the same default repository while GitHub answers: dispatch api --method PUT --path /api/v1/projects/%s/default-repository --body '{"repo":"%s"}'`, project, repo)
	noApp := errorf(apicode.DefaultRepositoryIDsNotRecorded,
		"Dispatch holds no GitHub ids of %s, the default repository of project %s, and has no GitHub App to read them with, so it cannot tell this token's repository from another of the same name: a Dispatch with no GitHub App writes no result of a GitHub Actions token",
		repo, project)
	if s.deps.GitHub == nil {
		return nil, noApp
	}
	read, err := s.readRepositoryIDs(ctx, repo)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		return nil, noApp
	case errors.Is(err, githubapp.ErrRepositoryUnreadable), errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
		return nil, errorf(apicode.DefaultRepositoryIDsNotRecorded,
			"Dispatch holds no GitHub ids of %s, the default repository of project %s, and GitHub refuses its GitHub App the read of them (%v), so it cannot tell this token's repository from another of the same name: %s",
			repo, project, err, byHand)
	case err != nil:
		return nil, githubUnanswered("the GitHub ids of "+repo+", the default repository of project "+project, apicode.RepositoryIDsUnreadable, err)
	}
	recorded, err := specresults.FillDefaultRepositoryIDs(ctx, s.deps.Store.Pool, project, repo, read)
	if err != nil {
		return nil, err
	}
	if recorded == nil {
		return nil, errorf(apicode.DefaultRepositoryIDsNotRecorded,
			"project %s no longer defaults to %s, so Dispatch recorded no GitHub ids of it: %s", project, repo, byHand)
	}
	return recorded, nil
}

// writeProjectDefaultRepository stores repo, nil for none, as the default repository of the
// project key names in tx, with ids, GitHub's ids of the repository and its owner, answering the
// project as tx holds it after the write and the project.updated event for the caller to publish
// once tx commits. Where ids are not nil it writes the project's row of
// project_default_repo_ids for repo (specresults.RecordDefaultRepositoryIDs); where they are nil,
// a change of the repository or a clear deletes the row, and a set of the repository the project
// holds already keeps it, so a set whose read of GitHub failed never clears ids recorded before. A
// change appends project.updated with the project row, as the gated steps' publish does. The row is
// read in the transaction that wrote it, so the event carries the row as this write left it, and a
// key no project carries is 404 PROJECT_NOT_FOUND. repo is the value parseIssueRepo read.
func (s *server) writeProjectDefaultRepository(ctx context.Context, tx pgx.Tx, actor model.Actor, key string, repo *string, ids *githubapp.RepositoryIDs) (model.Project, *model.Event, error) {
	// The project's owner lock before its row's update, as every projects writer takes them
	// (createIssue, writeProjectGatedSteps, lockEventOwner): taking the row first and the lock at
	// the append below would wait, holding the row, on an issue create that holds the lock in its
	// read phase and waits for the row to number the issue. The lock assigns no transaction id;
	// the first update is the first statement that writes.
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		return model.Project{}, nil, err
	}
	written, err := tx.Exec(ctx, `
		update projects set default_repo = $2
		where key = $1 and default_repo is distinct from $2
	`, key, repo)
	if err != nil {
		return model.Project{}, nil, err
	}
	// An unknown project is 404 PROJECT_NOT_FOUND here. The update wrote no row for it, so
	// nothing is left to roll back, and no ids row is written for it.
	project, err := s.loadProject(ctx, tx, key)
	if err != nil {
		return model.Project{}, nil, err
	}
	switch {
	case repo != nil && ids != nil:
		if err := specresults.RecordDefaultRepositoryIDs(ctx, tx, key, *repo, *ids); err != nil {
			return model.Project{}, nil, err
		}
	case written.RowsAffected() > 0:
		if _, err := tx.Exec(ctx, `delete from project_default_repo_ids where project = $1`, key); err != nil {
			return model.Project{}, nil, err
		}
	}
	if written.RowsAffected() == 0 {
		return project, nil, nil
	}
	event, err := s.appendEvent(ctx, tx, projectOwner(project.Key).event("project.updated", actor, project))
	if err != nil {
		return model.Project{}, nil, err
	}
	return project, &event, nil
}
