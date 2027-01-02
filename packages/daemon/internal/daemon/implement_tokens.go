package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
)

type implementTokens struct {
	apps    appauth.Tokens
	serving func(ghrepo.Repository) ghrepo.Repository
}

func newImplementTokens(apps appauth.Tokens, serving func(ghrepo.Repository) ghrepo.Repository) *implementTokens {
	return &implementTokens{apps: apps, serving: serving}
}

func (t *implementTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	if t.serving != nil {
		repo = t.serving(repo)
	}
	lease, err := t.apps.ReadToken(ctx, appauth.Implement, repo.Owner())
	if err != nil {
		return "", err
	}
	return lease.Token, nil
}

func leakCheckSource(apps appauth.Tokens, githubAPI string, setting leakguard.Setting) actors.LeakCheckReader {
	if apps == nil || !setting.Configured() {
		return nil
	}
	repository := setting.Repository
	source := &leakguard.Source{Repository: repository, Token: leakCheckToken(apps, repository), API: githubAPI}
	if forgetter, ok := apps.(appauth.Forgetter); ok {
		source.Forget = func() { forgetter.Forget(appauth.Implement, repository.Owner()) }
	}
	return source
}

func leakCheckToken(apps appauth.Tokens, repository ghrepo.Repository) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		lease, err := apps.ReadToken(ctx, appauth.Implement, repository.Owner())
		switch {
		case err == nil:
			return lease.Token, nil
		case appauth.NarrowingRefused(err):
			return "", fmt.Errorf("GitHub refused the daemon's implement App the reading permissions on %s, and the daemon reads %s with no wider token: %w", repository.Owner(), repository, err)
		default:
			return "", fmt.Errorf("the daemon could not mint its read-only token for %s: %w", repository, err)
		}
	}
}
