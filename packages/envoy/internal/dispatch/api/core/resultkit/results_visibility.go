package resultkit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SeenResults are the results that the request's viewer sees, in their order. results holds every result of one check: a
// carried pass repeats the run, the surface and the negative control of an earlier pass, so a viewer who does not see
// them there does not see the carried pass either. One earlier pass that the viewer sees and that holds the same words is
// enough here. The row policy of check_results compares no words and hides a carried pass as soon as one earlier pass is
// hidden, so the lists read the texts of the results that they name under store.OwnerJudgesChecks.
func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	withheld := WithheldResults(ctx, results)
	if len(withheld) == 0 {
		return results
	}
	return slices.DeleteFunc(slices.Clone(results), func(result displaymodel.CheckResult) bool { return withheld[result.ID] })
}

// WithheldResults are the ids of the results that SeenResults leaves out.
func WithheldResults(ctx context.Context, results []displaymodel.CheckResult) map[string]bool {
	if !sightkit.ViewerHidesRows(ctx) {
		return nil
	}
	sight := resultSight{results: results, sees: sightkit.IssueKeySeen(ctx), seen: make(map[string]bool, len(results))}
	withheld := map[string]bool{}
	for index := range results {
		if !sight.of(&results[index]) {
			withheld[results[index].ID] = true
		}
	}
	return withheld
}

type resultSight struct {
	results []displaymodel.CheckResult
	sees    func(issue string) bool
	seen    map[string]bool
}

func (sight resultSight) of(result *displaymodel.CheckResult) bool {
	seen, known := sight.seen[result.ID]
	if !known {
		sight.seen[result.ID] = false
		seen = sight.sees(result.IssueKey) && sight.ofCopiedWords(result)
		sight.seen[result.ID] = seen
	}
	return seen
}

func (sight resultSight) ofCopiedWords(result *displaymodel.CheckResult) bool {
	if result.CarriedFrom == nil {
		return true
	}
	hidden := false
	for index := range sight.results {
		source := &sight.results[index]
		if source.Verdict != "pass" || source.CommitSHA != *result.CarriedFrom || !recordedBefore(source, result) {
			continue
		}
		if !sight.of(source) {
			hidden = true
		} else if source.Run == result.Run && source.Surface == result.Surface && source.NegativeControl == result.NegativeControl {
			return true
		}
	}
	return !hidden
}

func recordedBefore(earlier, later *displaymodel.CheckResult) bool {
	if earlier.EventSeq != nil && later.EventSeq != nil {
		return *earlier.EventSeq < *later.EventSeq
	}
	return cmp.Or(earlier.CreatedAt.Compare(later.CreatedAt), strings.Compare(earlier.ID, later.ID)) < 0
}

// WithholdUnseenSupersession drops what result says of an earlier result whose issue the request's viewer
// does not see.
func WithholdUnseenSupersession(ctx context.Context, q wirekit.Queryer, result *displaymodel.CheckResult) error {
	if result.Supersession == nil {
		return nil
	}
	seen, err := SeesResult(ctx, q, result.Supersession.Supersedes)
	if err == nil && !seen {
		result.Supersession = nil
	}
	return err
}

// SeesResult is whether the request's viewer sees the issue that the result with this id is recorded on. A viewer does not
// see a result that the row policies hide, nor one that is gone.
func SeesResult(ctx context.Context, q wirekit.Queryer, id string) (bool, error) {
	if !sightkit.ViewerHidesRows(ctx) {
		return true, nil
	}
	defer sightkit.AuthTimeOf(ctx).Span()()
	var issue string
	err := q.QueryRow(ctx, `select issue_key from check_results where id = $1`, id).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sightkit.IssueKeySeen(ctx)(issue), nil
}

// ProjectKeptResult is a kept answer that is a check result, less what it says of an earlier result whose issue the
// request's viewer does not see.
func ProjectKeptResult(ctx context.Context, q wirekit.Queryer, body []byte) ([]byte, error) {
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
