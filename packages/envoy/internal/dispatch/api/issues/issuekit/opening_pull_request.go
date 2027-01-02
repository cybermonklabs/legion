package issuekit

import (
	"context"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	issueops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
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
	return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtextextended('issue-create-external:' || $1, 0)`, Arg: reference})
}

func (s *Server) existingExternalIssue(ctx context.Context, input issueops.CreateIssueInput, external issueCreationExternal, existingKey string, actor model.Actor) (CreatedIssue, error) {
	if err := ExternalProjectRefusal(ctx, s.Deps.Store.Pool, input.External, existingKey, input.Project); err != nil {
		return CreatedIssue{}, err
	}
	var opening *model.OpeningGitHubReference
	if repository, number, explicitPull := external.opening(); repository != "" {
		var err error
		opening, err = legionkit.Of(s.Server).RetryOpeningImport(ctx, existingKey, repository, number, explicitPull)
		if err != nil {
			return CreatedIssue{}, err
		}
	}
	return s.existingIssue(ctx, existingKey, input.Project, actor, opening)
}

func (s *Server) externalIssueOfRace(ctx context.Context, input issueops.CreateIssueInput, external issueCreationExternal, actor model.Actor) (CreatedIssue, error) {
	existingKey, err := s.ResolveIssueRef(ctx, external.reference)
	if err != nil {
		return CreatedIssue{}, err
	}
	return s.existingExternalIssue(ctx, input, external, existingKey, actor)
}
