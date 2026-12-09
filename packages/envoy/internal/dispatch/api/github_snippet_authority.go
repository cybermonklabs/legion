package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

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

// snippetReader is the linked reader of caller, as optionalActor resolved the request's caller,
// where it is a person at a browser (human): the connection of the verified principal that
// browser's own credential names for that person (identity.PrincipalIdentity's Principal), read
// without signing the person in again. It never derives a principal from an email, an actor's
// owner or a bearer token. A connected connection whose access token has expired is refreshed
// first (store.GitHubConnections.Refresh, one process at a time across replicas), and the reader
// is the connection the refresh left: linked under the new token generation, or not linked where
// the refresh ended the connection (reconnect_required) or could not reach GitHub. A server with
// no GitHub OAuth client refreshes nothing, and an expired token links no reader.
func (s *server) snippetReader(r *http.Request, caller model.Actor, human bool) (githubauthority.Reader, githubapp.Credential, error) {
	var reader githubauthority.Reader
	principals, ok := s.deps.Identity.(identity.PrincipalIdentity)
	if !human || !ok || s.deps.GitHubConnections == nil {
		return reader, githubapp.Credential{}, nil
	}
	principal, found, err := principals.Principal(r, caller.ID)
	if err != nil || !found {
		return reader, githubapp.Credential{}, err
	}
	c, err := s.deps.GitHubConnections.Get(r.Context(), principal)
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	if c.State == "connected" && accessExpired(c) && s.deps.GitHubOAuth != nil {
		if c, err = s.deps.GitHubConnections.Refresh(r.Context(), c, s.deps.GitHubOAuth); err != nil {
			slog.Warn("dispatch: a linked GitHub account's token was not refreshed", "github_user_id", c.GitHubUserID, "state", c.State, "error", err)
		}
	}
	reader.Key, reader.TokenExpiresAt = c.ReaderKey, c.AccessExpiresAt
	if c.State != "connected" || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	token, err := s.deps.GitHubConnections.AccessToken(r.Context(), c)
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

// accessExpired reports whether c's access token has expired by the database's clock as c was
// read: never for a token that does not expire.
func accessExpired(c store.GitHubConnection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

// currentSnippetReader ends an in-flight grant if its initiating connection changed.
func (s *server) currentSnippetReader(ctx context.Context, reader githubauthority.Reader) (githubauthority.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
	c, err := s.deps.GitHubConnections.Get(ctx, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		return reader, err
	}
	if c.State != "connected" || c.ReaderKey != reader.Key {
		reader.Linked = false
	}
	reader.TokenExpiresAt = c.AccessExpiresAt
	return reader, nil
}

// waitForClaim waits before a request that lost the claim on the read named key reads again.
func (c *gitHubSnippetFiles) waitForClaim(ctx context.Context, key string) error {
	if c.lost != nil {
		c.lost(key)
	}
	timer := time.NewTimer(25 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// gitHubSnippetPublication stores only evidence the credential actually established. A PUBLIC
// answer never creates a proof. A user's denied read never changes shared repository visibility.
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

// recheckSnippetAuthority coalesces checks by repository and, for a proof, by the complete reader
// key. Claim acquisition and publication use separate short database transactions around HTTP.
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
				// An App's definitive absence is a short repository denial on an authority recheck.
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
