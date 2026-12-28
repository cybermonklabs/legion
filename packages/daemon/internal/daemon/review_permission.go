package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const reviewPermissionTTL = 5 * time.Minute

type permissionKey struct{ repository, login string }

func (w *workflowRuntime) reviewerCanWrite(ctx context.Context, review intake.PullRequestReview) (bool, error) {
	if review.Author == w.reviewAppLogin {
		return false, nil
	}
	repository, recorded, err := w.reviewedRepository(ctx, review)
	if err != nil {
		return false, err
	}
	if !recorded {
		return false, nil
	}
	key := permissionKey{repository: strings.ToLower(repository.String()), login: strings.ToLower(review.Author)}
	if w.noWriteAccess(key) {
		return false, nil
	}
	if left := w.rateLimitLeft(); left > 0 {
		return false, rateLimitRefusal(left, fmt.Sprintf("read %s's permission on %s", review.Author, repository.String()))
	}
	canWrite, err := w.readPermission(ctx, repository, review.Author)
	if err != nil {
		return false, err
	}
	if !canWrite {
		w.keepNoWriteAccess(key)
	}
	return canWrite, nil
}

func (w *workflowRuntime) reviewedRepository(ctx context.Context, review intake.PullRequestReview) (repository ghrepo.Repository, recorded bool, err error) {
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = ghrepo.Under(w.repositories.renames, review.Repo, func(name string) (bool, error) {
			return record.PullRequestRecorded(ctx, tx, name, review.Number)
		})
		return err
	}); err != nil {
		return ghrepo.Repository{}, false, fmt.Errorf("read the record of pull request %s#%d: %w", review.Repo, review.Number, err)
	}
	if !recorded && !intake.ResolvingKeptReview(ctx) {
		return ghrepo.Repository{}, false, nil
	}
	repository, err = ghrepo.Parse("the review's repository", review.Repo)
	if err != nil {
		return ghrepo.Repository{}, false, err
	}
	return repository, true, nil
}

func rateLimitRefusal(left time.Duration, what string) *intake.RetryLater {
	return &intake.RetryLater{After: left,
		Err: fmt.Errorf("%s: GitHub's rate limit stands for another %s, so this read was not made", what, left)}
}

func (w *workflowRuntime) tokenRefused(repository ghrepo.Repository, lease appauth.Lease, err error) error {
	if age := time.Since(lease.Minted); age < tokenAcceptWindow {
		return &intake.RetryLater{After: tokenAcceptWindow - age,
			Err: fmt.Errorf("GitHub has not yet accepted the review App's token minted %s ago, tried again once it is %s old: %w", age.Round(time.Millisecond), tokenAcceptWindow, err)}
	}
	w.forget.Forget(appauth.Review, repository.Owner())
	return &intake.RetryLater{After: tokenRefusedWait,
		Err: fmt.Errorf("GitHub refused the review App's token, which is minted again: %w", err)}
}

const tokenAcceptWindow = 5 * time.Second

const tokenRefusedWait = 5 * time.Second

func (w *workflowRuntime) reviewAppClient(ctx context.Context, repository ghrepo.Repository) (githubrest.Client, appauth.Lease, ghrepo.Repository, error) {
	serving := w.repositories.serving(repository)
	lease, err := w.tokens.Token(ctx, appauth.Review, serving.Owner())
	if err != nil {
		if appauth.Pending(err) {
			return githubrest.Client{}, appauth.Lease{}, serving, &intake.RetryLater{After: time.Minute,
				Err: fmt.Errorf("mint the review App token for %s: its token_command's grant waits, retry in %s: %w", serving, time.Minute, err)}
		}
		var transient *appauth.TransientError
		if errors.As(err, &transient) {
			w.holdRateLimit(time.Minute)
			return githubrest.Client{}, appauth.Lease{}, serving, &intake.RetryLater{After: time.Minute,
				Err: fmt.Errorf("mint the review App token for %s: a transient failure minting it, retry in %s: %w", serving, time.Minute, err)}
		}
		return githubrest.Client{}, appauth.Lease{}, serving, fmt.Errorf("mint the review App token for %s: %w", serving, err)
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(w.githubAPI, serving)}, lease, serving, nil
}

