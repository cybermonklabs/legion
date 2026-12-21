//go:build e2e

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The pushed branch is the only durable copy of the marker after the issue's Sandbox and disk go.
func (r *liveRig) checkLostVolume() error {
	c := r.claim("lost-volume")
	if err := r.ensureRunning(c); err != nil {
		return err
	}
	dir, err := workspace.Location(TreeRoot, r.env.repo, c.issue)
	if err != nil {
		return err
	}
	base, err := r.githubHead(r.defaultBranch)
	if err != nil {
		return err
	}
	if err := r.sweepStaleRunBranches(); err != nil {
		return err
	}
	marker, content := ".legion-e2e/"+c.issue+".txt", fmt.Sprintf("the commit only %s holds, pushed at %s\n", dir.Bookmark, time.Now().UTC().Format(time.RFC3339Nano))
	branchHead, err := r.pushRunCommit(dir.Bookmark, base, marker, content)
	if err != nil {
		return err
	}
	if branchHead == base {
		return fmt.Errorf("the pushed %s has the same commit as the default branch: %s", dir.Bookmark, branchHead)
	}
	note("operator", "pushed %s on %s at %s, adding %s on the default branch's %s", dir.Bookmark, r.env.repo, branchHead, marker, base)

	r.stopRuntime()
	name := SandboxName(c.token)
	if _, err := r.kubectl("delete", "sandbox", name, "--wait=true", "--timeout=5m"); err != nil {
		return err
	}
	if err := r.awaitDiskGone(c); err != nil {
		return err
	}
	c.loc, c.last, c.state = nil, nil, stateNone
	note("operator", "deleted Sandbox %s while no runtime ran; its pod's own disk %s went with it", name, issueDiskName(c.token))

	if err := r.startRuntime(); err != nil {
		return err
	}
	if err := r.rt.ReconcileOrphans(r.ctx, r.known(c), time.Hour); err != nil {
		return err
	}
	since := time.Now()
	if err := r.recordSandbox(name); err != nil {
		return err
	}
	c.bootToken, c.gen = r.reg.mint(c.token, true)
	// A plain Spawn: nothing tells the launch that a disk was lost any more, since every launch of
	// an issue starts on a disk of its own. workspace-init provisions on the issue's branch
	// because origin holds one (internal/workspace's Provision), not because this names it.
	loc, err := r.rt.Spawn(r.ctx, r.spec(c, ""))
	if err != nil {
		return err
	}
	c.loc, c.last, c.state = &loc, &loc, stateRunning
	if _, err := r.awaitRunning(c, since); err != nil {
		return err
	}
	if _, err := r.exec(c, "test", "!", "-e", dir.Clone+"/.git/objects/info/alternates"); err != nil {
		return fmt.Errorf("the recovered issue's clone still has an alternates file: %w", err)
	}
	if _, err := r.exec(c, "git", "--git-dir="+dir.Clone+"/.git", "fsck", "--connectivity-only", "--no-progress"); err != nil {
		return fmt.Errorf("git fsck of the recovered issue's clone: %w", err)
	}
	log, err := r.initLog(name)
	if err != nil {
		return err
	}
	if want := "workspace-init: " + dir.Dir + " on " + dir.Bookmark + " from " + r.defaultBranch + "\n"; !strings.Contains(log, want) {
		return fmt.Errorf("the recovered pod's init log lacks %q: %s", strings.TrimSpace(want), strings.TrimSpace(log))
	}
	parent, err := r.exec(c, "jj", "-R", dir.Dir, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	if err != nil {
		return err
	}
	if parent != branchHead {
		return fmt.Errorf("the recovered workspace's @- is %q, want %s's commit %s (the default branch is %s)", parent, dir.Bookmark, branchHead, base)
	}
	held, err := r.exec(c, "cat", dir.Dir+"/"+marker)
	if err != nil || held != strings.TrimSpace(content) {
		return fmt.Errorf("the recovered workspace's %s holds %q (%v), want %q", marker, held, err, strings.TrimSpace(content))
	}
	note("runtime", "Spawn(%s) into a new Sandbox, a new pod and a disk of that pod's own; its workspace stands on %s", c.token, dir.Bookmark)
	note("operator", "init log: %s; workspace @- %s = %s, not the default branch's %s; %s holds the pushed line", oneLine(log), parent, dir.Bookmark, base, marker)
	return nil
}

// pushRunCommit puts branch on the run's repository at a new commit on parent that adds path
// holding content — built with GitHub's git data API, so nothing reaches the default branch — and
// deletes it when the run ends, whatever happens in between, while it still names that commit: a
// branch at another commit is not the run's own, and is left as it is. It returns the commit.
func (r *liveRig) pushRunCommit(branch, parent, path, content string) (string, error) {
	github, err := r.github()
	if err != nil {
		return "", err
	}
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := github.Get(r.ctx, "/git/commits/"+parent, &commit); err != nil {
		return "", fmt.Errorf("read the commit %s: %w", parent, err)
	}
	var tree, created struct {
		SHA string `json:"sha"`
	}
	if err := github.Post(r.ctx, "/git/trees", map[string]any{
		"base_tree": commit.Tree.SHA,
		"tree":      []map[string]string{{"path": path, "mode": "100644", "type": "blob", "content": content}},
	}, &tree); err != nil {
		return "", fmt.Errorf("write the tree adding %s: %w", path, err)
	}
	if err := github.Post(r.ctx, "/git/commits", map[string]any{
		"message": runCommitMessage(branch), "tree": tree.SHA, "parents": []string{parent},
	}, &created); err != nil {
		return "", fmt.Errorf("write the commit adding %s: %w", path, err)
	}
	r.t.Cleanup(func() {
		if err := r.deleteBranchAt(branch, created.SHA); err != nil {
			fmt.Printf("teardown: could not delete branch %s of %s: %v\n", branch, r.env.repo, err)
		}
	})
	if err := github.Post(r.ctx, "/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": created.SHA}, nil); err != nil {
		return "", fmt.Errorf("create refs/heads/%s at %s: %w", branch, created.SHA, err)
	}
	return created.SHA, nil
}

