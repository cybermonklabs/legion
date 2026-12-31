package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) askGitHub(ctx context.Context, repo string, item githubapi.RepositoryItem, ask func(id string) error) (unread, err error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) || viewer.EveryProject {
		return ask(item.ID), nil
	}
	if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		return err, nil
	}
	standIn := standInFor(item)
	for asked := ""; ; {
		hidden, closed, err := s.judgeGitHubItem(ctx, repo, item)
		if err != nil {
			return nil, err
		}
		if closed {
			return fmt.Errorf("%w on %s", githubapp.ErrNoInstallation, repo), nil
		}
		id := item.ID
		if hidden {
			id = standIn
		}
		if id == asked {
			return unread, nil
		}
		asked = id
		if unread = ask(id); unread != nil && hidden {
			unread = standInError{unread, standIn, item.ID}
		}
	}
}

func standInFor(item githubapi.RepositoryItem) string {
	switch item.Kind {
	case githubapi.RepositoryItemCommit:
		return standInCommit(item.ID)
	case githubapi.RepositoryItemBranch:
		return "stand-in-" + rand.Text()
	default:
		return strconv.Itoa(math.MaxInt32)
	}
}

func (s *server) judgeGitHubItem(ctx context.Context, repo string, item githubapi.RepositoryItem) (hidden, closed bool, err error) {
	lazy, carried := ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer)
	if !carried {
		return false, false, core.ErrNoRequestViewer
	}
	if item.Kind != githubapi.RepositoryItemBranch {
		opened, err := s.opensRepository(ctx, repo)
		if err != nil || !opened {
			return false, true, err
		}
		use, err := s.repositoryUse(ctx, lazy.Caller, repo)
		if err != nil || use.Hidden() {
			return false, true, err
		}
	}
	named, err := s.repositoryItemUse(ctx, lazy.Caller, repo, item)
	return named.Hidden || named.UnobservedKind, false, err
}

func (s *server) opensRepository(ctx context.Context, repo string) (bool, error) {
	ctx, tx, _, err := s.beginItemRead(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	facts := standingFacts{server: s}
	return facts.covers(ctx, tx, repo)
}

type standInError struct {
	error
	standIn, sent string
}

func (e standInError) Error() string { return strings.ReplaceAll(e.error.Error(), e.standIn, e.sent) }

func (e standInError) Unwrap() error { return e.error }

func (s *server) askRepositoryHoldsCommit(ctx context.Context, client *githubapp.Client, repo, sha string) (held bool, unread, err error) {
	unread, err = s.askGitHub(ctx, repo, githubapi.RepositoryItem{Kind: githubapi.RepositoryItemCommit, ID: sha}, func(id string) (err error) {
		held, err = delivery.RepositoryHoldsCommit(ctx, client, repo, id)
		return err
	})
	return held && unread == nil && err == nil, unread, err
}

func (s *server) askPullRequestOpenOrMerged(ctx context.Context, client *githubapp.Client, repo string, number int) (open bool, unread, err error) {
	unread, err = s.askGitHub(ctx, repo, githubapi.RepositoryItem{Kind: githubapi.RepositoryItemNumber, ID: strconv.Itoa(number)}, func(id string) error {
		asked, err := strconv.Atoi(id)
		if err != nil {
			return err
		}
		open, err = delivery.PullRequestOpenOrMerged(ctx, client, repo, asked)
		return err
	})
	return open && unread == nil && err == nil, unread, err
}
