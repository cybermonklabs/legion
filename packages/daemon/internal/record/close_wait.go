package record

import (
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// CloseFacts is what an issue's close is judged on, read in one transaction (workflow's
// closeWait). It holds the issue's own repository and its newest merge, the moment of its newest
// entry into verifying, what still runs beneath and under it, the pull requests of its set that
// hold its close, the newest read of Dispatch's states of its checks, its production check, its
// open defects and whether a next change of it is open. CloseWaitOf judges them, and nothing else
// is read: a role's statement, a sign-off or a handoff summary is none of them.
type CloseFacts struct {
	// Repo is the issue's own repository as Dispatch resolves it (Issue.Repo): the repository of
	// every basis of a read that names no repository of its own.
	Repo string
	// Merge is the issue's newest merge, from its own row (Issue.Merge); zero before its first
	// merge. A read decides a check only where it holds this merge.
	Merge Merge
	// Entered is the issue's newest entry into verifying, the stored wait's `entered`: a read
	// counts only where it began after it. Zero before the issue's first entry.
	Entered time.Time
	// Beneath is each recorded issue beneath this one that is still in the workflow (OpenBeneath).
	Beneath []string
	// OpenChildren is each child the read lists (CheckReadAnswer.Children) that ChildOpen reads
	// as open and the record does not hold in the workflow.
	OpenChildren []string
	// PullRequests is each pull request of the issue's set that holds its close (workflow's
	// setHolds, dispatch://INFRA-5910 D4): one the issue links that is open, one whose read is
	// still owed, and one whose link is refused as unserved or unreadable.
	PullRequests []HeldPullRequest
	// Read is the issue's newest read of Dispatch's states, nil before its first read.
	Read *CheckRead
	// Generation is the issue's generation, which each production check must carry.
	Generation uint64
	// Production holds every production check of the generation.
	Production []ProductionCheck
	// ProductionOn says that the issue's project runs a production check
	// (Config.ProductionCheckRole != "").
	ProductionOn bool
	// Defects is the issue's open reasons of a next change: unwithdrawn rows that no merged
	// change carried.
	Defects []Defect
	// OpenChange says that a next change of the issue has started and has neither merged nor
	// ended.
	OpenChange bool
}

// CloseWait is what an issue's close waits for. Done is true only where nothing is listed and
// nothing is unread.
type CloseWait struct {
	// Beneath and OpenChildren are CloseFacts' own: each issue beneath, and each open child, that
	// holds the close.
	Beneath, OpenChildren []string
	// PullRequests is CloseFacts' own: each pull request of the issue's set that holds the close.
	PullRequests []HeldPullRequest
	// Checks is each check whose counted state for the recorded merge is not a pass, with its
	// state and Dispatch's reason, in the order of the Verification document.
	Checks []CheckWait
	// Unapproved says that a check was removed or reworded since the Verification document's
	// approved version. A block that only gains subject, program or both, where the approved
	// block held neither, is not reworded. Any other change of them is.
	Unapproved bool
	// Unread says that the close has no usable answer: no read, a failed or undecodable answer,
	// a read before the newest entry into verifying, or a check whose basis does not count for
	// the recorded merge (checkAtNewestMerge).
	Unread bool
	// Production is the first reason the production term holds, or "" when it does not hold.
	Production string
	// Defects is the id of each reported defect that holds the close.
	Defects []string
	// Requests is the id of each open request for new work (DefectKindRequest) that holds the
	// close, listed apart from the defects: a request is no defect of the change, and the wait names
	// it as a request.
	Requests []string
	// OpenChange says that an open next change of the issue holds the close.
	OpenChange bool
}

// HeldPullRequest is a pull request of an issue's set that holds its close (workflow's setHolds,
// dispatch://INFRA-5910 D4): its repository and number, as the issue's link names it, and Hold, why
// it holds the close.
type HeldPullRequest struct {
	Repo   string
	Number int
	Hold   PullRequestHold
}

// PullRequestHold is why a pull request of an issue's set holds its close: it is open, Legion has
// not read it from GitHub yet, or its link is refused as unserved or unreadable
// (LinkRefusal.HoldsClose), whose words the last two are. The way out of each is the
// `pr-holds-close` notice's: remove the link, have the pull request merged, or give Legion what it
// lacks there.
type PullRequestHold string

// The holds of a pull request of an issue's set.
const (
	PullRequestHoldOpen       PullRequestHold = "open"
	PullRequestHoldUnread     PullRequestHold = "unread"
	PullRequestHoldUnserved   PullRequestHold = PullRequestHold(LinkRefusedUnserved)
	PullRequestHoldUnreadable PullRequestHold = PullRequestHold(LinkRefusedUnreadable)
)

// The values of CloseWait.Production. ProductionAwaitingChange is an open next change with no
// production check of its generation yet: no earlier generation's outcome shows as a current
// failure. ProductionOpening is no check of the newest merge yet. ProductionOpen,
// ProductionNotRun and ProductionDefect describe a check of this generation that still holds.
const (
	ProductionAwaitingChange = "awaiting_change"
	ProductionOpening        = "opening"
	ProductionOpen           = "open"
	ProductionNotRun         = "not_run"
	ProductionDefect         = "defect"
)

// CheckState is what the close makes of Dispatch's answer for one check (CloseCheckOf).
type CheckState string

const (
	// CheckStatePass is a pass that stands: Dispatch answers yes.
	CheckStatePass CheckState = "pass"
	// CheckStateFail is Dispatch's computed fail (no, for the reason fail): the one state that
	// starts the next change.
	CheckStateFail CheckState = "fail"
	// CheckStateNoResult is a check no result decides yet: no for the reason no_result, and a live
	// check's unknown for a reason of its deploy (liveWaitsForResult). It waits for evidence.
	CheckStateNoResult CheckState = "no_result"
	// CheckStateUnknown is every other answer: a pass and a fail at one commit, a result Dispatch
	// could not place, a read Dispatch could not make, and an answer the close does not know.
	CheckStateUnknown CheckState = "unknown"
)

// CheckWait is one check of the Verification document as the close reads it: its block id, its
// state, and Dispatch's answer and reason as Dispatch gave them. Result is a fail's deciding
// result (Dispatch's results[0]) and Commit its commit, both "" for every other state. An unknown
// state whose Reason is none of Dispatch's reasons of an unknown answer is one the caller logs,
// with the check and the answer.
type CheckWait struct {
	Check  string
	State  CheckState
	Answer string
	Reason string
	Result string
	Commit string
}

// CheckReadAnswer is what one read of Dispatch's states for an issue's close answered, the layout
// CheckRead.Answer keeps it in. Results is GET /api/v1/issues/{key}/results with no query.
// AtMergeHead is the same route asked at the recorded merge's final head (?at=<merge_head>), made
// only where a check of Results with subjects is read at that head (ReadAtMergeHead): another
// attributed pull request supplies the before_merge subjects, and the close takes only the
// answers of such checks. Children is each child of the issue as Dispatch's read of its children
// lists it (dispatch.Client.IssueChildren). Approval is the Verification document's newest
// approval and what it approved, nil where the issue has no Verification document. Every field
// uses Dispatch's own names, so a stored read decodes as the read did. MergeAncestry is positive
// directed evidence collected by the daemon, bound to the recorded merge and the selected
// after_merge basis.
type CheckReadAnswer struct {
	Results       dispatch.IssueResults  `json:"results"`
	AtMergeHead   *dispatch.IssueResults `json:"at_merge_head,omitempty"`
	Children      []dispatch.IssueChild  `json:"children,omitempty"`
	Approval      *CheckApproval         `json:"approval,omitempty"`
	MergeAncestry []MergeAncestry        `json:"merge_ancestry,omitempty"`
}

// MergeAncestry proves that BasisMerge contains RecordedMerge in Repo on the recorded Base.
// An incomplete or differently bound tuple grants no authority.
type MergeAncestry struct {
	Repo          string `json:"repo"`
	Base          string `json:"base"`
	RecordedMerge string `json:"recorded_merge"`
	BasisMerge    string `json:"basis_merge"`
}

// CheckApproval is the Verification document's newest approval as the close read takes it: the
// version a person approved, 0 for none, and the blocks of that version (Approved) and of the
// document's latest version (Current), each as Dispatch reads it from that version's own text
// (dispatch.HTTPClient.PlanDocument). The close compares their check blocks alone. Where Version
// is 0 no approved set exists to weaken, and Approved is empty.
type CheckApproval struct {
	Version  int                      `json:"version"`
	Approved []dispatch.DocumentBlock `json:"approved,omitempty"`
	Current  []dispatch.DocumentBlock `json:"current,omitempty"`
}

// checkBlockType is the block type of a check in a document version's blocks.
const checkBlockType = "check"

// The two attributes a check block may gain after its approval without rewording the check,
// where the approved block held neither: what the check reads, and the program it reads.
const (
	checkSubjectAttribute = "subject"
	checkProgramAttribute = "program"
)

// CloseWaitOf is the one predicate of an issue's close: what the close waits for, from the facts
// the workflow read. Each term is read as follows.
//
//   - Beneath, OpenChildren and PullRequests are taken as the facts give them.
//   - The read counts only where it answered and began after the issue's newest entry into
//     verifying. Each check's basis must count for the recorded merge under its class's rule
//     (checkAtNewestMerge). A before_merge check that names branches and has no subject at the
//     recorded merge's final head counts by its state at the final head of the pull request on its
//     branches that merged last, once every pull request on its branches has merged
//     (checkAtMergeHead). A check that does not count makes the read Unread and is not listed,
//     since its state is of another merge, or work on its branches is still open.
//     Each check that counts and does not pass is listed with its state (CloseCheckOf).
//   - Unapproved compares the approved version's check blocks with the current ones
//     (unapprovedSince).
//   - The production term reads every check of the issue's generation (productionTerm).
//     It waits for a check of the newest merge to open and for each check to close as recorded.
//   - Defects is each open defect that is no check's reason, no production check's reason and no
//     request: the read answers a check's reason, and the production term a production reason, so
//     neither holds the close as a defect. Requests is each open request for new work, listed
//     apart, since it is no defect of the change.
//   - OpenChange is taken as the facts give it.
func CloseWaitOf(f CloseFacts) CloseWait {
	wait := CloseWait{Production: productionTerm(f), OpenChange: f.OpenChange}
	if len(f.Beneath) > 0 {
		wait.Beneath = f.Beneath
	}
	if len(f.OpenChildren) > 0 {
		wait.OpenChildren = f.OpenChildren
	}
	if len(f.PullRequests) > 0 {
		wait.PullRequests = f.PullRequests
	}
	for _, defect := range f.Defects {
		switch {
		case !defect.Open() || defect.Kind == DefectKindCheck || defect.Kind == DefectKindProduction:
		case defect.Kind == DefectKindRequest:
			wait.Requests = append(wait.Requests, strconv.FormatInt(defect.ID, 10))
		default:
			wait.Defects = append(wait.Defects, strconv.FormatInt(defect.ID, 10))
		}
	}
	answer, counts := f.freshAnswer()
	if !counts {
		wait.Unread = true
		return wait
	}
	for _, check := range answer.Results.Checks {
		state, fresh := f.checkAtNewestMerge(check, answer)
		switch {
		case !fresh:
			wait.Unread = true
		case state.State != CheckStatePass:
			wait.Checks = append(wait.Checks, state)
		}
	}
	wait.Unapproved = unapprovedSince(answer.Approval)
	return wait
}

// Done says that the close waits for nothing: no term is listed and the read is not unread.
func (w CloseWait) Done() bool {
	return len(w.Beneath) == 0 && len(w.OpenChildren) == 0 && len(w.PullRequests) == 0 && len(w.Checks) == 0 && !w.Unapproved && !w.Unread &&
		w.Production == "" && len(w.Defects) == 0 && len(w.Requests) == 0 && !w.OpenChange
}

// CloseCheckOf is the one mapping of Dispatch's computed answer for a check to the close's state
// of it. It reads Dispatch's answer and reason alone, so the rule of a pass is Dispatch's, and
// where Dispatch's contract moves a name, this function alone changes:
//
//   - yes is a pass.
//   - no for the reason fail is a fail, with results[0] as its deciding result and commit as its
//     commit. It starts the next change.
//   - no for the reason no_result is no result yet.
//   - unknown for a reason of a live check's deploy (program_not_named, no_deploy,
//     deploy_not_merged or no_result_from_deploy) is no result yet from the live system. The
//     daily notice names the reason.
//   - Every other answer is unknown: a pass and a fail at one commit (unknown, pass_and_fail),
//     which the owner is told of at once; a result Dispatch could not place or a read it could not
//     make (unknown, not_placed or read_failed), read again on the backoff; and an answer with no
//     reason, or one the close does not know, which the caller logs.
func CloseCheckOf(check dispatch.CheckBlock) CheckWait {
	stands := check.PassStands
	state := CheckWait{Check: check.BlockID, State: CheckStateUnknown, Answer: stands.Answer, Reason: stands.Reason}
	switch {
	case stands.Answer == dispatch.PassStandsYes:
		state.State = CheckStatePass
	case stands.Answer == dispatch.PassStandsNo && stands.Reason == dispatch.PassStandsReasonFail:
		state.State, state.Commit = CheckStateFail, stands.Commit
		if len(stands.Results) > 0 {
			state.Result = stands.Results[0]
		}
	case stands.Answer == dispatch.PassStandsNo && stands.Reason == dispatch.PassStandsReasonNoResult,
		stands.Answer == dispatch.PassStandsUnknown && liveWaitsForResult(stands.Reason):
		state.State = CheckStateNoResult
	}
	return state
}

// liveWaitsForResult says whether reason is one Dispatch gives a live check (subject production
// or graph) that no result from the live system decides yet: it names no program and Dispatch
// holds the current deploys of several, no current deploy of its program is recorded, the
// current deploy's commit does not hold the merge, or no result was recorded from that deploy.
// Each waits for evidence, or for the check's author to name its program.
func liveWaitsForResult(reason string) bool {
	switch reason {
	case dispatch.PassStandsReasonProgramNotNamed, dispatch.PassStandsReasonNoDeploy, dispatch.PassStandsReasonDeployNotMerged,
		dispatch.PassStandsReasonNoResultFromDeploy:
		return true
	}
	return false
}

// freshAnswer is the newest read's answer where it counts for the close: the read answered, it
// began after the issue's newest entry into verifying, so a read in flight across an entry is not
// fresh, and its answer decodes. It answers false for every other read and for none.
func (f CloseFacts) freshAnswer() (CheckReadAnswer, bool) {
	read := f.Read
	if read == nil || read.Failure != "" || len(read.Answer) == 0 || !read.ReadAt.After(f.Entered) {
		return CheckReadAnswer{}, false
	}
	var answer CheckReadAnswer
	if err := json.Unmarshal(read.Answer, &answer); err != nil {
		return CheckReadAnswer{}, false
	}
	return answer, true
}

// checkAtNewestMerge is check as the close reads it, and whether the read holds the issue's newest
// merge for it, by the check's class:
//
//   - An after_merge check: its first matching branch basis names the recorded merge, or
//     daemon-collected ancestry binds that merge to the selected containing basis. A basis
//     with no merge_commit is not fresh.
//   - A default_branch check, which Dispatch compares with the default branch of each repository
//     alone: where that entry of the merge's repository is the merge's base branch, the same test.
//     Where it is another branch, the issue merged into an integration branch, and the entry names
//     a merge_commit only where a pull request that landed that branch holds the newest merge.
//     That rests on Dispatch's landing rule, so the entry is fresh, and where it names none the
//     work has not reached the default branch and Dispatch's answer is no result.
//   - A before_merge check: an ordinary-read not_yet_due answer remains deferred, even beside a
//     diagnostic read at the newest merge's final head. A check that names branches is fresh only
//     once every subject has merged, then uses its subject at that head or the one that merged
//     last. Every other check uses its subject at that head, or the read at that head
//     (atMergeHead), whose one basis names it (checkAtMergeHead).
//
// A check of another class is not fresh.
func (f CloseFacts) checkAtNewestMerge(check dispatch.CheckBlock, answer CheckReadAnswer) (CheckWait, bool) {
	switch check.When {
	case dispatch.CheckAfterMerge:
		_, counts := f.AfterMergeBasis(check, answer.MergeAncestry)
		return CloseCheckOf(check), counts
	case dispatch.CheckDefaultBranch:
		basis, named := f.mergeBranchBasis(check, false)
		if !named {
			return CheckWait{}, false
		}
		if basis.Branch == f.Merge.Base {
			return CloseCheckOf(check), sameCommit(basis.MergeCommit, f.Merge.SHA)
		}
		return CloseCheckOf(check), true
	case dispatch.CheckBeforeMerge:
		return f.checkAtMergeHead(check, answer.AtMergeHead)
	}
	return CheckWait{}, false
}

// mergeBranchBasis is the branch basis of check in the repository of the issue's newest merge: on
// the merge's base branch where onBase is set, and otherwise the first, which for a default_branch
// check is the repository's default branch, the one branch Dispatch compares such a check with. A
// basis that names no repository is of the issue's own. It answers false where no such basis is
// named, and where the merge's repository, base branch or commit is not known: no reader invents
// one.
func (f CloseFacts) mergeBranchBasis(check dispatch.CheckBlock, onBase bool) (dispatch.CheckBasis, bool) {
	if f.Merge.Repo == "" || f.Merge.Base == "" || f.Merge.SHA == "" {
		return dispatch.CheckBasis{}, false
	}
	for _, basis := range check.ComparedWith {
		repo := basis.Repo
		if repo == "" {
			repo = f.Repo
		}
		if basis.Kind != dispatch.CheckBasisBranch || !strings.EqualFold(repo, f.Merge.Repo) || onBase && basis.Branch != f.Merge.Base {
			continue
		}
		return basis, true
	}
	return dispatch.CheckBasis{}, false
}

// AfterMergeBasis selects an after_merge basis with the same policy as the close and checks
// its equality or bound ancestry. No other check class can use this evidence.
func (f CloseFacts) AfterMergeBasis(check dispatch.CheckBlock, ancestry []MergeAncestry) (dispatch.CheckBasis, bool) {
	if check.When != dispatch.CheckAfterMerge {
		return dispatch.CheckBasis{}, false
	}
	basis, named := f.mergeBranchBasis(check, true)
	if !named || basis.MergeCommit == "" {
		return basis, false
	}
	if sameCommit(basis.MergeCommit, f.Merge.SHA) {
		return basis, true
	}
	for _, proof := range ancestry {
		if strings.EqualFold(proof.Repo, f.Merge.Repo) && proof.Base == f.Merge.Base &&
			sameCommit(proof.RecordedMerge, f.Merge.SHA) && sameCommit(proof.BasisMerge, basis.MergeCommit) {
			return basis, true
		}
	}
	return basis, false
}

// LookTarget is the first accepted after_merge basis of a counted answer, or the recorded merge.
// It changes only the normal look's target, never the merge or production check's identity.
// The caller checks the read's time before passing its already-decoded answer.
func (f CloseFacts) LookTarget(answer CheckReadAnswer) string {
	var target string
	for _, check := range answer.Results.Checks {
		if check.When == dispatch.CheckAfterMerge {
			basis, counts := f.AfterMergeBasis(check, answer.MergeAncestry)
			if !counts {
				return f.Merge.SHA
			}
			if target == "" {
				target = basis.MergeCommit
			}
		} else if _, fresh := f.checkAtNewestMerge(check, answer); !fresh {
			return f.Merge.SHA
		}
	}
	if target == "" {
		return f.Merge.SHA
	}
	return target
}

// checkAtMergeHead is a before_merge check as the close reads it. An ordinary-read not_yet_due
// answer keeps its wait reason: a diagnostic read at one commit ignores that deferral and cannot
// decide the check. A check that names branches is fresh only once every subject has merged
// (Basis.Merged), even if an open subject shares the recorded merge's final head.
//
// Otherwise the close uses the subject whose basis.commit is that head, with its answer, reason,
// results and commit. A branch-scoped check with no subject there uses its first subject, which
// Dispatch names alone once none of its pull requests is open: the final head of the one that
// merged last. Dispatch's aggregate no answer omits its subject's reason, results and commit, so
// using that aggregate would lose a fail that must start the next change. A check whose branches
// match no pull request has no subject and keeps Dispatch's no_pull_request_on_branches answer.
// A due check with neither branches nor a subject at that head uses the diagnostic read
// (ReadAtMergeHead).
//
// It answers false where no read holds the head the check is read at, and before the first
// merge, which has no final head.
func (f CloseFacts) checkAtMergeHead(check dispatch.CheckBlock, atMergeHead *dispatch.IssueResults) (CheckWait, bool) {
	if f.Merge.Head == "" {
		return CheckWait{}, false
	}
	if check.PassStands.Reason == dispatch.PassStandsReasonNotYetDue {
		return CloseCheckOf(check), true
	}
	subjects := check.PassStands.Subjects
	if len(check.Branches) > 0 {
		for _, subject := range subjects {
			if !subject.Basis.Merged {
				return CheckWait{}, false
			}
		}
	}
	if ReadAtMergeHead(check, f.Merge.Head) {
		if atMergeHead == nil {
			return CheckWait{}, false
		}
		for _, read := range atMergeHead.Checks {
			if read.BlockID != check.BlockID || read.When != dispatch.CheckBeforeMerge {
				continue
			}
			for _, basis := range read.ComparedWith {
				if basis.Kind == dispatch.CheckBasisNamed && sameCommit(basis.Commit, f.Merge.Head) {
					return CloseCheckOf(read), true
				}
			}
		}
		return CheckWait{}, false
	}
	subject, atHead := subjectAtHead(check, f.Merge.Head)
	if !atHead {
		if len(subjects) == 0 {
			return CloseCheckOf(check), true
		}
		subject = subjects[0]
	}
	atSubject := check
	atSubject.PassStands = dispatch.PassStands{Answer: subject.Answer, Reason: subject.Reason, Results: subject.Results, Commit: subject.Basis.Commit}
	return CloseCheckOf(atSubject), true
}

// ReadAtMergeHead is the one rule of where the close reads a check at the newest merge's final
// head, mergeHead: in the results read at that head (CheckReadAnswer.AtMergeHead), for a
// before_merge check that names no branch, is due and has no subject at that head, since while
// another pull request of the issue is open Dispatch's subjects are the open heads alone. A check
// with a subject at that head is read at that subject. A check that names branches never is: Dispatch
// compares it only with the heads of pull requests on its branches, and a read at one commit
// ignores them, so where the newest merge is of another pull request, its head is no head of the
// check, and the read at that head would wait for a result no role records there; the close reads
// it at those heads (checkAtMergeHead). The close read makes the read at that head where such a
// check has subjects (the daemon's needsReadAtHead), and the close judges such a check by that
// read alone. Before the first merge there is no head to read at.
func ReadAtMergeHead(check dispatch.CheckBlock, mergeHead string) bool {
	if mergeHead == "" || check.When != dispatch.CheckBeforeMerge || len(check.Branches) > 0 ||
		check.PassStands.Reason == dispatch.PassStandsReasonNotYetDue {
		return false
	}
	_, atHead := subjectAtHead(check, mergeHead)
	return !atHead
}

// subjectAtHead is the first subject of check whose basis.commit is head, and false where none is.
func subjectAtHead(check dispatch.CheckBlock, head string) (dispatch.PassStandsSubject, bool) {
	for _, subject := range check.PassStands.Subjects {
		if sameCommit(subject.Basis.Commit, head) {
			return subject, true
		}
	}
	return dispatch.PassStandsSubject{}, false
}

// productionTerm requires a check of the newest merge and a recorded pass from every check of
// the generation when production checking is on. Generation zero binds no generation, so
// neither it nor a check of an earlier generation meets the term, even after a recorded pass.
// Before the newest check opens the term is awaiting_change if a next change is open, opening
// otherwise. Once it opens, an open check, a not_run and a defect each still hold the close.
// The check of the newest merge is the one ProductionCheck.CountsFor reads, which the workflow's
// opening of a check in verifying reads too, so the term never waits for an opening that passes
// over it.
func productionTerm(f CloseFacts) string {
	if !f.ProductionOn {
		return ""
	}
	var holds string
	var newest bool
	for _, check := range f.Production {
		if check.Generation == 0 || check.Generation != f.Generation {
			continue
		}
		newest = newest || check.CountsFor(f.Generation, f.Merge)
		if holds == "" {
			holds = ProductionCheckState(check)
		}
	}
	if !newest {
		if f.OpenChange {
			return ProductionAwaitingChange
		}
		return ProductionOpening
	}
	return holds
}

// ProductionCheckState is how a check holds the close, or "" once it passes.
func ProductionCheckState(check ProductionCheck) string {
	switch {
	case check.Open():
		return ProductionOpen
	case check.Outcome == CheckRecorded:
		return ""
	case check.Outcome == CheckDefect:
		return ProductionDefect
	}
	return ProductionNotRun
}

// unapprovedSince says whether a check block of the approved version was removed or reworded in
// the current version (UnapprovedChecks).
func unapprovedSince(approval *CheckApproval) bool { return len(UnapprovedChecks(approval)) > 0 }

// UnapprovedChecks is the id of each check block of the approved version that the current version
// removed or reworded, in the approved version's order: the checks the stored wait names as
// waiting for a person's approval. A block the current version holds as it was approved is the
// approved check. So is a block whose only difference is the attributes subject and program,
// where the approved block held neither: the comparison takes the two out of both blocks, and
// reads equal blocks as the approved check only where the approved block holds neither. Every
// other difference is a rewording: a changed value, a removed value, and a mark gained where the
// approved block held one of the two. A check added after the approval is no rewording: it holds
// the close like any other check. Where no version is approved, no approved set exists to
// weaken, and it is nil.
func UnapprovedChecks(approval *CheckApproval) []string {
	if approval == nil || approval.Version == 0 {
		return nil
	}
	current := make(map[string]dispatch.DocumentBlock, len(approval.Current))
	for _, block := range approval.Current {
		if block.Type == checkBlockType {
			current[block.ID] = block
		}
	}
	var unapproved []string
	for _, approved := range approval.Approved {
		if approved.Type != checkBlockType {
			continue
		}
		if now, kept := current[approved.ID]; !kept || !sameCheckBlock(approved, now) {
			unapproved = append(unapproved, approved.ID)
		}
	}
	return unapproved
}

// sameCheckBlock says whether now is the check approved approved: the same text and attributes,
// or, where the approved block holds neither subject nor program, the same once both are taken
// out of each.
func sameCheckBlock(approved, now dispatch.DocumentBlock) bool {
	if approved.Text != now.Text {
		return false
	}
	if maps.Equal(approved.Attributes, now.Attributes) {
		return true
	}
	_, subject := approved.Attributes[checkSubjectAttribute]
	_, program := approved.Attributes[checkProgramAttribute]
	if subject || program {
		return false
	}
	return maps.Equal(withoutMarks(approved.Attributes), withoutMarks(now.Attributes))
}

// withoutMarks is attributes without subject and program.
func withoutMarks(attributes map[string]string) map[string]string {
	kept := maps.Clone(attributes)
	delete(kept, checkSubjectAttribute)
	delete(kept, checkProgramAttribute)
	return kept
}

// sameCommit says whether two commits name one: both known and equal, in either case of their hex
// digits. An unknown commit names none, so two unknown commits are not the same merge.
func sameCommit(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
