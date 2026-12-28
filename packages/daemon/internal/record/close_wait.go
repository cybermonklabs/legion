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

const postMergeCheckOverdueReceiptSource = string(PostMergeCheckOverdueNotice) + ":"

func overdueCheckReceiptPrefix(issue, repo string) string {
	return issue + ":" + strings.ToLower(repo) + "#"
}

func OverdueCheckReceipt(project, issue string, merge Merge) (source, eventID string) {
	return postMergeCheckOverdueReceiptSource + strings.ToUpper(project),
		overdueCheckReceiptPrefix(issue, merge.Repo) + strconv.Itoa(merge.Number) + ":" + strings.ToLower(merge.SHA)
}

type CloseFacts struct {
	Repo                  string
	Merge                 Merge
	PullRequestSet        []PullRequest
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
	InFlight              []UnmergedHead
	mergeRenames          []CloseCheckMergeRename
}

// ReadCheckRepositories loads the issue's recorded pulls and the verified transfers of its merges.
func (f *CloseFacts) ReadCheckRepositories(ctx context.Context, records Store, tx pgx.Tx, issue string, groups ...[]dispatch.CheckBlock) error {
	var scoped, postMerge bool
	for _, checks := range groups {
		for _, check := range checks {
			if strings.TrimSpace(check.CIRepo) != "" {
				scoped = true
				postMerge = postMerge || check.When == dispatch.CheckAfterMerge || check.When == dispatch.CheckDefaultBranch
			}
		}
	}
	if !scoped {
		return nil
	}
	sets, err := records.PullRequestSetsOf(ctx, tx, []string{issue})
	if err != nil {
		return err
	}
	f.PullRequestSet = sets[issue]
	if !postMerge {
		return nil
	}
	f.mergeRenames, err = records.CloseCheckMergeRenames(ctx, tx, issue)
	return err
}

func (f CloseFacts) recordsRepository(repo string) bool {
	if strings.EqualFold(repo, f.Merge.Repo) {
		return true
	}
	for i := range f.PullRequestSet {
		if strings.EqualFold(repo, f.PullRequestSet[i].Repo) {
			return true
		}
	}
	return false
}

func (r CloseCheckMergeRename) names(repo string) bool {
	return strings.EqualFold(repo, r.OldRepo) || strings.EqualFold(repo, r.NewRepo)
}

func (f CloseFacts) transferredMerge(name string, repositoryID int64, merge Merge) bool {
	if repositoryID <= 0 || merge.RepositoryID != repositoryID || f.recordsRepository(name) {
		return false
	}
	// The two names may come from different transfers of this same repository and merge.
	var named, recorded bool
	for _, transfer := range f.mergeRenames {
		if transfer.RepositoryID != repositoryID || transfer.Number != merge.Number || !sameCommit(transfer.SHA, merge.SHA) {
			continue
		}
		named = named || transfer.names(name)
		recorded = recorded || transfer.names(merge.Repo)
		if named && recorded {
			return true
		}
	}
	return false
}

func (f CloseFacts) postMergeRepositoryMatches(check dispatch.CheckBlock, basis dispatch.CheckBasis, merge Merge) bool {
	scope := ghconfig.RepositoryName(strings.TrimSpace(check.CIRepo))
	if scope != "" && !strings.EqualFold(scope, merge.Repo) {
		// Dispatch omits the basis name when the scoped repository owns the issue.
		return (basis.Repo == "" || strings.EqualFold(basis.Repo, scope)) &&
			f.transferredMerge(scope, int64(basis.RepositoryID), merge)
	}
	name := f.basisRepository(basis)
	return strings.EqualFold(name, merge.Repo) ||
		scope != "" && f.transferredMerge(name, int64(basis.RepositoryID), merge)
}

func (f CloseFacts) CheckMerge(check dispatch.CheckBlock) (Merge, bool) {
	scope := strings.TrimSpace(check.CIRepo)
	if scope == "" {
		return f.Merge, true
	}
	scope = ghconfig.RepositoryName(scope)
	if _, err := ghrepo.Parse("check repository", scope); err != nil {
		return Merge{}, false
	}
	if len(f.mergeRenames) == 0 || check.When != dispatch.CheckAfterMerge && check.When != dispatch.CheckDefaultBranch ||
		f.recordsRepository(scope) {
		return f.checkMergeRecordedIn(scope)
	}
	var selected Merge
	for _, basis := range check.ComparedWith {
		if basis.Kind != dispatch.CheckBasisBranch || basis.Branch == "" || basis.RepositoryID <= 0 {
			continue
		}
		for _, transfer := range f.mergeRenames {
			if transfer.RepositoryID != int64(basis.RepositoryID) {
				continue
			}
			for _, repo := range [2]string{transfer.OldRepo, transfer.NewRepo} {
				if strings.EqualFold(repo, scope) || strings.EqualFold(repo, selected.Repo) {
					continue
				}
				merge, known := f.checkMergeRecordedInWithID(repo, transfer.RepositoryID)
				if !known || merge.Number != transfer.Number || !sameCommit(merge.SHA, transfer.SHA) ||
					!f.postMergeRepositoryMatches(check, basis, merge) {
					continue
				}
				if selected.Merged() {
					return Merge{}, false
				}
				selected = merge
			}
		}
	}
	return selected, selected.Merged()
}

