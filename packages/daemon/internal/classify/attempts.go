// Package classify contains the pure event-decision rules the workflow applies to durable records.
package classify

import (
	"sort"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// AttemptSetOrder describes an incoming check-run set relative to the stored per-name fence.
type AttemptSetOrder string

const (
	AttemptSetNewer AttemptSetOrder = "newer"
	AttemptSetEqual AttemptSetOrder = "equal"
	AttemptSetOlder AttemptSetOrder = "older"
	AttemptSetMixed AttemptSetOrder = "mixed"
)

// CompareAttemptSets orders only names reported by the incoming observation. Stored-only names are
// deliberately ignored because an incomplete observation may omit a check that remains fenced.
func CompareAttemptSets(stored, incoming []record.AttemptRun) AttemptSetOrder {
	known := make(map[string]int64, len(stored))
	for _, run := range stored {
		known[run.Name] = run.ID
	}

	var higher, lower bool
	for _, run := range incoming {
		storedID, found := known[run.Name]
		if !found || run.ID > storedID {
			higher = true
		} else if run.ID < storedID {
			lower = true
		}
	}

	switch {
	case higher && lower:
		return AttemptSetMixed
	case higher:
		return AttemptSetNewer
	case lower:
		return AttemptSetOlder
	default:
		return AttemptSetEqual
	}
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
