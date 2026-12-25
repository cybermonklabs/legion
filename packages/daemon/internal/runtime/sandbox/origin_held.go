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

func (r *Runtime) leaveOutOriginHeld(ctx context.Context, issue, name string, mergedHeads []string, work runtime.WorkspaceWork, read func(heads []string) (runtime.WorkspaceWork, error)) runtime.WorkspaceWork {
	if r.originTips == nil || (len(work.Commits) == 0 && !work.Changed) {
		return work
	}
	repo, named := r.podRepository(issue, name, work.PodUID)
	if !named {
		r.log.Warn("sandbox runtime: the workspace read's work stands unweighed against origin: the runtime cannot name the repository of the pod it read",
			"issue", issue, "pod", work.PodUID, "commits", work.Commits, "commitCount", work.Count)
		return work
	}
	tips, err := r.readOrigin(ctx, repo)
	if err != nil {
		r.log.Warn("sandbox runtime: the read of origin failed; using only verified refs",
			"issue", issue, "pod", work.PodUID, "repo", repo.String(), "commits", work.Commits, "commitCount", work.Count, "err", err)
	}
	if len(tips) == 0 {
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
			err = fmt.Errorf("the read again read pod %s, not pod %s: a pod that took its place holds another disk", again.PodUID, work.PodUID)
		}
		if err != nil {
			r.log.Warn("sandbox runtime: the workspace read's work stands as the last read that succeeded: the read again, leaving out the work origin holds, failed",
				"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", found, "err", err)
			break
		}
		held = append(held, found...)
		work = again
	}
	held = slices.DeleteFunc(held, func(commit string) bool {
		return slices.Contains(work.Commits, commit) || (work.Changed && work.Head == commit)
	})
	if len(held) == 0 {
		return work
	}
	work.OriginHeld = held
	r.log.Info("sandbox runtime: the workspace read left out work that origin holds",
		"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", held, "commits", work.Commits, "commitCount", work.Count)
	return work
}

func (r *Runtime) readOrigin(ctx context.Context, repo ghrepo.Repository) (map[string]bool, error) {
	if deadline, bounded := ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return r.originTips(ctx, repo)
}

func (r *Runtime) podRepository(issue, name, podUID string) (ghrepo.Repository, bool) {
	name, err := r.roundSandbox(issue, name)
	if err != nil {
		return ghrepo.Repository{}, false
	}
	pod := r.storedPod(name)
	if pod == nil || string(pod.UID) != podUID {
		return ghrepo.Repository{}, false
	}
	return fetchRepository(pod)
}
