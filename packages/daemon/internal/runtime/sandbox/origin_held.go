package sandbox

import (
	"context"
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

func (r *Runtime) leaveOutOriginHeld(ctx context.Context, issue string, mergedHeads []string, work runtime.WorkspaceWork, read func(heads []string) (runtime.WorkspaceWork, error)) runtime.WorkspaceWork {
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
	heads := slices.Clone(mergedHeads)
	if format := commitid.FormatName(work.Head); format != "" {
		heads = slices.DeleteFunc(heads, func(head string) bool { return commitid.FormatName(head) != format })
	}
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

// refusedMergedHeadWidth says whether a failed read again is a reader's refusal of a 64-digit
// merged head it carried: a shim or launcher built before 64-digit merged heads answers its own
// validator's text, "workspace-work mergedHeads <i>, <head>, is not a commit id" (shimwire, from
// 2026-12-06 to this release). Any other failure, a timeout or another refusal, is not one.
func refusedMergedHeadWidth(err error, heads []string) bool {
	if err == nil || !slices.ContainsFunc(heads, func(head string) bool { return commitid.FormatName(head) == commitid.SHA256 }) {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "workspace-work mergedHeads ") && strings.Contains(text, "is not a commit id")
}

func mergedHeadWidthRefusal(kind, refusal string, heads []string) bool {
	for i, head := range heads {
		if commitid.FormatName(head) == commitid.SHA256 &&
			refusal == fmt.Sprintf("%s: %s mergedHeads %d, %q, is not a commit id", shimwire.ErrMalformedFrame, kind, i, head) {
			return true
		}
	}
	return false
}

func withoutSHA256Heads(heads []string) []string {
	kept := make([]string, 0, len(heads))
	for _, head := range heads {
		if commitid.FormatName(head) != commitid.SHA256 {
			kept = append(kept, head)
		}
	}
	return kept
}

// olderSideHeadRefusal is the text a reader built before 64-digit commit ids answers an ordinary
// read with when a side head of the workspace has 64 digits (workspace ownSideHeads, at
// legion-v34.1.0 work.go:78 and :92).
var olderSideHeadRefusal = regexp.MustCompile(`jj answered "[0-9a-f]{64}( [0-9a-f]+)?" for a side head('s evolution)?, not a commit id`)

// refusedSideHeadWidth says whether an ordinary read was refused for a 64-digit side head; the
// reader's all-head read reads no side head and can still answer.
func refusedSideHeadWidth(refusal string) bool {
	return olderSideHeadRefusal.MatchString(refusal)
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
