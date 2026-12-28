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
	InFlight              []UnmergedHead
}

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
	if f.Renames.Same(scope, f.checkMergeRepository(check, f.Merge)) {
		newest = f.Merge
	}
	for _, merge := range f.Merges {
		if !f.Renames.Same(scope, f.checkMergeRepository(check, merge)) ||
			merge.Number == newest.Number && f.Renames.Same(merge.Repo, newest.Repo) {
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

func (f CloseFacts) checkMergeRepository(check dispatch.CheckBlock, merge Merge) string {
	if check.When == dispatch.CheckBeforeMerge {
		if basis, _ := f.mergeHeadBasis(check, merge); basis.PullRequest != nil {
			return f.headRepository(basis)
		}
		if subject, ok := f.subjectAtHead(check, merge); ok {
			return f.headRepository(subject.Basis)
		}
	}
	return merge.Repo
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
	Results       dispatch.IssueResults  `json:"results"`
	AtMergeHead   *dispatch.IssueResults `json:"at_merge_head,omitempty"`
	Children      []dispatch.IssueChild  `json:"children,omitempty"`
	Approval      *CheckApproval         `json:"approval,omitempty"`
	MergeAncestry []MergeAncestry        `json:"merge_ancestry,omitempty"`
	Unmerged      []UnmergedHead         `json:"unmerged,omitempty"`
	InFlight      []UnmergedHead         `json:"in_flight,omitempty"`
	// HeldLiveHeads are the heads of live unmerged-head reasons, carried by a change or not, that a
	// merge of the issue holds. The stored name is the one a release before this change reads,
	// which proves only the carried ones among them.
	HeldLiveHeads []string `json:"held_carried_heads,omitempty"`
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
	var fallback dispatch.CheckBasis
	for _, basis := range check.ComparedWith {
		if basis.Kind != dispatch.CheckBasisBranch || basis.Branch == "" ||
			!f.Renames.Same(f.basisRepository(basis), merge.Repo) {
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
		if f.Renames.Same(proof.Repo, merge.Repo) && proof.Base == merge.Base &&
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
	if check.PassStands.Answer == dispatch.PassStandsUnknown && dispatch.ReadsAsReadFailed(check.PassStands.Reason) {
		return CloseCheckOf(check), true
	}
	subject, atHead := f.subjectAtHead(check, merge)
	primary, listed := f.mergeHeadBasis(check, merge)
	placement := primary.Applicability
	if atHead && (placement == dispatch.CheckBasisExcluded ||
		primary.PullRequest != nil && !f.Renames.Same(f.headRepository(primary), f.headRepository(subject.Basis))) {
		return CheckWait{}, false
	}
	scope := strings.TrimSpace(check.CIRepo)
	if !atHead && len(check.Branches) == 0 && scope == "" && listed && placement != dispatch.CheckBasisApplicable && placement != dispatch.CheckBasisExcluded {
		return CheckWait{}, false
	}
	useApplicableSubjects := len(check.Branches) > 0 || !atHead && placement != dispatch.CheckBasisApplicable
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
				if basis.Kind == dispatch.CheckBasisNamed && sameCommit(basis.Commit, merge.Head) &&
					basis.Repo != "" && f.Renames.Same(basis.Repo, f.headRepository(primary)) {
					return CloseCheckOf(read), true
				}
			}
		}
		return CheckWait{}, false
	}
	if !atHead {
		if len(subjects) == 0 {
			if check.PassStands.Answer == dispatch.PassStandsYes {
				return CheckWait{}, false
			}
			return CloseCheckOf(check), true
		}
		if len(subjects) != 1 {
			return CheckWait{}, false
		}
		if len(check.Branches) == 0 && !listed && subjects[0].Basis.Applicability == dispatch.CheckBasisApplicable {
			// A current reader includes excluded heads in the inventory of an unnamed check.
			// An absent head is not evidence that the check excluded the recorded merge.
			return CheckWait{}, false
		}
		subject = subjects[0]
		basis := subject.Basis
		sameRepo := f.Renames.Same(f.checkBasisRepository(check, basis), merge.Repo)
		explicit := basis.Applicability == dispatch.CheckBasisApplicable
		if basis.Kind != dispatch.CheckBasisPullRequest || basis.PullRequest == nil || *basis.PullRequest <= 0 ||
			basis.Applicability == dispatch.CheckBasisExcluded || basis.Commit == "" ||
			!explicit && sameCommit(basis.Commit, merge.Head) || !sameRepo && (scope != "" || !explicit) ||
			sameRepo && *basis.PullRequest == merge.Number {
			return CheckWait{}, false
		}
	}
	atSubject := check
	atSubject.PassStands = dispatch.PassStands{Answer: subject.Answer, Reason: subject.Reason, Results: subject.Results, Commit: subject.Basis.Commit}
	return CloseCheckOf(atSubject), true
}

func (f CloseFacts) ReadAtMergeHead(check dispatch.CheckBlock) string {
	if f.Merge.Head == "" || check.When != dispatch.CheckBeforeMerge ||
		len(check.Branches) > 0 || len(check.PassStands.Subjects) == 0 {
		return ""
	}
	_, atHead := f.subjectAtHead(check, f.Merge)
	basis, _ := f.mergeHeadBasis(check, f.Merge)
	if atHead || basis.Applicability != dispatch.CheckBasisApplicable {
		return ""
	}
	repo := f.headRepository(basis)
	if scope := strings.TrimSpace(check.CIRepo); scope != "" && !f.Renames.Same(ghconfig.RepositoryName(scope), repo) {
		return ""
	}
	return repo
}

func (f CloseFacts) mergeHeadBasis(check dispatch.CheckBlock, merge Merge) (dispatch.CheckBasis, bool) {
	var exact dispatch.CheckBasis
	listed := false
	for _, basis := range check.ComparedWith {
		if !basis.Merged || basis.Kind != dispatch.CheckBasisPullRequest ||
			!sameCommit(basis.Commit, merge.Head) || !f.Renames.Same(f.checkBasisRepository(check, basis), merge.Repo) {
			continue
		}
		if basis.PullRequest == nil {
			listed = true
			continue
		}
		if *basis.PullRequest != merge.Number {
			continue
		}
		if exact.PullRequest != nil {
			return dispatch.CheckBasis{}, true
		}
		if basis.Repo == "" {
			basis.Repo = f.checkBasisRepository(check, basis)
		}
		exact, listed = basis, true
	}
	return exact, listed
}

func (f CloseFacts) headRepository(basis dispatch.CheckBasis) string {
	if basis.HeadRepo != "" {
		return basis.HeadRepo
	}
	return f.basisRepository(basis)
}

func (f CloseFacts) subjectAtHead(check dispatch.CheckBlock, merge Merge) (dispatch.PassStandsSubject, bool) {
	var exact dispatch.PassStandsSubject
	found := false
	for _, subject := range check.PassStands.Subjects {
		basis := subject.Basis
		if basis.Kind != dispatch.CheckBasisPullRequest || !basis.Merged ||
			basis.Applicability == dispatch.CheckBasisExcluded || basis.PullRequest == nil || *basis.PullRequest != merge.Number ||
			!sameCommit(basis.Commit, merge.Head) || !f.Renames.Same(f.checkBasisRepository(check, basis), merge.Repo) {
			continue
		}
		if found {
			return dispatch.PassStandsSubject{}, false
		}
		exact, found = subject, true
	}
	if found && exact.Basis.Repo == "" {
		exact.Basis.Repo = f.checkBasisRepository(check, exact.Basis)
	}
	return exact, found
}

func (f CloseFacts) checkBasisRepository(check dispatch.CheckBlock, basis dispatch.CheckBasis) string {
	if basis.Repo != "" {
		return basis.Repo
	}
	if check.Repo != "" {
		return check.Repo
	}
	return f.Repo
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
