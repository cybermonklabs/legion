package compare

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The kinds of a run class in simulated historical mode, as the raw record gives each recorded run
// (kindOf): a queue-independent run (a schedule, a manual dispatch, a push the merge queue did not
// make, or a background pull request event, of a pull request no copy follows), which keeps its
// recorded count; a run the simulated queue makes (a merge group's, a queue branch's push or
// deletion, or the queue's merge to the base branch); a copy's own event; a workflow_run run, which
// follows its parent's replayed completion; and one whose origin the record does not show.
const (
	KindQueueIndependent = "queue-independent"
	KindQueueCreated     = "queue-created"
	KindCopyEvent        = "a copy's event"
	KindChain            = "a workflow_run chain"
	KindUnknown          = "of unknown origin"
)

// The record's marks of the merge queue: the prefix of the branches it builds its groups on, and the
// activity type GitHub records for its push to the base branch.
const (
	queueBranchPrefix = "gh-readonly-queue/"
	mergeQueueMerge   = "merge_queue_merge"
)

// historicalClass is a (workflow, event) class of one repository's runs, of one kind.
type historicalClass struct {
	repository, workflow, event, kind string
}

func (c historicalClass) String() string {
	return fmt.Sprintf("runs of %s %s on %s (%s)", c.repository, c.workflow, c.event, c.kind)
}

