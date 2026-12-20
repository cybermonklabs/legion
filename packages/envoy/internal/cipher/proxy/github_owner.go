// packages/envoy/internal/cipher/proxy/github_owner.go
// Who owns a repository GitHub knows by id, as the chooser asks GitHub for a node id's repository
// (githubOwnerLookup), and the pod's cache of GitHub's answers (githubOwnerCache).
package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

// maxOwnerAnswer is the most of GitHub's answer to one owner lookup the chooser reads: a
// repository's object is a few kilobytes.
const maxOwnerAnswer = 1 << 20

// githubOwnerCache is the pod's answers to the owner lookups GitHub answered 200: each repository
// id's full name, and a digest of each token it was answered under. An answer is used again only
// for a grant holding one of those tokens, so a repository's name reaches only a grant whose own
// token GitHub showed it, rather than any grant of the pod that names its id, or one whose secret
// has the same name but a token that reaches less. A secret's next token, as an installation's
// is each hour, asks once again. It holds no 404: a repository nobody could read is asked again
// at each call naming it, since a grant's next token may reach it. The pod holds it until it is
// rolled; a repository GitHub moves to another owner meanwhile is sent under its old owner's
// secret, whose token GitHub then refuses. Its zero value is ready, so Server holds one with no
// setup.
type githubOwnerCache struct {
	mu     sync.Mutex
	owners map[int64]githubOwner
}

// githubOwner is one answer githubOwnerCache holds: the full name, and the SHA-256 of each token
// GitHub answered it under, so the cache holds no token.
type githubOwner struct {
	fullName string
	readers  [][sha256.Size]byte
}

// known is the full name held for id where one of routed's tokens read it.
func (c *githubOwnerCache) known(id int64, routed []routedSecret) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	owner, held := c.owners[id]
	if !held {
		return "", false
	}
	for _, secret := range routed {
		for _, token := range secret.Tokens {
			if slices.Contains(owner.readers, sha256.Sum256([]byte(token))) {
				return owner.fullName, true
			}
		}
	}
	return "", false
}

// keep holds GitHub's answer for id, read under token. A full name that differs from the one held
// is a repository renamed or moved since, and replaces it and its readers.
func (c *githubOwnerCache) keep(id int64, fullName, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owners == nil {
		c.owners = map[int64]githubOwner{}
	}
	owner := c.owners[id]
	if owner.fullName != fullName {
		owner = githubOwner{fullName: fullName}
	}
	if reader := sha256.Sum256([]byte(token)); !slices.Contains(owner.readers, reader) {
		owner.readers = append(owner.readers, reader)
	}
	c.owners[id] = owner
}

// githubOwnerLookup is the proxy's repositoryOwners: GET /repositories/{id} on GitHub's API host,
// on the transport every bound call goes out on (Server.upstream), under each token of each
// routed secret in order until one answers 200, held in the pod's githubOwnerCache. line writes
// each lookup's own call line (ownerLookupFields), nil for none.
type githubOwnerLookup struct {
	s    *Server
	line func(ownerAsk)
}

// ownerAsk is one owner lookup, as its call line names it: the routed secret, the slot and the
// installation of the token it was sent under, the account of that slot ("" for a stored token),
// the repository id asked about, GitHub's status (0 where the call did not happen), and why it did
// not, if it did not.
type ownerAsk struct {
	secret, slot, account string
	installation          int64
	repositoryID          int64
	status                int
	reason                string
}

// OwnerOf answers the full name the first 200 names, ErrRepositoryUnknown when every token was
// answered 404, and an error naming what went wrong when no token was answered 200 and one was not
// answered 404 either - a call that failed, a 401 of an ended token, a 403 of a spent budget - since
// that one could have been the reader.
func (l githubOwnerLookup) OwnerOf(ctx context.Context, repositoryID int64, routed []routedSecret) (string, error) {
	if fullName, held := l.s.githubOwners.known(repositoryID, routed); held {
		return fullName, nil
	}
	var unanswered error
	for _, secret := range routed {
		for i, token := range secret.Tokens {
			status, fullName, err := l.s.askRepositoryOwner(ctx, repositoryID, token)
			if l.line != nil {
				asked := ownerAsk{secret: secret.Name, slot: secret.Slots[i], installation: secret.Installations[i], repositoryID: repositoryID, status: status}
				if secret.App {
					asked.account = secret.Accounts[i]
				}
				if err != nil {
					asked.reason = err.Error()
				}
				l.line(asked)
			}
			switch {
			case err == nil && status == http.StatusOK:
				l.s.githubOwners.keep(repositoryID, fullName, token)
				return fullName, nil
			case err == nil && status == http.StatusNotFound:
			case unanswered == nil && err != nil:
				unanswered = err
			case unanswered == nil:
				unanswered = fmt.Errorf("GitHub answered %d under %s", status, secret.Name)
			}
		}
	}
	if unanswered != nil {
		return "", unanswered
	}
	return "", ErrRepositoryUnknown
}

// askRepositoryOwner is one GET /repositories/{id} under token: GitHub's status, and for a 200 the
// full_name its answer names. An error is a call that did not happen, in upstreamReason's words, or
// a 200 whose answer names no OWNER/REPO.
func (s *Server) askRepositoryOwner(ctx context.Context, repositoryID int64, token string) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.gitHubAPIHost+"/repositories/"+strconv.FormatInt(repositoryID, 10), nil)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		return 0, "", errors.New(upstreamReason(err))
	}
	defer answer.Body.Close()
	read := io.LimitReader(answer.Body, maxOwnerAnswer)
	if answer.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, read)
		return answer.StatusCode, "", nil
	}
	var repository struct {
		FullName string `json:"full_name"`
	}
	if err := json.NewDecoder(read).Decode(&repository); err != nil {
		return answer.StatusCode, "", errors.New("GitHub's answer for the repository could not be read")
	}
	if _, _, ok := splitRepository(repository.FullName); !ok {
		return answer.StatusCode, "", errors.New("GitHub's answer for the repository names no OWNER/REPO")
	}
	return answer.StatusCode, repository.FullName, nil
}
