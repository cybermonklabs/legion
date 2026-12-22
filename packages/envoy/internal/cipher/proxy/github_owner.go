// packages/envoy/internal/cipher/proxy/github_owner.go
// Resolve numeric GitHub repository IDs with installation tokens of the bound App.
package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// maxOwnerAnswer bounds the GitHub response to one repository ID lookup.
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

// known is the full name held for id where one of the bound App's tokens read it within its hour.
// An answer obtained by another credential gives this App no authority.
// It drops the readers past their hour, and the answer once none is left.
func (c *githubOwnerCache) known(id int64, installations []githubInstallation, now time.Time) (string, bool) {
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
	for _, installation := range installations {
		digest := sha256.Sum256([]byte(installation.token))
		if slices.ContainsFunc(owner.readers, func(reader githubOwnerReader) bool { return reader.digest == digest }) {
			return owner.fullName, true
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

// githubOwnerLookup asks GitHub under the bound App's installation tokens. Every lookup is
// recorded by line, just like a forwarded call.
type githubOwnerLookup struct {
	s    *Server
	line func(ownerAsk)
}

// ownerAsk records one repository lookup under an installation slot of the bound App.
type ownerAsk struct {
	slot, account string
	installation  int64
	repositoryID  int64
	status        int
	reason        string
	rate          githubRate
}

<<<<<<< 7bd8d26e87d6cd179cbbcfa31b8c866c4301b3d6
// installations returns the bound App's released tokens for granted slots in lookup order.
func (app boundGitHubApp) installations() []githubInstallation {
	installations := make([]githubInstallation, 0, len(app.slots))
	for _, slot := range slices.Sorted(maps.Keys(app.slots)) {
		account, installation := strings.CutPrefix(slot, requests.SlotGitHubPrefix)
		if token := app.value.Slots[slot]; installation && token != "" {
			installations = append(installations, githubInstallation{
				slot: slot, account: account, token: token, installation: app.value.GitHubScopes[slot].InstallationID,
			})
=======
// githubNode is GitHub's reading of one node id (nodes(ids:)): the object's type (__typename), the
// repository it is in, OWNER/REPO, which for a repository is its own name, and for a pull request
// the repository of its head ("" where GitHub shows the token none, as for a deleted fork).
type githubNode struct {
	typename, repository, head string
}

// githubNodeRead is GitHub's answer to one nodeRepositoriesQuery under a token: the login of the
// token's own account (viewer), each node it shows the token, by id, and, where a pull request was
// asked about by number, whether GitHub shows it (pullShown) and its head repository (pullHead,
// "" where GitHub shows the token none).
type githubNodeRead struct {
	viewer    string
	nodes     map[string]githubNode
	pullShown bool
	pullHead  string
}

// nodeRepositoriesQuery is the one GraphQL read of where a stored token's write lands, as GitHub
// reads it: the token's own account (viewer); for each node id, the repository of the object it
// names - each repository-scoped type a mutation's input may name, a field of GitHub's schema -
// and a pull request's head repository; and, where $pull is set, the head repository of the pull
// request $owner/$name#$number, as a REST branch update names it.
const nodeRepositoriesQuery = `query($ids:[ID!]!,$pull:Boolean!,$owner:String!,$name:String!,$number:Int!){viewer{login} nodes(ids:$ids){__typename ...on Repository{nameWithOwner} ...on Issue{repository{nameWithOwner}} ...on PullRequest{repository{nameWithOwner} headRepository{nameWithOwner}} ...on IssueComment{repository{nameWithOwner}} ...on PullRequestReview{repository{nameWithOwner}} ...on PullRequestReviewComment{repository{nameWithOwner}} ...on PullRequestReviewThread{repository{nameWithOwner}} ...on Label{repository{nameWithOwner}} ...on Milestone{repository{nameWithOwner}}} pull:repository(owner:$owner,name:$name)@include(if:$pull){pullRequest(number:$number){headRepository{nameWithOwner}}}}`

// RepositoriesOfNodes is GitHub's reading, under the one token of the stored token secret secret,
// of where a write lands: its account, each of ids, by id, and pull's head repository where pull
// is not nil, in one POST /graphql of nodeRepositoriesQuery, which writes its own call line. A
// node GitHub shows the token none of is absent. An error is a read that did not happen or was not
// answered 200 with a node for each id.
func (l githubOwnerLookup) RepositoriesOfNodes(ctx context.Context, secret routedSecret, ids []string, pull *githubPull) (githubNodeRead, error) {
	if len(secret.Values) != 1 {
		return githubNodeRead{}, errors.New(secret.Name + " holds no one token to ask GitHub under")
	}
	value := secret.Values[0]
	status, read, rate, err := l.s.askNodeRepositories(ctx, ids, pull, value)
	if l.line != nil {
		asked := ownerAsk{secret: secret.Name, slot: value.slot, account: value.account, installation: value.installation, graphql: true, nodes: len(ids), status: status, rate: rate}
		if err != nil {
			asked.reason = err.Error()
		}
		l.line(asked)
	}
	switch {
	case err != nil:
		return githubNodeRead{}, err
	case status != http.StatusOK:
		return githubNodeRead{}, fmt.Errorf("GitHub answered %d under %s", status, secret.Name)
	}
	return read, nil
}

// askNodeRepositories is one read of nodeRepositoriesQuery under token: GitHub's status, for a 200
// the token's account, each node it answered, by id, and pull's head where pull is not nil, and
// the rate-limit headers it answered with. An error is a call that did not happen, in
// upstreamReason's words, or a 200 whose answer holds no data (GitHub's answer to a token whose
// GraphQL budget is spent, which says nothing of the ids or the pull request asked about) or is
// not a list of one node or null per id.
func (s *Server) askNodeRepositories(ctx context.Context, ids []string, pull *githubPull, credential routedValue) (int, githubNodeRead, githubRate, error) {
	variables := map[string]any{"ids": append([]string{}, ids...), "pull": pull != nil, "owner": "", "name": "", "number": 0}
	if pull != nil {
		variables["owner"], variables["name"], variables["number"] = pull.owner, pull.name, pull.number
	}
	body, err := json.Marshal(map[string]any{"query": nodeRepositoriesQuery, "variables": variables})
	if err != nil {
		return 0, githubNodeRead{}, githubRate{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+s.gitHubAPIHost+"/graphql", bytes.NewReader(body))
	if err != nil {
		return 0, githubNodeRead{}, githubRate{}, err
	}
	request.Header.Set("Authorization", "Bearer "+credential.token)
	request.Header.Set("Content-Type", "application/json")
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		return 0, githubNodeRead{}, githubRate{}, errors.New(upstreamReason(err))
	}
	quota := s.gitHubQuota
	var observedAt time.Time
	var installation string
	if quota != nil {
		observedAt = s.clock.Now()
		installation = (githubQuotaReply{installation: credential.installation, token: credential.token}).installationOf(request.Header)
		if answer.StatusCode != http.StatusOK {
			quota.ObserveWireResponse(installation, request.Method, request.URL.Path, answer)
		}
	}
	defer answer.Body.Close()
	rate := githubRateOf(answer.Header)
	read := io.LimitReader(answer.Body, maxOwnerAnswer)
	if answer.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, read)
		return answer.StatusCode, githubNodeRead{}, rate, nil
	}
	type named struct {
		NameWithOwner string `json:"nameWithOwner"`
	}
	type nodesData struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
		Nodes []*struct {
			Typename       string `json:"__typename"`
			NameWithOwner  string `json:"nameWithOwner"`
			Repository     *named `json:"repository"`
			HeadRepository *named `json:"headRepository"`
		} `json:"nodes"`
		Pull *struct {
			PullRequest *struct {
				HeadRepository *named `json:"headRepository"`
			} `json:"pullRequest"`
		} `json:"pull"`
	}
	var decoded struct {
		Data   *nodesData      `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	decodeErr := json.NewDecoder(read).Decode(&decoded)
	if quota != nil {
		quota.ObserveDecodedGraphQL(installation, answer, observedAt, decoded.Errors, decodeErr == nil)
	}
	if decodeErr != nil || decoded.Data == nil || len(decoded.Data.Nodes) != len(ids) {
		return answer.StatusCode, githubNodeRead{}, rate, errors.New("GitHub's answer for the node ids could not be read")
	}
	nodes := githubNodeRead{viewer: decoded.Data.Viewer.Login, nodes: map[string]githubNode{}}
	for i, node := range decoded.Data.Nodes {
		if node == nil {
			continue
		}
		read := githubNode{typename: node.Typename, repository: node.NameWithOwner}
		if node.Repository != nil {
			read.repository = node.Repository.NameWithOwner
		}
		if node.HeadRepository != nil {
			read.head = node.HeadRepository.NameWithOwner
		}
		nodes.nodes[ids[i]] = read
	}
	if p := decoded.Data.Pull; pull != nil && p != nil && p.PullRequest != nil {
		nodes.pullShown = true
		if p.PullRequest.HeadRepository != nil {
			nodes.pullHead = p.PullRequest.HeadRepository.NameWithOwner
>>>>>>> e04e91ddfde23415e4d9477e6c9defffd7045b12
		}
	}
	return installations
}

// OwnerOf answers the full name the first 200 names, ErrRepositoryUnknown when every token was
// answered 404, and an error naming what went wrong when no token was answered 200 and one was not
// answered 404 either - a call that failed, a 401 of an ended token, a 403 of a spent budget - since
// that one could have been the reader.
func (l githubOwnerLookup) OwnerOf(ctx context.Context, repositoryID int64, name string, installations []githubInstallation) (string, error) {
	if fullName, held := l.s.githubOwners.known(repositoryID, installations, l.s.clock.Now()); held {
		return fullName, nil
	}
	var unanswered error
<<<<<<< 7bd8d26e87d6cd179cbbcfa31b8c866c4301b3d6
	for _, value := range installations {
		status, fullName, rate, err := l.s.askRepositoryOwner(ctx, repositoryID, value.token)
		if l.line != nil {
			asked := ownerAsk{slot: value.slot, account: value.account, installation: value.installation, repositoryID: repositoryID, status: status, rate: rate}
			if err != nil {
				asked.reason = err.Error()
=======
	for _, secret := range routed {
		for _, value := range secret.Values {
			token := value.token
			status, fullName, rate, err := l.s.askRepositoryOwner(ctx, repositoryID, value)
			if l.line != nil {
				asked := ownerAsk{secret: secret.Name, slot: value.slot, account: value.account, installation: value.installation, repositoryID: repositoryID, status: status, rate: rate}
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
>>>>>>> e04e91ddfde23415e4d9477e6c9defffd7045b12
			}
			l.line(asked)
		}
		switch {
		case err == nil && status == http.StatusOK:
			l.s.githubOwners.keep(repositoryID, fullName, value.token, l.s.clock.Now())
			return fullName, nil
		case err == nil && status == http.StatusNotFound:
		case unanswered == nil && err != nil:
			unanswered = err
		case unanswered == nil:
			unanswered = fmt.Errorf("GitHub answered %d under %s", status, name)
		}
	}
	if unanswered != nil {
		return "", unanswered
	}
	return "", ErrRepositoryUnknown
}

<<<<<<< 7bd8d26e87d6cd179cbbcfa31b8c866c4301b3d6
// askRepositoryOwner reads the status and rate headers of GET /repositories/{id}, and the
// full_name of a 200 response. A failed request or a 200 without OWNER/REPO returns an error.
func (s *Server) askRepositoryOwner(ctx context.Context, repositoryID int64, token string) (int, string, githubRate, error) {
=======
// askRepositoryOwner is one GET /repositories/{id} under token: GitHub's status, for a 200 the
// full_name its answer names, and the rate-limit headers it answered with, which the lookup's line
// names as a call's line does. An error is a call that did not happen, in upstreamReason's words,
// or a 200 whose answer names no OWNER/REPO.
func (s *Server) askRepositoryOwner(ctx context.Context, repositoryID int64, credential routedValue) (int, string, githubRate, error) {
>>>>>>> e04e91ddfde23415e4d9477e6c9defffd7045b12
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.gitHubAPIHost+"/repositories/"+strconv.FormatInt(repositoryID, 10), nil)
	if err != nil {
		return 0, "", githubRate{}, err
	}
	request.Header.Set("Authorization", "Bearer "+credential.token)
	request.Header.Set("Accept", "application/vnd.github+json")
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		return 0, "", githubRate{}, errors.New(upstreamReason(err))
	}
	if quota := s.gitHubQuota; quota != nil {
		installation := (githubQuotaReply{installation: credential.installation, token: credential.token}).installationOf(request.Header)
		quota.ObserveWireResponse(installation, request.Method, request.URL.Path, answer)
	}
	defer answer.Body.Close()
	rate := githubRateOf(answer.Header)
	read := io.LimitReader(answer.Body, maxOwnerAnswer)
	if answer.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, read)
		return answer.StatusCode, "", rate, nil
	}
	var repository struct {
		FullName string `json:"full_name"`
	}
	if err := json.NewDecoder(read).Decode(&repository); err != nil {
		return answer.StatusCode, "", rate, errors.New("GitHub's answer for the repository could not be read")
	}
	if _, _, ok := splitRepository(repository.FullName); !ok {
		return answer.StatusCode, "", rate, errors.New("GitHub's answer for the repository names no OWNER/REPO")
	}
	return answer.StatusCode, repository.FullName, rate, nil
}