// HistoricalScheduling is simulated historical mode's scheduling group, the stream's runs against
// the capacity input's raw runs of the project repositories over the stream's span [From, End). For
// each (workflow, event) class of each kind (kindOf), the count of runs created in the span on each
// side, the stream's counting only runs the workflow at their proven revision would start (the
// selection document's check of the recorded run each follows): a queue-independent class must keep
// its recorded count exactly, so a trigger removed from the historical workflows lowers it and
// fails, and any other class's difference is reported; and the busiest rolling 60 minutes of run
// starts, decided on integer instants, which fails below the record and is reported above it. For
// each recorded run the mode evaluates or uses (evaluatedRuns), its check against its proven
// workflow revision: a revision not proven, or a run the document holds no check of, is incomplete,
// naming why; a run its proven workflow would not start fails where the stream starts a run
// following it, and is reported where the stream starts none. And each fact of the run's own that
// leaves its scheduling not comparable (runGapRows).
func HistoricalScheduling(in Inputs, s Stream) Group {
	g := Group{Name: GroupScheduling}
	checked := checksOf(in.Selection)
	within := func(t time.Time) bool { return !t.Before(s.From) && t.Before(s.End) }
	copied := copiedPulls(s)
	type tally struct{ recorded, replayed []point }
	tallies := map[historicalClass]*tally{}
	tallyOf := func(c historicalClass) *tally {
		if tallies[c] == nil {
			tallies[c] = &tally{}
		}
		return tallies[c]
	}
	recorded := map[string]map[int64]raw.Run{}
	for _, repository := range projectRepositories(in) {
		r := in.Capacity.Repositories[repository]
		recorded[repository] = map[int64]raw.Run{}
		for _, run := range sortedRuns(r.Runs) {
			_, seen := recorded[repository][run.ID]
			recorded[repository][run.ID] = run
			if !seen && within(run.Created) {
				t := tallyOf(historicalClass{repository, run.Path, run.Event, kindOf(run, r, copied[repository])})
				t.recorded = append(t.recorded, point{run.Created.UnixNano(), 1})
			}
		}
	}
	followers := map[string]map[int64][]string{}
	for _, run := range s.Runs {
		byID := recorded[run.Repository]
		if byID == nil || !within(run.At) {
			continue
		}
		kind := streamKind(run)
		if source, held := byID[run.SourceRun]; held {
			kind = kindOf(source, in.Capacity.Repositories[run.Repository], copied[run.Repository])
			if followers[run.Repository] == nil {
				followers[run.Repository] = map[int64][]string{}
			}
			followers[run.Repository][source.ID] = append(followers[run.Repository][source.ID], run.Run)
			if status := checked[run.Repository][source.ID].Status; status == selection.StatusFault || status == selection.StatusNoRun {
				continue
			}
		}
		t := tallyOf(historicalClass{run.Repository, run.Workflow, run.Event, kind})
		t.replayed = append(t.replayed, point{run.At.UnixNano(), 1})
	}
	classes := slices.SortedFunc(maps.Keys(tallies), func(a, b historicalClass) int {
		return cmp.Or(strings.Compare(a.repository, b.repository), strings.Compare(a.workflow, b.workflow), strings.Compare(a.event, b.event), strings.Compare(a.kind, b.kind))
	})
	for _, c := range classes {
		t := tallies[c]
		count := valueRow(c.String(), UnitRuns, new(int64(len(t.recorded))), new(int64(len(t.replayed))))
		switch {
		case *count.Difference == 0:
			count.Verdict = VerdictPass
		case c.kind == KindQueueIndependent:
			count.Verdict, count.Reason = VerdictFail, fmt.Sprintf("the record created %d of them in the span, and the stream %d that the workflow at their proven "+
				"revision would start: a queue-independent class keeps its recorded count", len(t.recorded), len(t.replayed))
		default:
			count.Verdict, count.Reason = VerdictReported, fmt.Sprintf("the stream created %d of them in the span, %d from the record's %d: the count of a class "+
				"that is %s is reported, not held to the record", len(t.replayed), *count.Difference, len(t.recorded), c.kind)
		}
		peak := valueRow(c.String()+" busiest 60 minutes of run starts", UnitRuns, new(busiest(t.recorded)), new(busiest(t.replayed)))
		switch {
		case *peak.Difference == 0:
			peak.Verdict = VerdictPass
		case *peak.Difference < 0:
			peak.Verdict, peak.Reason = VerdictFail, fmt.Sprintf("the stream's busiest hour of run starts holds %d, below the record's %d", *peak.Replayed, *peak.Recorded)
		default:
			peak.Verdict, peak.Reason = VerdictReported, fmt.Sprintf("the stream's busiest hour of run starts holds %d, %d above the record's %d, an excess the mode reports", *peak.Replayed,
				*peak.Difference, *peak.Recorded)
		}
		g.Rows = append(g.Rows, count, peak)
	}
	evaluated, _ := evaluatedRuns(in, s)
	for _, repository := range slices.Sorted(maps.Keys(evaluated)) {
		for _, run := range evaluated[repository] {
			check, held := checked[repository][run.ID]
			g.Rows = append(g.Rows, revisionRow(repository, run, check, held, followers[repository][run.ID]))
		}
	}
	g.Rows = append(g.Rows, runGapRows(s)...)
	g.settle()
	return g
}

// revisionRow is a recorded run's check against its proven workflow revision in a simulated mode,
// with the stream's runs that follow it.
func revisionRow(repository string, run raw.Run, check selection.RunSelection, held bool, followers []string) Row {
	row := Row{Class: fmt.Sprintf("recorded run %d of %s (%s on %s) at its proven workflow revision", run.ID, repository, run.Path, run.Event)}
	noRun := check.Status == selection.StatusFault || check.Status == selection.StatusNoRun
	switch {
	case !held:
		row.Verdict, row.Reason = VerdictIncomplete, "the selection document holds no check of the run against its proven workflow revision"
	case check.Status == selection.StatusRun:
		row.Verdict = VerdictPass
	case noRun && len(followers) > 0:
		row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream starts %s following it, and the workflow at its proven revision would not start it: %s", strings.Join(followers, ", "),
			check.Reason)
	case noRun:
		row.Verdict, row.Reason = VerdictReported, "the workflow at its proven revision would not start it, so the stream starts no run following it: "+check.Reason
	default:
		row.Verdict, row.Reason = VerdictIncomplete, checkReason(check)
	}
	return row
}

