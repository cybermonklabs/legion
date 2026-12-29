package api

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func standingCommit(result displaymodel.CheckResult) string {
	if result.Retracted != nil || result.NotCounted != "" || result.CheckWordsMoved == nil || *result.CheckWordsMoved || result.CommitStands == nil {
		return ""
	}
	return result.CommitStands.Answer
}

type passRoles struct {
	roles  []string
	noRole bool
}

func (p *passRoles) add(role string) bool {
	if role == "" {
		first := !p.noRole
		p.noRole = true
		return first
	}
	if slices.Contains(p.roles, role) {
		return false
	}
	p.roles = append(p.roles, role)
	return true
}

func (p passRoles) any() bool {
	return len(p.roles) > 0 || p.noRole
}

func passStandsOf(check displaymodel.CheckBlock, compared comparison) displaymodel.CheckPassStands {
	if compared.live {
		return liveResultStands(check, compared)
	}
	if check.When == checkWhenAfterMerge || check.When == checkWhenDefaultBranch {
		return newestResultStands(check, compared)
	}
	switch compared.reason {
	case model.ReasonNoPullRequestOnBranches:
		return displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: compared.reason}
	case model.ReasonRepositoryUnreadable:
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown}
	}
	if named, ok := compared.namedCommit(); ok && check.When == docs.CheckWhenBeforeMerge {
		return namedCommitStands(check, compared, named, passAndFailCommits(check))
	}
	if (len(compared.subjects) == 0 && (compared.unread != "" || check.CI != nil && check.CI.State == model.CIStateUnread)) || compared.unordered {
		reason := model.PassStandsReasonReadFailed
		if compared.unread == "" && !compared.unordered {
			reason = unreadReason(check.CI)
		}
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: reason}
	}
	conflicted := passAndFailCommits(check)
	if check.When == docs.CheckWhenBeforeMerge && len(compared.subjects) > 0 {
		return eachSubjectStands(check, compared, conflicted)
	}
	var roles passRoles
	unknown, conflict := false, false
	for _, result := range check.Results {
		if result.Verdict != "pass" || result.CIAbsent {
			continue
		}
		switch standingCommit(result) {
		case model.CommitAtBasis:
			if conflicted[result.CommitSHA] {
				conflict = true
				continue
			}
			roles.add(result.Role)
		case model.CommitUnknown:
			unknown = true
		}
	}
	switch {
	case roles.any():
		return displaymodel.CheckPassStands{Answer: model.PassStandsYes, Roles: roles.roles, NoRole: roles.noRole}
	case conflict:
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonPassAndFail}
	case unknown:
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown}
	}
	return displaymodel.CheckPassStands{Answer: model.PassStandsNo}
}

func namedCommitStands(check displaymodel.CheckBlock, compared comparison, basis model.CheckBasis, conflicted map[string]bool) displaymodel.CheckPassStands {
	reason := ""
	for head, ci := range compared.ci {
		if head.commit == basis.Commit && ci != nil && ci.State == model.CIStateUnread {
			if reason = unreadReason(ci); reason == model.PassStandsReasonReadFailed {
				break
			}
		}
	}
	if reason != "" {
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: reason}
	}
	var subjects []headSubject
	for head, ci := range compared.ci {
		if head.commit == basis.Commit && ci == nil && (basis.Repo == "" || strings.EqualFold(head.repo, basis.Repo)) {
			for candidate := range compared.ci {
				if candidate.commit == basis.Commit && (basis.Repo == "" || strings.EqualFold(candidate.repo, basis.Repo)) {
					subjects = append(subjects, headSubject{basis: basis, repo: candidate.repo})
				}
			}
			break
		}
	}
	if len(subjects) != 0 {
		slices.SortFunc(subjects, func(a, b headSubject) int { return strings.Compare(a.repo, b.repo) })
		compared.subjects = subjects
		stands := eachSubjectStands(check, compared, conflicted)
		for _, subject := range stands.Subjects {
			if subject.Answer == stands.Answer {
				if stands.Reason == "" {
					stands.Reason = subject.Reason
				}
				for _, id := range subject.Results {
					if !slices.Contains(stands.Results, id) {
						stands.Results = append(stands.Results, id)
					}
				}
			}
		}
		if len(stands.Results) > 0 {
			stands.Commit = basis.Commit
		}
		stands.Subjects = nil
		return stands
	}
	subject := subjectState(check, basis, basis.Repo, false, conflicted, check.CI)
	stands := displaymodel.CheckPassStands{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles, NoRole: subject.NoRole, Results: subject.Results}
	if len(stands.Results) > 0 {
		stands.Commit = basis.Commit
	}
	return stands
}

