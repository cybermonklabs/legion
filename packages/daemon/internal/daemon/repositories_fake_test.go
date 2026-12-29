package daemon

import (
	"context"
	"log/slog"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func launchReadRuntime(pool *store.Pool, records record.Store, log *slog.Logger, cached ...string) *workflowRuntime {
	w := &workflowRuntime{pool: pool, records: records, log: log}
	held := map[string]ghrepo.Repository{}
	for _, repo := range cached {
		held[strings.ToLower(repo)] = ghrepo.MustParse(repo)
	}
	w.storeCacheRepositories(held)
	return w
}

func launchedRepository(ctx context.Context, w *workflowRuntime, key string) (ghrepo.Repository, string, error) {
	read, err := w.issueLaunchRepository(ctx, key)
	return read.Repo, read.DefaultBranch, err
}

var testRepositories = servedRepositories{"acme/widgets": "main", "sjawhar/legion": "main"}

type servedRepositories map[string]string

func (r servedRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if branch, ok := r[resolved]; ok {
		return workflow.Resolution{Repo: resolved, DefaultBranch: branch, GitHubRepo: resolved}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

func (r *repositories) fill(repos ...ghrepo.Repository) {
	for _, repo := range repos {
		r.fillRead(ghbranch.Repository{Name: repo, DefaultBranch: "main"})
	}
}

func (r *repositories) fillRead(read ghbranch.Repository) {
	answerInstalled(r, read.Name.String(), true)
	r.recordRepository(read.Name.String(), read)
}

func answerInstalled(repos *repositories, name string, installed bool) {
	answer := appInstallation{answered: true, installed: installed}
	repos.keepRead(ghrepo.MustParse(name), appInstallations{implement: answer, review: answer}, "")
}
