package api

import (
	"context"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BrowserRepositoryGate returns the gate of each person signed in with a browser. The GitHub proxy
// is mounted beside the API's route table, so its requests carry neither the API's viewer nor a
// route's owner rules, and the gate supplies both.
func BrowserRepositoryGate(deps core.Deps) func(login string) githubapi.RepositoryGate {
	s := &server{Server: &core.Server{Deps: deps}}
	return func(login string) githubapi.RepositoryGate {
		return func(ctx context.Context, repository string) (bool, error) {
			ctx = s.browserRepositoryContext(ctx, login)
			use, err := s.repositoryUse(ctx, model.BrowserActor(login), repository)
			return use.Hidden(), err
		}
	}
}

func (s *server) repositoryUse(ctx context.Context, caller model.Actor, repository string) (refs.RepositoryUse, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return refs.RepositoryUse{}, err
	}
	ctx = core.WithRequestViewer(ctx, caller)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return refs.RepositoryUse{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return refs.RepositoryUse{}, err
	}
	var use refs.RepositoryUse
	if viewer.EveryProject {
		return use, nil
	}
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsRepositoryReferences, func(q store.Queryer) error {
		var err error
		use, err = refs.ReadRepositoryUse(ctx, q, repository, viewer.Sees)
		if err != nil || use.Hidden() {
			return err
		}
		now, renamed, err := store.RenamedRepository(ctx, q, refs.RepoKey(repository))
		if err != nil || !renamed {
			return err
		}
		moved, err := refs.ReadRepositoryUse(ctx, q, now, viewer.Sees)
		if moved.Hidden() {
			use = moved
		}
		return err
	})
	return use, err
}

// BrowserRepositoryItemGate binds item admission to the signed-in person's fresh grants.
func BrowserRepositoryItemGate(deps core.Deps) func(string) githubapi.RepositoryItemGate {
	s := &server{Server: &core.Server{Deps: deps}}
	return func(login string) githubapi.RepositoryItemGate {
		return func(ctx context.Context, repository string, item githubapi.RepositoryItem) (githubapi.RepositoryItemUse, error) {
			ctx = s.browserRepositoryContext(ctx, login)
			return s.repositoryItemUse(ctx, model.BrowserActor(login), repository, item)
		}
	}
}

func (s *server) repositoryItemUse(ctx context.Context, caller model.Actor, repository string, item githubapi.RepositoryItem) (githubapi.RepositoryItemUse, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return githubapi.RepositoryItemUse{}, err
	}
	ctx = core.WithRequestViewer(ctx, caller)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return githubapi.RepositoryItemUse{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return githubapi.RepositoryItemUse{}, err
	}
	if viewer.EveryProject && viewer.Open {
		return githubapi.RepositoryItemUse{EveryProject: true}, nil
	}
	var use githubapi.RepositoryItemUse
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsRepositoryReferences, func(q store.Queryer) error {
		got, err := delivery.ReadGitHubItemUse(ctx, q, repository, string(item.Kind), item.ID, viewer.Sees, viewer.EveryProject, viewer.Open)
		if err != nil {
			return err
		}
		use = githubapi.RepositoryItemUse{Hidden: got.Hidden, UnobservedKind: got.UnobservedKind, EveryProject: viewer.EveryProject}
		return nil
	})
	return use, err
}

// BrowserObservedPullRequestQueuer returns the queue of each person signed in with a browser. Only
// this write takes the rule that stores pull requests: the proxy's reads declare none that writes.
func BrowserObservedPullRequestQueuer(deps core.Deps) func(string) githubapi.ObservedPullRequestQueuer {
	s := &server{Server: &core.Server{Deps: deps}}
	return func(login string) githubapi.ObservedPullRequestQueuer {
		return func(ctx context.Context, repository string, number int) error {
			ctx = store.WithOwnerRules(s.browserReader(ctx, login), "the GitHub proxy", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerStoresPullRequestHeads})
			tx, err := s.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
				return delivery.QueueObservedPullRequest(ctx, tx, repository, number)
			}); store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				slog.Info("dispatch: another write about an observed pull request is open, so the next read of it queues its words", "repo", repository, "number", number)
				return nil
			} else if err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
}

func (s *server) browserReader(ctx context.Context, login string) context.Context {
	person := model.BrowserActor(login)
	prepare := func(viewer model.Viewer) (*store.PreparedViewer, error) {
		return store.Prepare(store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Open: viewer.Open})
	}
	ctx = store.WithViewerSource(core.WithRequestViewer(ctx, person), func(ctx context.Context) (*store.PreparedViewer, error) {
		viewer, err := access.Resolve(store.WithSystemWork(ctx), s.Deps.Store.Pool, person)
		if err != nil {
			return nil, err
		}
		return prepare(viewer)
	})
	return store.WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return ctx, nil, err
		}
		prepared, err := prepare(viewer)
		return ctx, prepared, err
	})
}

func (s *server) browserRepositoryContext(ctx context.Context, login string) context.Context {
	return store.WithOwnerRules(s.browserReader(ctx, login), "the GitHub proxy", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences, store.OwnerReadsGitHubFactSettings, store.OwnerReadsGitHubFactIntegrity})
}

// BrowserRepositoryReadContext returns ctx carrying the person signed in as login and the owner rules
// of the GitHub proxy, so a stored answer is read as that person, at the grants of its own snapshot.
func BrowserRepositoryReadContext(ctx context.Context, deps core.Deps, login string) context.Context {
	return (&server{Server: &core.Server{Deps: deps}}).browserRepositoryContext(ctx, login)
}
