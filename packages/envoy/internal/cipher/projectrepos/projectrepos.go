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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

const Timeout = 2 * time.Second

const MaxAnswerBytes = 1 << 20

const (
	pathPrefix = "/api/v2/access/projects/"
	pathSuffix = "/repositories"
)

const program = "envoy-broker-project-repositories"

type Client struct {
	Commit string

	read dispatchread.Reader
}

func New(baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
	return NewOn(nil, baseURL, account, httpClient)
}

func NewOn(clk clock.Timeouts, baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
	return &Client{read: dispatchread.NewOn(clk, program, baseURL, account, httpClient, Timeout, MaxAnswerBytes)}
}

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

func ownerName(repository string) bool {
	owner, name, found := strings.Cut(repository, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return false
	}
	return !strings.ContainsFunc(repository, func(r rune) bool { return r <= ' ' || r == 0x7f })
}
