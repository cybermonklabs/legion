// Package projectrepos is the broker's read of Dispatch's answer to "which repositories does a
// project own" (GET /api/v2/access/projects/{key}/repositories, which Dispatch serves at /api/v2
// alone), which the broker relays to an edge listener (GET /v1/project-repositories,
// internal/cipher/api) and holds each request and release of a GitHub profile in the project form
// to (internal/cipher/requests). Its answer is the repositories the project's issues resolve to
// and those of their pull requests.
//
// Nothing here is kept: every read asks Dispatch, so an answer is never older than the call that
// relays it, and anything but a whole answer about the project asked is an error, never a list, a
// shorter one or an empty one. What an error means is the caller's: the route answers 503.
//
// It reads through the read internal/cipher/projectaccess uses too (internal/cipher/dispatchread),
// at a base URL and with a token of its own (BROKER_PROJECT_REPOSITORIES_URL,
// BROKER_PROJECT_REPOSITORIES_TOKEN_FILE), since Dispatch admits this route to the broker's own
// machine identity alone. It is a package of its own rather than a method of that client so that
// the list it reads reaches no reader of the membership answer. That answer still carries a list
// of its own (projectaccess.Answer's Repositories), which is to be removed; until then this
// package keeps the edge listener's list out of it.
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

// The route's path around the project key, at /api/v2: /api/v1 does not serve the route.
const (
	pathPrefix = "/api/v2/access/projects/"
	pathSuffix = "/repositories"
)

// program is the name every read gives in its User-Agent, before the broker's build
// (Client.Commit).
const program = "envoy-broker-project-repositories"

// Client reads Dispatch's route at one base URL, presenting the broker's own account token.
type Client struct {
	// Commit is the commit the broker was built from (cmd/cipherd's buildRelease), which every
	// read names in its User-Agent, `envoy-broker-project-repositories/<commit>`
	// (dispatchread.Reader.Get), so Dispatch's access log tells this route's reads from other
	// callers'; empty names `(devel)`, a build that holds none. It is set before the first read and
	// never after.
	Commit string

	read dispatchread.Reader
}

// New is a client of Dispatch at baseURL (BROKER_PROJECT_REPOSITORIES_URL), presenting account
// (BROKER_PROJECT_REPOSITORIES_TOKEN_FILE's reader) on every call. A nil httpClient is
// http.DefaultClient; each call is bounded by Timeout on the real clock whatever the client.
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

// Repositories is Dispatch's list for project, read now: each repository, as "owner/name", that
// an issue of the project resolves to or that holds a pull request of one, sorted byte-wise and
// each once, and an empty list, never nil, for a project with none. Every other outcome is an
// error naming what failed and never the token, with no list. An account token it cannot read
// (Dispatch is then asked nothing) and Dispatch's 401 or 403 to it are
// dispatchread.ErrBrokerRefused; so are they to projectaccess. A transport failure or Timeout
// passing, any other status but 200 (Dispatch's 503, a project it does not hold, a Dispatch that
// serves no such route), and a 200 whose body is past MaxAnswerBytes or is no whole answer about
// project (readAnswer) are errors.
func (c *Client) Repositories(ctx context.Context, project string) ([]string, error) {
	answer, err := c.read.Get(ctx, c.Commit, pathPrefix+url.PathEscape(project)+pathSuffix, nil)
	if err != nil {
		return nil, fmt.Errorf("projectrepos: read %s's repositories: %w", project, err)
	}
	if answer.Status != http.StatusOK {
		return nil, fmt.Errorf("projectrepos: dispatch answered %d with the code %q about %s", answer.Status, dispatchread.Clip(dispatchread.RefusalCode(answer.Body).String()), project)
	}
	return readAnswer(answer, project)
}

// readAnswer is the list a 200's body carries about project, or an error saying why the body is
// no whole answer about it. The body is read as Dispatch writes it and no other way: one JSON
// object holding the key "project", the project asked, and the key "repositories", a list of
// "owner/name" strings sorted byte-wise, each once; each key in its own case and once, and no
// other key. encoding/json alone would read a key in any case and the last of a key written twice,
// so the object is read key by key, from the answer's bytes (StreamTo); a key or a value the error
// names is Dispatch's words, named as the rule reads them (redact.Answer.Said).
func readAnswer(answer dispatchread.Answer, project string) ([]string, error) {
	refused := func(why string) error {
		return fmt.Errorf("projectrepos: dispatch's answer about %s %s", project, why)
	}
	quoted := func(text string) string { return dispatchread.Clip(answer.Body.Said(text).String()) }
	var body bytes.Buffer
	if _, err := answer.Body.StreamTo(&body); err != nil {
		return nil, refused("could not be read")
	}
	decoder := json.NewDecoder(&body)
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, refused("is no JSON object")
	}
	var answered *string
	var repositories *[]string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, refused("does not decode: " + err.Error())
		}
		switch key, _ := token.(string); {
		case key == "project" && answered == nil:
			answered = new(string)
			if err := decoder.Decode(answered); err != nil {
				return nil, refused("names no project: " + err.Error())
			}
		case key == "repositories" && repositories == nil:
			// null leaves list nil, and [] makes it an empty list that is not nil.
			var list []string
			if err := decoder.Decode(&list); err != nil {
				return nil, refused("carries no list of repository names: " + err.Error())
			}
			if list == nil {
				return nil, refused("carries no list of repositories")
			}
			repositories = &list
		default:
			return nil, refused(fmt.Sprintf("holds the key %q, which is neither project nor repositories or is written twice", quoted(key)))
		}
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') {
		return nil, refused("does not decode")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, refused("holds more than one value")
	}
	switch {
	case answered == nil:
		return nil, refused("names no project")
	case *answered != project:
		return nil, fmt.Errorf("projectrepos: dispatch answered about %q, asked about %s", quoted(*answered), project)
	case repositories == nil:
		return nil, refused("carries no list of repositories")
	}
	list := *repositories
	for index, repository := range list {
		if !ownerName(repository) {
			return nil, refused(fmt.Sprintf("lists %q, which is no owner/name", quoted(repository)))
		}
		if index > 0 && list[index-1] >= repository {
			return nil, refused(fmt.Sprintf("lists %q after %q: the list is sorted byte-wise and names each repository once", quoted(repository), quoted(list[index-1])))
		}
	}
	return list, nil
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
