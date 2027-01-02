package checkkit

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// WithheldResultsOf are the ids of the results of a document's checks that core.SeenResults leaves out.
func WithheldResultsOf(ctx context.Context, q store.Queryer, artifactID string) (map[string]bool, error) {
	if !core.ViewerHidesRows(ctx) {
		return nil, nil
	}
	results, err := loadCheckResultRows(ctx, q, artifactID, core.CheckResultSelectWithoutObserved)
	if err != nil {
		return nil, err
	}
	withheld := map[string]bool{}
	for _, ofCheck := range results {
		maps.Copy(withheld, core.WithheldResults(ctx, ofCheck))
	}
	return withheld, nil
}
