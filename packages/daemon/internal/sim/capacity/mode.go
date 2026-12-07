package capacity

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The three modes of a capacity run (`legion-sim capacity run --mode`), as event contract v19's
// header names them. Recorded-schedule mode plays the observed runs, attempts, jobs, starts, ends
// and outcomes of every repository at their recorded times, with no queue simulation, no slot
// wait and no draw: accounting reconstruction, after each run of a project repository is checked
// against the workflow at its proven revision (RecordedSchedule). Simulated historical mode and
// candidate mode run the simulated queue and the pool: the first gives each queue-created event
// the recorded runs of its source's counterpart event, each checked against its own proven
// revision; the second the final head's selection.
var Modes = []string{modeRecordedSchedule, modeSimulatedHistorical, modeCandidate}

// ParseMode is the capacity mode word names, which must be one of Modes.
func ParseMode(word string) (string, error) {
	if !slices.Contains(Modes, word) {
		return "", fmt.Errorf("the mode %q is none of %s", word, strings.Join(Modes, ", "))
	}
	return word, nil
}

// RecordedPlay is what recorded-schedule mode plays over a span: each recorded run of every
// repository of the capacity input that falls in it, with its jobs, and each fact the mode lacks,
// which makes its result incomplete: a project repository's run whose workflow revision is not
// proven, or whose check the selection document does not hold.
type RecordedPlay struct {
	Runs       []RecordedRun
	Incomplete []PolicyGap
}

// RecordedRun is one recorded run recorded-schedule mode plays: its repository, the run as GitHub
// listed it (its latest attempt), and every job of each of its attempts, in attempt and id order.
type RecordedRun struct {
	Repository string
	Run        raw.Run
	Jobs       []raw.Job
	Provenance *selection.Provenance
}

// RecordedSchedule is the recorded play of [from, end) of in, each run of a project repository
// first checked against the workflow at its proven revision, as doc, the selection document of the
// historical workload (task cr-select's `capacity select --workload historical`), holds that check
// (selection.CheckRecorded): a run its workflow would not start (a fault) fails the mode, which the
// error names, each such run by its id; a run whose revision is not proven, or that doc holds no
// check of, is played as the record shows it and makes the mode incomplete, named. A run is in the
// span where it was created in it, or created before it with a job that ended in it or never; a
// competing repository's run (an occupancy-only repository's) is played as recorded, no workflow of
// it simulated.
func RecordedSchedule(in Inputs, doc selection.Document, from, end time.Time) (RecordedPlay, error) {
	if doc.Workload != selection.WorkloadHistorical {
		return RecordedPlay{}, fmt.Errorf("recorded-schedule mode plays the historical workflows, and the selection document is of the workload %q", doc.Workload)
	}
	checked := map[string]map[int64]selection.RunSelection{}
	for _, event := range doc.Events {
		if checked[event.Repository] == nil {
			checked[event.Repository] = map[int64]selection.RunSelection{}
		}
		for _, run := range event.Runs {
			checked[event.Repository][run.Run] = run
		}
	}
	var play RecordedPlay
	var faults []string
	for _, repository := range slices.Sorted(maps.Keys(in.Repositories)) {
		r := in.Repositories[repository]
		if r == nil {
			continue
		}
		provenanceByRun := map[int64]*selection.Provenance{}
		if facts := in.Selection[repository]; facts != nil {
			for i := range facts.Provenance {
				p := &facts.Provenance[i]
				provenanceByRun[p.Run] = p
			}
		}
		project := r.Coverage != nil && !r.Coverage.OccupancyOnly
		runs := slices.Clone(r.Runs)
		slices.SortFunc(runs, func(a, b raw.Run) int { return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID)) })
		for _, run := range runs {
			jobs := slices.Clone(r.Jobs[run.ID])
			slices.SortFunc(jobs, func(a, b raw.Job) int { return cmp.Or(cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.ID, b.ID)) })
			if !inSpan(run, jobs, from, end) {
				continue
			}
			provenance := checked[repository][run.ID].Provenance
			if provenance == nil {
				provenance = provenanceByRun[run.ID]
			}
			if project {
				subject := "run " + strconv.FormatInt(run.ID, 10)
				check, held := checked[repository][run.ID]
				switch {
				case !held:
					play.Incomplete = append(play.Incomplete, PolicyGap{Repository: repository, Subject: subject,
						Reason: "the selection document holds no check of the run against its proven workflow revision"})
				case check.Status == selection.StatusFault:
					faults = append(faults, fmt.Sprintf("%s %s (%s, %s): %s", repository, subject, run.Path, run.Event, check.Reason))
					continue
				case check.Status == selection.StatusIncomplete:
					play.Incomplete = append(play.Incomplete, PolicyGap{Repository: repository, Subject: subject,
						Reason: "its workflow revision is not proven: " + check.Reason})
				}
			}
			play.Runs = append(play.Runs, RecordedRun{Repository: repository, Run: run, Jobs: jobs, Provenance: provenance})
		}
	}
	if len(faults) > 0 {
		return RecordedPlay{}, errors.New("recorded-schedule mode fails: the workflow at its proven revision would not start each of these recorded runs:\n" + strings.Join(faults, "\n"))
	}
	return play, nil
}

// inSpan says whether a recorded run is played over [from, end): created in it, or created before
// it with a job that ended in it or has no recorded end.
func inSpan(run raw.Run, jobs []raw.Job, from, end time.Time) bool {
	if !run.Created.Before(end) {
		return false
	}
	if !run.Created.Before(from) {
		return true
	}
	for _, job := range jobs {
		if job.Completed == nil || !job.Completed.Before(from) {
			return true
		}
	}
	return false
}
