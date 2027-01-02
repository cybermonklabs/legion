package checkkit

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// withholdUnseenResults leaves in check the results of the issues that sees holds of, with the evidence
// that they give. It leaves every result where sees is nil.
func withholdUnseenResults(sees func(issue string) bool, check *displaymodel.CheckBlock, compared comparison) {
	if sees == nil {
		return
	}
	seen := slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool { return !sees(result.IssueKey) })
	if len(seen) == len(check.Results) {
		return
	}
	withheld := map[string]bool{}
	for _, result := range check.Results {
		withheld[result.ID] = true
	}
	for _, result := range seen {
		delete(withheld, result.ID)
	}
	for index := range seen {
		if later := seen[index].Supersession; later != nil && withheld[later.Supersedes] {
			seen[index].Supersession = nil
		}
	}
	check.Results = seen
	whole, among := &check.PassStands, passStandsOf(*check, compared)
	top := core.EvidenceAmong(core.WholeSubject(*whole), core.WholeSubject(among), withheld)
	if whole.Answer == among.Answer && whole.Reason == among.Reason {
		whole.Commit = among.Commit
	} else if len(top.Results) == 0 {
		whole.Commit = ""
	}
	whole.Roles, whole.NoRole, whole.Results = top.Roles, top.NoRole, top.Results
	whole.Subjects = slices.Clone(whole.Subjects)
	for index := range whole.Subjects {
		whole.Subjects[index] = core.EvidenceAmong(whole.Subjects[index], among.Subjects[index], withheld)
	}
}
