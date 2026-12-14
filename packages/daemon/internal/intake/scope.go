package intake

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// ScopeOf is the barrier and keys fact's transaction takes (treelock.Take, through ApplyFact):
// the project barrier in shared mode and the keys of the trees the fact names, or the barrier in
// exclusive mode.
//
//   - A pull request event (the ten types that name a pull request by its repository and number)
//     takes the tree of that pull request's issue. A merge also takes, read before its take, the
//     trees of the pull requests its handler reads: those based on its branch, those whose stacked
//     check waits on it, and those whose branch is its base (treelock.ForMergedPullRequest). A pull
//     request that is not recorded raises LGT03 at the take, and the fact runs exclusive; an
//     opened fact of one is the one that records it. A synchronize of a pull request that is not
//     recorded writes nothing, so it takes no tree
//     (treelock.ForPullRequestIfRecorded): its handler reads the pull request in its transaction
//     and, finding it recorded, ends the attempt (treelock.ErrConditionFailed), and the synchronize
//     runs again exclusive. A close and a dequeue of one stay exclusive (LGT03): applied before the
//     opened that records the pull request, a dequeue is lost and a close loses the merge state the
//     opened's read would have recorded, so they wait for the replay of an unrecorded pull
//     request's facts.
//   - A base push (decodePush's push to a branch that is no issue's and no linked head) writes
//     only where an open recorded pull request is based on its branch, so it takes no tree and may
//     read the open pull requests on that base (treelock.ForBase); finding one, its handler ends the
//     attempt and the push runs again exclusive.
//   - A push to an issue's branch (claim.BranchIssue) takes that issue's tree, or no tree where the
//     issue is not recorded, since no recorded pull request is then on the branch and the push
//     writes nothing.
//   - Any other push is a push to the head branch of a pull request an issue links (decodePush):
//     it takes the tree of every pull request recorded on that head, or runs exclusive where none
//     is (LGT03). It is also the base push of that branch (workflow's push), so the scope allows
//     that base's read of the open pull requests on it; a stacked pull request of another tree
//     trips the write fence and the push runs again exclusive.
//   - A listener's report of a role message takes the tree of the claim it names, or no tree where
//     no claim of that token is recorded; an agent's message and a followed topic take the tree of
//     the claim that holds their session (treelock.ForSessions).
//   - A listener's ready report, a foreign issue's rank input and a kill of one of the controller's
//     programs write no tree's row (the project's listener_reports row; admission's rank journal;
//     the project's controller notice of the kill), so they take no tree (None()).
//   - A fact that names its issue (IssueOf) takes that issue's tree; an unrecorded issue raises
//     LGT03 and the fact runs exclusive. A Dispatch update of an issue without the legion label
//     takes its tree where it is recorded and its own issue key. An approving review takes its pull
//     request's tree, or runs exclusive from its first take where its issue stands in reviewing,
//     whose move out of reviewing owes the issue's slot, an admission grant (treelock.ForApproval).
//   - Every other fact runs exclusive: the admission passes and the facts whose own transaction
//     runs one (the end of a root's boot catch-up, CatchUpApplied, among them, though it names its
//     root), the rank read and its expiry, an adoption, the boot and the daemon's own
//     sweeps. The daemon package's TestNoTreeScopedFactTypeFallsBack applies one fact of each type
//     and fails naming a type that falls back from the tree scope this function gives it.
//
// A fact that writes outside the trees it holds, or reads tree state across the project, under a
// shared scope is refused by the fences and runs again exclusive (store.TransactScoped).
func ScopeOf(fact Fact) treelock.Scope {
	if override := scopeOverride.Load(); override != nil {
		if scope, ok := (*override)(fact); ok {
			return scope
		}
	}
	return typeScope(fact)
}

