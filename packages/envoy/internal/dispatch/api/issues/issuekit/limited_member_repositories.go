package issuekit

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const otherRepositoryRefused = "a limited member can name only the default repository of a project that they see, or the repository that the issue has already: " +
	"a full member of the project can set another one"

type repositoriesHeld func(ctx context.Context, q core.Queryer) (resolved *string, links []model.ExternalLink, err error)

func heldByIssue(key string) repositoriesHeld {
	return func(ctx context.Context, q core.Queryer) (*string, []model.ExternalLink, error) {
		resolved, err := refs.IssueRepository(ctx, q, key)
		if err != nil {
			return nil, nil, err
		}
		rows, err := q.Query(ctx, IssueExternalLinksStatement, key)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		links, err := ScanExternalLinks(rows)
		return resolved, links, err
	}
}

func passedOnByParent(parent, project string) repositoriesHeld {
	return func(ctx context.Context, q core.Queryer) (*string, []model.ExternalLink, error) {
		if parent == "" {
			return nil, nil, nil
		}
		of, _, err := core.IssueProject(ctx, q, parent)
		if err != nil || of != project {
			return nil, nil, err
		}
		resolved, err := refs.IssueRepository(ctx, q, parent)
		return resolved, nil, err
	}
}

func refuseOtherRepositories(ctx context.Context, q core.Queryer, repo *string, links []string, heldBy repositoriesHeld) error {
	viewer, limited := core.RestrictedPersonViewer(ctx)
	if !limited || repo == nil && len(links) == 0 {
		return nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	resolved, held, err := heldBy(ctx, q)
	if err != nil {
		return err
	}
	var named []string
	if repo != nil {
		named = append(named, *repo)
	}
	for _, link := range links {
		if err := validateExternalURL(link); err != nil {
			return err
		}
		if slices.ContainsFunc(held, func(held model.ExternalLink) bool { return held.URL == link }) {
			continue
		}
		if repository, onGitHub := gitHubRepositoryOf(link); onGitHub {
			named = append(named, repository)
		}
	}
	for _, repository := range named {
		if resolved != nil && strings.EqualFold(repository, *resolved) {
			continue
		}
		if isDefault, err := issues.ProjectsDefaultToRepository(ctx, q, viewer.Sees, repository); err != nil {
			return err
		} else if !isDefault {
			return core.Errorf(apicode.InvalidIssue, otherRepositoryRefused)
		}
	}
	return nil
}

func gitHubRepositoryOf(link string) (repository string, onGitHub bool) {
	address, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return "", true
	}
	if host := strings.ToLower(address.Hostname()); host != "github.com" && host != "www.github.com" {
		return "", false
	}
	path := strings.SplitN(address.EscapedPath(), "/", 4)
	if len(path) < 3 {
		return "", true
	}
	owner, name, err := refs.ParseGitHubRepo(path[1] + "/" + path[2])
	if err != nil {
		return "", true
	}
	return owner + "/" + name, true
}
