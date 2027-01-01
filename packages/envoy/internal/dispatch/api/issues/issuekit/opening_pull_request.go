package issuekit

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	repo, number, err := ExternalRef(raw)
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
	if err := ExternalProjectRefusal(r.Context(), s.Deps.Store.Pool, input.External, existingKey, input.Project); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var opening *model.OpeningGitHubReference
	if repository, number, explicitPull := external.opening(); repository != "" {
		var err error
		opening, err = legionkit.Of(s.Server).RetryOpeningImport(r.Context(), existingKey, repository, number, explicitPull)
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