// typeScope is the scope fact's type gives it (ScopeOf).
func typeScope(fact Fact) treelock.Scope {
	switch f := fact.(type) {
	case PullRequestOpened:
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestSynchronized:
		return pullRequestIfRecorded(f.Repo, f.Number)
	case PullRequestReview:
		if strings.EqualFold(f.State, "approved") {
			// An approval of an issue in reviewing moves it out of reviewing and owes its slot,
			// which admission restores in the same fact (an admission grant): the take reads that
			// before any lock and runs such an approval exclusive; any other takes its pull
			// request's tree (treelock.ForApproval).
			return treelock.ForApproval(f.Repo, f.Number)
		}
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestChecks:
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestMergeability:
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestMergeStateUnread:
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestReviewRequests:
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestMerged:
		// Its handler tells the open pull requests based on the merged branch of the merge
		// (workflow's tellBaseMerged) and opens the checks of those whose stacked check waits on it
		// (openStackedChecks): it holds their trees, read before its take, and may read the pull
		// requests on that branch (treelock.ForMergedPullRequest).
		return treelock.ForMergedPullRequest(f.Repo, f.Number, f.Base)
	case PullRequestLinkReadDone:
		if f.State == record.PullRequestMerged {
			// A read that shows the linked pull request merged applies the merge (workflow's
			// linkReadOf), which tells the pull requests based on its branch: the trees of the pull
			// requests the merge reads, read before the take by the record's branch or, for a pull
			// request the record does not hold yet, by the read's (treelock.MergedRef), beside the
			// tree of the issue that links it. It names no pull request the take must find recorded.
			return treelock.Scope{Kind: treelock.KindTrees, Issues: []string{f.Issue},
				Merged: &treelock.MergedRef{Repo: f.Repo, Number: f.Number, Base: f.Base, Branch: f.Branch}}
		}
		return treelock.ForIssues(f.Issue)
	case PullRequestClosed:
		return pullRequestScope(f.Repo, f.Number)
	case PullRequestDequeued:
		return pullRequestScope(f.Repo, f.Number)
	case BasePush:
		return treelock.ForBase(f.Repo, f.Branch)
	case Push:
		if issue, ok := claim.BranchIssue(f.Branch); ok {
			// A push to another project's issue branch writes nothing (workflow's ownPullRequests),
			// so it takes no tree of that project. A push to an issue's branch writes each pull
			// request recorded on it (workflow's pushedTo), which can be another issue's, of another
			// tree: it holds their trees too, read before the take (OptionalHeads). It is also the
			// base push of its branch, since a task's pull request is based on the branch of the
			// task it needs (workflow's push fact): the scope allows that read of the open pull
			// requests on the branch, and a write it leads to on one of another tree trips the
			// write fence, so the push runs again exclusive.
			scope := treelock.ForOwnIssueIfRecorded(issue)
			scope.OptionalHeads = []treelock.HeadRef{{Repo: f.Repo, Branch: f.Branch}}
			scope.Base = &treelock.BaseRef{Repo: f.Repo, Branch: f.Branch}
			return scope
		}
		return treelock.ForPullRequestHeadIfRecorded(f.Repo, f.Branch, f.BaseRepository())
	case ListenerWake:
		switch f.Kind {
		case ListenerWakeAgent, ListenerWakeFollowed:
			// An agent's message and a followed topic are read and written by their session
			// (workflow's wake): the tree of the claim that holds it, or no tree where none does.
			return treelock.ForSessions(f.Session)
		case ListenerWakeReady:
			// The listener's ready report writes only the project's listener_reports row, which
			// takes no barrier to read and keeps itself by its greatest() upsert (record's open
			// class): no tree.
			return treelock.None()
		}
		// A role message, and any kind the handler does not name, which it reads as one
		// (workflow's listenerWake): the claim its role names.
		return treelock.ForClaims(f.Role)
	case ControllerMemoryGuardKill:
		// Its one write is the project's own controller notice of the kill, a row of no tree that
		// the write fence passes under a shared scope, since no fact folds it into another.
		return treelock.None()
	case ForeignIssue:
		// A rank input of another project's issue, which no tree of this daemon's holds: only
		// admission observes it, for its rank (the rank journal and admission_rank, of record's
		// open class), so it takes no tree.
		return treelock.None()
	case CatchUpApplied:
		// Its own transaction runs admission's promotion pass (admit's passFact), which reads the
		// whole project.
		return treelock.Exclusive()
	case Handover, ReparentRead:
		// A move between trees (spec R2's cross-tree operations).
		return treelock.Exclusive()
	case GateRegistered:
		// The registration writes a step resting on its basis ancestor, so it holds the ancestor's
		// key too: its tree's, or its own issue key where it is not recorded (the design_gates
		// fence).
		if f.Basis != nil && f.Basis.Issue != "" && f.Basis.Issue != f.Issue {
			return treelock.Scope{Kind: treelock.KindTrees, Issues: []string{f.Issue}, OptionalIssues: []string{f.Basis.Issue}, IssueKeys: []string{f.Basis.Issue}}
		}
		return treelock.ForIssues(f.Issue)
	case SignOff:
		// A sign-off that accepts reads the news told in its tree (record.TreeTold), which counts
		// the credits standing deliveries of other trees' claims carry: it holds those trees too.
		return treelock.Scope{Kind: treelock.KindTrees, Issues: []string{f.Issue}, NewsOfIssues: []string{f.Issue}}
	case PendingBasisRead:
		// The read of an ancestor's approval request ends or opens a step resting on it, so it holds
		// the ancestor's key as a registration does.
		if f.Ancestor != "" && f.Ancestor != f.Issue {
			return treelock.Scope{Kind: treelock.KindTrees, Issues: []string{f.Issue}, OptionalIssues: []string{f.Ancestor}, IssueKeys: []string{f.Ancestor}}
		}
		return treelock.ForIssues(f.Issue)
	case ClaimReady:
		return claimScope(f.Issue)
	case ClaimFailed:
		return claimScope(f.Issue)
	case ClaimLaunched:
		return claimScope(f.Issue)
	case PlanGiven:
		return claimScope(f.Issue)
	case DispatchArtifact:
		// Its handler reads every step of another root that rests on the document (workflow's
		// basisArtifact), which the ancestor guard allows under the key of the document's issue:
		// its tree's, or its own issue key where it is not recorded. It writes onto those steps
		// (their pending-basis seeds and notices), so it holds their trees, read before its take.
		return treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{f.Key}, IssueKeys: []string{f.Key},
			Resting: &treelock.RestingRef{Artifacts: []string{f.ArtifactID}}}
	case BasisChangesRead:
		// Its handler tells the architect of the step's basis ancestor, an issue of another tree
		// (workflow's tellBasisChanges): it holds that tree, read before the take.
		return treelock.Scope{Kind: treelock.KindTrees, Issues: []string{f.Issue},
			Resting: &treelock.RestingRef{StepsOf: []string{f.Issue}}}
	case DispatchAskClosed:
		// A request's close ends the steps pending on it, of any tree (GatesByPendingAsk): it holds
		// their trees, read before its take, and its root's tree where the record holds the root.
		return treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{f.Key}, Resting: &treelock.RestingRef{Asks: []string{f.Ask}}}
	case DispatchAskOpened:
		return treelock.ForIssueIfRecorded(f.Key)
	case DispatchAskRestored:
		return treelock.ForIssueIfRecorded(f.Key)
	case DispatchAskReply:
		return treelock.ForIssueIfRecorded(f.Key)
	case DispatchApprovalMoved:
		// An ask's events write only its root's mirror row, and nothing where the record holds no
		// root (workflow's recordedRoot): no tree there.
		return treelock.ForIssueIfRecorded(f.Key)
	case WaitDeclared:
		// A declaration is its claim's, on that claim's own stored run: it writes that run's wait, in
		// the claim's tree, which is the tree of the run's issue. Its claim names the tree also where
		// a run carries no issue the record holds.
		return treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{f.Run.Issue()}, Claims: []string{string(f.Claim)}}
	case DispatchIssue:
		var scope treelock.Scope
		if !f.HandedOver {
			// An issue without the legion label may have no record: its update takes its tree
			// where it is recorded and its own issue key, under which the leave cue's read of the
			// steps resting on it (workflow's readBasisOnCue) is allowed.
			scope = treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{f.Key}, IssueKeys: []string{f.Key}}
		} else {
			// A labelled issue with no record is admission's to record (an admission grant): the
			// take reads that before it takes anything and begins exclusive with that reason
			// (treelock.Scope.Admits).
			scope = treelock.ForIssues(f.Key)
			scope.Admits = f.Key
		}
		// An update that moves its issue between trees (a parent set, changed or removed, a child
		// first recorded under a tree, a re-read of the Dispatch chain under it, or a labelled
		// todo of a child whose tree ended) begins exclusive with the reason tree_move; the take
		// reads that before it takes anything and again under its keys (treelock.Scope.Moves).
		scope.Moves = &treelock.MoveRef{Issue: f.Key, Parent: f.Parent, Seq: f.Seq, Todo: f.Status == "todo",
			LabelledTodo: f.HandedOver && f.Status == "todo", Reread: len(f.Reread) > 0}
		if f.ShowsLeave() {
			// The leave cue writes onto the steps of other trees resting on the issue: it holds
			// their trees, read before its take.
			scope.Resting = &treelock.RestingRef{Issues: []string{f.Key}}
		}
		return scope
	}
	if issue, ok := IssueOf(fact); ok {
		return treelock.ForIssues(issue)
	}
	return treelock.Exclusive()
}

