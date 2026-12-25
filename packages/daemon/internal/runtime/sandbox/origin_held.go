package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type workspaceReread func(heads []string) (runtime.WorkspaceWork, error)

func (r *Runtime) leaveOutOriginHeld(ctx context.Context, issue string, mergedHeads []string, work runtime.WorkspaceWork, read workspaceReread) runtime.WorkspaceWork {
	if r.originTips == nil || !work.HoldsWork() {
		return work
	}
	repo, tips, _ := r.workspaceOrigin(ctx, issue, &work)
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
		next := append(heads, found...)
		again, err := read(slices.Clone(next))
		if err == nil && again.PodUID != work.PodUID {
			err = fmt.Errorf("the read again read pod %s, not pod %s: a pod that took its place holds another disk", again.PodUID, work.PodUID)
		}
		if err != nil {
			r.log.Warn("sandbox runtime: the workspace read's work stands as the last read that succeeded: the read again, leaving out the work origin holds, failed",
				"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", found, "err", err)
			break
		}
		heads = next
		held = append(held, found...)
		work = again
	}
	held = slices.DeleteFunc(held, func(commit string) bool {
		return slices.Contains(work.Commits, commit) || (work.Changed && work.Head == commit)
	})
	if work.OriginComparisonLimit == "" && len(heads) == shimwire.MaxWorkspaceWorkMergedHeads && work.HoldsWork() {
		work.OriginComparisonLimit = fmt.Sprintf("%d merged heads", len(heads))
		r.log.Warn("sandbox runtime: the legacy workspace read reached its merged-head limit before completing the origin comparison",
			"issue", issue, "pod", work.PodUID, "repo", repo.String(), "mergedHeadLimit", len(heads))
	}
	if len(held) == 0 {
		return work
	}
	work.OriginHeld = held
	r.log.Info("sandbox runtime: the workspace read left out work that origin holds",
		"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", held, "commits", work.Commits, "commitCount", work.Count)
	return work
}

func (r *Runtime) compareLauncherOrigin(ctx context.Context, issue, pod string, session *launcherSession, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work := runtime.WorkspaceWork{PodUID: pod}
	repo, tips, err := r.workspaceOrigin(ctx, issue, &work)
	if err != nil && (tips == nil || !errors.Is(err, workspace.ErrOriginNotes)) {
		return work, fmt.Errorf("read %s's workspace in pod %s: %w", issue, pod, err)
	}
	verified := make([]string, 0, len(tips))
	for tip, held := range tips {
		if held {
			verified = append(verified, tip)
		}
	}
	slices.Sort(verified)
	compared, err := r.launcherRead(ctx, issue, pod, session, allHeads, mergedHeads, verified)
	if err != nil {
		if errors.Is(err, shimwire.ErrFrameTooLarge) {
			work.OriginComparisonLimit = fmt.Sprintf("%d MiB for launcher snapshot reassembly", shimwire.MaxReassembledBytes>>20)
			err = fmt.Errorf("%s: %w", work.OriginComparisonLimit, err)
		}
		return work, err
	}
	if current, ok := r.podRepository(issue, pod); !ok || current != repo {
		return work, fmt.Errorf("read %s's workspace in pod %s: the pod or its repository changed during the origin comparison", issue, pod)
	}
	return compared, nil
}

func (r *Runtime) workspaceOrigin(ctx context.Context, issue string, work *runtime.WorkspaceWork) (ghrepo.Repository, map[string]bool, error) {
	repo, named := r.podRepository(issue, work.PodUID)
	if !named {
		r.log.Warn("sandbox runtime: the workspace read's work stands unweighed against origin: the runtime cannot name the repository of the pod it read",
			"issue", issue, "pod", work.PodUID, "commits", work.Commits, "commitCount", work.Count)
		return ghrepo.Repository{}, nil, errors.New("the runtime cannot name the repository of the pod it read")
	}
	tips, err := r.readOrigin(ctx, repo)
	if err != nil {
		var limit *workspace.OriginRefListingLimitError
		if errors.As(err, &limit) {
			work.OriginComparisonLimit = fmt.Sprintf("%d MiB for the origin ref listing", limit.Bytes>>20)
		}
		r.log.Warn("sandbox runtime: the read of origin failed; using only verified refs",
			"issue", issue, "pod", work.PodUID, "repo", repo.String(), "commits", work.Commits, "commitCount", work.Count, "err", err)
	}
	return repo, tips, err
}

func (r *Runtime) readOrigin(ctx context.Context, repo ghrepo.Repository) (map[string]bool, error) {
	if deadline, bounded := ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return r.originTips(ctx, repo)
}

func (r *Runtime) podRepository(issue, podUID string) (ghrepo.Repository, bool) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return ghrepo.Repository{}, false
	}
	pod := r.storedPod(name)
	if pod == nil || string(pod.UID) != podUID {
		return ghrepo.Repository{}, false
	}
	return fetchRepository(pod)
}
