package api

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

var testRepositories = servedRepositories{"acme/widgets": "main", "sjawhar/legion": "main"}

type servedRepositories map[string]string

func (r servedRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if branch, ok := r[resolved]; ok {
		return workflow.Resolution{Repo: resolved, DefaultBranch: branch, GitHubRepo: resolved}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

func (r servedRepositories) prepare(_ context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
	if branch, ok := r[issue.ResolvedRepo]; ok {
		issue.RepositoryRead = &ghbranch.Repository{Name: ghrepo.MustParse(issue.ResolvedRepo), DefaultBranch: branch}
	}
	return issue, nil
}
