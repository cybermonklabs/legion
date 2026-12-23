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

// mergeAttemptSets is the fence after accepting incoming: for each check name the whole run of
// highest id over both sets, sorted by name. The run is kept whole - its id, the head GitHub
// reported it on and what it concluded - because those facts belong to one run, and a name that
// took the id of one run and the conclusion of another would report a conclusion no run of it
// ever had. Nothing is pruned, so a check a settlement leaves out keeps its run, and an older
// view of that check stays older. An equal id is the same run reported again and the later report
// is taken, which is how a run stored before it carried a head and a conclusion gains them.
// An ungrouped run can change its conclusion without changing its ID. Its own generation
// prevents a delayed mixed settlement from replacing a newer conclusion.
//
// The one fact a kept run takes from other runs is its Verdict, and only where GitHub concluded
// the run skipped (record.AttemptRun.RanNothing): the newest run of its name over both sets, below it, that was not
// skipped - a run of either set itself, or the verdict a skipped run of either set already carries
// (from an earlier merge, or from the settlement's concluded runs, stampedRuns). It is ordered by
// its id alone, apart from the fence's own order, so an older run that did not skip, reported
// after a newer one, changes no verdict, however the settlement that reports it compares to the
// fence (CompareAttemptSets). Every other kept run decides its name itself and keeps no verdict.
func mergeAttemptSets(stored, incoming []record.AttemptRun) []record.AttemptRun {
	merged := make(map[string]record.AttemptRun, len(stored)+len(incoming))
	verdicts := make(map[string]record.RunVerdict, len(stored)+len(incoming))
	for _, set := range [][]record.AttemptRun{stored, incoming} {
		for _, run := range set {
			if verdict := verdictOf(run); verdict.ID != 0 && verdict.ID >= verdicts[run.Name].ID {
				verdicts[run.Name] = verdict
			}
			known, found := merged[run.Name]
			if !found || run.ID > known.ID || (run.ID == known.ID && sameRunTakesIncoming(known, run)) {
				merged[run.Name] = run
			}
		}
	}
	fence := make([]record.AttemptRun, 0, len(merged))
	for _, run := range merged {
		run.Verdict = record.RunVerdict{}
		if verdict := verdicts[run.Name]; !run.InNoGroup && run.RanNothing() && verdict.ID < run.ID {
			run.Verdict = verdict
		}
		fence = append(fence, run)
	}
	sort.Slice(fence, func(i, j int) bool { return fence[i].Name < fence[j].Name })
	return fence
}

func sameRunTakesIncoming(known, incoming record.AttemptRun) bool {
	return !known.InNoGroup || !incoming.InNoGroup || incoming.ConclusionGeneration > known.ConclusionGeneration
}

// verdictOf is what run says of its name for the failing and cancelled lists: itself, where it was
// not skipped and carries a conclusion, and otherwise the verdict it carries (zero for none).
func verdictOf(run record.AttemptRun) record.RunVerdict {
	if run.InNoGroup {
		return record.RunVerdict{}
	}
	if run.RanNothing() || run.Conclusion == "" {
		return run.Verdict
	}
	return record.RunVerdict{ID: run.ID, Conclusion: run.Conclusion, GitHubConclusion: run.GitHubConclusion}
}