const passStandsReasonRecordUndecided = "record_undecided"

func unreadReason(ci *model.CheckCI) string {
	if ci != nil && ci.Case == ciCaseRecordUndecided {
		return passStandsReasonRecordUndecided
	}
	return model.PassStandsReasonReadFailed
}

func ciUnread(check displaymodel.CheckBlock, compared comparison) bool {
	if check.CI != nil && check.CI.State == model.CIStateUnread {
		return true
	}
	named, atCommit := compared.namedCommit()
	for head, ci := range compared.ci {
		if ci != nil && ci.State == model.CIStateUnread && (!atCommit || head.commit == named.Commit) {
			return true
		}
	}
	return false
}

func eachSubjectStands(check displaymodel.CheckBlock, compared comparison, conflicted map[string]bool) displaymodel.CheckPassStands {
	stands := displaymodel.CheckPassStands{Answer: model.PassStandsYes, Subjects: make([]model.PassStandsSubject, 0, len(compared.subjects))}
	for _, head := range compared.subjects {
		ci, read := compared.ci[ciHeadKeyOf(head.repo, head.basis.Commit)]
		subject := subjectState(check, head.basis, head.repo, read && ci == nil, conflicted, ci)
		stands.Subjects = append(stands.Subjects, subject)
		switch {
		case subject.Answer == model.PassStandsNo:
			stands.Answer = model.PassStandsNo
		case subject.Answer == model.PassStandsUnknown && stands.Answer == model.PassStandsYes:
			stands.Answer = model.PassStandsUnknown
		}
	}
	if stands.Answer == model.PassStandsUnknown && slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
		return subject.Reason == model.PassStandsReasonPassAndFail
	}) {
		stands.Reason = model.PassStandsReasonPassAndFail
	}
	placedNowhere := slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return !result.CIAbsent && result.Verdict == "pass" && standingCommit(result) == model.CommitUnknown
	})
	switch {
	case compared.unread != "" && stands.Reason != model.PassStandsReasonPassAndFail:
		stands.Answer, stands.Reason = model.PassStandsUnknown, model.PassStandsReasonReadFailed
	case stands.Answer == model.PassStandsNo && placedNowhere:
		stands.Answer, stands.Reason = model.PassStandsUnknown, ""
	}
	if stands.Answer != model.PassStandsYes {
		return stands
	}
	for _, role := range stands.Subjects[0].Roles {
		if !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
			return !slices.Contains(subject.Roles, role)
		}) {
			stands.Roles = append(stands.Roles, role)
		}
	}
	stands.NoRole = !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
		return !subject.NoRole
	})
	return stands
}

func subjectState(check displaymodel.CheckBlock, basis model.CheckBasis, repo string, allowFallback bool, conflicted map[string]bool, ci *model.CheckCI) model.PassStandsSubject {
	state := model.PassStandsSubject{Basis: basis, Answer: model.PassStandsNo, Reason: model.PassSubjectReasonNoResult, CI: ci}
	if ci != nil && ci.Result == "" {
		switch ci.State {
		case model.CIStateFail:
			state.Reason = model.PassSubjectReasonFail
			return state
		case model.CIStatePass:
			state.Answer, state.Reason = model.PassStandsYes, ""
			state.Roles = []string{"ci"}
			return state
		}
	}
	atCommit := func(result *displaymodel.CheckResult) bool {
		return result.CommitSHA == basis.Commit && (!result.CIAbsent || allowFallback && fallbackAt(result, repo, basis.Commit))
	}
	if conflicted[basis.Commit] || (allowFallback && hasCIAbsenceAt(&check, repo, basis.Commit)) {
		var pass, fail *displaymodel.CheckResult
		for index := range check.Results {
			result := &check.Results[index]
			if !atCommit(result) || standingCommit(*result) == "" {
				continue
			}
			newest := &fail
			if result.Verdict == "pass" {
				newest = &pass
			}
			if *newest == nil || newerResultFirst(*result, **newest) < 0 {
				*newest = result
			}
		}
		if pass != nil && fail != nil {
			state.Answer, state.Reason = model.PassStandsUnknown, model.PassStandsReasonPassAndFail
			state.Results = []string{pass.ID, fail.ID}
			return state
		}
	}
	if ci != nil && ci.State == model.CIStateUnread {
		state.Answer, state.Reason = model.PassStandsUnknown, unreadReason(ci)
		return state
	}
	newestFail := ""
	var roles passRoles
	for i := range check.Results {
		result := &check.Results[i]
		if !atCommit(result) || standingCommit(*result) != model.CommitAtBasis || derivedAtAnotherHead(*result, ci) {
			continue
		}
		switch {
		case result.Verdict != "pass":
			if newestFail == "" {
				newestFail = result.ID
			}
		case roles.add(result.Role):
			state.Results = append(state.Results, result.ID)
		}
	}
	state.Roles, state.NoRole = roles.roles, roles.noRole
	switch {
	case roles.any():
		state.Answer, state.Reason = model.PassStandsYes, ""
	case newestFail != "":
		state.Reason, state.Results = model.PassSubjectReasonFail, []string{newestFail}
	}
	return state
}

