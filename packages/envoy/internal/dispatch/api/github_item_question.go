package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// askGitHub puts a question about item of repo to GitHub for the caller of ctx. ask gets the item's ID, or one that
// nobody has where the caller may not know of the item. Only GitHub's answer to such an ID is the answer of a missing
// item everywhere, also where the App cannot read the repository. A repository closed to the caller answers as one
// without the App, unasked. The access can end while GitHub answers, so the item is judged again before its answer counts.
//
// unread is why GitHub gave no answer. err is a failure of Dispatch's own reads, which must not pass for one of GitHub's.
func (s *server) askGitHub(ctx context.Context, repo string, item RepositoryItem, ask func(id string) error) (unread, err error) {
	if viewer := viewerOrNobody(ctx, true); access.SeesEveryRow(viewer) || viewer.EveryProject {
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

func standInFor(item RepositoryItem) string {
	switch item.Kind {
	case RepositoryItemCommit:
		return standInCommit(item.ID)
	case RepositoryItemBranch:
		return "stand-in-" + rand.Text()
	default:
		return strconv.Itoa(math.MaxInt32)
	}
}

// judgeGitHubItem says whether the caller of ctx may not know of item, and whether repo is closed to them. The caller's own link
// makes repositoryUse call a repository readable, so that gate only adds the repositories that a stored rename closes.
// A branch is asked for to make repo a source of the caller's project, which opens it, so there the branch alone is judged.
func (s *server) judgeGitHubItem(ctx context.Context, repo string, item RepositoryItem) (hidden, closed bool, err error) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return false, false, errNoRequestViewer
	}
	if item.Kind != RepositoryItemBranch {
		opened, err := s.opensRepository(ctx, repo)
		if err != nil || !opened {
			return false, true, err
		}
		use, err := s.repositoryUse(ctx, lazy.caller, repo)
		if err != nil || use.Hidden() {
			return false, true, err
		}
	}
	named, err := s.repositoryItemUse(ctx, lazy.caller, repo, item)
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

// standInError names the ID that the caller sent where GitHub's error names the stand-in, which would show that the
// item is hidden.
type standInError struct {
	error
	standIn, sent string
}

func (e standInError) Error() string { return strings.ReplaceAll(e.error.Error(), e.standIn, e.sent) }

func (e standInError) Unwrap() error { return e.error }

func (s *server) askRepositoryHoldsCommit(ctx context.Context, client *githubapp.Client, repo, sha string) (held bool, unread, err error) {
	unread, err = s.askGitHub(ctx, repo, RepositoryItem{Kind: RepositoryItemCommit, ID: sha}, func(id string) (err error) {
		held, err = delivery.RepositoryHoldsCommit(ctx, client, repo, id)
		return err
	})
	return held && unread == nil && err == nil, unread, err
}

func (s *server) askPullRequestOpenOrMerged(ctx context.Context, client *githubapp.Client, repo string, number int) (open bool, unread, err error) {
	unread, err = s.askGitHub(ctx, repo, RepositoryItem{Kind: RepositoryItemNumber, ID: strconv.Itoa(number)}, func(id string) error {
		asked, err := strconv.Atoi(id)
		if err != nil {
			return err
		}
		open, err = delivery.PullRequestOpenOrMerged(ctx, client, repo, asked)
		return err
	})
	return open && unread == nil && err == nil, unread, err
}