func (w *workflowRuntime) readPermission(ctx context.Context, repository ghrepo.Repository, login string) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerReviewPermission)
	client, lease, repository, err := w.reviewAppClient(ctx, repository)
	if errors.Is(err, appauth.ErrNotInstalled) {
		w.log.Error("workflow: the review App is not installed on the owner GitHub holds the review's repository under, so the review decides nothing; install the review App there for its reviews to decide a round",
			"app", appauth.Review, "installation_owner", repository.Owner(), "repo", repository.String(), "login", login, "error", err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var answer struct {
		Permission string `json:"permission"`
		User       struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
	}
	if err := client.Get(ctx, "/collaborators/"+url.PathEscape(login)+"/permission", &answer); err != nil {
		var refused *githubrest.Answer
		if !errors.As(err, &refused) {
			return false, fmt.Errorf("read %s's permission on %s: %w", login, repository.String(), err)
		}
		switch {
		case refused.RateLimited:
			wait := w.rateLimitWait(refused)
			w.holdRateLimit(wait)
			return false, &intake.RetryLater{After: wait,
				Err: fmt.Errorf("read %s's permission on %s: GitHub's rate limit, retry in %s: %w", login, repository.String(), wait, err)}
		case refused.Status == http.StatusNotFound:
			w.log.Info("workflow: GitHub gives the review's author no write access to the repository",
				"repo", repository.String(), "login", login, "status", refused.Status)
			return false, nil
		case refused.Status == http.StatusForbidden:
			w.log.Error("workflow: GitHub refuses the review App's installation a review author's repository permission, so the review decides nothing; while the installation may not read the repository's collaborators, no review but the review App's decides a round",
				"app", appauth.Review, "bot", lease.Identity.Name, "installation_owner", repository.Owner(), "repo", repository.String(), "login", login, "status", refused.Status, "body", refused.Body)
			return false, nil
		case refused.Status == http.StatusUnauthorized:
			return false, w.tokenRefused(repository, lease, fmt.Errorf("read %s's permission on %s: %w", login, repository.String(), err))
		}
		return false, fmt.Errorf("read %s's permission on %s: %w", login, repository.String(), err)
	}
	if !strings.EqualFold(answer.User.Login, login) {
		w.log.Warn("workflow: GitHub answered the repository permission of another account than the review's author, so the review decides nothing",
			"repo", repository.String(), "login", login, "answered_login", answer.User.Login, "permission", answer.Permission)
		return false, nil
	}
	if w.oneApp && answer.User.Type != "User" {
		w.log.Info("workflow: GitHub gives the review's author no person's account, and under github_apps.one_app_for_both_roles only a person's review decides a round",
			"repo", repository.String(), "login", login, "type", answer.User.Type, "permission", answer.Permission)
		return false, nil
	}
	if answer.Permission != "admin" && answer.Permission != "write" {
		w.log.Info("workflow: GitHub gives the review's author no write access to the repository",
			"repo", repository.String(), "login", login, "permission", answer.Permission)
		return false, nil
	}
	return true, nil
}

func (w *workflowRuntime) noWriteAccess(key permissionKey) bool {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	return time.Now().Before(w.permissions[key])
}

func (w *workflowRuntime) keepNoWriteAccess(key permissionKey) {
	ttl := w.permissionTTL
	if ttl == 0 {
		ttl = reviewPermissionTTL
	}
	now := time.Now()
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	if w.permissions == nil {
		w.permissions = map[permissionKey]time.Time{}
	}
	for cached, until := range w.permissions {
		if !now.Before(until) {
			delete(w.permissions, cached)
		}
	}
	w.permissions[key] = now.Add(ttl)
}

func (w *workflowRuntime) rateLimitLeft() time.Duration {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	return time.Until(w.limitedUntil)
}

func (w *workflowRuntime) rateLimitWait(refused *githubrest.Answer) time.Duration {
	wait, _ := refused.Limit.WaitAt(w.clockNow())
	return wait
}

func (w *workflowRuntime) holdRateLimit(after time.Duration) {
	until := time.Now().Add(after)
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	if until.After(w.limitedUntil) {
		w.limitedUntil = until
	}
}
