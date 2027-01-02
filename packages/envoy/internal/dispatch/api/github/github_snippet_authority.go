package github

import (
	"context"

	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) snippetConnection(w http.ResponseWriter, r *http.Request, caller model.Actor, human bool) (c dispatchgithub.Connection, waited bool, err error) {
	if !human || s.Deps.GitHubConnections == nil {
		return dispatchgithub.Connection{}, false, nil
	}
	c, found, err := s.linkedConnection(r, caller)
	if err != nil || !found {
		return dispatchgithub.Connection{}, false, err
	}
	if c.State != dispatchgithub.Connected || !accessExpired(c) || s.Deps.GitHubOAuth == nil {
		return c, false, nil
	}
	httpanswer.DeclareReadBound(w, snippetRefreshReadBound)
	endWait := s.TimeGitHubSnippetWait(snippetWaitRefresh)
	c, err = s.Deps.GitHubConnections.Refresh(r.Context(), c, declaringProvider{s.Deps.GitHubOAuth, w})
	endWait()
	if err != nil {
		slog.Warn("dispatch: a linked GitHub account's token was not refreshed",
			append([]any{"github_user_id", c.GitHubUserID, "state", c.State}, apirefusal.LogFields(err)...)...)
	}
	return c, true, nil
}

func (s *Server) snippetReader(ctx context.Context, c dispatchgithub.Connection) (dispatchgithub.Reader, githubapp.Credential, error) {
	reader := dispatchgithub.Reader{Key: c.ReaderKey, TokenExpiresAt: c.AccessExpiresAt}
	if c.State != dispatchgithub.Connected || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	stop := core.AuthTimeOf(ctx).Span()
	token, err := s.Deps.GitHubConnections.AccessToken(ctx, s.StoreOf(ctx).Pool, c)
	stop()
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

type declaringProvider struct {
	dispatchgithub.Provider
	w http.ResponseWriter
}

func (p declaringProvider) Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error) {
	httpanswer.DeclareReadBound(p.w, snippetRefreshReadBound)
	return p.Provider.Refresh(ctx, refreshToken)
}

func snippetAuthority(ctx context.Context, pool *store.Pool, repository string, reader dispatchgithub.Reader) (dispatchgithub.RepositoryAuthority, error) {
	defer core.AuthTimeOf(ctx).Span()()
	return dispatchgithub.Authority(ctx, pool, repository, reader)
}

func accessExpired(c dispatchgithub.Connection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

func (s *Server) linkedConnection(r *http.Request, caller model.Actor) (dispatchgithub.Connection, bool, error) {
	defer core.AuthTimeOf(r.Context()).Span()()
	principal, found, _, err := s.BrowserPrincipal(r, caller.ID)
	if err != nil || !found {
		return dispatchgithub.Connection{}, false, err
	}
	c, err := s.Deps.GitHubConnections.AccountOn(r.Context(), s.StoreOf(r.Context()).Pool, principal)
	return c, err == nil, err
}

func (s *Server) currentSnippetReader(ctx context.Context, reader dispatchgithub.Reader) (dispatchgithub.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	c, err := s.Deps.GitHubConnections.AccountOn(ctx, s.StoreOf(ctx).Pool, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		return reader, err
	}
	if c.State != dispatchgithub.Connected || c.ReaderKey != reader.Key {
		reader.Linked = false
	}
	reader.TokenExpiresAt = c.AccessExpiresAt
	return reader, nil
}

func (s *Server) recheckSnippetAuthority(ctx context.Context, pool *store.Pool, repository, owner, name string, reader dispatchgithub.Reader, as githubapp.Credential, want dispatchgithub.Verdict) error {
	key := "visibility " + repository
	if want == dispatchgithub.AskProof {
		key = "proof " + repository + " " + core.GitHubReaderReadKey(reader.Key)
	}
	_, err := s.GithubSnippets.Shared(ctx, key+" "+core.GitHubReaderReadKey(reader.Key),
		func() (core.GitHubSnippetFile, bool, error) { return core.GitHubSnippetFile{}, false, nil },
		func(core.GitHubSnippetFile, error) {}, func(ctx context.Context) (core.GitHubSnippetFile, error) {
			for {
				a, err := dispatchgithub.Authority(ctx, pool, repository, reader)
				if err != nil {
					return core.GitHubSnippetFile{}, err
				}
				if verdict, _ := dispatchgithub.Judge(a.State); verdict != want {
					return core.GitHubSnippetFile{}, nil
				}
				claim, won, err := dispatchgithub.Claim(ctx, pool, repository, dispatchgithub.CacheKey(key))
				if err != nil {
					core.ReleaseGitHubSnippetClaim(ctx, pool, claim)
					return core.GitHubSnippetFile{}, err
				}
				if !won {
					if err := s.GithubSnippets.WaitForClaim(ctx, key); err != nil {
						return core.GitHubSnippetFile{}, err
					}
					continue
				}
				a, err = dispatchgithub.Authority(ctx, pool, repository, reader)
				if err != nil {
					core.ReleaseGitHubSnippetClaim(ctx, pool, claim)
					return core.GitHubSnippetFile{}, err
				}
				if verdict, _ := dispatchgithub.Judge(a.State); verdict != want {
					core.ReleaseGitHubSnippetClaim(ctx, pool, claim)
					return core.GitHubSnippetFile{}, nil
				}
				credential := as
				if want == dispatchgithub.AskVisibility {
					token, tokenErr := s.Deps.GitHub.RepositoryToken(ctx, owner, name)
					if tokenErr == nil {
						credential = githubapp.InstallationCredential(token)
					} else if !reader.Linked {
						core.ReleaseGitHubSnippetClaim(ctx, pool, claim)
						return core.GitHubSnippetFile{}, tokenErr
					}
				}
				repo, fetchErr := s.Deps.GitHub.RepositoryAuthority(ctx, credential, owner, name)
				var limited *githubapp.RateLimitError
				if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
					repo, fetchErr = s.Deps.GitHub.RepositoryAuthorityREST(ctx, credential, owner, name)
				}
				publication := core.GitHubSnippetPublication(claim, a.Generation, reader, credential, repo, fetchErr)
				if credential.GitHubUserID() == 0 && errors.Is(fetchErr, githubapp.ErrRepositoryUnreadable) {
					publication.Decision = &dispatchgithub.Decision{DecidedAt: claim.StartedAt, Generation: a.Generation}
				}
				published, err := dispatchgithub.Publish(ctx, pool, claim, publication)
				if err != nil {
					core.ReleaseGitHubSnippetClaim(ctx, pool, claim)
					return core.GitHubSnippetFile{}, err
				}
				if !published {
					continue
				}
				return core.GitHubSnippetFile{}, fetchErr
			}
		})
	return err
}
