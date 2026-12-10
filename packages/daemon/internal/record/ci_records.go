package record

import "time"

// AttemptRun is the latest check-run id the daemon observed for one check name (ID), with the
// head GitHub reported that run on (Head) and what the run came to (Conclusion). Those two are
// facts of the run rather than of the settlement that carried it, and they are kept with the id
// because the fence is merged per check name over the settlements of the head it stands at
// (classify's mergeAttemptSets): each name keeps its highest run id, so the head and the
// conclusion must be the ones of that run and never a mixture of two runs'. What they answer is
// which names are red (classify.ApplySettlement derives Failing and Cancelled from them), which
// names are green on the pull request's current head (classify.GreenContexts), and whether GitHub
// has reported a check run on that head itself (classify.ChecksConcludedOnHead). A skipped run
// answers each of them exactly as a succeeded one does (RunConclusion says why).
//
// Both are optional in the stored JSON, so a row written before dispatch://INFRA-714 added them
// still parses, and such a row carries neither. It fails closed on both readings: an empty Head
// is no head, so the run is never one on the current head, and an empty Conclusion is no
// conclusion, so it never makes its name red. The names of such a row come to what the stored
// Failing and Cancelled lists say of them, which is what they came to before.
//
// GitHubConclusion is the word GitHub gave the run (success, neutral, skipped, timed_out, or one
// GitHub adds later), as the listener's settlement carried it, and only once intake's decoder
// took it for a word (decodeChecks). It decides nothing: every decision reads Conclusion, so two
// runs that differ only in their word decide alike. It is kept so the texts the roles read name a
// run by GitHub's own word rather than by the coarser conclusion. It is optional in the stored
// JSON too: a row written before dispatch://INFRA-4135 added it carries no word and reads as it
// did, a run named by its conclusion, and a daemon of the release before this one ignores it.
type AttemptRun struct {
	Name             string        `json:"name"`
	ID               int64         `json:"id"`
	Head             string        `json:"head,omitempty"`
	Conclusion       RunConclusion `json:"conclusion,omitempty"`
	GitHubConclusion string        `json:"githubConclusion,omitempty"`
}

// RunConclusion is what one check run concluded, as the settlement reporting it said: the
// listener names a run that failed and a run that was cancelled, and a run it reports as neither
// succeeded, since it settles a commit only once every check it has seen there is terminal
// (classify.ApplySettlement, which reads a candidate's Failing and Cancelled lists for it). A run
// the settlement's skipped group names is skipped: GitHub concluded it skipped, so it ran nothing
// on that head. Every decision takes a skipped run exactly as a succeeded one
// (dispatch://INFRA-4135 R2): neither makes its name red, each is a run on the head GitHub
// reported it on, and each makes its name green there (classify.GreenContexts), since GitHub's
// branch protection takes a skipped required check as passing. Only the texts the roles read name
// it differently, so no role is told that a check which never ran passed. "" is a run recorded
// before the conclusion was kept beside the id.
type RunConclusion string

const (
	RunSucceeded RunConclusion = "succeeded"
	RunSkipped   RunConclusion = "skipped"
	RunFailed    RunConclusion = "failed"
	RunCancelled RunConclusion = "cancelled"
)

// CommitStatus is one commit status a CI settlement named for the head it was of: GitHub's
// context, the state the newest terminal status of that context came to, spelled as GitHub
// spells it (CommitStatusSuccess, CommitStatusFailure, CommitStatusError), and GitHub's
// created_at of that status. A status is an entry of its own kind, apart from the check runs, so
// a context that shares its name with a check run is never that run. CreatedAt is what orders two
// statuses of one context (classify.ClassifySettlement, ApplySettlement): a status has no id, and
// the listener numbers the settlements of a record the bucket's TTL removed and wrote again
// afresh, so its generation does not order them. It is a plain field, since every status a
// settlement names carries one (intake's decodeChecks). Head is the head whose settlement named
// the status: the pull request keeps the statuses of its checked head (PullRequest.Statuses),
// and each text names only those stamped with the head it is about (workflow's settledChecks and
// headChecks), since a daemon of an earlier release writes checked_head after a rollback and
// leaves this list as it was. A settlement's own list (Settlement.Statuses) carries no stamp: the
// settlement names its head, and the stamp is put on where the list is kept
// (classify.ApplySettlement).
type CommitStatus struct {
	Context   string            `json:"context"`
	State     CommitStatusState `json:"state"`
	CreatedAt time.Time         `json:"created_at"`
	Head      string            `json:"head,omitempty"`
}

// CommitStatusState is the state a settlement names a commit status in. GitHub's other states,
// pending and expected, are never recorded, so no settlement names one.
type CommitStatusState string

const (
	CommitStatusSuccess CommitStatusState = "success"
	CommitStatusFailure CommitStatusState = "failure"
	CommitStatusError   CommitStatusState = "error"
)

// Failed is whether the status is a failed one: in failure or in error.
func (s CommitStatus) Failed() bool {
	return s.State == CommitStatusFailure || s.State == CommitStatusError
}

// StampedWith is whether the status is one the pull request keeps for head: it carries head's
// stamp (PullRequest.Statuses). A status with no stamp, as a settlement names it, is kept for no
// head. It is the one place that test is written, and the classification of a settlement
// (classify's statusNews), the merge of its statuses (mergedStatuses) and each text that names
// them (workflow's keptStatuses) read it, so none of them can drift from another.
func (s CommitStatus) StampedWith(head string) bool {
	return s.Head != "" && s.Head == head
}

// ClassifiedPush is one branch push as the daemon records it: a fact about two commits, the head it
// replaced (Before) and the head it left (SHA), true whenever it is learned, and whose push it was.
type ClassifiedPush struct {
	SHA string `json:"sha"`
	// Before is the head the push replaced, empty when the push did not say.
	Before string `json:"before,omitempty"`
	// ByReviewApp is whether the push was the review App's (its pusher is the review App's bot login).
	ByReviewApp bool `json:"byReviewApp,omitempty"`
	// Sender is the login of the account that pushed (the webhook's sender), empty from a listener
	// that predates the field. A synchronize names its move's push by it (classify.pushOf).
	Sender string `json:"sender,omitempty"`
}

// NoCommit is the commit GitHub names for a ref that does not exist: a push webhook's `after`
// when the push deleted the branch, and its `before` when the push created it.
const NoCommit = "0000000000000000000000000000000000000000"
