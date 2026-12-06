// Package projectrepos is the broker's read of Dispatch's two answers about a project's
// repositories. Repositories is the answer to "which repositories do a project's issues resolve
// to" (GET /api/v1/access/projects/{key}/repositories), which the broker relays to an edge listener
// (GET /v1/project-repositories, internal/cipher/api); it lists a repository an open join names,
// for discovery. AdmittedRepositories (admitted.go) answers "which repositories has a project
// admitted" (GET /api/v1/access/projects/{key}/admitted-repositories), which holds a session
// preservation service's releases (internal/cipher/requests) and never lists a repository only an
// open join names. Each has a reader of its own, so neither answer is ever read as the other.
//
// Nothing here is kept: every read asks Dispatch, so an answer is never older than the call that
// relays it, and anything but a whole answer about the project asked is an error, never a list, a
// shorter one or an empty one. What an error means is the caller's: the route answers 503.
//
// It reads the Dispatch internal/cipher/projectaccess reads, through the same read
// (internal/cipher/dispatchread), at the same base URL with the same account token
// (BROKER_PROJECT_ACCESS_URL, BROKER_PROJECT_ACCESS_TOKEN_FILE), so the broker has one Dispatch and
// one account there, and a token that does not work is the same error to both. It is a package of
// its own rather than a method of that client so that the list it reads reaches no reader of the
// membership answer. That answer still carries a list of its own (projectaccess.Answer's
// Repositories), which is to be removed; until then this package keeps the edge listener's list
// out of it.
package projectrepos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
)

// Timeout bounds one read of Dispatch, the dial included: past it the read is an error.
const Timeout = 2 * time.Second

// MaxAnswerBytes caps the answer read from Dispatch. An answer past it is refused rather than
// held, and never cut to a shorter list.
const MaxAnswerBytes = 1 << 20

// The repository route's path around the project key.
const (
	pathPrefix = "/api/v1/access/projects/"
	pathSuffix = "/repositories"
)

// program is the name every read gives in its User-Agent, before the broker's build
// (Client.Commit).
const program = "envoy-broker-project-repositories"

// Client reads Dispatch's repository routes at one base URL, presenting the broker's own account
// token.
type Client struct {
	// Commit is the commit the broker was built from (cmd/cipherd's buildRelease), which every
	// read names in its User-Agent, `envoy-broker-project-repositories/<commit>`
	// (dispatchread.Reader.Get), so Dispatch's access log tells this client's reads from other
	// callers'; empty names `(devel)`, a build that holds none. It is set before the first read and
	// never after.
	Commit string

	read dispatchread.Reader
}

// New is a client of Dispatch at baseURL (BROKER_PROJECT_ACCESS_URL), presenting account
// (BROKER_PROJECT_ACCESS_TOKEN_FILE's reader, the one projectaccess presents) on every call. A nil
// httpClient is http.DefaultClient; each call is bounded by Timeout on the real clock whatever the
// client.
func New(baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
	return NewOn(nil, baseURL, account, httpClient)
}

// NewOn is New whose reads' Timeout is armed on clk, and a nil clk is clock.Real()
// (dispatchread.NewOn). The clock is there for a test that asserts the read gives up at Timeout:
// it passes a clocktest.Fake and moves it past Timeout, rather than waiting the two seconds out on
// the wall clock. Production passes none: cmd/cipherd makes its client with New.
func NewOn(clk clock.Timeouts, baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
	return &Client{read: dispatchread.NewOn(clk, program, baseURL, account, httpClient, Timeout, MaxAnswerBytes)}
}

// RepositoryIdentity is one verified name/id pair. Reuse can give one name
// several immutable ids; every pair is sorted by name and then id.
type RepositoryIdentity struct {
	Repository   string `json:"repository"`
	RepositoryID int64  `json:"repository_id"`
}

// Answer is the complete R7 response. RepositoryIDs is nil for a public
// project's answer and non-nil (possibly empty) when the response carries ids.
type Answer struct {
	Project       string               `json:"project"`
	Repositories  []string             `json:"repositories"`
	RepositoryIDs []RepositoryIdentity `json:"repository_ids,omitempty"`
}

// Repositories is Dispatch's list for project, read now: each repository, as "owner/name", that
// an issue of the project resolves to, sorted byte-wise and each once, and an empty list, never
// nil, for a project none of whose issues resolves to one. Every other outcome is an error naming
// what failed and never the token, with no list. An account token it cannot read (Dispatch is
// then asked nothing) and Dispatch's 401 or 403 to it are dispatchread.ErrBrokerRefused; so are
// they to projectaccess. A transport failure or Timeout passing, any other status but 200
// (Dispatch's 503, a project it does not hold, a Dispatch that serves no such route), and a 200
// whose body is past MaxAnswerBytes or is no whole answer about project (readAnswer) are errors.
// It never reads the admitted answer, and its reader (readAnswer) is never that answer's.
func (c *Client) Repositories(ctx context.Context, project string) ([]string, error) {
	answer, err := c.Answer(ctx, project)
	if err != nil {
		return nil, err
	}
	return answer.Repositories, nil
}