func pullRequestScope(repo string, number int) treelock.Scope {
	return treelock.ForPullRequests(treelock.PullRequestRef{Repo: repo, Number: number})
}

func pullRequestIfRecorded(repo string, number int) treelock.Scope {
	return treelock.ForPullRequestIfRecorded(treelock.PullRequestRef{Repo: repo, Number: number})
}

// claimScope is the scope of a fact of a claim of issue: the issue's tree where the record holds
// it, the tree of each claim of the issue, read before the take, and the issue's own key. A claim
// fact writes its claim's rows, in the claim's tree, and an operator tree's root has claims and no
// issue the record holds, whose own rows (its plan's) the write fence passes under that key
// (a fact takes the trees it writes). A fact that names no issue takes the issue
// scope of "", which the take refuses (LGT03), so it runs exclusive.
func claimScope(issue string) treelock.Scope {
	if issue == "" {
		return treelock.ForIssues(issue)
	}
	return treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{issue}, ClaimsOfIssues: []string{issue}, IssueKeys: []string{issue}}
}

// ShowsLeave says whether the update shows its issue leaving R1's first condition, the condition
// a step resting on the issue as an ancestor waits on: Dispatch shows it accepted (done or retro,
// record.AcceptedStatus) or it does not carry the legion label. Such an update is a cue for every
// step of another root resting on the issue (workflow's readBasisOnCue), whose read the ancestor
// guard allows under the issue's key (ScopeOf).
func (f DispatchIssue) ShowsLeave() bool {
	return record.AcceptedStatus(f.Status) || !f.HandedOver
}

// scopeOverride is the test seam UseScopeOverride sets; nil in production.
var scopeOverride atomic.Pointer[func(Fact) (treelock.Scope, bool)]

// UseScopeOverride makes ScopeOf answer override's scope for each fact override accepts, until
// the returned restore runs. A test's control runs a fact under a scope its type does not get (an
// exclusive push, a shared unfenced pass). It panics outside a test binary, so production can
// never set it.
func UseScopeOverride(override func(Fact) (treelock.Scope, bool)) (restore func()) {
	if !testing.Testing() {
		panic("intake: UseScopeOverride outside a test binary")
	}
	previous := scopeOverride.Swap(&override)
	return func() { scopeOverride.Store(previous) }
}