func derivedAtAnotherHead(result displaymodel.CheckResult, ci *model.CheckCI) bool {
	return ci != nil && ci.Result != "" && result.ID != ci.Result &&
		strings.HasPrefix(result.ID, ciResultIDPrefix) && result.Verdict == ci.State
}

func passAndFailCommits(check displaymodel.CheckBlock) map[string]bool {
	conflicted := map[string]bool{}
	if check.When != docs.CheckWhenBeforeMerge {
		return conflicted
	}
	verdicts := map[string][2]bool{}
	for _, result := range check.Results {
		if result.CIAbsent || standingCommit(result) == "" {
			continue
		}
		seen := verdicts[result.CommitSHA]
		if result.Verdict == "pass" {
			seen[0] = true
		} else {
			seen[1] = true
		}
		verdicts[result.CommitSHA] = seen
	}
	for commit, seen := range verdicts {
		if seen[0] && seen[1] {
			conflicted[commit] = true
		}
	}
	return conflicted
}

func newestResultStands(check displaymodel.CheckBlock, compared comparison) displaymodel.CheckPassStands {
	if compared.mergeUnread != "" {
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}
	}
	switch compared.reason {
	case model.ReasonRepositoryUnreadable, model.ReasonReadFailed:
		return displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: "read_failed"}
	case model.ReasonNotMerged, model.ReasonNoPullRequestOrBranch:
		return displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: "no_result"}
	}
	results := standingBranchResults(check.Results)
	if len(results) == 0 {
		return displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}
	}
	first := results[0]
	stands := displaymodel.CheckPassStands{Results: []string{first.ID}, Commit: first.CommitSHA}
	if standingCommit(first) == model.CommitUnknown {
		stands.Answer, stands.Reason = model.PassStandsUnknown, model.PassStandsReasonNotPlaced
		return branchStandsWithTies(stands, results)
	}
	var pass, fail, unplacedPass, unplacedFail string
	var roles passRoles
	for _, result := range results {
		if result.CommitSHA != first.CommitSHA {
			continue
		}
		if compared.unplacedResult(result) {
			if result.Verdict == "pass" {
				unplacedPass = cmp.Or(unplacedPass, result.ID)
			} else {
				unplacedFail = cmp.Or(unplacedFail, result.ID)
			}
			continue
		}
		if standingCommit(result) != model.CommitAtBasis {
			continue
		}
		if result.Verdict == "pass" {
			if pass == "" {
				pass = result.ID
			}
			roles.add(result.Role)
		} else if fail == "" {
			fail = result.ID
		}
	}
	switch {
	case pass != "" && fail != "":
		stands.Answer, stands.Reason = model.PassStandsUnknown, model.PassStandsReasonPassAndFail
		stands.Results = []string{pass, fail}
		return stands
	case fail == "" && unplacedFail != "":
		stands.Answer, stands.Reason = model.PassStandsUnknown, model.PassStandsReasonNotPlaced
		stands.Results = []string{unplacedFail}
		return stands
	case pass == "" && unplacedPass != "":
		stands.Answer, stands.Reason = model.PassStandsUnknown, model.PassStandsReasonNotPlaced
		stands.Results = []string{unplacedPass}
		return stands
	case fail != "":
		stands.Answer, stands.Reason = model.PassStandsNo, model.PassStandsReasonFail
	default:
		stands.Answer, stands.Roles, stands.NoRole = model.PassStandsYes, roles.roles, roles.noRole
	}
	return branchStandsWithTies(stands, results)
}

