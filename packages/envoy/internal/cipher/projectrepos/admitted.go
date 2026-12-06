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

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// admittedPathSuffix is the admitted route's path after the project key, under the repository
// route's pathPrefix.
const admittedPathSuffix = "/admitted-repositories"

// AdmittedRepositories is Dispatch's list of project's admitted repositories, read now (GET
// /api/v1/access/projects/{key}/admitted-repositories): each as "owner/name", sorted byte-wise and
// each once, and an empty list, never nil, for a project that admitted none. For a closing or
// private project Dispatch lists the repositories it admitted and never one only an open join
// names; for a public project, what Repositories lists. It asks over the same read as
// Repositories (the broker's own account token, Timeout and MaxAnswerBytes) and keeps no answer,
// so every call is one request. Every other outcome is an error naming what failed and never the
// token, with no list: a project that is no project key (Dispatch is then asked nothing), an
// account token it cannot read and Dispatch's 401 or 403 to it (dispatchread.ErrBrokerRefused), a
// transport failure or Timeout passing (dispatchread.ErrNoAnswer), any other status but 200
// (Dispatch's 503 of a read that failed, a project it does not hold, a Dispatch that serves no
// such route), and a 200 whose body is past MaxAnswerBytes or is no whole answer about project
// (readAdmittedAnswer). Only a whole answer holds a release, so a caller releases nothing on an
// error.
func (c *Client) AdmittedRepositories(ctx context.Context, project string) ([]string, error) {
	if err := oauthwire.ValidProjects([]string{project}); err != nil {
		return nil, fmt.Errorf("projectrepos: admitted repositories: %w", err)
	}
	answer, err := c.read.Get(ctx, c.Commit, pathPrefix+url.PathEscape(project)+admittedPathSuffix, nil)
	if err != nil {
		return nil, fmt.Errorf("projectrepos: read %s's admitted repositories: %w", project, err)
	}
	if answer.Status != http.StatusOK {
		return nil, fmt.Errorf("projectrepos: dispatch answered %d with the code %q about %s's admitted repositories", answer.Status, dispatchread.RefusalCode(answer.Body), project)
	}
	return readAdmittedAnswer(answer.Body, project)
}

// readAdmittedAnswer is the list a 200's body of the admitted route carries about project, or an
// error saying why the body is no whole answer about it. It is not readAnswer: the admitted answer
// is one JSON object with exactly the keys "project", which must be project, and "repositories",
// a list of "owner/name" strings sorted byte-wise and each once, each key once, and nothing after
// the object. A null or missing list, another project, a third key, a key twice, a repository that
// is no owner/name, a list out of order and a body cut short are each refused, never read as an
// empty or shorter list.
func readAdmittedAnswer(body []byte, project string) ([]string, error) {
	refused := func(why string) error {
		return fmt.Errorf("projectrepos: dispatch's admitted answer about %s %s", project, why)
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
				return nil, refused("carries no repository list: " + err.Error())
			}
			if list == nil {
				return nil, refused("carries a null repository list")
			}
			repositories = &list
		default:
			return nil, refused(fmt.Sprintf("holds unknown or duplicate key %q", dispatchread.Clip(key)))
		}
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') {
		return nil, refused("does not decode")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, refused("holds more than one value")
	}
	if answered == nil || *answered != project {
		return nil, refused("does not name the requested project")
	}
	if repositories == nil {
		return nil, refused("carries no repository list")
	}
	list := *repositories
	for i, repository := range list {
		account, name, split := githubname.SplitEntry(repository)
		if !split || !githubname.ValidLogin(account) || !githubname.ValidRepositoryName(name) {
			return nil, refused(fmt.Sprintf("lists %q, which is no owner/name", dispatchread.Clip(repository)))
		}
		if i > 0 && list[i-1] >= repository {
			return nil, refused("lists repositories out of byte order or more than once")
		}
	}
	return list, nil
}