// checkReason is why a recorded run's check is neither a run nor a fault: its status and reason,
// the provenance's detail where it gives one (the candidates' differing selections of an ambiguous
// proof), and, where its proof is a test's controlled input, that it is no observed run.
func checkReason(check selection.RunSelection) string {
	reason := fmt.Sprintf("its check is %s: %s", check.Status, check.Reason)
	if p := check.Provenance; p != nil {
		if p.Detail != "" {
			reason += "; " + p.Detail
		}
		if p.Proof != nil && p.Proof.Controlled {
			reason += "; its proof is a controlled input, not an observed run"
		}
	}
	return reason
}

// runGapRows are the facts of a simulated run's own that leave its scheduling not comparable, each
// incomplete and named: a group the job model froze no required checks for (the run's course was
// not collected, or no version of it was in force at the group's creation), a required context of a
// group that two or more job instances match (an ambiguous mapping, of which no instance is
// chosen), and a competitor's contribution over a part of the span its record leaves uncovered with
// no bound from its source (competing coverage missing inside the span).
func runGapRows(s Stream) []Row {
	var rows []Row
	for _, g := range s.Groups {
		if g.ChecksDigest == "" || g.ChecksVersion == "" {
			rows = append(rows, Row{Class: fmt.Sprintf("required checks of group %s of %s", g.Group, g.Repository), Verdict: VerdictIncomplete,
				Reason: "the job model froze no required checks for it: the run's required-check course was not collected (" + capacity.RequiredChecksNotCollected +
					"), or no version of it was in force at the group's creation, so its resolution by its checks is not known"})
		}
		for _, c := range g.Checks {
			if c.Ambiguous {
				rows = append(rows, Row{Class: fmt.Sprintf("required context %q of group %s of %s", c.Context, g.Group, g.Repository), Verdict: VerdictIncomplete,
					Reason: fmt.Sprintf("an ambiguous required-check mapping: the context matches the job instances %s, and no instance is chosen", strings.Join(c.Jobs, " and "))})
			}
		}
	}
	for _, c := range s.Contributions {
		if c.Status != sim.ContributionUnknown {
			continue
		}
		rows = append(rows, Row{Class: fmt.Sprintf("competing %s %s over [%s, %s)", c.Kind, c.Competitor, stamp(c.From), stamp(c.To)), Verdict: VerdictIncomplete,
			Reason: fmt.Sprintf("competing coverage is missing inside the span: the record of %s leaves [%s, %s) uncovered and its source supplies no bound", c.Competitor,
				stamp(c.From), stamp(c.To))})
	}
	return rows
}

// kindOf is the kind of a recorded run of r, whose pull requests copied names the copies follow: a
// merge group's run, the deletion of a queue branch, a push to a queue branch and the queue's
// merge to the base branch (its activity entry a merge queue merge) are the queue's; a workflow_run
// run follows its parent; a pull request event of a copied pull request, and a push to one's head,
// is that copy's; a schedule, a dispatch, any other push to the base branch that its activity record
// names, any other push, and a pull request event of no copied pull request are queue-independent;
// and a push to the base branch its activity record does not name, and any other deletion, are of
// unknown origin.
func kindOf(run raw.Run, r *raw.CapacityRepository, copied map[int]bool) string {
	pulls := run.PullRequests
	if len(pulls) == 0 && strings.HasPrefix(run.Event, "pull_request") {
		pulls = nil
		for _, n := range slices.Sorted(maps.Keys(r.Pulls)) {
			if r.Pulls[n].HeadRef == run.HeadBranch {
				pulls = append(pulls, n)
			}
		}
	}
	ofCopy := slices.ContainsFunc(pulls, func(n int) bool { return copied[n] })
	switch run.Event {
	case "merge_group":
		return KindQueueCreated
	case "workflow_run":
		return KindChain
	case "schedule", "workflow_dispatch":
		return KindQueueIndependent
	case "delete":
		if strings.HasPrefix(run.DisplayTitle, queueBranchPrefix) {
			return KindQueueCreated
		}
	case "push":
		base := cmp.Or(r.DefaultBranch, "main")
		switch {
		case strings.HasPrefix(run.HeadBranch, queueBranchPrefix):
			return KindQueueCreated
		case run.HeadBranch == base:
			i := slices.IndexFunc(r.Activity, func(a raw.Activity) bool { return a.Ref == "refs/heads/"+base && a.After == run.HeadSHA })
			switch {
			case i < 0:
				return KindUnknown
			case r.Activity[i].Type == mergeQueueMerge:
				return KindQueueCreated
			}
			return KindQueueIndependent
		case ofCopy:
			return KindCopyEvent
		}
		return KindQueueIndependent
	case "pull_request", "pull_request_review", "pull_request_target":
		if ofCopy {
			return KindCopyEvent
		}
		return KindQueueIndependent
	}
	return KindUnknown
}

