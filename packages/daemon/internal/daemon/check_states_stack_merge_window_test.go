//go:build e2e

package daemon

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const statesMergeWindowStack = "merge-window"
const statesWindowCIJob = "ci"

func init() {
	registerStatesStack(statesMergeWindowStack, startStatesMergeWindow)
}

func startStatesMergeWindow(r *statesProof) {
	legion := &rankWindow{t: r.t, repo: "acme/legion"}
	legion.origin()
	infra := &rankWindow{t: r.t, repo: "acme/infra", server: legion.server}
	infra.origin()
	legion.github = newRankWindowGitHub(r.t, legion.repo, legion.base)
	infra.github = newRankWindowGitHub(r.t, infra.repo, infra.base)
	legion.github.repoID, infra.github.repoID = statesRepositoryIDs[legion.repo], statesRepositoryIDs[infra.repo]
	legion.github.requiredCheck = statesWindowCIJob
	infra.github.requiredCheck = statesWindowCIJob
	legion.github.readiness, infra.github.readiness = r.statesReadiness(legion), r.statesReadiness(infra)
	legion.github.others = []*rankWindowGitHub{infra.github}
	r.github.window = legion.github
	worker := legion.startWorker()
	r.windows = map[string]*rankWindow{"acme/legion": legion, "acme/infra": infra}
	r.dispatchEnv = append(r.dispatchEnv,
		"DISPATCH_APP_ID=1",
		"DISPATCH_MERGE_WINDOW_REPOS=acme/legion,acme/infra",
		"DISPATCH_MERGE_WINDOW_WORKER_URL="+worker,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s",
		"DISPATCH_MERGE_BOT_MODES=acme/legion=print,acme/infra=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES=acme/legion=4,acme/infra=4",
		"DISPATCH_TEST_MERGE_BOT_FAST=1",
	)
}

// statesReadiness answers, as GitHub's GraphQL does, the readiness facts of a pull request of w at
// the window's current base: that base's commit, the check rollup of the head with the check runs
// the proof holds for it, and the potential merge commit of the head into the base, made in w's
// origin. The merge window judges a pull request only at facts its readiness sweep stored, and
// the sweep stores them only where all of these are read (covered, in
// delivery/window_github_readiness_sweep.go). The answer runs under the window stand-in's lock, so
// merges needs no lock of its own.
func (r *statesProof) statesReadiness(w *rankWindow) func(rankWindowPull, string) map[string]any {
	merges := map[[2]string]string{}
	return func(p rankWindowPull, base string) map[string]any {
		held, _ := r.github.heldAt(p.Head)
		checks := make([]any, 0, len(held))
		for _, run := range held {
			check := map[string]any{"__typename": "CheckRun", "id": fmt.Sprintf("CR_%d", run.id), "name": run.name, "databaseId": run.id,
				"status": strings.ToUpper(run.status), "startedAt": run.startedAt.UTC().Format(time.RFC3339),
				"checkSuite": map[string]any{"app": map[string]any{"databaseId": statesActionsAppID}}}
			if run.conclusion != "" {
				check["conclusion"] = strings.ToUpper(run.conclusion)
			}
			if !run.completedAt.IsZero() {
				check["completedAt"] = run.completedAt.UTC().Format(time.RFC3339)
			}
			checks = append(checks, check)
		}
		fields := map[string]any{"baseRefOid": base, "baseRef": map[string]any{"target": map[string]string{"oid": base}},
			"readinessHead": map[string]any{"commit": map[string]string{"oid": p.Head}, "contexts": map[string]any{
				"totalCount": len(checks), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": checks}}}
		merge, made := merges[[2]string{base, p.Head}]
		if !made {
			var err error
			if merge, err = w.previewMerge(base, p.Head); err != nil {
				r.t.Errorf("make the potential merge of %s#%d (%s) into %s: %v", w.repo, p.Number, p.Head, base, err)
				return fields
			}
			merges[[2]string{base, p.Head}] = merge
		}
		fields["potentialMergeCommit"] = map[string]any{"oid": merge, "readinessMerge": nil,
			"parents": map[string]any{"nodes": []map[string]string{{"oid": base}, {"oid": p.Head}}}}
		return fields
	}
}

// previewMerge makes, in w's origin, the commit that merges head into base, as GitHub makes a pull
// request's potential merge commit: base is its first parent and head its second.
func (w *rankWindow) previewMerge(base, head string) (string, error) {
	bare := filepath.Join(w.server, filepath.FromSlash(w.repo)+".git")
	git := func(args ...string) (string, error) {
		output, err := w.git.Try(w.work, append([]string{"git", "--git-dir=" + bare}, args...)...)
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, output)
		}
		return strings.TrimSpace(output), nil
	}
	tree, err := git("merge-tree", "--write-tree", "--end-of-options", base, head)
	if err != nil {
		return "", err
	}
	tree, _, _ = strings.Cut(tree, "\n")
	return git("commit-tree", "-p", base, "-p", head, "-m", "Test merge", "--end-of-options", tree)
}