// Killed live runs can leave their test branches behind. Recheck the commit before deletion.
func (r *liveRig) sweepStaleRunBranches() error {
	github, err := r.github()
	if err != nil {
		return err
	}
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.Get(r.ctx, "/git/matching-refs/heads/legion/S4A-", &refs); err != nil {
		return fmt.Errorf("list the legion/S4A- branches of %s: %w", r.env.repo, err)
	}
	var branches []runBranch
	heads := map[string]string{}
	for _, ref := range refs {
		var commit struct {
			Message   string `json:"message"`
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		}
		if err := github.Get(r.ctx, "/git/commits/"+ref.Object.SHA, &commit); err != nil {
			return fmt.Errorf("read the commit %s of %s: %w", ref.Object.SHA, ref.Ref, err)
		}
		name := strings.TrimPrefix(ref.Ref, "refs/heads/")
		branches = append(branches, runBranch{name: name, message: commit.Message, committed: commit.Committer.Date})
		heads[name] = ref.Object.SHA
	}
	for _, name := range staleRunBranches(branches, time.Now()) {
		if err := r.deleteBranchAt(name, heads[name]); err != nil {
			return err
		}
		note("operator", "deleted %s on %s, a killed run's test branch at %s, older than %s", name, r.env.repo, heads[name], staleRunBranchAge)
	}
	return nil
}

// deleteBranchAt deletes branch of the run's repository while it names sha: one gone already, or
// at another commit, is left as it is.
func (r *liveRig) deleteBranchAt(branch, sha string) error {
	github, err := r.github()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.Get(ctx, "/git/ref/heads/"+branchPath(branch), &ref); err != nil {
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("read refs/heads/%s: %w", branch, err)
	}
	if ref.Object.SHA != sha {
		fmt.Printf("teardown: left branch %s of %s, now at %s, not the run's %s\n", branch, r.env.repo, ref.Object.SHA, sha)
		return nil
	}
	return r.deleteBranch(branch)
}

// The live proof writes GitHub refs; its ordinary provisioning lease is read-only.
func (r *liveRig) github() (githubrest.Client, error) {
	lease, err := r.tokens.apps.Token(r.ctx, appauth.Implement, r.env.repo.Owner())
	if err != nil {
		return githubrest.Client{}, fmt.Errorf("minting the implement App's write token for %s: %w", r.env.repo, err)
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI("", r.env.repo)}, nil
}

// githubHead is the commit GitHub names for branch of the run's repository.
func (r *liveRig) githubHead(branch string) (string, error) {
	github, err := r.github()
	if err != nil {
		return "", err
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.Get(r.ctx, "/git/ref/heads/"+branchPath(branch), &ref); err != nil {
		return "", fmt.Errorf("read refs/heads/%s of %s: %w", branch, r.env.repo, err)
	}
	if ref.Object.SHA == "" {
		return "", fmt.Errorf("read refs/heads/%s of %s: GitHub named no commit", branch, r.env.repo)
	}
	return ref.Object.SHA, nil
}

// deleteBranch deletes branch of the run's repository; one already gone is no failure.
func (r *liveRig) deleteBranch(branch string) error {
	github, err := r.github()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, github.API+"/git/refs/heads/"+branchPath(branch), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+github.Token)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	switch response.StatusCode {
	case http.StatusNoContent, http.StatusNotFound, http.StatusUnprocessableEntity:
		return nil
	}
	return fmt.Errorf("DELETE refs/heads/%s answered %s: %s", branch, response.Status, strings.TrimSpace(string(body)))
}

// branchPath is branch as the path of its ref: each character a URL path reads as its own syntax
// escaped, each `/` kept.
func branchPath(branch string) string {
	return strings.ReplaceAll(url.PathEscape(branch), "%2F", "/")
}
