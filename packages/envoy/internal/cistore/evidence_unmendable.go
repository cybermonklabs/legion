package cistore

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// unmendableRun is a run a read answer marked as one no read can make whole, and the field it
// lacks, for the answer's one log line of it (recordAnswer).
type unmendableRun struct {
	run   cievidence.CheckRun
	field string
}

// heldSeqs is the sequence of each run the record holds for a read of its fields (Held), as it
// stood before an answer took its runs: the version the answer's boundary must cover to mark it.
func (value *evidenceValue) heldSeqs() map[int64]uint64 {
	held := map[int64]uint64{}
	for _, run := range value.Record.CheckRuns {
		if run.Held {
			held[run.ID] = run.Seq
		}
	}
	return held
}

// markUnmendable marks, once a read answer has taken its runs (recordAnswer), each run the record
// still holds for a read of its fields that no later read can give them (Unmendable): one the answer
// returned still lacking a field GitHub never gives for it (lacksField), and a verdict-named one
// (tester, architect, legion-verdict) the answer left out, as Dispatch's App rule leaves out another
// App's verdict run. A run the record held before the answer is marked only where the answer's
// boundary covers the state it held (before), since a run observed after the boundary may be
// whole by the next read; a run of another name the answer left out may be in the next read, so
// neither is marked. The mark stops only that read: an unresolved run, a guard and the whole-read
// hold still ask theirs (askForHeldRuns), and the run stays held, so no revision carries it and the
// record stays not complete. It answers each run it newly marked, with the field it lacks.
func (value *evidenceValue) markUnmendable(answer cievidence.ReadAnswer, before map[int64]uint64) []unmendableRun {
	returned := make(map[int64]cievidence.CheckRun, len(answer.CheckRuns))
	for _, run := range answer.CheckRuns {
		returned[run.ID] = run
	}
	var marked []unmendableRun
	for _, run := range value.Record.CheckRuns {
		if !run.Held {
			continue
		}
		seq, heldBefore := before[run.ID]
		if heldBefore && seq > answer.Read.Boundary {
			continue
		}
		given, ok := returned[run.ID]
		field := ""
		switch {
		case ok:
			field = lacksField(given)
		case heldBefore && contracts.ReviewerVerdictDecision(run.Name, "", "") != contracts.VerdictNotAVerdict:
			field = "the run: the read leaves it out"
		}
		if field == "" {
			continue
		}
		if i, found := slices.BinarySearch(value.Unmendable, run.ID); !found {
			value.Unmendable = slices.Insert(value.Unmendable, i, run.ID)
			marked = append(marked, unmendableRun{run: run, field: field})
		}
	}
	return marked
}

// lacksField is the first field run, as a read answer gave it, lacks that a revision's run needs
// (runNeedsRead apart from a hold of its own), "" where it lacks none: GitHub gave the run so, and
// gives it so again.
func lacksField(run cievidence.CheckRun) string {
	run.Held = false
	switch {
	case !runNeedsRead(run):
		return ""
	case run.AppID <= 0:
		return "app.id"
	case run.AppSlug == "":
		return "app.slug"
	case run.Name == "":
		return "name"
	case run.URL == "":
		return "html_url"
	case run.CheckSuiteID <= 0:
		return "check_suite.id"
	case run.Status == cievidence.RunCompleted:
		return "conclusion"
	}
	return "status"
}

// unmendable reports whether a read answer marked run id as one no read can make whole.
func (value *evidenceValue) unmendable(id int64) bool {
	_, found := slices.BinarySearch(value.Unmendable, id)
	return found
}

// mended ends the mark of run id, whose whole state the record now holds (takeRun), and reports
// whether it held one.
func (value *evidenceValue) mended(id int64) bool {
	i, found := slices.BinarySearch(value.Unmendable, id)
	if found {
		value.Unmendable = slices.Delete(value.Unmendable, i, i+1)
	}
	return found
}
