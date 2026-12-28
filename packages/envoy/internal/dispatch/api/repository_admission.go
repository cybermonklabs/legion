package api

import (
	"context"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RepositoryGate reads what Dispatch's projects say of repository (owner/name) to one caller. It
// reads the caller's access again each time, so a caller that has waited asks it again before it is
// answered.
type RepositoryGate func(ctx context.Context, repository string) (refs.RepositoryUse, error)

// BrowserRepositoryGate returns the gate of each person signed in with a browser. The GitHub proxy
// is mounted beside the API's route table, so its requests carry neither the API's viewer nor a
// route's owner rules, and the gate supplies both.
func BrowserRepositoryGate(deps Deps) func(login string) RepositoryGate {
	s := &server{deps: deps}
	return func(login string) RepositoryGate {
		return func(ctx context.Context, repository string) (refs.RepositoryUse, error) {
			ctx = s.browserRepositoryContext(ctx, login)
			return s.repositoryUse(ctx, model.BrowserActor(login), repository)
		}
	}
}

// repositoryUse reads what caller sees and which projects name repository in one snapshot, so no
// change of either between the two reads can admit a caller that neither state admits. A repository
// that a stored rename took to a name hidden from the caller is hidden under its old name too.
func (s *server) repositoryUse(ctx context.Context, caller model.Actor, repository string) (refs.RepositoryUse, error) {
	pool, err := s.readyPool()
	if err != nil {
		return refs.RepositoryUse{}, err
	}
	ctx = withRequestViewer(ctx, caller)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return refs.RepositoryUse{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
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

// RepositoryItemKind identifies the metadata needed for an item decision.
type RepositoryItemKind string

const (
	RepositoryItemNumber RepositoryItemKind = "number"
	RepositoryItemCommit RepositoryItemKind = "commit"
	RepositoryItemBranch RepositoryItemKind = "branch"
)

// RepositoryItem names a number, a commit or a head branch within one repository.
type RepositoryItem struct {
	Kind RepositoryItemKind
	ID   string
}

// RepositoryItemUse discloses no protected claim identity.
type RepositoryItemUse struct {
	Hidden bool
	// UnobservedKind says a Dispatch issue links this number, the caller sees every linking issue,
	// Dispatch stores no evidence of whether the number is a pull request or a GitHub issue, and
	// the caller does not see every project. /pulls/N refuses it as missing; /issues/N decides from
	// GitHub's own body.
	UnobservedKind bool
	// EveryProject says that no project is hidden from the caller, so no answer needs to be judged by
	// where GitHub took it from.
	EveryProject bool
}

// RepositoryItemGate applies the same item decision after each external wait.
type RepositoryItemGate func(context.Context, string, RepositoryItem) (RepositoryItemUse, error)

// BrowserRepositoryItemGate binds item admission to the signed-in person's fresh grants.
func BrowserRepositoryItemGate(deps Deps) func(string) RepositoryItemGate {
	s := &server{deps: deps}
	return func(login string) RepositoryItemGate {
		return func(ctx context.Context, repository string, item RepositoryItem) (RepositoryItemUse, error) {
			ctx = s.browserRepositoryContext(ctx, login)
			return s.repositoryItemUse(ctx, model.BrowserActor(login), repository, item)
		}
	}
}

// repositoryItemUse reads nothing about the item for a full member who sees every project, since nothing is hidden from
// them. A limited member who sees every project still gets only the pull requests of its issues.
func (s *server) repositoryItemUse(ctx context.Context, caller model.Actor, repository string, item RepositoryItem) (RepositoryItemUse, error) {
	pool, err := s.readyPool()
	if err != nil {
		return RepositoryItemUse{}, err
	}
	ctx = withRequestViewer(ctx, caller)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return RepositoryItemUse{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return RepositoryItemUse{}, err
	}
	if viewer.EveryProject && viewer.Open {
		return RepositoryItemUse{EveryProject: true}, nil
	}
	var use RepositoryItemUse
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsRepositoryReferences, func(q store.Queryer) error {
		got, err := delivery.ReadGitHubItemUse(ctx, q, repository, string(item.Kind), item.ID, viewer.Sees, viewer.EveryProject, viewer.Open)
		if err != nil {
			return err
		}
		use = RepositoryItemUse{Hidden: got.Hidden, UnobservedKind: got.UnobservedKind, EveryProject: viewer.EveryProject}
		return nil
	})
	return use, err
}

// ObservedPullRequestQueuer records that number of repository (owner/name) is a pull request whose
// words Dispatch has not read, so that they are read.
type ObservedPullRequestQueuer func(ctx context.Context, repository string, number int) error

// BrowserObservedPullRequestQueuer returns the queue of each person signed in with a browser. Only
// this write takes the rule that stores pull requests: the proxy's reads declare none that writes.
func BrowserObservedPullRequestQueuer(deps Deps) func(string) ObservedPullRequestQueuer {
	s := &server{deps: deps}
	return func(login string) ObservedPullRequestQueuer {
		return func(ctx context.Context, repository string, number int) error {
			ctx = withRequestViewer(s.requestContext(ctx), model.BrowserActor(login))
			ctx = store.WithOwnerRules(ctx, "the GitHub proxy", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerStoresPullRequestHeads})
			tx, err := s.begin(ctx)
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

func (s *server) browserRepositoryContext(ctx context.Context, login string) context.Context {
	ctx = withRequestViewer(s.requestContext(ctx), model.BrowserActor(login))
	return store.WithOwnerRules(ctx, "the GitHub proxy", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences, store.OwnerReadsGitHubFactSettings, store.OwnerReadsGitHubFactIntegrity, store.OwnerReadsCILaneEvidence})
}

// BrowserRepositoryReadContext returns ctx carrying the person signed in as login and the owner rules
// of the GitHub proxy, so a stored answer is read as that person, at the grants of its own snapshot.
func BrowserRepositoryReadContext(ctx context.Context, deps Deps, login string) context.Context {
	return (&server{deps: deps}).browserRepositoryContext(ctx, login)
}

// LoggedRepositoryFault retains diagnostic classes without database row values.
func LoggedRepositoryFault(err error) slog.Value { return docs.LoggedFault(err) }
