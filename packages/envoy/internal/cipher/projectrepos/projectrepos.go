// Package projectrepos reads the repositories a project's issues and pull requests resolve to
// from Dispatch's GET /api/v2/access/projects/{key}/repositories route. It requires a whole
// answer about the requested project and does not cache the result.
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

// program is the name every read gives in its User-Agent before Client.Commit.
const program = "envoy-broker-project-repositories"

// Client reads Dispatch's route at one base URL, presenting the caller's account token.
type Client struct {
	// Commit identifies the caller's build in the User-Agent; an empty value names (devel).
	// Set it before the first read.
	Commit string

	read dispatchread.Reader
}

// New reads Dispatch at baseURL, presenting account on each call. A nil httpClient uses
// http.DefaultClient. Each call is bounded by Timeout.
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
		return nil, fmt.Errorf("projectrepos: dispatch answered %d with the code %q about %s", answer.Status, dispatchread.RefusalCode(answer.Body), project)
	}
	return readAnswer(answer.Body, project)
}

// readAnswer is the list a 200's body carries about project, or an error saying why the body is
// no whole answer about it. The body is read as Dispatch writes it and no other way: one JSON
// object holding the key "project", the project asked, and the key "repositories", a list of
// "owner/name" strings sorted byte-wise, each once; each key in its own case and once, and no
// other key. encoding/json alone would read a key in any case and the last of a key written twice,
// so the object is read key by key.
func readAnswer(body []byte, project string) ([]string, error) {
	refused := func(why string) error {
		return fmt.Errorf("projectrepos: dispatch's answer about %s %s", project, why)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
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
			return nil, refused(fmt.Sprintf("holds the key %q, which is neither project nor repositories or is written twice", dispatchread.Clip(key)))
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
		return nil, fmt.Errorf("projectrepos: dispatch answered about %q, asked about %s", dispatchread.Clip(*answered), project)
	case repositories == nil:
		return nil, refused("carries no list of repositories")
	}
	list := *repositories
	for index, repository := range list {
		if !ownerName(repository) {
			return nil, refused(fmt.Sprintf("lists %q, which is no owner/name", dispatchread.Clip(repository)))
		}
		if index > 0 && list[index-1] >= repository {
			return nil, refused(fmt.Sprintf("lists %q after %q: the list is sorted byte-wise and names each repository once", dispatchread.Clip(repository), dispatchread.Clip(list[index-1])))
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
