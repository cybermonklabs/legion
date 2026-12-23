package record

import (
	"bytes"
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
	Repo                  string
	Merge                 Merge
	Merges                []Merge
	Renames               ghrepo.Renames
	Entered               time.Time
	EnteredGeneration     uint64
	Beneath               []string
	OpenChildren          []string
	PullRequests          []HeldPullRequest
	Read                  *CheckRead
	Generation            uint64
	Production            []ProductionCheck
	ProductionOn          bool
	Defects               []Defect
	OpenChange            bool
	NextChangeFollows     int
	NextChangeFollowsRepo string
	Told                  []string
	Unmerged              []UnmergedHead
}

// CloseCheckFacts reads the repository-specific merges used by close and look decisions.
// It reads no set for unscoped checks, whose primary-snapshot behavior is unchanged.
func CloseCheckFacts(ctx context.Context, records Store, tx pgx.Tx, issue Issue, renames ghrepo.Renames, checks []dispatch.CheckBlock) (CloseFacts, error) {
	facts := CloseFacts{Repo: issue.Repo, Merge: issue.Merge, Renames: renames}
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

func (f CloseFacts) basisRepository(basis dispatch.CheckBasis) string {
	if basis.Repo == "" {
		return f.Repo
	}
	return basis.Repo
}

// CloseWait is what an issue's close waits for. Done is true only where nothing is listed and
// nothing is unread.
type CloseWait struct {
	Beneath, OpenChildren []string
	PullRequests          []HeldPullRequest
	Checks                []CheckWait
	Unlisted              []string
	Unapproved            bool
	Unread                bool
	Production            string
	Defects               []string
	Requests              []string
	OpenChange            bool
	Tell, Told            []string
	Unmerged              []UnmergedHead
}

// UnmergedHead is a task of the issue's plan in force whose passed head no merged head of the
// issue's set holds: the task's id and that head (Close.Rules.UnmergedHead).
type UnmergedHead struct {
	Task string `json:"task"`
	Head string `json:"head"`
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
// only where a check with subjects needs it (CloseFacts.ReadAtMergeHead). A named-commit read
// does not know which pull requests the check applies to, so the ordinary read must supply
// that basis. Children is each child of the issue as Dispatch's read of its children
// lists it (dispatch.Client.IssueChildren). Approval is the Verification document's newest
// approval and what it approved, nil where the issue has no Verification document. MergeAncestry
// is positive directed evidence collected by the daemon, bound to the recorded merge and the
// selected after_merge basis. Unmerged is each passed or carried head that no merged head of
// the issue's set holds, once per commit, by GitHub's compare (daemon's readUnmergedHeads).
// HeldCarriedHeads is the carried heads the same read found in a merge. Only a read that counts
// can make a missing head a reason for a change or retire a carried reason it proved.
type CheckReadAnswer struct {
	Results          dispatch.IssueResults  `json:"results"`
	AtMergeHead      *dispatch.IssueResults `json:"at_merge_head,omitempty"`
	Children         []dispatch.IssueChild  `json:"children,omitempty"`
	Approval         *CheckApproval         `json:"approval,omitempty"`
	MergeAncestry    []MergeAncestry        `json:"merge_ancestry,omitempty"`
	Unmerged         []UnmergedHead         `json:"unmerged,omitempty"`
	HeldCarriedHeads []string               `json:"held_carried_heads,omitempty"`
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
// (dispatch.HTTPClient.VersionBlocks). The close compares their check blocks alone. Where Version
// is 0 no approved set exists to weaken, and Approved is empty.
type CheckApproval struct {
	Version  int                      `json:"version"`
	Approved []dispatch.DocumentBlock `json:"approved,omitempty"`
	Current  []dispatch.DocumentBlock `json:"current,omitempty"`
}

// CheckBlockType is the block type of a check in a document version's blocks, as Dispatch's block
// schema spells it (pmdoc/schema/blocks.json, block `check`).
const CheckBlockType = "check"

const (
	checkSubjectAttribute = "subject"
	checkProgramAttribute = "program"
)

// CloseWaitOf is the one predicate of an issue's close: what the close waits for, from the facts
// the workflow read. It is the close core's ruled judge (Cores/Close/Rules.lean,
// Close.Rules.closeWaitOf), over which guarantee 7b is proved. Each term is read as follows.
//
//   - Beneath, OpenChildren and PullRequests are taken as the facts give them.
//   - The read counts only where it answered, its answer decodes and is no JSON null, an
//     entry was stamped in the issue's generation, the read is of that generation, and it began
//     after the entry (freshAnswer). Each check's basis must count for the recorded merge
//     under its class's rule (checkAtNewestMerge).
//     Each check that counts and does not pass is listed with its state (CloseCheckOf).
//   - Unlisted is each check block of the approved version, still in the current version, that
//     the answer lists no check of: the close holds on every agreed check,
//     not only on those Dispatch lists. Tell is each of them not in the facts' told mark, which the
//     owner is told of once, and Told the mark the wait keeps: the ids missing now. Where the read
//     does not count, nothing is known missing, nothing is told, and the mark stays.
//   - Unapproved compares the approved version's check blocks with the current ones
//     (unapprovedSince).
//   - The production term reads every check of the issue's generation but an assessment a
//     corrective merge replaced. It waits for a check of the newest merge to open and for
//     each check to close as recorded.
//   - An open defect holds unless a counted read shows its check passed or an approved version
//     removed the check, or production checking is on and its term answers the production defect.
//     Open requests for new work are listed separately.
//   - OpenChange is taken as the facts give it.
//   - Unmerged is taken as the facts give it, whether or not the read counts: the close never
//     closes over a task's passed head that no merge contains.
func CloseWaitOf(f CloseFacts) CloseWait {
	production := productionTerm(f)
	wait := CloseWait{Production: production, OpenChange: f.OpenChange, Told: f.Told}
	if len(f.Beneath) > 0 {
		wait.Beneath = f.Beneath
	}
	if len(f.OpenChildren) > 0 {
		wait.OpenChildren = f.OpenChildren
	}
	if len(f.PullRequests) > 0 {
		wait.PullRequests = f.PullRequests
	}
	if len(f.Unmerged) > 0 {
		wait.Unmerged = f.Unmerged
	}
	answer, counts := f.freshAnswer()
	for _, defect := range f.Defects {
		switch {
		case !defect.Open():
		case defect.Kind == DefectKindRequest:
			wait.Requests = append(wait.Requests, strconv.FormatInt(defect.ID, 10))
		case defect.Kind == DefectKindCheck && counts && (f.passesAll(answer, defect.Check) || approvedCheckRemoved(answer.Approval, defect.Check)),
			defect.Kind == DefectKindProduction && f.ProductionOn && production == "":
		default:
			wait.Defects = append(wait.Defects, strconv.FormatInt(defect.ID, 10))
		}
	}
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
	wait.Unlisted = unlistedChecks(answer)
	wait.Tell, wait.Told = nil, wait.Unlisted
	for _, id := range wait.Unlisted {
		if !slices.Contains(f.Told, id) {
			wait.Tell = append(wait.Tell, id)
		}
	}
	wait.Unapproved = unapprovedSince(answer.Approval)
	return wait
}

// Done says that the close waits for nothing: no term is listed and the read is not unread.
func (w CloseWait) Done() bool {
	return len(w.Beneath) == 0 && len(w.OpenChildren) == 0 && len(w.PullRequests) == 0 && len(w.Checks) == 0 && len(w.Unlisted) == 0 &&
		!w.Unapproved && !w.Unread && w.Production == "" && len(w.Defects) == 0 && len(w.Requests) == 0 && !w.OpenChange &&
		len(w.Unmerged) == 0
}

func (f CloseFacts) passesAll(answer CheckReadAnswer, id string) bool {
	listed := false
	for _, check := range answer.Results.Checks {
		if check.BlockID != id {
			continue
		}
		state, fresh := f.checkAtNewestMerge(check, answer)
		if !fresh || state.State != CheckStatePass {
			return false
		}
		listed = true
	}
	return listed
}

func approvedCheckRemoved(approval *CheckApproval, id string) bool {
	return approval != nil && approval.Version > 0 && !slices.ContainsFunc(approval.Approved, func(block dispatch.DocumentBlock) bool {
		return block.Type == CheckBlockType && block.ID == id
	})
}

func unlistedChecks(answer CheckReadAnswer) []string {
	approval := answer.Approval
	if approval == nil || approval.Version == 0 {
		return nil
	}
	current := map[string]bool{}
	for _, block := range approval.Current {
		if block.Type == CheckBlockType {
			current[block.ID] = true
		}
	}
	var unlisted []string
	for _, approved := range approval.Approved {
		if approved.Type != CheckBlockType || !current[approved.ID] ||
			slices.ContainsFunc(answer.Results.Checks, func(check dispatch.CheckBlock) bool { return check.BlockID == approved.ID }) {
			continue
		}
		unlisted = append(unlisted, approved.ID)
	}
	return unlisted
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
//     reason is in the issue's stored wait and close-wait.md; close_waits names only the hold.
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

func liveWaitsForResult(reason string) bool {
	switch reason {
	case dispatch.PassStandsReasonProgramNotNamed, dispatch.PassStandsReasonNoDeploy, dispatch.PassStandsReasonDeployNotMerged,
		dispatch.PassStandsReasonNoResultFromDeploy:
		return true
	}
	return false
}

func (f CloseFacts) freshAnswer() (CheckReadAnswer, bool) {
	read := f.Read
	if read == nil || read.Failure != "" || f.Entered.IsZero() || f.EnteredGeneration != f.Generation || read.Generation != f.Generation ||
		!read.ReadAt.After(f.Entered) {
		return CheckReadAnswer{}, false
	}
	return DecodeCheckAnswer(read.Answer)
}

// ReadCounts says whether the newest read counts for the close (freshAnswer), whatever each of its
// checks' bases holds.
func (f CloseFacts) ReadCounts() bool {
	_, counts := f.freshAnswer()
	return counts
}

// DecodeCheckAnswer is a stored read's answer (CheckRead.Answer) as the close reads it, and false
// where it holds none: it is empty, it does not decode, or it is JSON null, which json.Unmarshal
// would otherwise read as an answer listing no checks.
func DecodeCheckAnswer(raw json.RawMessage) (CheckReadAnswer, bool) {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return CheckReadAnswer{}, false
	}
	var answer CheckReadAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return CheckReadAnswer{}, false
	}
	return answer, true
}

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
		merge, _ := f.CheckMerge(check)
		if basis.Branch == merge.Base {
			return CloseCheckOf(check), sameCommit(basis.MergeCommit, merge.SHA)
		}
		return CloseCheckOf(check), true
	case dispatch.CheckBeforeMerge:
		return f.checkAtMergeHead(check, answer.AtMergeHead)
	}
	return CheckWait{}, false
}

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
		} else if _, fresh := f.checkAtNewestMerge(check, answer); !fresh {
			return f.Merge.SHA
		}
	}
	if target == "" {
		return f.Merge.SHA
	}
	return target
}

