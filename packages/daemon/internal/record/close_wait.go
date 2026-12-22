package record

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	// DefaultBranch is the issue repository's recorded default branch; an empty name proves no basis.
	DefaultBranch string
	// Merge is the issue's newest merge, from its own row (Issue.Merge); zero before its first merge.
	Merge Merge
	// Merges are the merged pull requests of this issue's actual set, not another issue's.
	// Scoped checks select their repository's newest merge independently of Merge.
	Merges  []Merge
	Renames ghrepo.Renames
	// EarlierTaskMerges are the run's other actual task merges. An unscoped before-merge
	// check must pass at these heads as well as the newest merge's head.
	EarlierTaskMerges []Merge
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
	// ProductionMerges are the other actual merges of this run, beside the newest snapshot.
	ProductionMerges []Merge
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

// CloseCheckFacts reads the repository-specific merges used by close and look decisions.
// It reads no set for unscoped checks, whose primary-snapshot behavior is unchanged.
func CloseCheckFacts(ctx context.Context, records Store, tx pgx.Tx, issue Issue, renames ghrepo.Renames, checks []dispatch.CheckBlock) (CloseFacts, error) {
	facts := CloseFacts{Repo: issue.Repo, DefaultBranch: issue.DefaultBranch, Merge: issue.Merge, Renames: renames}
	scoped := false
	for _, check := range checks {
		if strings.TrimSpace(check.CIRepo) != "" {
			scoped = true
			break
		}
	}
	if !scoped {
		return facts, nil
	}
	sets, err := records.PullRequestSetsOf(ctx, tx, []string{issue.Key})
	if err != nil {
		return CloseFacts{}, err
	}
	for _, pull := range sets[issue.Key] {
		if IssueMerged(&pull) {
			facts.Merges = append(facts.Merges, pull.MergeSnapshot())
		}
	}
	return facts, nil
}

// CheckMerge is the merge a check must prove. Unscoped checks retain the recorded primary
// snapshot. Explicit scope selects only that repository's newest actual merge; an invalid
// repository or an unordered set of merges supplies no authority.
func (f CloseFacts) CheckMerge(check dispatch.CheckBlock) (Merge, bool) {
	scope := strings.TrimSpace(check.CIRepo)
	if scope == "" {
		return f.Merge, true
	}
	scope = ghconfig.RepositoryName(scope)
	if _, err := ghrepo.Parse("check repository", scope); err != nil {
		return Merge{}, false
	}
	var newest Merge
	if f.Renames.Same(scope, f.Merge.Repo) {
		newest = f.Merge
	}
	for _, merge := range f.Merges {
		if !f.Renames.Same(scope, merge.Repo) || merge.Number == newest.Number && f.Renames.Same(merge.Repo, newest.Repo) {
			continue
		}
		if newest.Merged() && (newest.MergedAt.IsZero() || merge.MergedAt.IsZero()) {
			return Merge{}, false
		}
		if !newest.Merged() || merge.MergedAt.After(newest.MergedAt) || merge.MergedAt.Equal(newest.MergedAt) && merge.Number > newest.Number {
			newest = merge
		}
	}
	return newest, newest.Merged()
}

// EarlierTaskMergesOfRun reads the other task merges beside the issue's newest snapshot.
// A stacked merge is not an actual merge into the issue's base. A prior run's row does
// not count unless it was taken as this task's own merge.
func EarlierTaskMergesOfRun(ctx context.Context, records Store, tx pgx.Tx, issue Issue, renames ghrepo.Renames) ([]Merge, error) {
	if !issue.Merge.Merged() {
		return nil, nil
	}
	rows, err := records.MergePullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	newestRepo := cmp.Or(issue.Merge.Repo, issue.GitHubRepo, issue.Repo)
	var start time.Time
	var readStart bool
	var earlier []Merge
	for i := range rows {
		row := &rows[i]
		if !IssueMerged(row) || row.Number == issue.Merge.Number && renames.Same(row.Repo, newestRepo) {
			continue
		}
		if !row.MergedAsOwn && !row.MergedAt.IsZero() {
			if !readStart {
				run, err := records.RunRetro(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return nil, err
				}
				if run != nil {
					start = run.StartedAt.Truncate(time.Second)
				}
				readStart = true
			}
			if row.MergedAt.Before(start) {
				continue
			}
		}
		earlier = append(earlier, row.MergeSnapshot())
	}
	return earlier, nil
}

func (f CloseFacts) basisRepository(basis dispatch.CheckBasis) string {
	if basis.Repo == "" {
		return f.Repo
	}
	return basis.Repo
}

