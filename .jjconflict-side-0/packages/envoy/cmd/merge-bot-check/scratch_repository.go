package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type repositoryMeta struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
}

// guardScratchRepository refuses a run on the operator's production repository, by name and by
// GitHub's repository ID, so that a scratch name that resolves to the production repository is
// refused too. When GitHub answers the production repository 404, the token cannot see it, so it
// cannot write to it either, and the name checks alone apply.
func (c *apiClient) guardScratchRepository(ctx context.Context, repo, branch, production string) error {
	c.refuseWriteRedirects()
	if strings.EqualFold(repo, production) {
		return fmt.Errorf("%s is the production repository: name a scratch repository", repo)
	}
	var prod, meta repositoryMeta
	var status *statusError
	switch err := c.get(ctx, "/repos/"+production, &prod); {
	case errors.As(err, &status) && status.status == http.StatusNotFound:
	case err != nil:
		return fmt.Errorf("the production repository %s: %w", production, err)
	case prod.ID == 0:
		return fmt.Errorf("GitHub answered the production repository %s with no id", production)
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return err
	}
	switch {
	case prod.ID != 0 && meta.ID == prod.ID, strings.EqualFold(meta.FullName, production), prod.FullName != "" && strings.EqualFold(meta.FullName, prod.FullName):
		return fmt.Errorf("%s is %s on GitHub (%s, id %d): the production repository is refused", repo, production, meta.FullName, meta.ID)
	case meta.ID == 0 || meta.FullName == "":
		return fmt.Errorf("GitHub answered %s with no full name or id", repo)
	case !strings.EqualFold(meta.FullName, repo):
		return fmt.Errorf("GitHub answers %s as %s: name the scratch repository as GitHub does", repo, meta.FullName)
	case meta.DefaultBranch != branch:
		return fmt.Errorf("scratch repository default branch must be %s, not %q", branch, meta.DefaultBranch)
	}
	return nil
}

var errWriteRedirect = errors.New("refusing GitHub's redirect of a write")

func (c *apiClient) refuseWriteRedirects() {
	client := http.Client{}
	if c.http != nil {
		client = *c.http
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if method := via[0].Method; method != http.MethodGet && method != http.MethodHead {
			return fmt.Errorf("%w: %s %s to %s", errWriteRedirect, method, via[0].URL.Path, req.URL.Path)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	c.http = &client
}

func (c *apiClient) mainHead(ctx context.Context, repo, branch string) (string, string, error) {
	sha, err := c.mainSHA(ctx, repo, branch)
	if err != nil {
		return "", "", err
	}
	tree, err := c.tree(ctx, repo, sha)
	return sha, tree, err
}
