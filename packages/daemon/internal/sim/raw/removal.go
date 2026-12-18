package raw

import (
	"slices"
	"time"
)

// RemovalClass is the cause of a pull request's removal from a merge queue.
type RemovalClass string

const (
	// RemovalMerged is a removal by the merge queue as it merged the pull request.
	RemovalMerged RemovalClass = "merged"
	// RemovalFailedChecks is a removal by the merge queue after a required check of the entry's
	// own group failed.
	RemovalFailedChecks RemovalClass = "failed-checks"
	// RemovalConflict is a removal by the merge queue of an entry it could not build a group of.
	RemovalConflict RemovalClass = "conflict"
	// RemovalHeadPushed is a removal at a new head of the pull request, pushed while it was queued.
	RemovalHeadPushed RemovalClass = "head-pushed"
	// RemovalDequeued is a removal by a person or an agent's App.
	RemovalDequeued RemovalClass = "dequeued"
	// RemovalUnknown is a removal none of the other classes fits.
	RemovalUnknown RemovalClass = "unknown"
)

// RemovalCause is the cause of a removal: its class and, where the class is GitHub's own reason
// for the removal, the word GitHub gives (GitHubReason); "" where the class is the classifier's,
// read from GitHub's REST facts (ClassifyRemoval), which the output counts apart.
type RemovalCause struct {
	Class        RemovalClass
	GitHubReason string
}

// githubReasonClasses is the class of each reason GitHub's GraphQL API gives a removal
// (RemovedFromMergeQueueEvent.reason). A pull request removed at a new head reads as manual there.
var githubReasonClasses = map[string]RemovalClass{
	"merged":         RemovalMerged,
	"failed_checks":  RemovalFailedChecks,
	"merge_conflict": RemovalConflict,
	"manual":         RemovalDequeued,
}

// mergeAtRemoval is how far apart the merge of a pull request and the merge queue's removal of it
// may be for the merge to be the removal's cause: GitHub writes the two in the same second or up to
// three seconds apart, either first.
const mergeAtRemoval = 10 * time.Second

// ClassifyRemoval names the cause of removal, a removed_from_merge_queue event of the timeline of
// the pull request pr. Where GitHub's own reason for it is given (githubReason, read outside the
// collection with GraphQL, which REST does not serve), the cause is GitHub's reason: its class,
// or RemovalUnknown for a word this reader does not know, with the word beside it. Where none is,
// the cause is read from GitHub's REST facts: the pull request's timeline and the window's
// merge_group runs (groups), the first of these that holds:
//
//   - merged: the merge queue's App removed it, and the timeline holds a merge of it within
//     mergeAtRemoval of the removal;
//   - head-pushed: another actor removed it, and a commit or a force push of the pull request falls
//     after its last add to the queue and at or before the removal;
//   - dequeued: another actor removed it, a person or an agent's App;
//   - conflict: the merge queue's App removed it, and no group of it was built between its last add
//     and the removal;
//   - failed-checks: the merge queue's App removed it, and a run of the last group of it built
//     before the removal ended in failure, or was cancelled after the removal while it ran at it:
//     the queue removes an entry at the first required check that fails, before its run ends;
//   - unknown: none of these.
//
// A group is of pr where its run's head branch names pr (Run.Group).
func ClassifyRemoval(pr int, removal TimelineEvent, timeline []TimelineEvent, groups []Run, githubReason string) RemovalCause {
	if githubReason != "" {
		class, known := githubReasonClasses[githubReason]
		if !known {
			class = RemovalUnknown
		}
		return RemovalCause{Class: class, GitHubReason: githubReason}
	}
	at := removal.At
	var entered time.Time
	for _, event := range timeline {
		if event.Kind == EventAddedToQueue && !event.At.After(at) && event.At.After(entered) {
			entered = event.At
		}
	}
	if removal.Actor != MergeQueueApp {
		pushed := slices.ContainsFunc(timeline, func(event TimelineEvent) bool {
			return (event.Kind == EventCommitted || event.Kind == EventForcePushed) && event.At.After(entered) && !event.At.After(at)
		})
		if pushed {
			return RemovalCause{Class: RemovalHeadPushed}
		}
		return RemovalCause{Class: RemovalDequeued}
	}
	merged := slices.ContainsFunc(timeline, func(event TimelineEvent) bool {
		return event.Kind == EventMerged && event.At.Sub(at).Abs() <= mergeAtRemoval
	})
	if merged {
		return RemovalCause{Class: RemovalMerged}
	}
	var own []Run
	for _, run := range groups {
		if run.Group != nil && run.Group.PullRequest == pr && !run.Created.Before(entered) && !run.Created.After(at) {
			own = append(own, run)
		}
	}
	if len(own) == 0 {
		return RemovalCause{Class: RemovalConflict}
	}
	last := slices.MaxFunc(own, func(a, b Run) int { return a.Started.Compare(b.Started) }).HeadBranch
	failed := slices.ContainsFunc(own, func(run Run) bool {
		return run.HeadBranch == last && (run.Conclusion == "failure" || (run.Conclusion == "cancelled" && run.Updated.After(at)))
	})
	if failed {
		return RemovalCause{Class: RemovalFailedChecks}
	}
	return RemovalCause{Class: RemovalUnknown}
}