// CloseWait is what an issue's close waits for. Done is true only where nothing is listed and
// nothing is unread.
type CloseWait struct {
	// Beneath and OpenChildren are CloseFacts' own: each issue beneath, and each open child, that
	// holds the close.
	Beneath, OpenChildren []string
	// PullRequests is CloseFacts' own: each pull request of the issue's set that holds the close.
	PullRequests []HeldPullRequest
	// Checks lists each check with an applicable nonpassing result or a confirmed missing basis.
	Checks []CheckWait
	// Unapproved says that a check was removed or reworded since the Verification document's
	// approved version. A block may gain subject and/or program where it lacked that mark at
	// approval. Its text, other attributes and each mark held at approval must stay unchanged.
	Unapproved bool
	// Unread says that the close has no usable answer: no read, a failed or undecodable answer,
	// a read before the newest entry into verifying, or a check whose basis does not count for
	// the recorded merge (checkAtNewestMerge).
	Unread bool
	// Production is the first reason the production term holds, or "" when it does not hold.
	Production string
	// ProductionMissing lists the unchecked merges when the wait includes an earlier merge.
	ProductionMissing []Merge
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

const (
	comparedNothingNotMerged     = "not_merged"
	comparedNothingNoPullRequest = "no_pull_request_or_branch"
)

// MissingMergeBasis reports a wait that a check run cannot resolve until a comparison basis exists.
func (w CheckWait) MissingMergeBasis() bool {
	if w.State != CheckStateNoResult {
		return false
	}
	switch w.Reason {
	case comparedNothingNotMerged, comparedNothingNoPullRequest, dispatch.PassStandsReasonNoPullRequestOnBranches:
		return true
	}
	return false
}

// CheckReadAnswer is what one read of Dispatch's states for an issue's close answered, the layout
// CheckRead.Answer keeps it in. Results is GET /api/v1/issues/{key}/results with no query.
// AtMergeHead is the same route asked at the recorded merge's final head (?at=<merge_head>), made
// only where a check of Results with subjects needs it (CloseFacts.ReadAtMergeHead): another
// pull request supplies the subjects of a before_merge check that carries no ci_repo, and none
// names that head in the merge's repository. The close takes from it only the answer of a due
// before_merge check that names no branch, proves the recorded merge and has no subject at that
// head (checkAtMergeHead). Children is each child of the issue as Dispatch's read of its children
// lists it (dispatch.Client.IssueChildren). Approval is the Verification document's newest
// approval and what it approved, nil where the issue has no Verification document. MergeAncestry
// is positive directed evidence collected by the daemon, bound to the recorded merge and the
// selected after_merge basis.
// AtEarlierMergeHeads holds the same named-head reads for earlier task merges, keyed by head.
type CheckReadAnswer struct {
	Results             dispatch.IssueResults            `json:"results"`
	AtMergeHead         *dispatch.IssueResults           `json:"at_merge_head,omitempty"`
	AtEarlierMergeHeads map[string]dispatch.IssueResults `json:"at_earlier_merge_heads,omitempty"`
	Children            []dispatch.IssueChild            `json:"children,omitempty"`
	Approval            *CheckApproval                   `json:"approval,omitempty"`
	MergeAncestry       []MergeAncestry                  `json:"merge_ancestry,omitempty"`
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

// CheckBlockType is the block type of a check in a document version's blocks, as Dispatch's block
// schema spells it (pmdoc/schema/blocks.json, block `check`).
const CheckBlockType = "check"

// The two attributes a check block may gain after approval where it lacked that mark: what the
// check reads, and the program it reads. Its text, other attributes and approved marks must stay
// unchanged.
const (
	checkSubjectAttribute = "subject"
	checkProgramAttribute = "program"
)

// CloseWaitOf is the one predicate of an issue's close: what the close waits for, from the facts
// the workflow read. Each term is read as follows.
//
//   - Beneath, OpenChildren and PullRequests are taken as the facts give them.
//   - The read counts only where it answered and began after the issue's newest entry into
//     verifying. Each check's basis must count under its class's rule (checkForClose).
//     A before_merge check that names branches but not the final head of the merge it proves
//     (CheckMerge) counts by its state at the final head of the
//     pull request on its branches that merged last, once every pull request on its branches has
//     merged, and where it carries ci_repo only if that head is in the merge's repository
//     (checkAtMergeHead). Unusable evidence leaves the read Unread. A check that counts and
//     does not pass is listed, as is a merge-bound check Dispatch says has no basis because
//     the issue never merged.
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
	production, missing := productionTerm(f)
	wait := CloseWait{Production: production, ProductionMissing: missing, OpenChange: f.OpenChange}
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
		state, fresh := f.checkForClose(check, answer)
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

// checkForClose is check as the close reads it, and whether the read holds its merge evidence,
// by the check's class:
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
//     Where the issue never merged, the basis must name the issue repository's recorded default
//     branch with no merge requirement. Dispatch determines whether the result stands there.
//   - A before_merge check: an ordinary-read not_yet_due answer remains deferred, even beside a
//     diagnostic read at the newest merge's final head. A check that names branches is fresh only
//     once every subject has merged, then uses its subject at the final head of the merge it
//     proves or the one that merged last, which must be in that merge's repository where the
//     check carries ci_repo. Every other check uses its subject at that head in that merge's
//     repository, else the named-head read. An unscoped check requires that proof at the final
//     head of every actual task merge in the run.
//
// A check of another class is not fresh.
func (f CloseFacts) checkForClose(check dispatch.CheckBlock, answer CheckReadAnswer) (CheckWait, bool) {
	withoutMerge := !f.Merge.Merged() && len(f.Merges) == 0
	if withoutMerge {
		if wait, missing := checkWithoutMergeBasis(check); missing {
			return wait, true
		}
	}
	switch check.When {
	case dispatch.CheckAfterMerge:
		_, counts := f.AfterMergeBasis(check, answer.MergeAncestry)
		return CloseCheckOf(check), counts
	case dispatch.CheckDefaultBranch:
		if withoutMerge {
			scope := strings.TrimSpace(check.CIRepo)
			if f.Repo == "" || f.DefaultBranch == "" || scope != "" && !f.Renames.Same(ghconfig.RepositoryName(scope), f.Repo) {
				return CheckWait{}, false
			}
			for _, basis := range check.ComparedWith {
				if basis.Kind == dispatch.CheckBasisBranch && basis.Branch == f.DefaultBranch && f.Renames.Same(f.basisRepository(basis), f.Repo) {
					return CloseCheckOf(check), basis.MergeCommit == ""
				}
			}
			return CheckWait{}, false
		}
		basis, named := f.mergeBranchBasis(check, false)
		if !named {
			return CheckWait{}, false
		}
		merge, _ := f.CheckMerge(check)
		if basis.Branch == merge.Base {
			return CloseCheckOf(check), sameCommit(basis.MergeCommit, merge.SHA)
		}
		return CloseCheckOf(check), true
	case dispatch.CheckBeforeMerge:
		merge, known := f.CheckMerge(check)
		if !known {
			return CheckWait{}, false
		}
		state, fresh := f.checkAtMergeHead(check, merge, answer.AtMergeHead)
		if UnscopedBeforeMerge(check) {
			for _, earlier := range f.EarlierTaskMerges {
				at, found := answer.AtEarlierMergeHeads[strings.ToLower(earlier.Head)]
				var named *dispatch.IssueResults
				if found {
					named = &at
				}
				got, counts := f.checkAtMergeHead(check, earlier, named)
				fresh = fresh && counts
				if counts && (state.State == CheckStatePass || state.State != CheckStateFail && got.State == CheckStateFail) {
					state = got
				}
			}
		}
		return state, fresh
	}
	return CheckWait{}, false
}

// A comparison that found no merge or pull request is not a failed read. Keep Dispatch's
// diagnosis as a check wait, without accepting a result at an unproved basis.
func checkWithoutMergeBasis(check dispatch.CheckBlock) (CheckWait, bool) {
	why := check.ComparedNothing
	switch check.When {
	case dispatch.CheckAfterMerge:
		if why != comparedNothingNotMerged {
			return CheckWait{}, false
		}
	case dispatch.CheckBeforeMerge:
		if why != comparedNothingNoPullRequest && why != dispatch.PassStandsReasonNoPullRequestOnBranches {
			return CheckWait{}, false
		}
	default:
		return CheckWait{}, false
	}
	state := CloseCheckOf(check)
	if len(check.ComparedWith) != 0 || len(check.PassStands.Subjects) != 0 || state.State == CheckStatePass || state.State == CheckStateFail {
		return CheckWait{}, false
	}
	switch state.Reason {
	case dispatch.PassStandsReasonReadFailed, dispatch.PassStandsReasonNotPlaced:
		return CheckWait{}, false
	}
	state.State, state.Reason = CheckStateNoResult, why
	return state, true
}

// mergeBranchBasis selects a branch of the check's actual repository and merge.
// A basis with no repository belongs to the issue's own repository.
func (f CloseFacts) mergeBranchBasis(check dispatch.CheckBlock, onBase bool) (dispatch.CheckBasis, bool) {
	merge, known := f.CheckMerge(check)
	if !known || merge.Repo == "" || merge.Base == "" || merge.SHA == "" {
		return dispatch.CheckBasis{}, false
	}
	for _, basis := range check.ComparedWith {
		if basis.Kind != dispatch.CheckBasisBranch || !f.Renames.Same(f.basisRepository(basis), merge.Repo) || onBase && basis.Branch != merge.Base {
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
	merge, _ := f.CheckMerge(check)
	if sameCommit(basis.MergeCommit, merge.SHA) {
		return basis, true
	}
	for _, proof := range ancestry {
		if f.Renames.Same(proof.Repo, merge.Repo) && proof.Base == merge.Base &&
			sameCommit(proof.RecordedMerge, merge.SHA) && sameCommit(proof.BasisMerge, basis.MergeCommit) {
			return basis, true
		}
	}
	return basis, false
}

// LookTarget is the first accepted after_merge basis in the recorded merge's repository,
// or the recorded merge itself. A source check never retargets the primary production check.
// The caller checks the read's time before passing its already-decoded answer.
func (f CloseFacts) LookTarget(answer CheckReadAnswer) string {
	var target string
	for _, check := range answer.Results.Checks {
		if check.When == dispatch.CheckAfterMerge {
			basis, counts := f.AfterMergeBasis(check, answer.MergeAncestry)
			if !counts {
				return f.Merge.SHA
			}
			if target == "" && f.Renames.Same(f.basisRepository(basis), f.Merge.Repo) {
				target = basis.MergeCommit
			}
		} else if _, fresh := f.checkForClose(check, answer); !fresh {
			return f.Merge.SHA
		}
	}
	if target == "" {
		return f.Merge.SHA
	}
	return target
}

// checkAtMergeHead is a before_merge check as the close reads it, at the final head of the merge
// it proves (CheckMerge), in that merge's repository: the recorded merge for a check that carries
// no ci_repo, and its repository's newest merge for one that does. An ordinary-read not_yet_due
// answer keeps its wait reason: a diagnostic read at one commit ignores that deferral and cannot
// decide the check. So does an ordinary-read answer that is not known for read_failed, whatever
// its subjects answer: Dispatch could not learn which pull requests carry a result's commit, and
// the pull request it missed may be a head of the check, so no subject's pass, and no read at one
// commit, confirms the check. A check that names branches is fresh only once every subject has
// merged (Basis.Merged), even if an open subject shares that final head.
//
// Otherwise the close uses the subject whose basis is that head in that repository, with its
// answer, reason, results and commit. A branch-scoped check with no subject there uses its first
// subject, which Dispatch names alone once none of its pull requests is open: the final head of
// the one that merged last. A check that carries ci_repo uses that subject only where it is in
// the merge's repository, and is otherwise not fresh. Dispatch's aggregate no answer omits its
// subject's reason, results and commit, so using that aggregate would lose a fail that must start
// the next change. A check whose branches match no pull request has no subject and keeps
// Dispatch's no_pull_request_on_branches answer. A due check with neither branches nor a subject
// at that head uses the diagnostic read (atMergeHead), and only where the merge it proves is the
// recorded one, the one head that read is made at: a pass of another repository's head cannot
// replace the recorded primary proof. The close read makes that read for a check that carries no
// ci_repo alone (ReadAtMergeHead).
//
// It answers false where no read holds the head the check is read at, and where the merge it
// proves is not known or has no final head, as before the first merge.
func (f CloseFacts) checkAtMergeHead(check dispatch.CheckBlock, merge Merge, atMergeHead *dispatch.IssueResults) (CheckWait, bool) {
	if merge.Head == "" {
		return CheckWait{}, false
	}
	if check.PassStands.Reason == dispatch.PassStandsReasonNotYetDue ||
		check.PassStands.Answer == dispatch.PassStandsUnknown && check.PassStands.Reason == dispatch.PassStandsReasonReadFailed {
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
	subject, atHead := f.subjectAtHead(check, merge)
	if !atHead && len(check.Branches) == 0 {
		if atMergeHead == nil || !UnscopedBeforeMerge(check) {
			return CheckWait{}, false
		}
		for _, read := range atMergeHead.Checks {
			if read.BlockID != check.BlockID || read.When != dispatch.CheckBeforeMerge {
				continue
			}
			for _, basis := range read.ComparedWith {
				if basis.Kind == dispatch.CheckBasisNamed && sameCommit(basis.Commit, merge.Head) {
					return CloseCheckOf(read), true
				}
			}
		}
		return CheckWait{}, false
	}
	if !atHead {
		if len(subjects) == 0 {
			return CloseCheckOf(check), true
		}
		subject = subjects[0]
		if strings.TrimSpace(check.CIRepo) != "" && !f.Renames.Same(f.basisRepository(subject.Basis), merge.Repo) {
			return CheckWait{}, false
		}
	}
	atSubject := check
	atSubject.PassStands = dispatch.PassStands{Answer: subject.Answer, Reason: subject.Reason, Results: subject.Results, Commit: subject.Basis.Commit}
	return CloseCheckOf(atSubject), true
}

// UnscopedBeforeMerge identifies checks that apply to every actual task merge,
// rather than just a named repository or the pull requests on named branches.
func UnscopedBeforeMerge(check dispatch.CheckBlock) bool {
	return check.When == dispatch.CheckBeforeMerge && strings.TrimSpace(check.CIRepo) == "" && len(check.Branches) == 0
}

// ReadAtMergeHead says whether an unscoped check needs a supplemental read at merge's head.
// A subject at that head already carries its answer. A read at a commit ignores branch scope.
func (f CloseFacts) ReadAtMergeHead(check dispatch.CheckBlock, merge Merge) bool {
	if merge.Head == "" || !UnscopedBeforeMerge(check) || check.PassStands.Reason == dispatch.PassStandsReasonNotYetDue {
		return false
	}
	_, atHead := f.subjectAtHead(check, merge)
	return !atHead
}

// subjectAtHead is the first subject of check whose basis is merge's final head in merge's
// repository, and false where none is.
func (f CloseFacts) subjectAtHead(check dispatch.CheckBlock, merge Merge) (dispatch.PassStandsSubject, bool) {
	for _, subject := range check.PassStands.Subjects {
		if sameCommit(subject.Basis.Commit, merge.Head) && f.Renames.Same(f.basisRepository(subject.Basis), merge.Repo) {
			return subject, true
		}
	}
	return dispatch.PassStandsSubject{}, false
}

// A check from an earlier generation cannot satisfy a merge of the current run.
// Keep missing earlier merges separate from the newest snapshot so an operator
// can see the exact merge that still owes a check.
func productionTerm(f CloseFacts) (string, []Merge) {
	if !f.ProductionOn || !f.Merge.Merged() && len(f.ProductionMerges) == 0 {
		return "", nil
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
	var missing []Merge
	for _, merge := range f.ProductionMerges {
		if !slices.ContainsFunc(f.Production, func(check ProductionCheck) bool { return check.CountsFor(f.Generation, merge) }) {
			missing = append(missing, merge)
		}
	}
	if len(missing) != 0 && !newest && f.Merge.Merged() {
		missing = append(missing, f.Merge)
	}
	if !newest || len(missing) != 0 {
		if f.OpenChange {
			return ProductionAwaitingChange, missing
		}
		return ProductionOpening, missing
	}
	return holds, nil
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
// approved check. So is a block that only gained subject and/or program where the approved block
// lacked that mark. Its text, other attributes and each mark the approved block held must stay
// unchanged. A changed or removed mark, changed text or any other changed attribute is a
// rewording. A check added after the approval is no rewording: it holds the close like any other
// check. Where no version is approved, no approved set exists to weaken, and it is nil.
func UnapprovedChecks(approval *CheckApproval) []string {
	if approval == nil || approval.Version == 0 {
		return nil
	}
	current := make(map[string]dispatch.DocumentBlock, len(approval.Current))
	for _, block := range approval.Current {
		if block.Type == CheckBlockType {
			current[block.ID] = block
		}
	}
	var unapproved []string
	for _, approved := range approval.Approved {
		if approved.Type != CheckBlockType {
			continue
		}
		if now, kept := current[approved.ID]; !kept || !sameCheckBlock(approved, now) {
			unapproved = append(unapproved, approved.ID)
		}
	}
	return unapproved
}

// sameCheckBlock says whether now is the approved check: its text and attributes are unchanged,
// except that it may gain subject and/or program where approved lacked that mark. Each mark
// approved held must stay unchanged.
func sameCheckBlock(approved, now dispatch.DocumentBlock) bool {
	if approved.Text != now.Text {
		return false
	}
	for name, value := range approved.Attributes {
		if got, held := now.Attributes[name]; !held || got != value {
			return false
		}
	}
	for name := range now.Attributes {
		if _, held := approved.Attributes[name]; !held && name != checkSubjectAttribute && name != checkProgramAttribute {
			return false
		}
	}
	return true
}

// sameCommit says whether two commits name one: both known and equal, in either case of their hex
// digits. An unknown commit names none, so two unknown commits are not the same merge.
func sameCommit(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
