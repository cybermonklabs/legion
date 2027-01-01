package github

import (
	"context"

	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) snippetReader(w http.ResponseWriter, r *http.Request, caller model.Actor, human bool) (githubauthority.Reader, githubapp.Credential, error) {
	var reader githubauthority.Reader
	if !human || s.Deps.GitHubConnections == nil {
		return reader, githubapp.Credential{}, nil
	}
	c, found, err := s.linkedConnection(r, caller)
	if err != nil || !found {
		return reader, githubapp.Credential{}, err
	}
	if c.State == store.GitHubConnected && accessExpired(c) && s.Deps.GitHubOAuth != nil {
		httpanswer.DeclareReadBound(w, snippetRefreshReadBound)
		endWait := s.TimeGitHubSnippetWait(snippetWaitRefresh)
		c, err = s.Deps.GitHubConnections.Refresh(r.Context(), c, declaringProvider{s.Deps.GitHubOAuth, w})
		endWait()
		if err != nil {
			slog.Warn("dispatch: a linked GitHub account's token was not refreshed",
				append([]any{"github_user_id", c.GitHubUserID, "state", c.State}, apirefusal.LogFields(err)...)...)
		}
	}
	reader.Key, reader.TokenExpiresAt = c.ReaderKey, c.AccessExpiresAt
	if c.State != store.GitHubConnected || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	stop := core.AuthTimeOf(r.Context()).Span()
	token, err := s.Deps.GitHubConnections.AccessToken(r.Context(), c)
	stop()
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

type declaringProvider struct {
	store.GitHubProvider
	w http.ResponseWriter
}

func (p declaringProvider) Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error) {
	httpanswer.DeclareReadBound(p.w, snippetRefreshReadBound)
	return p.GitHubProvider.Refresh(ctx, refreshToken)
}

func snippetAuthority(ctx context.Context, backing store.GitHubSnippets, repository string, reader githubauthority.Reader) (store.GitHubAuthority, error) {
	defer core.AuthTimeOf(ctx).Span()()
	return backing.Authority(ctx, repository, reader)
}

func accessExpired(c store.GitHubConnection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

func (s *Server) linkedConnection(r *http.Request, caller model.Actor) (store.GitHubConnection, bool, error) {
	defer core.AuthTimeOf(r.Context()).Span()()
	principal, found, _, err := s.BrowserPrincipal(r, caller.ID)
	if err != nil || !found {
		return store.GitHubConnection{}, false, err
	}
	c, err := s.Deps.GitHubConnections.Get(r.Context(), principal)
	return c, err == nil, err
}

func (s *Server) currentSnippetReader(ctx context.Context, reader githubauthority.Reader) (githubauthority.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	c, err := s.Deps.GitHubConnections.Get(ctx, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		return reader, err
	}
	if c.State != store.GitHubConnected || c.ReaderKey != reader.Key {
		reader.Linked = false
	}
	reader.TokenExpiresAt = c.AccessExpiresAt
	return reader, nil
}

func (s *Server) recheckSnippetAuthority(ctx context.Context, pool *store.Pool, repository, owner, name string, reader githubauthority.Reader, as githubapp.Credential, want githubauthority.Verdict) error {
	key := "visibility " + repository
	if want == githubauthority.AskProof {
		key = "proof " + repository + " " + core.GitHubReaderReadKey(reader.Key)
	}
	_, err := s.GithubSnippets.Shared(ctx, key+" "+core.GitHubReaderReadKey(reader.Key),
		func() (core.GitHubSnippetFile, bool, error) { return core.GitHubSnippetFile{}, false, nil },
		func(core.GitHubSnippetFile, error) {}, func(ctx context.Context) (core.GitHubSnippetFile, error) {
			backing := store.GitHubSnippets{Pool: pool}
			for {
				a, err := backing.Authority(ctx, repository, reader)
				if err != nil {
					return core.GitHubSnippetFile{}, err
				}
				if verdict, _ := githubauthority.Judge(a.State); verdict != want {
					return core.GitHubSnippetFile{}, nil
				}
				claim, won, err := backing.Claim(ctx, repository, store.GitHubCacheKey(key))
				if err != nil {
					core.ReleaseGitHubSnippetClaim(ctx, backing, claim)
					return core.GitHubSnippetFile{}, err
				}
				if !won {
					if err := s.GithubSnippets.WaitForClaim(ctx, key); err != nil {
						return core.GitHubSnippetFile{}, err
					}
					continue
				}
				a, err = backing.Authority(ctx, repository, reader)
				if err != nil {
					core.ReleaseGitHubSnippetClaim(ctx, backing, claim)
					return core.GitHubSnippetFile{}, err
				}
				if verdict, _ := githubauthority.Judge(a.State); verdict != want {
					core.ReleaseGitHubSnippetClaim(ctx, backing, claim)
					return core.GitHubSnippetFile{}, nil
				}
				credential := as
				if want == githubauthority.AskVisibility {
					token, tokenErr := s.Deps.GitHub.RepositoryToken(ctx, owner, name)
					if tokenErr == nil {
						credential = githubapp.InstallationCredential(token)
					} else if !reader.Linked {
						core.ReleaseGitHubSnippetClaim(ctx, backing, claim)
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
					publication.Decision = &githubauthority.Decision{DecidedAt: claim.StartedAt, Generation: a.Generation}
				}
				published, err := backing.Publish(ctx, claim, publication)
				if err != nil {
					core.ReleaseGitHubSnippetClaim(ctx, backing, claim)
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
