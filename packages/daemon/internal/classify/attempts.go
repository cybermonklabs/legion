package classify

import (
	"sort"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
)

type AttemptSetOrder = cievidence.AttemptSetOrder

const (
	AttemptSetNewer = cievidence.AttemptSetNewer
	AttemptSetEqual = cievidence.AttemptSetEqual
	AttemptSetOlder = cievidence.AttemptSetOlder
	AttemptSetMixed = cievidence.AttemptSetMixed
)

func CompareAttemptSets(stored, incoming []record.AttemptRun) AttemptSetOrder {
	known := make(map[string]int64, len(stored))
	for _, run := range stored {
		known[run.Name] = run.ID
	}

	return cievidence.CompareAttemptIDs(known, incoming, func(run record.AttemptRun) (string, int64) {
		return run.Name, run.ID
	})
}

func mergeAttemptSets(stored, incoming []record.AttemptRun) []record.AttemptRun {
	merged := make(map[string]record.AttemptRun, len(stored)+len(incoming))
	verdicts := make(map[string]record.RunVerdict, len(stored)+len(incoming))
	for _, set := range [][]record.AttemptRun{stored, incoming} {
		for _, run := range set {
			if verdict := verdictOf(run); verdict.ID != 0 && verdict.ID >= verdicts[run.Name].ID {
				verdicts[run.Name] = verdict
			}
			if known, found := merged[run.Name]; !found || run.ID >= known.ID {
				merged[run.Name] = run
			}
		}
	}
	fence := make([]record.AttemptRun, 0, len(merged))
	for _, run := range merged {
		run.Verdict = record.RunVerdict{}
		if verdict := verdicts[run.Name]; run.RanNothing() && verdict.ID < run.ID {
			run.Verdict = verdict
		}
		fence = append(fence, run)
	}
	sort.Slice(fence, func(i, j int) bool { return fence[i].Name < fence[j].Name })
	return fence
}

func verdictOf(run record.AttemptRun) record.RunVerdict {
	if run.RanNothing() || run.Conclusion == "" {
		return run.Verdict
	}
	return record.RunVerdict{ID: run.ID, Conclusion: run.Conclusion, GitHubConclusion: run.GitHubConclusion}
}
