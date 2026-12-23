package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	productionRepo   = "cybermonklabs/legion"
	productionRepoID = 1146927990
)

func (c *apiClient) guardScratchRepository(ctx context.Context, repo string) error {
	c.refuseWriteRedirects()
	if strings.EqualFold(repo, productionRepo) {
		return fmt.Errorf("%s is the production repository: name a scratch repository", repo)
	}
	var meta struct {
		ID            int64  `json:"id"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return err
	}
	switch {
	case meta.ID == productionRepoID || strings.EqualFold(meta.FullName, productionRepo):
		return fmt.Errorf("%s is cybermonklabs/legion on GitHub (%s, id %d): the production repository is refused", repo, meta.FullName, meta.ID)
	case meta.ID == 0 || meta.FullName == "":
		return fmt.Errorf("GitHub answered %s with no full name or id", repo)
	case !strings.EqualFold(meta.FullName, repo):
		return fmt.Errorf("GitHub answers %s as %s: name the scratch repository as GitHub does", repo, meta.FullName)
	case meta.DefaultBranch != "main":
		return fmt.Errorf("scratch repository default branch must be main, not %q", meta.DefaultBranch)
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

func (c *apiClient) mainHead(ctx context.Context, repo string) (string, string, error) {
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return "", "", err
	}
	tree, err := c.tree(ctx, repo, sha)
	return sha, tree, err
}
