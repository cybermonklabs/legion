// packages/envoy/internal/cipher/proxy/github_owner.go
// Who owns a repository GitHub knows by id, as the chooser asks GitHub for a node id's repository
// (githubOwnerLookup), and the pod's cache of GitHub's answers (githubOwnerCache).
package proxy

import (
	"bytes"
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
	"time"
)

// maxOwnerAnswer is the most of GitHub's answer to one owner lookup the chooser reads: a
// repository's object is a few kilobytes.
const maxOwnerAnswer = 1 << 20

// githubOwnerReaderLife is how long the cache uses an owner answer for one token from when that
// token read it: an hour, the life of an installation token, the token it most often is.
const githubOwnerReaderLife = time.Hour

// githubOwnerCache is the pod's answers to the owner lookups GitHub answered 200: each repository
// id's full name, and a digest of each token it was answered under, with when. An answer is used
// again only for a grant holding one of those tokens, and only within githubOwnerReaderLife of
// that token's read, so a repository's name reaches only a grant whose own token GitHub showed
// it, rather than any grant of the pod that names its id, or one whose secret has the same name
// but a token that reaches less; a secret's next token, as an installation's is each hour, asks
// once again, and a digest past its hour is dropped, the answer with its last one. It holds no
// 404: a repository nobody could read is asked again at each call naming it, since a grant's next
// token may reach it. A repository GitHub moves to another owner within the hour is sent under its
// old owner's secret, whose token GitHub then refuses. Its zero value is ready, so Server holds
// one with no setup.
type githubOwnerCache struct {
	mu     sync.Mutex
	owners map[int64]githubOwner
}

// githubOwner is one answer githubOwnerCache holds: the full name, and each token GitHub answered
// it under, by digest.
type githubOwner struct {
	fullName string
	readers  []githubOwnerReader
}

// githubOwnerReader is one token an owner answer was read under: its SHA-256, so the cache holds no
// token, and when it read it.
type githubOwnerReader struct {
	digest [sha256.Size]byte
	read   time.Time
}

// live is the readers of owner still within their hour at now.
func (owner githubOwner) live(now time.Time) []githubOwnerReader {
	return slices.DeleteFunc(slices.Clone(owner.readers), func(reader githubOwnerReader) bool {
		return now.Sub(reader.read) >= githubOwnerReaderLife
	})
}

// known is the full name held for id where one of routed's tokens read it within its hour at now.
// It drops the readers past their hour, and the answer once none is left.
func (c *githubOwnerCache) known(id int64, routed []routedSecret, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	owner, held := c.owners[id]
	if !held {
		return "", false
	}
	if owner.readers = owner.live(now); len(owner.readers) == 0 {
		delete(c.owners, id)
		return "", false
	}
	c.owners[id] = owner
	for _, secret := range routed {
		for _, value := range secret.Values {
			digest := sha256.Sum256([]byte(value.token))
			if slices.ContainsFunc(owner.readers, func(reader githubOwnerReader) bool { return reader.digest == digest }) {
				return owner.fullName, true
			}
		}
	}
	return "", false
}

// keep holds GitHub's answer for id, read under token at now, and drops the readers past their
// hour. A full name that differs from the one held is a repository renamed or moved since, and
// replaces it and its readers. A token that read it before keeps the time of its first read, so
// its hour is never stretched.
func (c *githubOwnerCache) keep(id int64, fullName, token string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owners == nil {
		c.owners = map[int64]githubOwner{}
	}
	owner := c.owners[id]
	if owner.fullName != fullName {
		owner = githubOwner{fullName: fullName}
	}
	owner.readers = owner.live(now)
	digest := sha256.Sum256([]byte(token))
	if !slices.ContainsFunc(owner.readers, func(reader githubOwnerReader) bool { return reader.digest == digest }) {
		owner.readers = append(owner.readers, githubOwnerReader{digest: digest, read: now})
	}
	c.owners[id] = owner
}

// githubOwnerLookup is the proxy's repositoryOwners: GET /repositories/{id} on GitHub's API host,
// on the transport every bound call goes out on (Server.upstream), under each token of each
// routed secret in order until one answers 200, held in the pod's githubOwnerCache, and one
// nodes(ids:) read of a stored token's mutation targets (RepositoriesOfNodes). line writes each
// lookup's own call line (ownerLookupFields), nil for none.
type githubOwnerLookup struct {
	s    *Server
	line func(ownerAsk)
}

// ownerAsk is one owner lookup, as its call line names it: the routed secret, the slot and the
// installation of the token it was sent under, the account of that slot ("" for a stored token),
// the repository id asked about, or for a nodes(ids:) read how many node ids it asked about,
// GitHub's status (0 where the call did not happen), and why it did not, if it did not.
type ownerAsk struct {
	secret, slot, account string
	installation          int64
	repositoryID          int64
	nodes                 int
	status                int
	reason                string
}

