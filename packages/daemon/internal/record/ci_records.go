package record

import (
	"iter"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// AttemptRun is the latest check-run id the daemon observed for one check name (ID), with the
// head GitHub reported that run on (Head) and what the run came to (Conclusion). Those two are
// facts of the run rather than of the settlement that carried it, and they are kept with the id
// because the fence is merged per check name over the settlements of the head it stands at
// (classify's mergeAttemptSets): each name keeps its highest run id, so the head and the
// conclusion must be the ones of that run and never a mixture of two runs'. What they answer is
// which names are red (classify.ApplySettlement derives Failing and Cancelled from them), which
// names are green on the pull request's current head (classify.GreenContexts), and whether GitHub
// has reported a check run on that head itself (classify.ChecksConcludedOnHead). A skipped run
// answers the last two exactly as a succeeded one does (RunConclusion says why); for the first, a
// run GitHub concluded skipped by its word says nothing, and its name comes to what Verdict says
// (RanNothing).
//
// Both are optional in the stored JSON, so a row written before dispatch://INFRA-714 added them
// still parses, and such a row carries neither. It fails closed on both readings: an empty Head
// is no head, so the run is never one on the current head, and an empty Conclusion is no
// conclusion, so it never makes its name red. The names of such a row come to what the stored
// Failing and Cancelled lists say of them, which is what they came to before.
//
// GitHubConclusion is the raw word from the settlement. For a run outside the CI groups, intake
// uses it to determine Conclusion. The daemon also uses the word for display and to distinguish
// a run GitHub skipped from a neutral result, because only the former keeps the older CI verdict.
// A record without the word displays the stored conclusion.
//
// Verdict is kept on a run GitHub concluded skipped (RanNothing) alone: the newest run
// of its name below it that the settlements of the head reported and that was not skipped, which is
// what the name comes to in the failing and cancelled lists (classify's concludedBy), and the run
// a later report of the name must be newer than to change that (mergeAttemptSets). It is no run of
// the fence: the fence's run of the name is this skipped one, and the merge gate reads it as it
// reads any skipped run. It is zero where no such run was reported, and on every run that did not
// skip, which decides its name itself. It travels with the run wherever the fence goes - the
// pull request's row, the fences it remembers of its settled heads, a head run's anchor - and is
// optional in the stored JSON, so a row written before it reads as one that knows no such run, and
// a daemon of the release before ignores it and drops it at its next write.
//
// AppID is the ID of the GitHub App that posted the run, or 0 when the settlement named none.
// Pinned verification checks and settlement notices use it with the run's own conclusion.
// The field is optional in the stored JSON.
type AttemptRun struct {
	Name             string        `json:"name"`
	ID               int64         `json:"id"`
	Head             string        `json:"head,omitempty"`
	Conclusion       RunConclusion `json:"conclusion,omitempty"`
	GitHubConclusion string        `json:"githubConclusion,omitempty"`
	AppID            int64         `json:"appId,omitempty"`
	// SecondaryVerificationAppResults holds the other Apps' Dispatch verification results
	// as app:id:conclusion; entries, ordered by App ID. These results can satisfy a pinned
	// requirement or wake a role, but do not decide ordinary CI.
	SecondaryVerificationAppResults string `json:"secondaryVerificationAppResults,omitempty"`
	// InNoGroup keeps the run's own result for merge readiness, apart from ordinary CI.
	InNoGroup bool `json:"inNoGroup,omitempty"`
	// ConclusionGeneration orders in-place conclusion updates to the same ungrouped run,
	// even when an older settlement contributes a new run of a different check.
	ConclusionGeneration int64      `json:"conclusionGeneration,omitempty"`
	Verdict              RunVerdict `json:"verdict,omitzero"`
}

// SecondaryVerificationResult is one other App's check run and its exact GitHub conclusion.
type SecondaryVerificationResult struct {
	AppID      int64
	ID         int64
	Conclusion string
}

// SecondaryVerificationResults reads valid entries of the stored secondary verification key.
func SecondaryVerificationResults(key string) iter.Seq[SecondaryVerificationResult] {
	return func(yield func(SecondaryVerificationResult) bool) {
		for key != "" {
			var row string
			var terminated bool
			row, key, terminated = strings.Cut(key, ";")
			if !terminated {
				return
			}
			app, rest, hasApp := strings.Cut(row, ":")
			id, conclusion, hasID := strings.Cut(rest, ":")
			appID, appErr := strconv.ParseInt(app, 10, 64)
			runID, idErr := strconv.ParseInt(id, 10, 64)
			if !hasApp || !hasID || appErr != nil || idErr != nil || appID <= 0 || runID <= 0 || len(conclusion) > 32 ||
				strings.IndexFunc(conclusion, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) >= 0 {
				continue
			}
			if !yield(SecondaryVerificationResult{AppID: appID, ID: runID, Conclusion: conclusion}) {
				return
			}
		}
	}
}

// RanNothing reports whether the run says nothing of what its check came to, for the failing and
// cancelled lists the roles read: GitHub concluded it skipped, by its word, and no list of the
// settlement named it failed or cancelled. The shared CI conclusion vocabulary
// (cievidence.Conclusion.RanNothing) gives the literal-skipped meaning: a neutral run is a
// conclusion its job chose and decides, and a run whose word was not carried decides as before.
// This adapts that vocabulary to the record, as CommitStatus.Failed and StampedWith interpret
// their fields, so classify reads the record without importing the CI evidence contract.
// The fence and merge gate continue to read Conclusion, where RunSkipped is green.
func (run AttemptRun) RanNothing() bool {
	return cievidence.Conclusion(run.GitHubConclusion).RanNothing() && run.Conclusion != RunFailed && run.Conclusion != RunCancelled
}

// RunVerdict is a run of a check name as it decides that name beside a newer run of the name that
// GitHub skipped (AttemptRun.Verdict): its id, what it concluded, and GitHub's word for it where
// the settlement carried one. A value, so two runs compare whole.
type RunVerdict struct {
	ID               int64         `json:"id"`
	Conclusion       RunConclusion `json:"conclusion"`
	GitHubConclusion string        `json:"githubConclusion,omitempty"`
}

// RunConclusion is what one check run concluded, as the settlement reporting it said: the
// listener names a run that failed and a run that was cancelled, and a run it reports as neither
// succeeded, since it settles a commit only once every check it has seen there is terminal
// (classify.ApplySettlement, which reads a candidate's Failing and Cancelled lists for it). A run
// the settlement's skipped group names is skipped: GitHub concluded it skipped, so it ran nothing
// on that head, or neutral, so it ran and proved nothing. The listener puts both in that group, by
// the one table of conclusion classes, where a listener of an earlier release put a neutral run in
// passed; GitHubConclusion tells the two apart. Every decision takes a skipped run exactly as a
// succeeded one: neither makes its name red in the fence, each is a run on the head GitHub
// reported it on, and each makes its name green there (classify.GreenContexts), since GitHub's
// branch protection takes a skipped or neutral required check as passing. The texts the roles
// read name it differently, so no role is told that a check which never ran, or proved nothing,
// passed; and the failing and cancelled lists they read take a run GitHub concluded skipped (not
// neutral) as saying nothing of its name, so an older run's failure stands beside it
// (classify.EffectiveOutcome, concludedBy). An ungrouped run uses its own conclusion but does not
// contribute to either list. An empty conclusion is unknown, not succeeded.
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

// HeadRun is a pull request's head run (PullRequest.Run): Anchor, the judgement before the run's
// first step; Pushes, the anchor's pushes and every push recorded since, in delivery
// order, less those the record's bound let go; Names, the moves synchronizes that moved no head
// named while the run was open (classify.NameMove), less those an arrival spent; and Steps, in the
// order they were applied. Replaying the steps from the anchor with every push and every named
// move gives the judgement the facts would have given had every push and synchronize arrived
// before every head (classify.ApplyPush).
type HeadRun struct {
	Anchor Judgement        `json:"anchor"`
	Pushes []ClassifiedPush `json:"pushes"`
	Names  []Named          `json:"names,omitempty"`
	// Since is GitHub's clock of the anchor's head (PullRequest.HeadUpdatedAt when the run opened),
	// zero when unknown: a named move older than it is no arrival's of the run.
	Since time.Time `json:"since,omitzero"`
	// Settled is what the pull request remembered of its settled heads at the anchor
	// (PullRequest.SettledHeads), which the replay starts from: each settlement among the steps is
	// then weighed against what was settled before it, as it was when it arrived, never against a
	// later step of the same run. The pull request's own SettledHeads holds every step already, and
	// against it a step that was not stale when it arrived can be: one newer for some check names
	// and older for others than a later step, or one newer for its statuses alone. Such a step
	// shows a head again after its fence was reset (classify's settle) when it arrives, and would
	// show nothing in the replay.
	//
	// The head_run column's JSON leaves it out: the store keeps it in pull_request_settled_heads as
	// the rows of kind head_run, beside the pull request's own, and the whole reads of a pull
	// request (PullRequest.SettledHeads names them) load it while a run is open. A daemon of the
	// release before the table writes the run and never those rows, so after a roll forward an open
	// run reads the rows this release last wrote: those of the run open at the rollback, a memory
	// no newer than a later run's anchor, which fences no more than that anchor's would; or none,
	// where no run was open then, and the replay starts from nothing remembered.
	Settled []Settlement `json:"-"`
	Steps   []RunStep    `json:"steps"`
}

// Named is a move a synchronize named without moving the head: the move from Before to SHA, made by
// the push of Sender, at At by GitHub's clock (the pull request's updated_at).
type Named struct {
	Before string    `json:"before"`
	SHA    string    `json:"sha"`
	Sender string    `json:"sender"`
	At     time.Time `json:"at,omitzero"`
}

// Judgement is the part of a pull request a head run replays: its head, its CI settlement, the
// moves it has made, and GitHub's verdict on merging the head it stood at with the time that
// verdict was read.
//
// The verdict is the anchor's alone to give back, and only to a record that holds none: a move no
// push links yet takes the verdict with it (classify's advance), and the push that links the move
// replays the run, which is where a verdict the move turns out to have carried comes back. A read
// of GitHub made while the run was open answers for the head the run has reached, which is newer
// than the anchor's, so it stands and the anchor's is dropped (classify's withJudgement). A run
// recorded before these fields carries no verdict, and gives none back.
type Judgement struct {
	HeadSHA     string       `json:"headSha"`
	CheckedHead string       `json:"checkedHead,omitempty"`
	Failing     []string     `json:"failing"`
	Cancelled   []string     `json:"cancelled"`
	CheckRuns   []AttemptRun `json:"checkRuns"`
	Generation  int64        `json:"generation,omitempty"`
	Snapshot    string       `json:"snapshot,omitempty"`
	// omitempty, so a run anchored before the field reads as it did, and one anchored on a record
	// that keeps no status writes the same bytes as before it.
	Statuses     []CommitStatus `json:"statuses,omitempty"`
	Moves        []Move         `json:"moves,omitempty"`
	Mergeability Mergeability   `json:"mergeability,omitempty"`
	MergeState   MergeState     `json:"mergeState,omitempty"`
	// omitempty and omitzero, so a run anchored before any of these fields reads as it did, and a
	// nil count, no read of it, stays nil (PullRequest.ReviewsRequested, HeadChecks, the null reads
	// and EvidenceReadAt).
	ReviewsRequested   *int       `json:"reviewsRequested,omitempty"`
	HeadChecks         HeadChecks `json:"headChecks,omitempty"`
	NullMergeableReads int        `json:"nullMergeableReads,omitempty"`
	NullMergeableSince time.Time  `json:"nullMergeableSince,omitzero"`
	EvidenceReadAt     time.Time  `json:"evidenceReadAt,omitzero"`
	// omitzero, as HeadRun.Since and Named.At are: omitempty leaves a zero time in the JSON. A run
	// anchored before any read answered carries none, and so does one anchored before migration
	// 20261112070503 (PullRequest.StateReadAt says what that means).
	StateReadAt time.Time `json:"stateReadAt,omitzero"`
}

// Move is a move from the head Before to the head SHA, which a push with the same two heads makes.
// Pushed is whether that push is recorded: the move was made by it, it arrived after the move and
// the move spent it, or a chain of several recorded pushes made the move, for which GitHub sends no
// push of its own. Repeats are the pushes of the same two heads that arrived once the move was
// pushed, oldest first and at most 16: each is the push delivered again or the branch moving
// between the two heads again, which only a head's next arrival by that move tells apart.
// An arrival takes one of them for its push only through the head its synchronize says it moved
// from: its sender's when the synchronize names its sender, the oldest otherwise
// (classify.arrivalPushes). A move recorded before these fields existed reads as not
// pushed, with no repeats, so the next push of its two heads is taken as its own, as every such
// push was before.
type Move struct {
	Before  string           `json:"before"`
	SHA     string           `json:"sha"`
	Pushed  bool             `json:"pushed,omitempty"`
	Repeats []ClassifiedPush `json:"repeats,omitempty"`
}

// RunStep is one fact a head run replays: exactly one of a head's arrival (Head, with Before the
// head its synchronize says the branch moved from and Sender the account whose push moved it, each
// empty when the fact named none, and SyncedAt GitHub's clock of the synchronize), a CI settlement
// (Settlement), or a reopen, which starts the CI settlement afresh (Reopened). A step stored
// before Before, Sender or SyncedAt existed reads as naming none, and one a daemon before
// dispatch://INFRA-714 wrote for a read of what the base branch required, for the clearing of the
// head its workflow runs were read at, or for the arrival clock of a head whose red was held,
// reads as a step that replays as nothing: no required set and no held red is left to replay
// (classify.applyStep).
type RunStep struct {
	Head       string      `json:"head,omitempty"`
	Before     string      `json:"before,omitempty"`
	Sender     string      `json:"sender,omitempty"`
	SyncedAt   time.Time   `json:"syncedAt,omitzero"`
	Settlement *Settlement `json:"settlement,omitempty"`
	Reopened   bool        `json:"reopened,omitempty"`
}

// Settlement is a CI settlement of Head, in one of two uses. As a step of a head run (RunStep) it
// is one settlement as the listener reported it (classify.SettlementFor): Statuses are the commit
// statuses it named, in context order and with no stamp of their own (CommitStatus.Head);
// omitempty, so a step stored before the field reads as naming none, and a step of a settlement
// that names none is the same bytes as before it. Concluded is the runs it named in its
// concluded_runs (classify.SettlementCandidate.Concluded), omitempty for the same reason, so a
// replay of the step reads the failing and cancelled lists from them as the settlement's first
// apply did.
//
// As an entry of what a pull request remembers of its settled heads (PullRequest.SettledHeads,
// HeadRun.Settled) it is Head's check fence as the last settlement applied on it left it, the merge
// of every settlement applied on the head rather than one report of the listener's: CheckRuns is
// the run of highest id of each check name, stamped with the head and what it concluded; Failing
// and Cancelled are the names that came to failed and to cancelled, a check GitHub started no run
// of among them; Generation and Snapshot number the settlement in the listener's record; and
// Statuses is the status of latest created_at of each context, stamped with the head. Such an
// entry holds no Concluded: what those runs came to is in its Failing and Cancelled. CheckRuns
// is never nil on such an entry: a fence a settlement applied to holds a list
// (classify.ApplySettlement), and a nil one would read as a head never settled. The store keeps
// such an entry in a row of its own rather than as this JSON (settled_heads.go), and reads it back
// as it was put.
type Settlement struct {
	Head                       string         `json:"head"`
	CheckRuns                  []AttemptRun   `json:"checkRuns"`
	Generation                 int64          `json:"generation"`
	Snapshot                   string         `json:"snapshot"`
	Failing                    []string       `json:"failing"`
	Cancelled                  []string       `json:"cancelled"`
	Concluded                  []AttemptRun   `json:"concluded,omitempty"`
	Statuses                   []CommitStatus `json:"statuses,omitempty"`
	VerificationApps           []int64        `json:"verificationApps,omitzero"`
	VerificationAppsGeneration int64          `json:"verificationAppsGeneration,omitempty"`
}
