package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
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
// A person's set of the default repository also records GitHub's ids of it and of its owner, read
// through the App before the write (defaultRepositoryIDs), as the project's row of
// project_default_repo_ids. Where GitHub does not answer, the default is set all the same: a set of
// the repository the project holds already keeps the row it holds, and a change or a clear deletes
// it. A project with no row for its default, every project after the migration that added the
// table among them, gets one from Dispatch's fill (RunDefaultRepositoryIDsFill) at boot and every
// DefaultRepositoryIDsFillInterval after: the ids, where they agree with the ids Dispatch recorded
// for that name before (specresults.KnownRepositoryIDs), or a refusal where one disagrees. A read
// GitHub refuses or does not answer writes no row, and the next pass reads again, as an App
// installed or a suspension lifted later lets it pass. A CI job's write never reads GitHub for
// them. The results route holds the job's GitHub Actions token to the ids
// (recordActionsTokenResult), so a repository another account registers under a name Dispatch has
// seen with another id writes no result; a name it never saw is taken as GitHub names it at the
// fill. A set of the same repository while GitHub answers records the ids by hand, a project the
// fill refused among them:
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
		s.log().Warn("dispatch: the default repository's GitHub ids were not read; Dispatch's fill reads them at its next pass",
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

// DefaultRepositoryIDsFillInterval is the pause between two passes of Dispatch's fill of the
// default repositories' GitHub ids (RunDefaultRepositoryIDsFill).
const DefaultRepositoryIDsFillInterval = 10 * time.Minute

// RunDefaultRepositoryIDsFill fills the GitHub ids of every project's default repository that has
// none recorded (fillDefaultRepositoryIDs), at once and then every DefaultRepositoryIDsFillInterval,
// until ctx ends. Every process runs it: a pass reads GitHub only for a project with no row, and
// writes each row under the project's owner lock, so two processes' passes write each row once. A
// Dispatch with no GitHub App runs none, and writes no result of a GitHub Actions token.
func RunDefaultRepositoryIDsFill(ctx context.Context, deps Deps) {
	if deps.GitHub == nil {
		return
	}
	ctx = githubrate.WithCaller(ctx, "default_repository_ids_fill")
	s := &server{deps: deps}
	for {
		s.fillDefaultRepositoryIDs(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(DefaultRepositoryIDsFillInterval):
		}
	}
}

// fillDefaultRepositoryIDs is one pass of the fill: for each project with a default repository and
// no row for it (specresults.ProjectsOwingRepositoryIDs), it reads the ids through the App
// (readDefaultRepositoryIDs), outside any lock, and writes the ids or a refusal under the project's
// owner lock where the project still defaults to the repository and still holds no row for it
// (specresults.FillDefaultRepositoryIDs). A read GitHub refuses or does not answer writes nothing,
// and the next pass reads again. It logs each row it writes and each read that failed.
func (s *server) fillDefaultRepositoryIDs(ctx context.Context) {
	owing, err := specresults.ProjectsOwingRepositoryIDs(ctx, s.deps.Store.Pool)
	if err != nil {
		s.log().Warn("dispatch: the fill of the default repositories' GitHub ids read no projects", "error", err)
		return
	}
	for _, project := range owing {
		ids, refusal, err := s.readDefaultRepositoryIDs(ctx, project.Repo)
		if err != nil {
			s.log().Warn("dispatch: GitHub refused or did not answer the read of a default repository's ids; the next pass reads again",
				"project", project.Project, "repository", project.Repo, "error", err)
			continue
		}
		written, err := specresults.FillDefaultRepositoryIDs(ctx, s.deps.Store.Pool, project.Project, project.Repo, ids, refusal)
		switch {
		case err != nil:
			s.log().Warn("dispatch: the fill of a default repository's GitHub ids wrote nothing",
				"project", project.Project, "repository", project.Repo, "error", err)
		case written && ids != nil:
			s.log().Info("dispatch: recorded a default repository's GitHub ids",
				"project", project.Project, "repository", project.Repo, "repository_id", ids.ID, "owner_id", ids.OwnerID)
		case written:
			s.log().Warn("dispatch: recorded no GitHub ids of a default repository; its project writes no result of a GitHub Actions token until a person sets it again",
				"project", project.Project, "repository", project.Repo, "refusal", refusal)
		}
	}
}

// readDefaultRepositoryIDs reads GitHub's ids of repo and of its owner through the App, and checks
// the repository's against the ids Dispatch recorded for that name before
// (specresults.KnownRepositoryIDs). It answers the ids where none disagrees; a refusal, why
// Dispatch records none, where one disagrees, as when another account registered the name after a
// repository Dispatch read under it; or err where the read failed, GitHub refusing the App for
// good among them (its 403 or 404, an App not installed or suspended): an App installed or a
// suspension lifted later can pass, so a later pass reads again.
func (s *server) readDefaultRepositoryIDs(ctx context.Context, repo string) (*githubapp.RepositoryIDs, string, error) {
	read, err := s.readRepositoryIDs(ctx, repo)
	if err != nil {
		return nil, "", err
	}
	known, err := specresults.KnownRepositoryIDs(ctx, s.deps.Store.Pool, repo)
	if err != nil {
		return nil, "", err
	}
	for _, id := range known {
		if id != read.ID {
			return nil, fmt.Sprintf("GitHub names %s the repository %d, and Dispatch recorded that name as the repository %d before, so another repository may hold the name now",
				repo, read.ID, id), nil
		}
	}
	return &read, "", nil
}

// defaultRepositoryIDsRefusal is the refusal of a GitHub Actions token's result for project, whose
// default repository is repo, where Dispatch holds no GitHub ids of repo, with refusal, why the
// fill recorded none, or "" where it holds no row for repo yet. A Dispatch with no GitHub App
// records none and writes no such result: 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED saying so. A
// refusal is the same 409 with the refusal and the set that records the ids by hand. No row yet is
// 503 REPOSITORY_IDS_UNREADABLE: the fill reads them at its next pass, never at a write, so the
// job's write again passes once it has.
func (s *server) defaultRepositoryIDsRefusal(project, repo, refusal string) error {
	switch {
	case s.deps.GitHub == nil:
		return errorf(apicode.DefaultRepositoryIDsNotRecorded,
			"Dispatch holds no GitHub ids of %s, the default repository of project %s, and has no GitHub App to read them with, so it cannot tell this token's repository from another of the same name: a Dispatch with no GitHub App writes no result of a GitHub Actions token",
			repo, project)
	case refusal != "":
		return errorf(apicode.DefaultRepositoryIDsNotRecorded,
			`Dispatch recorded no GitHub ids of %s, the default repository of project %s: %s. Once %s is the repository the project means, record its ids by hand with a set of the same default repository while GitHub answers: dispatch api --method PUT --path /api/v1/projects/%s/default-repository --body '{"repo":"%s"}'`,
			repo, project, refusal, repo, project, repo)
	}
	return errorf(apicode.RepositoryIDsUnreadable,
		"Dispatch has not yet read GitHub's ids of %s, the default repository of project %s: it reads them at boot and every %d minutes after, never at a write, and GitHub has not answered that read yet or refuses Dispatch's GitHub App the repository (an App not installed there, or suspended). The result was not judged; write it again once the read passes",
		repo, project, int(DefaultRepositoryIDsFillInterval/time.Minute))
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