// Answer asks Dispatch on every call. An unreadable account token, transport
// failure, non-200 status, oversized body or incomplete answer is an error with
// no partial response. Authentication refusals retain dispatchread.ErrBrokerRefused.
func (c *Client) Answer(ctx context.Context, project string) (Answer, error) {
	answer, err := c.read.Get(ctx, c.Commit, pathPrefix+url.PathEscape(project)+pathSuffix, nil)
	if err != nil {
		return Answer{}, fmt.Errorf("projectrepos: read %s's repositories: %w", project, err)
	}
	if answer.Status != http.StatusOK {
		return Answer{}, fmt.Errorf("projectrepos: dispatch answered %d with the code %q about %s", answer.Status, dispatchread.RefusalCode(answer.Body), project)
	}
	return readAnswer(answer.Body, project)
}

// readAnswer reads keys explicitly: encoding/json alone accepts another case
// and silently replaces duplicated keys. No malformed id can yield a names-only
// success, because the complete fenced set must be read together.
func readAnswer(body []byte, project string) (Answer, error) {
	refused := func(why string) error {
		return fmt.Errorf("projectrepos: dispatch's answer about %s %s", project, why)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return Answer{}, refused("is no JSON object")
	}
	var answer Answer
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return Answer{}, refused("does not decode: " + err.Error())
		}
		key, _ := token.(string)
		if seen[key] {
			return Answer{}, refused(fmt.Sprintf("holds the key %q twice", dispatchread.Clip(key)))
		}
		seen[key] = true
		switch key {
		case "project":
			if err := decoder.Decode(&answer.Project); err != nil {
				return Answer{}, refused("names no project")
			}
		case "repositories":
			if err := decoder.Decode(&answer.Repositories); err != nil || answer.Repositories == nil {
				return Answer{}, refused("carries no list of repositories")
			}
		case "repository_ids":
			ids, err := readRepositoryIDs(decoder)
			if err != nil {
				return Answer{}, refused(err.Error())
			}
			answer.RepositoryIDs = ids
		default:
			return Answer{}, refused(fmt.Sprintf("holds the unknown key %q", dispatchread.Clip(key)))
		}
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') {
		return Answer{}, refused("does not decode")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Answer{}, refused("holds more than one value")
	}
	if !seen["project"] || answer.Project != project || !seen["repositories"] {
		return Answer{}, refused("does not give the asked project's whole answer")
	}
	for index, repository := range answer.Repositories {
		if !ownerName(repository) {
			return Answer{}, refused(fmt.Sprintf("lists %q, which is no owner/name", dispatchread.Clip(repository)))
		}
		if index > 0 && answer.Repositories[index-1] >= repository {
			return Answer{}, refused("does not sort each repository name once")
		}
	}
	if seen["repository_ids"] {
		nameIndex := 0
		for index, identity := range answer.RepositoryIDs {
			if index > 0 {
				previous := answer.RepositoryIDs[index-1]
				if previous.Repository > identity.Repository || (previous.Repository == identity.Repository && previous.RepositoryID >= identity.RepositoryID) {
					return Answer{}, refused("does not sort each repository identity once")
				}
			}
			if index > 0 && answer.RepositoryIDs[index-1].Repository == identity.Repository {
				continue
			}
			if nameIndex >= len(answer.Repositories) || answer.Repositories[nameIndex] != identity.Repository {
				return Answer{}, refused("has no matching name for a repository id, or no id for a name")
			}
			nameIndex++
		}
		if nameIndex != len(answer.Repositories) {
			return Answer{}, refused("has a name with no repository id")
		}
	}
	return answer, nil
}

func readRepositoryIDs(decoder *json.Decoder) ([]RepositoryIdentity, error) {
	invalid := errors.New("carries no complete list of positive repository ids")
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return nil, invalid
	}
	ids := []RepositoryIdentity{}
	for decoder.More() {
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return nil, invalid
		}
		var identity RepositoryIdentity
		var named, numbered bool
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, invalid
			}
			switch {
			case key == "repository" && !named:
				named = true
				if err := decoder.Decode(&identity.Repository); err != nil {
					return nil, invalid
				}
			case key == "repository_id" && !numbered:
				numbered = true
				if err := decoder.Decode(&identity.RepositoryID); err != nil {
					return nil, invalid
				}
			default:
				return nil, invalid
			}
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim('}') || !named || !numbered || !ownerName(identity.Repository) || identity.RepositoryID <= 0 {
			return nil, invalid
		}
		ids = append(ids, identity)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return nil, invalid
	}
	return ids, nil
}

// ownerName reports whether repository is "owner/name": one slash, neither side empty, and no
// space or control character anywhere.
func ownerName(repository string) bool {
	owner, name, found := strings.Cut(repository, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return false
	}
	return !strings.ContainsFunc(repository, func(r rune) bool { return r <= ' ' || r == 0x7f })
}