func standingBranchResults(results []displaymodel.CheckResult) []displaymodel.CheckResult {
	type resultAtBranch struct{ id, branch string }
	superseded := map[resultAtBranch]bool{}
	for _, later := range results {
		link := later.Supersession
		if link == nil || standingCommit(later) != model.CommitAtBasis || later.CommitStands.Basis == nil ||
			!independentSupersessionActor(link.Actor, later) {
			continue
		}
		branch := later.CommitStands.Basis.Branch
		attested := verifiedLegacyBranchAttestation(*link)
		if branch != "" && branch == link.LaterContext.Branch && branch == link.EarlierContext.Branch &&
			matchesSupersessionBranch(later, branch, attested) {
			key := resultAtBranch{link.Supersedes, branch}
			superseded[key] = superseded[key] || attested
		}
	}
	var standing []displaymodel.CheckResult
	for _, result := range results {
		switch standingCommit(result) {
		case model.CommitAtBasis:
			if basis := result.CommitStands.Basis; basis != nil {
				attested, linked := superseded[resultAtBranch{result.ID, basis.Branch}]
				if linked && matchesSupersessionBranch(result, basis.Branch, attested) {
					continue
				}
			}
		case model.CommitUnknown:
		default:
			continue
		}
		standing = append(standing, result)
	}
	return standing
}

func branchStandsWithTies(stands displaymodel.CheckPassStands, results []displaymodel.CheckResult) displaymodel.CheckPassStands {
	latest := results[0]
	for _, tied := range results[1:] {
		if !tied.OrderTime().Equal(latest.OrderTime()) {
			break
		}
		stands.Results = append(stands.Results, tied.ID)
		if tied.CommitSHA != latest.CommitSHA {
			stands.Commit = ""
		}
	}
	if len(stands.Results) > 1 {
		stands.Answer, stands.Reason = model.PassStandsUnknown, model.PassStandsReasonSameRecordedTime
		stands.Roles, stands.NoRole = nil, false
	}
	return stands
}

func liveResultStands(check displaymodel.CheckBlock, compared comparison) displaymodel.CheckPassStands {
	answer := displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Deploy: compared.deploy}
	if compared.mergeUnread != "" {
		answer.Reason = model.PassStandsReasonReadFailed
		return answer
	}
	switch compared.reason {
	case model.ReasonRepositoryUnreadable, model.ReasonReadFailed:
		answer.Reason = "read_failed"
		return answer
	case model.ReasonNotMerged, model.ReasonNoPullRequestOrBranch:
		answer.Answer, answer.Reason = model.PassStandsNo, "no_result"
		return answer
	}
	if compared.deployReason != "" {
		answer.Reason = compared.deployReason
		return answer
	}
	if compared.deployHolds.Answer == model.CommitUnknown {
		answer.Reason = "read_failed"
		return answer
	}
	if compared.deployHolds.Answer != model.CommitAtBasis {
		answer.Reason = "deploy_not_merged"
		return answer
	}
	var unplacedPass, unplacedFail string
	for _, result := range check.Results {
		if compared.unplacedResult(result) {
			if result.Verdict == "fail" {
				unplacedFail = cmp.Or(unplacedFail, result.ID)
			} else {
				unplacedPass = cmp.Or(unplacedPass, result.ID)
			}
			continue
		}
		if standingCommit(result) != model.CommitAtBasis {
			continue
		}
		unplaced := unplacedFail
		if result.Verdict == "fail" {
			unplaced = unplacedPass
		}
		if unplaced != "" {
			answer.Reason, answer.Results, answer.Commit = "not_placed", []string{unplaced}, result.CommitSHA
			return answer
		}
		answer.Results, answer.Commit = []string{result.ID}, result.CommitSHA
		if result.Verdict == "fail" {
			answer.Answer, answer.Reason = model.PassStandsNo, "fail"
			return answer
		}
		answer.Answer = model.PassStandsYes
		var roles passRoles
		for _, pass := range check.Results {
			if pass.Verdict == "pass" && standingCommit(pass) == model.CommitAtBasis {
				roles.add(pass.Role)
			}
		}
		answer.Roles, answer.NoRole = roles.roles, roles.noRole
		return answer
	}
	answer.Reason = "no_result_from_deploy"
	return answer
}

func (c comparison) unplacedResult(result displaymodel.CheckResult) bool {
	return c.unplaced[result.ID] && standingCommit(result) == model.CommitUnknown
}
