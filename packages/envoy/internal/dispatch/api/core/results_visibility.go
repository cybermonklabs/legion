package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SeenResults are the results that the request's viewer sees, in their order (WithheldResults). results holds every result
// of one check. The row policy of check_results compares no words, so the lists read the texts of the results that they
// name under store.OwnerJudgesChecks.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	withheld := WithheldResults(ctx, results)
	if len(withheld) == 0 {
		return results
	}
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool { return withheld[result.ID] })
}

// WithholdUnseenSupersession drops what result says of an earlier result that the request's viewer does not see.
func WithholdUnseenSupersession(ctx context.Context, q Queryer, result *displaymodel.CheckResult) error {
	if result.Supersession == nil {
		return nil
	}
	seen, err := SeesResult(ctx, q, result.Supersession.Supersedes)
	if err == nil && !seen {
		result.Supersession = nil
	}
	return err
}

// ProjectKeptResult is a kept answer that is a check result, less what it says of an earlier result that the request's
// viewer does not see.
func ProjectKeptResult(ctx context.Context, q Queryer, body []byte) ([]byte, error) {
	var result displaymodel.CheckResult
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode a kept result: %w", err)
	}
	if result.Supersession == nil {
		return body, nil
	}
	if err := WithholdUnseenSupersession(ctx, q, &result); err != nil || result.Supersession != nil {
		return body, err
	}
	return contracts.WithoutMembers(body, "supersession")
}

func WholeSubject(stands displaymodel.CheckPassStands) model.PassStandsSubject {
	return model.PassStandsSubject{Answer: stands.Answer, Reason: stands.Reason, Roles: stands.Roles, NoRole: stands.NoRole, Results: stands.Results}
}

func EvidenceAmong(every, seen model.PassStandsSubject, withheld map[string]bool) model.PassStandsSubject {
	if every.Answer == seen.Answer && every.Reason == seen.Reason {
		every.Roles, every.NoRole, every.Results = seen.Roles, seen.NoRole, seen.Results
		return every
	}
	every.Roles, every.NoRole = nil, false
	every.Results = slices.DeleteFunc(slices.Clone(every.Results), func(id string) bool { return withheld[id] })
	return every
}