func (f CloseFacts) checkAtMergeHead(check dispatch.CheckBlock, atMergeHead *dispatch.IssueResults) (CheckWait, bool) {
	merge, known := f.CheckMerge(check)
	if !known || merge.Head == "" {
		return CheckWait{}, false
	}
	if check.PassStands.Reason == dispatch.PassStandsReasonNotYetDue ||
		check.PassStands.Answer == dispatch.PassStandsUnknown && check.PassStands.Reason == dispatch.PassStandsReasonReadFailed {
		return CloseCheckOf(check), true
	}
	subject, atHead := f.subjectAtHead(check, merge)
	useApplicableSubjects := len(check.Branches) > 0 || !atHead && !f.mergeHeadIsBasis(check, merge)
	subjects := check.PassStands.Subjects
	if useApplicableSubjects {
		for _, subject := range subjects {
			if !subject.Basis.Merged {
				return CheckWait{}, false
			}
		}
	}
	if !atHead && !useApplicableSubjects {
		if atMergeHead == nil || !sameCommit(merge.Head, f.Merge.Head) || !f.Renames.Same(merge.Repo, f.Merge.Repo) {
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

// ReadAtMergeHead reports whether the ordinary read proves that a diagnostic read at the
// recorded merge head can decide this check. A diagnostic read ignores branch applicability.
func (f CloseFacts) ReadAtMergeHead(check dispatch.CheckBlock) bool {
	if f.Merge.Head == "" || check.When != dispatch.CheckBeforeMerge || strings.TrimSpace(check.CIRepo) != "" ||
		len(check.Branches) > 0 || check.PassStands.Reason == dispatch.PassStandsReasonNotYetDue {
		return false
	}
	_, atHead := f.subjectAtHead(check, f.Merge)
	return !atHead && f.mergeHeadIsBasis(check, f.Merge)
}

func (f CloseFacts) mergeHeadIsBasis(check dispatch.CheckBlock, merge Merge) bool {
	for _, basis := range check.ComparedWith {
		if basis.Kind == dispatch.CheckBasisPullRequest && sameCommit(basis.Commit, merge.Head) &&
			f.Renames.Same(f.basisRepository(basis), merge.Repo) {
			return true
		}
	}
	return false
}

func (f CloseFacts) subjectAtHead(check dispatch.CheckBlock, merge Merge) (dispatch.PassStandsSubject, bool) {
	for _, subject := range check.PassStands.Subjects {
		if sameCommit(subject.Basis.Commit, merge.Head) && f.Renames.Same(f.basisRepository(subject.Basis), merge.Repo) {
			return subject, true
		}
	}
	return dispatch.PassStandsSubject{}, false
}

func productionTerm(f CloseFacts) string {
	if !f.ProductionOn {
		return ""
	}
	var holds string
	var newest bool
	for _, check := range f.Production {
		if check.Generation == 0 || check.Generation != f.Generation || replacedAssessment(check, f.Generation, f.Merge, f.NextChangeFollows, f.NextChangeFollowsRepo) {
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

func sameCommit(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
