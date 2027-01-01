package checkkit

import (
	"context"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func withholdUnseenResults(ctx context.Context, check *displaymodel.CheckBlock, compared comparison) {
	seen, withheld := shownResults(ctx, check.Results)
	if len(withheld) == 0 {
		return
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

// shownResults gives the results that the reader of ctx sees, each with no word of a withheld
// result that it replaces, and the ids of the withheld.
func shownResults(ctx context.Context, results []displaymodel.CheckResult) ([]displaymodel.CheckResult, map[string]bool) {
	seen := core.SeenResults(ctx, results)
	if len(seen) == len(results) {
		return seen, nil
	}
	withheld := map[string]bool{}
	for _, result := range results {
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
	return seen, withheld
}