// streamKind is the kind of a stream run that follows no recorded run of the input, by what the
// stream says started it: a group, a parent's completion, a copy's event, or an event source's.
func streamKind(run StreamRun) string {
	switch {
	case run.Group != "":
		return KindQueueCreated
	case run.Event == "workflow_run":
		return KindChain
	case run.Copy != "":
		return KindCopyEvent
	}
	return KindQueueIndependent
}

// copiedPulls is each pull request a copy of the stream follows, by repository.
func copiedPulls(s Stream) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	for _, a := range s.Arrivals {
		if out[a.Repository] == nil {
			out[a.Repository] = map[int]bool{}
		}
		out[a.Repository][a.PullRequest] = true
	}
	return out
}

// RevisionCounts is one repository's recorded-run counts in one mode: over the recorded runs the
// mode evaluated or used (Scope, evaluatedRuns), each keyed by its run id and attempt and counted
// once however many copies reuse it, how many stand at an exact workflow revision, how many are
// content_proven and selection_determined, and how many are ambiguous or unrecoverable, each of
// those named with its reason; and each counted run whose proof is a controlled input, a test's
// built input rather than an observed run, named. The counts describe the recorded evidence, never
// the generated runs, whose own workload revisions stay apart. Its fields are declared in the byte
// order of their JSON names, as a stream report writes them.
type RevisionCounts struct {
	ContentProven       int      `json:"content_proven"`
	Controlled          []string `json:"controlled"`
	Exact               int      `json:"exact"`
	Mode                string   `json:"mode"`
	Repository          string   `json:"repository"`
	Scope               string   `json:"scope"`
	SelectionDetermined int      `json:"selection_determined"`
	Unproven            int      `json:"unproven"`
	UnprovenRuns        []string `json:"unproven_runs"`
}

// RevisionCountsOf is the recorded-run counts of stream s, one for each project repository with a
// recorded run its mode evaluated or used, each run's status as the selection document's provenance
// of it gives it.
func RevisionCountsOf(in Inputs, s Stream) []RevisionCounts {
	checked := checksOf(in.Selection)
	evaluated, scope := evaluatedRuns(in, s)
	var out []RevisionCounts
	for _, repository := range slices.Sorted(maps.Keys(evaluated)) {
		c := RevisionCounts{Mode: s.Mode, Repository: repository, Scope: fmt.Sprintf(scope, repository)}
		for _, run := range evaluated[repository] {
			name := fmt.Sprintf("run %d attempt %d", run.ID, run.Attempt)
			var p *selection.Provenance
			if check, held := checked[repository][run.ID]; held {
				p = check.Provenance
			}
			switch {
			case p != nil && p.Status == selection.Exact:
				c.Exact++
			case p != nil && p.Status == selection.ContentProven:
				c.ContentProven++
			case p != nil && p.Status == selection.SelectionDetermined:
				c.SelectionDetermined++
			case p == nil:
				c.Unproven++
				c.UnprovenRuns = append(c.UnprovenRuns, name+": the selection document holds no provenance of it")
			default:
				c.Unproven++
				reason := name + ": " + cmp.Or(p.Reason, p.Status)
				if p.Detail != "" {
					reason += "; " + p.Detail
				}
				c.UnprovenRuns = append(c.UnprovenRuns, reason)
			}
			if p != nil && p.Proof != nil && p.Proof.Controlled {
				c.Controlled = append(c.Controlled, fmt.Sprintf("%s (%s): a controlled input, not an observed run", name, p.Status))
			}
		}
		out = append(out, c)
	}
	return out
}

