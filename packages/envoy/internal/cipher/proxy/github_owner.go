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

	"github.com/sjawhar/envoy/githubrate"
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
// recorded by line, just like a forwarded call. Each one GitHub answers counts on
// broker_airlock_github_calls_total (askRepositoryOwner) under call, the grant and the profile of
// the call the lookup is sent for, and under the value generation's installation of the slot whose
// token it carries (githubInstallation.valueInstallation), which the forwarded call counts by.
//
// A lookup carries a token of the grant, so it is sent under decided, the policy of the call it is
// sent for, as the call itself is. unsent is where the errUnsent of one its last check refused is
// written, for the call to be decided again: that lookup asked GitHub nothing.
type githubOwnerLookup struct {
	s       *Server
	line    func(ownerAsk)
	call    githubCall
	decided requests.AirlockPolicy
	unsent  *error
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

// installations returns the bound App's released tokens for granted slots in lookup order.
func (app boundGitHubApp) installations() []githubInstallation {
	installations := make([]githubInstallation, 0, len(app.slots))
	for _, slot := range slices.Sorted(maps.Keys(app.slots)) {
		account, installation := strings.CutPrefix(slot, requests.SlotGitHubPrefix)
		if token := app.value.Slots[slot]; installation && token != "" {
			installations = append(installations, githubInstallation{
				slot: slot, account: account, token: token, installation: app.value.GitHubScopes[slot].InstallationID,
				valueInstallation: app.value.Installations[slot].ID,
			})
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
	for _, value := range installations {
		call := l.call
		call.installation = value.valueInstallation
		status, fullName, rate, err := l.s.askRepositoryOwner(ctx, repositoryID, value.token, call, l.decided)
		if errors.Is(err, errUnsent) {
			*l.unsent = err
			return "", err
		}
		if l.line != nil {
			asked := ownerAsk{slot: value.slot, account: value.account, installation: value.installation, repositoryID: repositoryID, status: status, rate: rate}
			if err != nil {
				asked.reason = err.Error()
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

// askRepositoryOwner reads the status and rate headers of GET /repositories/{id}, the class of a
// rate-limit refusal, and the full_name of a 200 response. A failed request or a 200 without
// OWNER/REPO returns an error. An answer GitHub gave counts on broker_airlock_github_calls_total
// under call, by the rule githubCallTransport counts a forwarded call by; a request GitHub did not
// answer counts nothing. One the last check of decided refused was not sent, and answers errUnsent.
func (s *Server) askRepositoryOwner(ctx context.Context, repositoryID int64, token string, call githubCall, decided requests.AirlockPolicy) (int, string, githubRate, error) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.gitHubAPIHost+"/repositories/"+strconv.FormatInt(repositoryID, 10), nil)
	if err != nil {
		return 0, "", githubRate{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request, last := s.beforeSend(nil, request, decided)
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		if refused := unsent(last); refused != nil {
			return 0, "", githubRate{}, refused
		}
		return 0, "", githubRate{}, errors.New(upstreamReason(err))
	}
	if s.githubCalls != nil {
		s.githubCalls.count(call, request, answer.StatusCode)
	}
	defer answer.Body.Close()
	rate := githubRateOf(answer.Header)
	read := io.LimitReader(answer.Body, maxOwnerAnswer)
	if answer.StatusCode != http.StatusOK {
		body, reading := githubrate.ReadAnswer(answer.StatusCode, answer.Header, io.NopCloser(read), false)
		_, _ = io.Copy(io.Discard, body)
		_ = body.Close()
		rate.class, rate.gap = reading.Class()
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