func (f CloseFacts) checkMergeRecordedIn(scope string) (Merge, bool) {
	return f.checkMergeRecordedInWithID(scope, 0)
}

func (f CloseFacts) checkMergeRecordedInWithID(scope string, repositoryID int64) (Merge, bool) {
	var newest Merge
	if strings.EqualFold(scope, f.Merge.Repo) && (repositoryID == 0 || f.Merge.RepositoryID == repositoryID) {
		newest = f.Merge
	}
	for i := range f.PullRequestSet {
		pull := &f.PullRequestSet[i]
		if !strings.EqualFold(scope, pull.Repo) || pull.Number == newest.Number || !IssueMerged(pull) {
			continue
		}
		merge := pull.MergeSnapshot()
		if repositoryID != 0 && merge.RepositoryID != repositoryID {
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
	InFlight              []UnmergedHead
}

type UnmergedHead struct {
	Task string `json:"task"`
	Head string `json:"head"`
}

type HeldPullRequest struct {
	Repo   string
	Number int
	Hold   PullRequestHold
}

type PullRequestHold string

const (
	PullRequestHoldOpen       PullRequestHold = "open"
	PullRequestHoldUnread     PullRequestHold = "unread"
	PullRequestHoldUnserved   PullRequestHold = PullRequestHold(LinkRefusedUnserved)
	PullRequestHoldUnreadable PullRequestHold = PullRequestHold(LinkRefusedUnreadable)
)

const (
	ProductionAwaitingChange = "awaiting_change"
	ProductionOpening        = "opening"
	ProductionOpen           = "open"
	ProductionNotRun         = "not_run"
	ProductionDefect         = "defect"
)

type CheckState string

const (
	CheckStatePass     CheckState = "pass"
	CheckStateFail     CheckState = "fail"
	CheckStateNoResult CheckState = "no_result"
	CheckStateUnknown  CheckState = "unknown"
)

type CheckWait struct {
	Check  string
	State  CheckState
	Answer string
	Reason string
	Result string
	Commit string
}

type CheckReadAnswer struct {
	Results         dispatch.IssueResults  `json:"results"`
	ApprovedResults *dispatch.IssueResults `json:"approved_results,omitempty"`
	AtMergeHead     *dispatch.IssueResults `json:"at_merge_head,omitempty"`
	Children        []dispatch.IssueChild  `json:"children,omitempty"`
	Approval        *CheckApproval         `json:"approval,omitempty"`
	MergeAncestry   []MergeAncestry        `json:"merge_ancestry,omitempty"`
	Unmerged        []UnmergedHead         `json:"unmerged,omitempty"`
	InFlight        []UnmergedHead         `json:"in_flight,omitempty"`
	// HeldLiveHeads are the heads of live unmerged-head reasons, carried by a change or not, that a
	// merge of the issue holds. The stored name is the one a release before this change reads,
	// which proves only the carried ones among them.
	HeldLiveHeads []string `json:"held_carried_heads,omitempty"`
}

func (a CheckReadAnswer) ApprovedCheckBlocks() []dispatch.CheckBlock {
	if a.ApprovedResults == nil {
		return nil
	}
	return a.ApprovedResults.Checks
}

type MergeAncestry struct {
	Repo          string `json:"repo"`
	Base          string `json:"base"`
	RecordedMerge string `json:"recorded_merge"`
	BasisMerge    string `json:"basis_merge"`
}

type CheckApproval struct {
	Version  int                      `json:"version"`
	Approved []dispatch.DocumentBlock `json:"approved,omitempty"`
	Current  []dispatch.DocumentBlock `json:"current,omitempty"`
}

const CheckBlockType = "check"

const (
	checkSubjectAttribute = "subject"
	checkProgramAttribute = "program"
)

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
	if len(f.InFlight) > 0 {
		wait.InFlight = f.InFlight
	}
	// The read names a pending head among the unmerged heads too, for a release before this change
	// that reads only that field. Here the two are separate: a pending head holds the close and
	// starts no change.
	for _, head := range f.Unmerged {
		if !slices.ContainsFunc(f.InFlight, func(pending UnmergedHead) bool { return pending.Head == head.Head }) {
			wait.Unmerged = append(wait.Unmerged, head)
		}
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
		state, fresh := f.CheckAtNewestMerge(check, answer)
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

func (w CloseWait) Done() bool {
	return len(w.Beneath) == 0 && len(w.OpenChildren) == 0 && len(w.PullRequests) == 0 && len(w.Checks) == 0 && len(w.Unlisted) == 0 &&
		!w.Unapproved && !w.Unread && w.Production == "" && len(w.Defects) == 0 && len(w.Requests) == 0 && !w.OpenChange &&
		len(w.Unmerged) == 0 && len(w.InFlight) == 0
}

func (f CloseFacts) passesAll(answer CheckReadAnswer, id string) bool {
	listed := false
	for _, check := range answer.Results.Checks {
		if check.BlockID != id {
			continue
		}
		state, fresh := f.CheckAtNewestMerge(check, answer)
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

func (f CloseFacts) ReadIsCurrent() bool {
	read := f.Read
	return read != nil && read.Failure == "" && !f.Entered.IsZero() && f.EnteredGeneration == f.Generation &&
		read.Generation == f.Generation && read.ReadAt.After(f.Entered)
}

func (f CloseFacts) freshAnswer() (CheckReadAnswer, bool) {
	if !f.ReadIsCurrent() {
		return CheckReadAnswer{}, false
	}
	return DecodeCheckAnswer(f.Read.Answer)
}

func (f CloseFacts) ReadCounts() bool {
	_, counts := f.freshAnswer()
	return counts
}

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

func (f CloseFacts) CheckAtNewestMerge(check dispatch.CheckBlock, answer CheckReadAnswer) (CheckWait, bool) {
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
	var fallback dispatch.CheckBasis
	for _, basis := range check.ComparedWith {
		if basis.Kind != dispatch.CheckBasisBranch || basis.Branch == "" ||
			!f.postMergeRepositoryMatches(check, basis, merge) {
			continue
		}
		if !onBase || basis.Branch == merge.Base {
			return basis, true
		}
		if fallback.Branch == "" {
			fallback = basis
		}
	}
	return fallback, fallback.Branch != ""
}

func (f CloseFacts) AfterMergeBasis(check dispatch.CheckBlock, ancestry []MergeAncestry) (dispatch.CheckBasis, bool) {
	if check.When != dispatch.CheckAfterMerge {
		return dispatch.CheckBasis{}, false
	}
	basis, named := f.mergeBranchBasis(check, true)
	if !named || basis.MergeCommit == "" {
		return basis, false
	}
	merge, _ := f.CheckMerge(check)
	if basis.Branch == merge.Base && sameCommit(basis.MergeCommit, merge.SHA) {
		return basis, true
	}
	for _, proof := range ancestry {
		if strings.EqualFold(proof.Repo, merge.Repo) && proof.Base == merge.Base &&
			sameCommit(proof.RecordedMerge, merge.SHA) && sameCommit(proof.BasisMerge, basis.MergeCommit) {
			return basis, true
		}
	}
	return basis, false
}

func (f CloseFacts) LookTarget(answer CheckReadAnswer) string {
	var target string
	for _, check := range answer.Results.Checks {
		if check.When == dispatch.CheckAfterMerge {
			basis, counts := f.AfterMergeBasis(check, answer.MergeAncestry)
			if !counts {
				return f.Merge.SHA
			}
			if target == "" && f.postMergeRepositoryMatches(check, basis, f.Merge) {
				target = basis.MergeCommit
			}
		} else if _, fresh := f.CheckAtNewestMerge(check, answer); !fresh {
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
	if check.PassStands.Answer == dispatch.PassStandsUnknown && dispatch.ReadsAsReadFailed(check.PassStands.Reason) {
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
		if atMergeHead == nil || !sameCommit(merge.Head, f.Merge.Head) || !strings.EqualFold(f.Merge.Repo, merge.Repo) {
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
		if strings.TrimSpace(check.CIRepo) != "" && !strings.EqualFold(f.basisRepository(subject.Basis), merge.Repo) {
			return CheckWait{}, false
		}
	}
	atSubject := check
	atSubject.PassStands = dispatch.PassStands{Answer: subject.Answer, Reason: subject.Reason, Results: subject.Results, Commit: subject.Basis.Commit}
	return CloseCheckOf(atSubject), true
}

func (f CloseFacts) ReadAtMergeHead(check dispatch.CheckBlock) bool {
	if f.Merge.Head == "" || check.When != dispatch.CheckBeforeMerge || strings.TrimSpace(check.CIRepo) != "" ||
		len(check.Branches) > 0 {
		return false
	}
	_, atHead := f.subjectAtHead(check, f.Merge)
	return !atHead && f.mergeHeadIsBasis(check, f.Merge)
}

func (f CloseFacts) mergeHeadIsBasis(check dispatch.CheckBlock, merge Merge) bool {
	for _, basis := range check.ComparedWith {
		if basis.Kind == dispatch.CheckBasisPullRequest && sameCommit(basis.Commit, merge.Head) &&
			strings.EqualFold(f.basisRepository(basis), merge.Repo) {
			return true
		}
	}
	return false
}

func (f CloseFacts) subjectAtHead(check dispatch.CheckBlock, merge Merge) (dispatch.PassStandsSubject, bool) {
	for _, subject := range check.PassStands.Subjects {
		if sameCommit(subject.Basis.Commit, merge.Head) && strings.EqualFold(f.basisRepository(subject.Basis), merge.Repo) {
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
