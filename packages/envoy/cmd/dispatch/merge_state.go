package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// mergeStateLoop builds the loop of Dispatch's half of the merge-state path (internal/mergestate):
// the read of GitHub's `mergeable` for each pull request whose record in the merge-state bucket
// owes one, as the App whose key Dispatch holds, under the GitHub rate limits every process shares
// and on counted, the process's one count of its calls to GitHub. It returns nil when it cannot
// run: no NATS to read the records from, or no App private key. A pass while NATS is not connected
// reads nothing and says so; mergestate.Bound opens the bucket again on each new connection, so a
// bus that is down at boot does not stop the boot. The reads need no lease: each record is claimed
// for its read (mergestate.Record.Take), so two processes never read one pull request at once.
func mergeStateLoop(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, counted *githubrate.Counter) (*duty.WokenLoop, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(counted))
	if err != nil || github == nil {
		return nil, err
	}
	logger := slog.Default().With(slog.String("loop", "merge-state"))
	bucket := &mergestate.Bound{Client: natsClient, Log: logger}
	reader := &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) {
			if !natsClient.Connected() {
				return nil, errors.New("NATS is not connected, so the merge-state records cannot be read yet")
			}
			return bucket, nil
		},
		GitHub:      appMergeStates{github},
		Log:         logger,
		NewResolver: func() mergestate.RepositoryResolver { return newMergeRepositoryResolver(github) },
	}
	return &duty.WokenLoop{MinGap: mergestate.PassInterval, Pass: reader.Pass}, nil
}

// appMergeStates reads the merge state of up to mergestate.QueryChunk pull requests of one
// repository in one GraphQL query, as the App's installation of that repository.
type appMergeStates struct{ client *githubapp.Client }

func (g appMergeStates) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	if err := mergestate.CheckNumbers(numbers); err != nil {
		return nil, err
	}
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	body, status, _, err := g.client.GraphQL(ctx, token, mergestate.Query(numbers), map[string]any{"owner": owner, "name": repo})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("the merge-state query for " + owner + "/" + repo + " answered " + githubapp.StatusText(status, body))
	}
	return mergestate.ParseAnswer(owner, repo, numbers, body)
}

// repositoryCatalog supplies authoritative names to one discovery pass.
// A subject is lossy: a dot and an underscore can name the same topic, never the same lookup.
type repositoryCatalog interface {
	ReadInstallations(context.Context) ([]githubapp.Installation, error)
	ReadInstallationRepositoriesByID(context.Context, int64) ([]string, error)
}

type catalogRepositories struct {
	names []string
	err   error
}

type mergeCatalogSnapshot struct {
	source          repositoryCatalog
	installations   []githubapp.Installation
	installationErr error
	loaded          bool
	repositories    map[int64]catalogRepositories
}

func (s *mergeCatalogSnapshot) ReadInstallations(ctx context.Context) ([]githubapp.Installation, error) {
	if !s.loaded {
		s.installations, s.installationErr = s.source.ReadInstallations(ctx)
		s.loaded = true
	}
	return s.installations, s.installationErr
}

func (s *mergeCatalogSnapshot) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	if result, ok := s.repositories[id]; ok {
		return result.names, result.err
	}
	if s.repositories == nil {
		s.repositories = make(map[int64]catalogRepositories)
	}
	names, err := s.source.ReadInstallationRepositoriesByID(ctx, id)
	s.repositories[id] = catalogRepositories{names: names, err: err}
	return names, err
}

func newMergeRepositoryResolver(catalog repositoryCatalog) mergestate.RepositoryResolver {
	snapshot := &mergeCatalogSnapshot{source: catalog}
	return func(ctx context.Context, p mergestate.PullRequest) ([]mergestate.PullRequest, error) {
		return resolveMergeRepository(ctx, snapshot, p)
	}
}

func resolveMergeRepository(ctx context.Context, catalog repositoryCatalog, p mergestate.PullRequest) ([]mergestate.PullRequest, error) {
	installations, err := catalog.ReadInstallations(ctx)
	if err != nil {
		return nil, err
	}
	ownerTopic := contracts.SanitizeSubjectSegment(p.Owner)
	repoTopic := contracts.SanitizeSubjectSegment(p.Repo)
	var matches []mergestate.PullRequest
	for _, installation := range installations {
		if !strings.EqualFold(contracts.SanitizeSubjectSegment(installation.AccountLogin), ownerTopic) {
			continue
		}
		repositories, err := catalog.ReadInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			return nil, err
		}
		for _, name := range repositories {
			owner, repo, ok := strings.Cut(name, "/")
			if ok && strings.EqualFold(contracts.SanitizeSubjectSegment(owner), ownerTopic) && strings.EqualFold(contracts.SanitizeSubjectSegment(repo), repoTopic) {
				canonical := mergestate.PullRequest{Owner: owner, Repo: repo, Number: p.Number}
				if !slices.Contains(matches, canonical) {
					matches = append(matches, canonical)
				}
			}
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("merge-state topic %s/%s resolves to no installed repository", p.Owner, p.Repo)
	}
	return matches, nil
}
