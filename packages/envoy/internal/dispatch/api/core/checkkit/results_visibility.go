package checkkit

import (
	"context"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func withholdUnseenResults(ctx context.Context, check *displaymodel.CheckBlock, compared comparison) {
	withheld := core.WithheldResults(ctx, check.Results)
	if len(withheld) == 0 {
		return
	}
	seen := slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool { return withheld[result.ID] })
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
