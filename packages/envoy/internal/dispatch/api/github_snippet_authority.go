package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func gitHubReaderReadKey(key githubauthority.ReaderKey) string {
	encoded, _ := json.Marshal(key)
	return store.GitHubCacheKey(string(encoded))
}

func (s *server) snippetReader(r *http.Request, caller model.Actor, human bool) (githubauthority.Reader, githubapp.Credential, error) {
	var reader githubauthority.Reader
	principals, ok := s.deps.Identity.(identity.PrincipalIdentity)
	if !human || !ok || s.deps.GitHubConnections == nil {
		return reader, githubapp.Credential{}, nil
	}
	c, found, err := s.linkedConnection(r, principals, caller)
	if err != nil || !found {
		return reader, githubapp.Credential{}, err
	}
	if c.State == store.GitHubConnected && accessExpired(c) && s.deps.GitHubOAuth != nil {
		if c, err = s.deps.GitHubConnections.Refresh(r.Context(), c, s.deps.GitHubOAuth); err != nil {
			slog.Warn("dispatch: a linked GitHub account's token was not refreshed", "github_user_id", c.GitHubUserID, "state", c.State, "error", err)
		}
	}
	reader.Key, reader.TokenExpiresAt = c.ReaderKey, c.AccessExpiresAt
	if c.State != store.GitHubConnected || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	stop := authTimeOf(r.Context()).span()
	token, err := s.deps.GitHubConnections.AccessToken(r.Context(), c)
	stop()
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

func snippetAuthority(ctx context.Context, backing store.GitHubSnippets, repository string, reader githubauthority.Reader) (store.GitHubAuthority, error) {
	defer authTimeOf(ctx).span()()
	return backing.Authority(ctx, repository, reader)
}

func accessExpired(c store.GitHubConnection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

func (s *server) linkedConnection(r *http.Request, principals identity.PrincipalIdentity, caller model.Actor) (store.GitHubConnection, bool, error) {
	defer authTimeOf(r.Context()).span()()
	principal, found, err := principals.Principal(r, caller.ID)
	if err != nil || !found {
		return store.GitHubConnection{}, false, err
	}
	c, err := s.deps.GitHubConnections.Get(r.Context(), principal)
	return c, err == nil, err
}

func (s *server) currentSnippetReader(ctx context.Context, reader githubauthority.Reader) (githubauthority.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
	defer authTimeOf(ctx).span()()
	c, err := s.deps.GitHubConnections.Get(ctx, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		return reader, err
	}
	if c.State != store.GitHubConnected || c.ReaderKey != reader.Key {
		reader.Linked = false
	}
	reader.TokenExpiresAt = c.AccessExpiresAt
	return reader, nil
}

func (c *gitHubSnippetFiles) waitForClaim(ctx context.Context, key string) error {
	if c.lost != nil {
		c.lost(key)
	}
	return clock.Real().Sleep(ctx, 25*time.Millisecond)
}

func gitHubSnippetPublication(claim store.GitHubReadClaim, generation int64, reader githubauthority.Reader, as githubapp.Credential, repo githubapp.Repository, err error) store.GitHubPublication {
	result := store.GitHubPublication{Generation: generation, RepositoryID: repo.ID}
	if repo.ID > 0 {
		visibility, _ := githubauthority.ParseVisibility(repo.Visibility)
		result.Decision = &githubauthority.Decision{Visibility: visibility, DecidedAt: claim.StartedAt, Generation: generation}
		if as.GitHubUserID() != 0 && reader.Linked && (visibility == githubauthority.Private || visibility == githubauthority.Internal) {
			result.Reader = &reader.Key
			result.Proof = &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt}
		}
	} else if as.GitHubUserID() != 0 && reader.Linked && errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		result.Reader = &reader.Key
		result.Proof = &githubauthority.Proof{MadeAt: claim.StartedAt}
	}
	return result
}

func (s *server) recheckSnippetAuthority(ctx context.Context, pool *store.Pool, repository, owner, name string, reader githubauthority.Reader, as githubapp.Credential, want githubauthority.Verdict) error {
	key := "visibility " + repository
	if want == githubauthority.AskProof {
		key = "proof " + repository + " " + gitHubReaderReadKey(reader.Key)
	}
	_, err := s.githubSnippets.shared(ctx, key+" "+gitHubReaderReadKey(reader.Key),
		func() (gitHubSnippetFile, bool, error) { return gitHubSnippetFile{}, false, nil },
		func(gitHubSnippetFile, error) {}, func(ctx context.Context) (gitHubSnippetFile, error) {
			backing := store.GitHubSnippets{Pool: pool}
			for {
				a, err := backing.Authority(ctx, repository, reader)
				if err != nil {
					return gitHubSnippetFile{}, err
				}
				if verdict, _ := githubauthority.Judge(a.State); verdict != want {
					return gitHubSnippetFile{}, nil
				}
				claim, won, err := backing.Claim(ctx, repository, store.GitHubCacheKey(key))
				if err != nil {
					return gitHubSnippetFile{}, err
				}
				if !won {
					if err := s.githubSnippets.waitForClaim(ctx, key); err != nil {
						return gitHubSnippetFile{}, err
					}
					continue
				}
				a, err = backing.Authority(ctx, repository, reader)
				if err != nil {
					_ = backing.Release(ctx, claim)
					return gitHubSnippetFile{}, err
				}
				if verdict, _ := githubauthority.Judge(a.State); verdict != want {
					_ = backing.Release(ctx, claim)
					return gitHubSnippetFile{}, nil
				}
				credential := as
				if want == githubauthority.AskVisibility {
					token, tokenErr := s.deps.GitHub.RepositoryToken(ctx, owner, name)
					if tokenErr == nil {
						credential = githubapp.InstallationCredential(token)
					} else if !reader.Linked {
						_ = backing.Release(ctx, claim)
						return gitHubSnippetFile{}, tokenErr
					}
				}
				repo, fetchErr := s.deps.GitHub.RepositoryAuthority(ctx, credential, owner, name)
				var limited *githubapp.RateLimitError
				if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
					repo, fetchErr = s.deps.GitHub.RepositoryAuthorityREST(ctx, credential, owner, name)
				}
				publication := gitHubSnippetPublication(claim, a.Generation, reader, credential, repo, fetchErr)
				if credential.GitHubUserID() == 0 && errors.Is(fetchErr, githubapp.ErrRepositoryUnreadable) {
					publication.Decision = &githubauthority.Decision{DecidedAt: claim.StartedAt, Generation: a.Generation}
				}
				published, err := backing.Publish(ctx, claim, publication)
				if err != nil {
					_ = backing.Release(ctx, claim)
					return gitHubSnippetFile{}, err
				}
				if !published {
					continue
				}
				return gitHubSnippetFile{}, fetchErr
			}
		})
	return err
}
