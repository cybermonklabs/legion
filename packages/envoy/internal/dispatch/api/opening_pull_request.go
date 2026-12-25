package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

func (s *server) answerExistingExternalCreate(w http.ResponseWriter, r *http.Request, input createIssueInput, existingKey string, actor model.Actor) {
	var existingProject string
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `
		select project_key from issues where key = $1
	`, existingKey).Scan(&existingProject); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if existingProject != input.Project {
		linked := fmt.Sprintf("%s of project %s", existingKey, existingProject)
		if viewer, held := viewerFrom(r.Context()); held && !viewerSeesEveryRow(viewer) && !slices.Contains(viewer.Sees, existingProject) {
			linked = "an issue of another project"
		}
		writeError(w, r, apicode.ExternalProjectMismatch, fmt.Sprintf(
			"%s is already linked to %s, so it cannot be imported into project %s", input.External, linked, input.Project))
		return
	}
	s.respondWithExistingExternalIssue(w, r, existingKey, input.Project, actor)
}

func (s *server) answerExternalCreateRace(w http.ResponseWriter, r *http.Request, tx pgx.Tx, input createIssueInput, reference string, actor model.Actor) {
	if err := tx.Rollback(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	existingKey, err := s.resolveIssueRef(r.Context(), reference)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerExistingExternalCreate(w, r, input, existingKey, actor)
}

func readOpeningGitHubReference(ctx context.Context, q store.Queryer, issue string) (reference *report.ResultPullRequest, isPull bool, err error) {
	var sources []model.ExternalLink
	err = q.QueryRow(ctx, `
		select payload->'external_links' from events
		where issue_key = $1 and seq = 1 and type = 'issue.created'
	`, issue).Scan(&sources)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || len(sources) != 1 {
		return nil, false, err
	}
	source := sources[0]
	var repo, number string
	switch source.Kind {
	case "github_pr":
		var ok bool
		repo, number, ok = openingPullURLParts(source.URL)
		if !ok {
			return nil, false, nil
		}
		isPull = true
	case "github_issue":
		path, ok := strings.CutPrefix(source.URL, "https://github.com/")
		if !ok {
			return nil, false, nil
		}
		repo, number, ok = strings.Cut(path, "/issues/")
		if !ok {
			return nil, false, nil
		}
		repo, number, ok = refs.ParseExternalRef(repo + "#" + number)
		if !ok || externalURL(repo, number) != source.URL {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return nil, false, nil
	}
	return &report.ResultPullRequest{Repository: repo, Number: n}, isPull, nil
}
