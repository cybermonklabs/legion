package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mergeStateCaller = "merge_state"

func mergeStateLoop(natsClient *envoybus.Publisher, database *store.Store, app *auth.AppConfig, apiBase string, counted *githubrate.Counter,
	conditional *githubapp.ConditionalReads) (*duty.WokenLoop, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(counted),
		githubapp.WithConditionalReads(conditional))
	if err != nil || github == nil {
		return nil, err
	}
	logger := slog.Default().With(slog.String("loop", "merge-state"))
	githubReads, catalog := appMergeStates{github}, appRepositoryCatalog{github}
	reader := natsClient.MergeStateReader(logger, envoybus.MergeStateCallbacks{
		Query: githubReads.query, Installations: catalog.ReadInstallations, Repositories: catalog.ReadInstallationRepositoriesByID,
	})
	return &duty.WokenLoop{MinGap: envoybus.MergeStatePassInterval, Pass: func(ctx context.Context) time.Time {
		return reader.Pass(githubrate.WithCaller(ctx, mergeStateCaller))
	}}, nil
}

type appMergeStates struct{ client *githubapp.Client }

func (g appMergeStates) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]envoybus.MergeStateAnswer, error) {
	return envoybus.ReadMergeStates(ctx, owner, repo, numbers, g.query)
}

func (g appMergeStates) query(ctx context.Context, owner, repo, query string) ([]byte, error) {
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	body, status, _, err := g.client.GraphQL(ctx, token, query, map[string]any{"owner": owner, "name": repo})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("the merge-state query for " + owner + "/" + repo + " answered " + githubapp.StatusText(status, body))
	}
	return body, nil
}

type appRepositoryCatalog struct{ client *githubapp.Client }

func (c appRepositoryCatalog) ReadInstallations(ctx context.Context) ([]envoybus.MergeStateInstallation, error) {
	installations, err := c.client.ReadInstallations(ctx)
	if err != nil {
		return nil, err
	}
	read := make([]envoybus.MergeStateInstallation, len(installations))
	for i, installation := range installations {
		read[i] = envoybus.MergeStateInstallation{ID: installation.ID, AccountLogin: installation.AccountLogin}
	}
	return read, nil
}

func (c appRepositoryCatalog) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	return c.client.ReadInstallationRepositoriesByID(ctx, id)
}
