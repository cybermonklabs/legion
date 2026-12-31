package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func answerCompatibilityCurrency(checks []displaymodel.CheckBlock, at string) {
	if at != core.NoCommitNamed {
		return
	}
	for index := range checks {
		for result := range checks[index].Results {
			checks[index].Results[result].Currency = compatibilityCurrency(checks[index].Results[result])
		}
	}
}

func leaveOutCompatibilityCurrency(ctx context.Context, checks []displaymodel.CheckBlock) {
	checkAt := asof.ElementsOf("/checks")
	for index := range checks {
		resultAt := asof.ElementsOf(checkAt(index) + "/results")
		for result := range checks[index].Results {
			asof.LeaveOut(ctx, resultAt(result)+"/currency")
		}
	}
}

func compatibilityCurrency(result displaymodel.CheckResult) string {
	if result.CommitStands == nil || result.CheckWordsMoved == nil {
		return ""
	}
	switch result.CommitStands.Answer {
	case model.CommitOtherCommit:
		return model.CurrencyOlder
	case model.CommitAtBasis:
		switch {
		case *result.CheckWordsMoved:
			return model.CurrencyOlder
		case core.StandingCommit(result) == model.CommitAtBasis:
			return model.CurrencyCurrent
		}
	}
	return ""
}
