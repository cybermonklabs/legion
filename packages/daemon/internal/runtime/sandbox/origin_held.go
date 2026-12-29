package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func (r *Runtime) readLeavingOut(ctx context.Context, issue, pod string, mergedHeads []string, firstRead bool, read func(heads []string) (runtime.WorkspaceWork, error)) (runtime.WorkspaceWork, error) {
	work, err := read(mergedHeads)
	if firstRead && asksOnceMore(ctx, err, mergedHeads) {
		mergedHeads = r.withoutSHA256Heads(issue, pod, mergedHeads, err)
		work, err = read(mergedHeads)
	}
	if err == nil {
		work.MergedHeads = mergedHeads
	}
	return work, err
}

func (r *Runtime) withoutSHA256Heads(issue, pod string, mergedHeads []string, refusal error) []string {
	kept := slices.DeleteFunc(slices.Clone(mergedHeads), isSHA256)
	r.log.Info("sandbox runtime: the pod's reader refused a SHA-256 merged head, as a reader made before SHA-256 merged heads does; it is asked once more with the other merged heads alone",
		"issue", issue, "pod", pod, "mergedHeads", mergedHeads, "mergedHeadsKept", kept, "err", refusal)
	return kept
}

func (r *Runtime) leaveOutOriginHeld(ctx context.Context, issue string, work runtime.WorkspaceWork, read func(heads []string) (runtime.WorkspaceWork, error)) runtime.WorkspaceWork {
	if r.originTips == nil || (len(work.Commits) == 0 && !work.Changed) {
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
		r.log.Warn("sandbox runtime: the read of origin failed; using only verified refs",
			"issue", issue, "pod", work.PodUID, "repo", repo.String(), "commits", work.Commits, "commitCount", work.Count, "err", err)
	}
	if len(tips) == 0 {
		return work
	}
	heads := slices.Clone(work.MergedHeads)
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
		if refusedMergedHeadWidth(err, heads) && originHoldsWhole(work, tips) {
			r.log.Info("sandbox runtime: the pod's reader refused the read again's 64-digit merged head, and its whole answer is commits that are origin tips with no change in the working copy; none is work",
				"issue", issue, "pod", work.PodUID, "repo", repo.String(), "originHeld", work.Commits, "err", err)
			held = append(held, work.Commits...)
			work.Commits, work.Count = nil, 0
			break
		}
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

// originHoldsWhole says whether a read's answer is all work origin holds with no read again: the
// answer affirms it read the side heads or every head, the working copy is unchanged, the list is
// whole (its count is its length), and every listed commit is a tip that origin names. A pod made
// before 64-digit merged heads refuses the read again in a SHA-256 repository; this keeps its clean
// case clean and leaves every other answer as the pod read it.
func originHoldsWhole(work runtime.WorkspaceWork, tips map[string]bool) bool {
	if !work.SideHeadsRead || work.Changed || len(work.Commits) == 0 || work.Count != len(work.Commits) {
		return false
	}
	for _, commit := range work.Commits {
		if !tips[commit] {
			return false
		}
	}
	return true
}

func isSHA256(head string) bool {
	sha256, known := commitid.SHA256()
	format, valid := commitid.FormatOf(head)
	return known && valid && format == sha256
}

func asksOnceMore(ctx context.Context, err error, heads []string) bool {
	ended := ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runtime.ErrNoAnswer)
	return !ended && refusedMergedHeadWidth(err, heads)
}

func refusedMergedHeadWidth(err error, heads []string) bool {
	refused := slices.IndexFunc(heads, isSHA256)
	if err == nil || refused < 0 {
		return false
	}
	text, refusal := err.Error(), fmt.Sprintf(" mergedHeads %d, %q, is not a commit id", refused, heads[refused])
	return strings.Contains(text, shimwire.TypeWorkspaceWork+refusal) || strings.Contains(text, shimwire.TypeReadUnpushed+refusal)
}

var olderSideHeadRefusal = func() *regexp.Regexp {
	format, known := commitid.SHA256()
	if !known {
		return nil
	}
	return regexp.MustCompile(fmt.Sprintf(`jj answered "[0-9a-f]{%d}( [0-9a-f]+)?" for a side head('s evolution)?, not a commit id`, format.HexLength()))
}()

func refusedSideHeadWidth(refusal string) bool {
	return olderSideHeadRefusal != nil && olderSideHeadRefusal.MatchString(refusal)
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
