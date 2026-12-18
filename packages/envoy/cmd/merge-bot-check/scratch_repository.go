package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// The guard every check that writes to a scratch repository runs before its first write: the
// repository is the one it names, not cybermonklabs/legion, with its one merge-queue ruleset active
// and set as the check needs, and its default branch main. github-groups uses it, and so does every
// later check that writes to a scratch repository; none keeps its own copy.

// The production repository, by the name and the id GitHub answers for it.
const (
	productionRepo   = "cybermonklabs/legion"
	productionRepoID = 1146927990
)

// guardScratchRepository refuses, before any write, a repository GitHub answers as
// cybermonklabs/legion, by full name or by id, or as any name but repo: a renamed or moved
// repository's old name resolves to its new one, sjawhar/legion to cybermonklabs/legion. It also
// refuses a default branch other than main, and makes c refuse to follow GitHub's redirect of any
// write, since a 307 re-sends the write, token and body, to the repository the old name now names.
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

// errWriteRedirect is the refusal of a write GitHub redirects.
var errWriteRedirect = errors.New("refusing GitHub's redirect of a write")

// refuseWriteRedirects makes c follow a redirect only of a read. Go's client re-sends a 307 or 308
// with the same method, body and token, so a write GitHub redirects would land where the redirect
// points.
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

// scratchMergeQueueRuleset reads the scratch repository's one merge-queue ruleset, refused unless it
// is active and check passes it. It answers what it found, also with an error, so a record keeps it.
func (c *apiClient) scratchMergeQueueRuleset(ctx context.Context, repo string, check func(ruleset) result) (ruleset, error) {
	var found ruleset
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, err
	}
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, err
		}
		for _, rule := range rules.Rules {
			if rule.Type != "merge_queue" {
				continue
			}
			if found.ID != 0 {
				return found, fmt.Errorf("scratch repository has multiple merge queue rulesets")
			}
			found = rules
			var settings result
			checkScratchEnforcement(rules, &settings)
			more := check(rules)
			settings.unknown = append(settings.unknown, more.unknown...)
			settings.failures = append(settings.failures, more.failures...)
			if len(settings.unknown) > 0 || len(settings.failures) > 0 {
				return found, fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
			}
		}
	}
	if found.ID == 0 {
		return found, fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	return found, nil
}

// checkScratchEnforcement reads a recorded scratch ruleset's enforcement: a disabled or evaluate-only
// ruleset requires none of its checks, so a measurement under it proves nothing, and one that
// records none cannot be read.
func checkScratchEnforcement(r ruleset, out *result) {
	switch r.Enforcement {
	case "active":
	case "":
		out.unread("scratch ruleset %d records no enforcement", r.ID)
	default:
		out.unread("scratch ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", r.ID, r.Enforcement)
	}
}

// mainHead answers the scratch repository's main head commit and its tree.
func (c *apiClient) mainHead(ctx context.Context, repo string) (string, string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/ref/heads/main", &ref); err != nil {
		return "", "", err
	}
	tree, err := c.tree(ctx, repo, ref.Object.SHA)
	return ref.Object.SHA, tree, err
}