// evaluatedRuns is each recorded run of each project repository that stream s's mode evaluated or
// used, by repository in run id and attempt order, each once, with the scope that names them (a
// format of the repository): in recorded-schedule mode each run the span plays; in simulated
// historical mode each run a run of the stream created in the span follows, and each run of a
// queue-independent class created in the span, whose count the mode holds; in candidate mode each
// run a run of the stream follows.
func evaluatedRuns(in Inputs, s Stream) (map[string][]raw.Run, string) {
	within := func(t time.Time) bool { return !t.Before(s.From) && t.Before(s.End) }
	span := fmt.Sprintf("[%s, %s)", stamp(s.From), stamp(s.End))
	scope := "each recorded run of %s that a run of the stream created in " + span + " follows"
	switch s.Mode {
	case modeRecordedSchedule:
		scope = "each recorded run of %s that the span " + span + " plays"
	case modeSimulatedHistorical:
		scope += ", and each run of a queue-independent class created in the span, whose count the mode holds"
	}
	followed := map[string]map[int64]bool{}
	for _, run := range s.Runs {
		if run.SourceRun != 0 && within(run.At) {
			if followed[run.Repository] == nil {
				followed[run.Repository] = map[int64]bool{}
			}
			followed[run.Repository][run.SourceRun] = true
		}
	}
	copied := copiedPulls(s)
	out := map[string][]raw.Run{}
	for _, repository := range projectRepositories(in) {
		r := in.Capacity.Repositories[repository]
		seen := map[[2]int64]bool{}
		for _, run := range sortedRuns(r.Runs) {
			key := [2]int64{run.ID, int64(run.Attempt)}
			var counted bool
			switch s.Mode {
			case modeRecordedSchedule:
				counted = played(run, r.Jobs[run.ID], s.From, s.End)
			case modeSimulatedHistorical:
				counted = followed[repository][run.ID] || within(run.Created) && kindOf(run, r, copied[repository]) == KindQueueIndependent
			default:
				counted = followed[repository][run.ID]
			}
			if counted && !seen[key] {
				seen[key] = true
				out[repository] = append(out[repository], run)
			}
		}
		slices.SortFunc(out[repository], func(a, b raw.Run) int { return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Attempt, b.Attempt)) })
	}
	return out, scope
}

// checksOf is the selection document's check of each recorded run, by repository and run id.
func checksOf(doc selection.Document) map[string]map[int64]selection.RunSelection {
	checked := map[string]map[int64]selection.RunSelection{}
	for _, event := range doc.Events {
		if checked[event.Repository] == nil {
			checked[event.Repository] = map[int64]selection.RunSelection{}
		}
		for _, run := range event.Runs {
			checked[event.Repository][run.Run] = run
		}
	}
	return checked
}

// projectRepositories is the capacity input's repositories whose own runs a replay simulates, in
// name order: each whose capacity reads finished and that was not read for occupancy alone.
func projectRepositories(in Inputs) []string {
	var repos []string
	for _, repository := range slices.Sorted(maps.Keys(in.Capacity.Repositories)) {
		if r := in.Capacity.Repositories[repository]; r != nil && r.Coverage != nil && !r.Coverage.OccupancyOnly {
			repos = append(repos, repository)
		}
	}
	return repos
}
