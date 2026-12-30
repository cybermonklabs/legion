package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) snippetReader(r *http.Request, caller model.Actor, human bool) (githubauthority.Reader, githubapp.Credential, error) {
	var reader githubauthority.Reader
	if !human || s.Deps.GitHubConnections == nil {
		return reader, githubapp.Credential{}, nil
	}
	principal, found, _, err := s.BrowserPrincipal(r, caller.ID)
	if err != nil || !found {
		return reader, githubapp.Credential{}, err
	}
	c, revocation, err := s.Deps.GitHubConnections.GetForSnippet(r.Context(), principal)
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Key, reader.CachedAppOnly = c.ReaderKey, revocation.CachedAppOnly
	if revocation.Pending {
		return reader, githubapp.Credential{}, nil
	}
	if c.State == store.GitHubConnected && accessExpired(c) && s.Deps.GitHubOAuth != nil {
		if c, err = s.Deps.GitHubConnections.Refresh(r.Context(), c, s.Deps.GitHubOAuth); err != nil {
			var pending *store.GitHubRevocationPendingError
			if errors.As(err, &pending) {
				reader.Key, reader.CachedAppOnly = c.ReaderKey, pending.CachedAppOnly
				return reader, githubapp.Credential{}, nil
			}
			slog.Warn("dispatch: a linked GitHub account's token was not refreshed", "github_user_id", c.GitHubUserID, "state", c.State, "error", err)
		}
	}
	reader.Key, reader.TokenExpiresAt = c.ReaderKey, c.AccessExpiresAt
	if c.State != store.GitHubConnected || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	token, err := s.Deps.GitHubConnections.AccessToken(r.Context(), c)
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

func accessExpired(c store.GitHubConnection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

func (s *Server) currentSnippetReader(ctx context.Context, reader githubauthority.Reader) (githubauthority.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
	c, revocation, err := s.Deps.GitHubConnections.GetForSnippet(ctx, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		return reader, err
	}
	reader.CachedAppOnly = reader.CachedAppOnly || revocation.CachedAppOnly
	if revocation.Pending || c.State != store.GitHubConnected || c.ReaderKey != reader.Key {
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
				reader.CachedAppOnly = a.Reader.CachedAppOnly
				if verdict, _ := githubauthority.Judge(a.State); verdict != want {
					return core.GitHubSnippetFile{}, nil
				}
				claim, won, err := backing.Claim(ctx, repository, store.GitHubCacheKey(key))
				if err != nil {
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
					_ = backing.Release(ctx, claim)
					return core.GitHubSnippetFile{}, err
				}
				reader.CachedAppOnly = a.Reader.CachedAppOnly
				if verdict, _ := githubauthority.Judge(a.State); verdict != want {
					_ = backing.Release(ctx, claim)
					return core.GitHubSnippetFile{}, nil
				}
				credential := as
				if !a.Reader.Linked {
					credential = githubapp.Credential{}
				}
				if want == githubauthority.AskVisibility {
					token, tokenErr := s.Deps.GitHub.RepositoryToken(ctx, owner, name)
					if tokenErr == nil {
						credential = githubapp.InstallationCredential(token)
					} else {
						a, err = backing.Authority(ctx, repository, reader)
						if err != nil || !a.Reader.Linked {
							_ = backing.Release(ctx, claim)
							return core.GitHubSnippetFile{}, errors.Join(tokenErr, err)
						}
						if verdict, _ := githubauthority.Judge(a.State); verdict != want {
							_ = backing.Release(ctx, claim)
							return core.GitHubSnippetFile{}, nil
						}
					}
				}
				repo, fetchErr := s.Deps.GitHub.RepositoryAuthority(ctx, credential, owner, name)
				var limited *githubapp.RateLimitError
				if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
					a, err = backing.Authority(ctx, repository, reader)
					if err != nil || !a.Reader.Linked {
						_ = backing.Release(ctx, claim)
						return core.GitHubSnippetFile{}, err
					}
					if verdict, _ := githubauthority.Judge(a.State); verdict != want {
						_ = backing.Release(ctx, claim)
						return core.GitHubSnippetFile{}, nil
					}
					repo, fetchErr = s.Deps.GitHub.RepositoryAuthorityREST(ctx, credential, owner, name)
				}
				publication := core.GitHubSnippetPublication(claim, a.Generation, a.Reader, credential, repo, fetchErr)
				if credential.GitHubUserID() == 0 && errors.Is(fetchErr, githubapp.ErrRepositoryUnreadable) {
					publication.Decision = &githubauthority.Decision{DecidedAt: claim.StartedAt, Generation: a.Generation}
				}
				published, err := backing.Publish(ctx, claim, publication)
				if err != nil {
					_ = backing.Release(ctx, claim)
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
