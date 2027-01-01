package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func answerCompatibilityCurrency(checks []displaymodel.CheckBlock, at string) {
	if at != checkkit.NoCommitNamed {
		return
	}
	for index := range checks {
		for result := range checks[index].Results {
			checks[index].Results[result].Currency = compatibilityCurrency(checks[index].Results[result])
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
		case checkkit.StandingCommit(result) == model.CommitAtBasis:
			return model.CurrencyCurrent
		}
	}
	return ""
}
