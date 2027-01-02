package actors

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// leaveOutOriginHeld leaves out of a workspace read the work that origin already holds, as the
// Agent Sandbox runtime does (sandbox leaveOutOriginHeld): a commit that is the tip of a ref origin
// names is pushed, so it is no work a delete would lose, though no merged head holds it yet. The
// workspace is read again with each such commit, and the working copy's head where it changed, as
// a merged head, until no commit left is one; what the reads left out is the work's OriginHeld. A
// read of an actor whose repository this daemon cannot name, or whose read of origin fails or
// names nothing, stands as it was read. An actor's launcher is of the daemon's release, so it
// takes a SHA-256 merged head, which a pod's older reader may refuse.
func (r *Runtime) leaveOutOriginHeld(ctx context.Context, issue string, mergedHeads []string, work runtime.WorkspaceWork, read func(heads []string) (runtime.WorkspaceWork, error)) runtime.WorkspaceWork {
	if r.originTips == nil || (len(work.Commits) == 0 && !work.Changed) {
		return work
	}
	r.mu.Lock()
	repo := r.repos[issue]
	r.mu.Unlock()
	if repo.IsZero() {
		r.log.Warn("actor runtime: the workspace read's work stands unweighed against origin: this daemon has not adopted the issue's actor, so it cannot name its repository",
			"issue", issue, "actor", work.PodUID, "commits", work.Commits, "commitCount", work.Count)
		return work
	}
	tips, err := r.readOrigin(ctx, repo)
	if err != nil {
		r.log.Warn("actor runtime: the read of origin failed; the workspace read's work stands as read",
			"issue", issue, "actor", work.PodUID, "repo", repo.String(), "commits", work.Commits, "commitCount", work.Count, "err", err)
	}
	if len(tips) == 0 {
		return work
	}
	if work.MergedHeads != nil {
		mergedHeads = work.MergedHeads
	}
	heads := slices.Clone(workspace.MatchingMergedHeads(mergedHeads, work.Head))
	var held []string
	for {
		var found []string
		for _, commit := range work.Commits {
			if tips[commit] && !slices.Contains(heads, commit) && len(heads)+len(found) < shimwire.MaxWorkspaceWorkMergedHeads {
				found = append(found, commit)
			}
		}
		if work.Changed && tips[work.Head] && len(heads)+len(found) < shimwire.MaxWorkspaceWorkMergedHeads &&
			!slices.Contains(heads, work.Head) && !slices.Contains(found, work.Head) {
			found = append(found, work.Head)
		}
		if len(found) == 0 {
			break
		}
		heads = append(heads, found...)
		again, err := read(slices.Clone(heads))
		if err == nil && again.PodUID != work.PodUID {
			err = fmt.Errorf("the read again read actor %s, not actor %s", again.PodUID, work.PodUID)
		}
		if err != nil {
			r.log.Warn("actor runtime: the workspace read's work stands as the last read that succeeded: the read again, leaving out the work origin holds, failed",
				"issue", issue, "actor", work.PodUID, "repo", repo.String(), "originHeld", found, "err", err)
			break
		}
		held = append(held, found...)
		if again.MergedHeads == nil {
			again.MergedHeads = work.MergedHeads
		}
		work = again
	}
	held = slices.DeleteFunc(held, func(commit string) bool {
		return slices.Contains(work.Commits, commit) || (work.Changed && work.Head == commit)
	})
	if len(held) == 0 {
		return work
	}
	work.OriginHeld = held
	r.log.Info("actor runtime: the workspace read left out work that origin holds",
		"issue", issue, "actor", work.PodUID, "repo", repo.String(), "originHeld", held, "commits", work.Commits, "commitCount", work.Count)
	return work
}

// readOrigin reads the tips of origin's refs for repo within half of what ctx has left, so that
// the read again has the other half.
func (r *Runtime) readOrigin(ctx context.Context, repo ghrepo.Repository) (map[string]bool, error) {
	if deadline, bounded := ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return r.originTips(ctx, repo)
}
