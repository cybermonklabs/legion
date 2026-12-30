package core

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var openingPullURLPattern = regexp.MustCompile(refs.PullRequestURLPattern)

func openingPullURLParts(raw string) (repository, number string, ok bool) {
	parts := openingPullURLPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if parts == nil || parts[2] == "." || parts[2] == ".." {
		return "", "", false
	}
	return strings.ToLower(parts[1] + "/" + parts[2]), parts[3], true
}

type issueCreationExternal struct {
	reference string
	link      model.ExternalLink
}

func (external issueCreationExternal) opening() (repository, number string, explicitPull bool) {
	if external.link.Kind == "github_issue" || external.link.Kind == "github_pr" {
		repository, number, _ = strings.Cut(external.reference, "#")
	}
	return repository, number, external.link.Kind == "github_pr"
}

func parseIssueCreationExternal(raw string) (issueCreationExternal, error) {
	if repo, number, ok := openingPullURLParts(raw); ok {
		return issueCreationExternal{
			reference: repo + "#" + number,
			link:      model.ExternalLink{URL: "https://github.com/" + repo + "/pull/" + number, Kind: "github_pr"},
		}, nil
	}
	repo, number, err := externalRef(raw)
	if err != nil {
		return issueCreationExternal{}, err
	}
	return issueCreationExternal{
		reference: repo + "#" + number,
		link:      model.ExternalLink{URL: externalURL(repo, number), Kind: "github_issue"},
	}, nil
}

func lockExternalIssueCreation(ctx context.Context, tx pgx.Tx, reference string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('issue-create-external:' || $1, 0))`, reference)
}

func (s *Server) answerExistingExternalCreate(w http.ResponseWriter, r *http.Request, input CreateIssueInput, external issueCreationExternal, existingKey string, actor model.Actor) {
	var existingProject string
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `
		select project_key from issues where key = $1
	`, existingKey).Scan(&existingProject); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if existingProject != input.Project {
		linked := fmt.Sprintf("%s of project %s", existingKey, existingProject)
		if viewer, held := ViewerFrom(r.Context()); held && !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, existingProject) {
			linked = "an issue of another project"
		}
		WriteError(w, r, apicode.ExternalProjectMismatch, fmt.Sprintf(
			"%s is already linked to %s, so it cannot be imported into project %s", input.External, linked, input.Project))
		return
	}
	var opening *model.OpeningGitHubReference
	if repository, number, explicitPull := external.opening(); repository != "" {
		var err error
		opening, err = s.retryOpeningImport(r.Context(), existingKey, repository, number, explicitPull)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.respondWithExistingExternalIssue(w, r, existingKey, input.Project, actor, opening)
}

func (s *Server) answerExternalCreateRace(w http.ResponseWriter, r *http.Request, tx pgx.Tx, input CreateIssueInput, external issueCreationExternal, actor model.Actor) {
	if err := tx.Rollback(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	existingKey, err := s.ResolveIssueRef(r.Context(), external.reference)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerExistingExternalCreate(w, r, input, external, existingKey, actor)
}