// githubNode is GitHub's reading of one node id (nodes(ids:)): the object's type (__typename), and
// the repository it is in, OWNER/REPO, which for a repository is its own name.
type githubNode struct {
	typename, repository string
}

// nodeRepositoriesQuery is the one GraphQL read of the repositories node ids are in, as GitHub
// reads each id: by the object it names. It asks for the types a stored token's mutation may target
// (storedTargetTypes), each a field GitHub's schema has.
const nodeRepositoriesQuery = `query($ids:[ID!]!){nodes(ids:$ids){__typename ...on Repository{nameWithOwner} ...on Issue{repository{nameWithOwner}} ...on PullRequest{repository{nameWithOwner}} ...on IssueComment{repository{nameWithOwner}} ...on PullRequestReview{repository{nameWithOwner}}}}`

// RepositoriesOfNodes is GitHub's reading of ids under the one token of the stored token secret
// secret, by id: one POST /graphql of nodeRepositoriesQuery, which writes its own call line. A node
// GitHub shows the token none of is absent. An error is a read that did not happen or was not
// answered 200 with a node for each id.
func (l githubOwnerLookup) RepositoriesOfNodes(ctx context.Context, secret routedSecret, ids []string) (map[string]githubNode, error) {
	if len(secret.Values) != 1 {
		return nil, errors.New(secret.Name + " holds no one token to ask GitHub under")
	}
	value := secret.Values[0]
	status, nodes, err := l.s.askNodeRepositories(ctx, ids, value.token)
	if l.line != nil {
		asked := ownerAsk{secret: secret.Name, slot: value.slot, account: value.account, installation: value.installation, nodes: len(ids), status: status}
		if err != nil {
			asked.reason = err.Error()
		}
		l.line(asked)
	}
	switch {
	case err != nil:
		return nil, err
	case status != http.StatusOK:
		return nil, fmt.Errorf("GitHub answered %d under %s", status, secret.Name)
	}
	return nodes, nil
}

// askNodeRepositories is one nodes(ids:) read of nodeRepositoriesQuery under token: GitHub's
// status, and for a 200 each node it answered, by id. An error is a call that did not happen, in
// upstreamReason's words, or a 200 whose answer is not a list of one node or null per id.
func (s *Server) askNodeRepositories(ctx context.Context, ids []string, token string) (int, map[string]githubNode, error) {
	body, err := json.Marshal(map[string]any{"query": nodeRepositoriesQuery, "variables": map[string]any{"ids": ids}})
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+s.gitHubAPIHost+"/graphql", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		return 0, nil, errors.New(upstreamReason(err))
	}
	defer answer.Body.Close()
	read := io.LimitReader(answer.Body, maxOwnerAnswer)
	if answer.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, read)
		return answer.StatusCode, nil, nil
	}
	var decoded struct {
		Data struct {
			Nodes []*struct {
				Typename      string `json:"__typename"`
				NameWithOwner string `json:"nameWithOwner"`
				Repository    *struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"nodes"`
		} `json:"data"`
	}
	if json.NewDecoder(read).Decode(&decoded) != nil || len(decoded.Data.Nodes) != len(ids) {
		return answer.StatusCode, nil, errors.New("GitHub's answer for the node ids could not be read")
	}
	nodes := map[string]githubNode{}
	for i, node := range decoded.Data.Nodes {
		if node == nil {
			continue
		}
		repository := node.NameWithOwner
		if node.Repository != nil {
			repository = node.Repository.NameWithOwner
		}
		nodes[ids[i]] = githubNode{typename: node.Typename, repository: repository}
	}
	return answer.StatusCode, nodes, nil
}

// OwnerOf answers the full name the first 200 names, ErrRepositoryUnknown when every token was
// answered 404, and an error naming what went wrong when no token was answered 200 and one was not
// answered 404 either - a call that failed, a 401 of an ended token, a 403 of a spent budget - since
// that one could have been the reader.
func (l githubOwnerLookup) OwnerOf(ctx context.Context, repositoryID int64, routed []routedSecret) (string, error) {
	if fullName, held := l.s.githubOwners.known(repositoryID, routed, l.s.clock.Now()); held {
		return fullName, nil
	}
	var unanswered error
	for _, secret := range routed {
		for _, value := range secret.Values {
			token := value.token
			status, fullName, err := l.s.askRepositoryOwner(ctx, repositoryID, token)
			if l.line != nil {
				asked := ownerAsk{secret: secret.Name, slot: value.slot, account: value.account, installation: value.installation, repositoryID: repositoryID, status: status}
				if err != nil {
					asked.reason = err.Error()
				}
				l.line(asked)
			}
			switch {
			case err == nil && status == http.StatusOK:
				l.s.githubOwners.keep(repositoryID, fullName, token, l.s.clock.Now())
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
