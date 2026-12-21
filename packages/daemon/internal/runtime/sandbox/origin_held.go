package sandbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// leaveOutOriginHeld weighs work, the answer of a read of issue's workspace made with mergedHeads,
// against what origin holds now (Options.OriginTips), and answers the read that results.
//
// The pod's read counts as work each commit that the clone's own view of origin does not hold
// (workspace.WorkRevset), and that view is the clone's last fetch: an issue pod's clone fetches the
// default branch and the issue's branches alone, and a ref pushed after the last fetch, such as a
// tag a role keeps a commit under with `git push origin <commit>:refs/tags/<name>`, is in no view
// until the next one, since such a push writes no ref in the clone. The read then names that commit
// as work no branch or tag on origin holds, a round's replacement tells the architect it is lost,
// and a round or a release keeps the pod for it.
//
// So where work lists commits, the runtime reads origin's branches and tags of the pod's
// repository, and each listed commit one of them names is held: it reads the workspace again with
// those commits beside mergedHeads (read), which leaves each out with its ancestors as it leaves a
// merged head out, and does so again for any commit the next answer lists that origin names, while
// the frame has room for more heads (shimwire.MaxWorkspaceWorkMergedHeads). The answer names the
// commits it left out (runtime.WorkspaceWork.OriginHeld). Only listed commits are weighed, the
// first shimwire.MaxWorkspaceWorkCommits of each answer: a commit held only through an origin ref
// that names a commit no answer lists, such as a descendant past the list or one the clone does not
// hold, stays work.
//
// Anything that keeps the weighing from being made leaves the answer as it stands, since a work
// commit counted as held would let a release take the pod with it: no reader of origin, a pod the
// runtime cannot name the repository of, a read of origin that fails, and a read again that fails
// or reads another pod. A pod whose shim or launcher ignores merged heads answers the same commits
// again, and those are not named as left out.
//
// The read of origin and each read again share what is left of ctx's bound, and a read again that
// runs out of it fails, so the first read stands. The read of origin takes at most half of what is
// left (readOrigin), so a slow origin leaves the read again the other half, a read that snapshots
// the same working copy the first read did.
func (r *Runtime) leaveOutOriginHeld(ctx context.Context, issue string, mergedHeads []string, work runtime.WorkspaceWork, read func(heads []string) (runtime.WorkspaceWork, error)) runtime.WorkspaceWork {
	if r.originTips == nil || len(work.Commits) == 0 {
		return work
	}
	repo, named := r.podRepository(issue, work.PodUID)
	if !named {
		r.log.Warn("sandbox runtime: the workspace read's work stands unweighed against origin: the runtime cannot name the repository of the pod it read",
			"issue", issue, "pod", work.PodUID, "commits", work.Commits, "commitCount", work.Count)
		return work
	}
	tips, err := r.readOrigin(ctx, repo)
	if err != nil {
		r.log.Warn("sandbox runtime: the workspace read's work stands unweighed against origin: the read of origin's branches and tags failed",
			"issue", issue, "pod", work.PodUID, "repo", repo.String(), "commits", work.Commits, "commitCount", work.Count, "err", err)
		return work
	}
	heads := slices.Clone(mergedHeads)
	var held []string
	for {
		var found []string
		for _, commit := range work.Commits {
			if tips[commit] && !slices.Contains(heads, commit) && len(heads)+len(found) < shimwire.MaxWorkspaceWorkMergedHeads {
				found = append(found, commit)
			}
		}
		if len(found) == 0 {
			break
		}
		heads = append(heads, found...)
		again, err := read(slices.Clone(heads))
		if err == nil && again.PodUID != work.PodUID {
			err = fmt.Errorf("the read again read pod %s, not pod %s: a pod that took its place holds another disk", again.PodUID, work.PodUID)
		}
		if err != nil {
			r.log.Warn("sandbox runtime: the workspace read's work stands as the last read that succeeded: the read again, leaving out the work origin's branches or tags hold, failed",
				"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", found, "err", err)
			break
		}
		held = append(held, found...)
		work = again
	}
	held = slices.DeleteFunc(held, func(commit string) bool { return slices.Contains(work.Commits, commit) })
	if len(held) == 0 {
		return work
	}
	work.OriginHeld = held
	r.log.Info("sandbox runtime: the workspace read left out work that origin's branches or tags hold, which the pod's clone had not fetched",
		"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", held, "commits", work.Commits, "commitCount", work.Count)
	return work
}

// readOrigin is the read of origin's branches and tags of repo (Options.OriginTips) within half of
// what is left of ctx's bound, so the read again keeps at least as long as origin took, and within
// ctx alone where it has none.
func (r *Runtime) readOrigin(ctx context.Context, repo ghrepo.Repository) (map[string]bool, error) {
	if deadline, bounded := ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return r.originTips(ctx, repo)
}

// podRepository is the repository the workspace-init of issue's pod podUID names (fetchRepository),
// read from the pod store, and false where the store holds no pod of that uid for issue or the pod
// names none.
func (r *Runtime) podRepository(issue, podUID string) (ghrepo.Repository, bool) {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return ghrepo.Repository{}, false
	}
	pod := r.storedPod(name)
	if pod == nil || string(pod.UID) != podUID {
		return ghrepo.Repository{}, false
	}
	return fetchRepository(pod)
}
