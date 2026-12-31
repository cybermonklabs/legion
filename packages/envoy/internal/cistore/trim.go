package cistore

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func trimSuperseded(st *State, verdictApp string) (suites, runs int) {
	runsBySuite := suiteRuns(*st, verdictApp)
	kept := map[string]bool{}
	for _, gap := range suiteGapsOf(*st, runsBySuite) {
		kept[gap.suite] = true
	}
	for _, check := range st.Checks {
		kept[check.SuiteID] = true
	}
	type group struct{ name, path, event string }
	type suiteJob struct {
		firstSkipped, lastSkipped checkRunID
		runs                      []Check
		conclusion                string
		conflictingConclusions    bool
	}
	type newest struct {
		run, ranRun     Check
		suite, ranSuite int64
		hasRan          bool
		jobs            map[string]suiteJob
	}
	groups := map[group]*newest{}
	visit := func(name string, run Check) {
		facts := st.SuiteFacts[run.SuiteID]
		if !trimmableRun(name, run) {
			kept[run.SuiteID] = true
		}
		if run.AppID != contracts.GithubActionsAppID || !facts.Known() || facts.Path == "" {
			kept[run.SuiteID] = true
			return
		}
		suite, err := strconv.ParseInt(run.SuiteID, 10, 64)
		if err != nil || suite <= 0 || strconv.FormatInt(suite, 10) != run.SuiteID {
			kept[run.SuiteID] = true
			return
		}
		key := group{name, facts.Path, facts.Event}
		g, held := groups[key]
		if !held {
			g = &newest{run: run, suite: suite, jobs: map[string]suiteJob{}}
			groups[key] = g
		}
		if run.CheckRunID > g.run.CheckRunID {
			g.run = run
		}
		if suite > g.suite {
			g.suite = suite
		}
		job := g.jobs[run.SuiteID]
		run.RunAttempt = placedAttempt(*st, run)
		job.runs = append(job.runs, run)
		if ranSomething(run) {
			job.conclusion = cmp.Or(job.conclusion, run.Conclusion)
			job.conflictingConclusions = job.conflictingConclusions || job.conclusion != run.Conclusion
		} else {
			job.firstSkipped = min(cmp.Or(job.firstSkipped, run.CheckRunID), run.CheckRunID)
			job.lastSkipped = max(job.lastSkipped, run.CheckRunID)
		}
		if completedRun(run) && ranSomething(run) {
			if !g.hasRan || run.CheckRunID > g.ranRun.CheckRunID {
				g.ranRun = run
			}
			if !g.hasRan || suite > g.ranSuite {
				g.ranSuite = suite
			}
			g.hasRan = true
		}
		g.jobs[run.SuiteID] = job
	}
	for name, check := range st.Checks {
		visit(name, check)
	}
	for name, held := range st.Runs {
		for _, run := range held {
			visit(name, run)
		}
	}
	for _, g := range groups {
		kept[g.run.SuiteID] = true
		kept[strconv.FormatInt(g.suite, 10)] = true
		if g.hasRan {
			kept[g.ranRun.SuiteID] = true
			kept[strconv.FormatInt(g.ranSuite, 10)] = true
		}
		var newestOriginal checkRunID
		for _, job := range g.jobs {
			newestOriginal = max(newestOriginal, job.firstSkipped)
		}
		for id, job := range g.jobs {
			if job.lastSkipped > 0 && job.lastSkipped >= newestOriginal {
				kept[id] = true
			}
			if !kept[id] && ambiguousRunAttempts(job.runs, st.SuiteFacts[id].Attempts, job.conflictingConclusions) {
				kept[id] = true
			}
		}
	}
	trimmed := map[string]int{}
	for id, suite := range st.Suites {
		if suite.AppID == contracts.GithubActionsAppID && suite.Status == "completed" && !suiteHolds(suite) &&
			st.SuiteFacts[id].Known() && !kept[id] {
			trimmed[id] = newestAttemptOf(*st, id, runsBySuite[id])
		}
	}
	if len(trimmed) == 0 {
		return 0, 0
	}
	dropped := map[string]int{}
	through := map[string]checkRunID{}
	for name, held := range st.Runs {
		left := held[:0]
		for _, run := range held {
			if trimmed[run.SuiteID] > 0 {
				dropped[run.SuiteID]++
				through[run.SuiteID] = max(through[run.SuiteID], run.CheckRunID)
				delete(st.JobAttempts, run.CheckRunID)
				continue
			}
			left = append(left, run)
		}
		if len(left) == 0 {
			delete(st.Runs, name)
		} else {
			st.Runs[name] = slices.Clip(left)
		}
	}
	for id, attempt := range trimmed {
		if dropped[id] == 0 {
			continue
		}
		for _, run := range st.DroppedRuns[id] {
			through[id] = max(through[id], run)
			delete(st.JobAttempts, run)
		}
		delete(st.DroppedRuns, id)
		suites++
		runs += dropped[id]
		suite := st.Suites[id]
		suite.TrimmedAttempt = attempt
		suite.TrimmedThrough = max(suite.TrimmedThrough, through[id])
		st.Suites[id] = suite
	}
	if len(st.Runs) == 0 {
		st.Runs = nil
	}
	if len(st.DroppedRuns) == 0 {
		st.DroppedRuns = nil
	}
	if len(st.JobAttempts) == 0 {
		st.JobAttempts = nil
	}
	return suites, runs
}

func trimmableRun(name string, run Check) bool {
	return run.AppID == contracts.GithubActionsAppID && run.CheckRunID != 0 && completedRun(run) && !provesCIOK(name, run)
}

func completedRun(run Check) bool {
	return run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassNotCompleted
}

func ranSomething(run Check) bool {
	return !completedRun(run) || !cievidence.Conclusion(run.Conclusion).RanNothing()
}

func ambiguousRunAttempts(runs []Check, attempts []Attempt, conflictingConclusions bool) bool {
	if len(runs) < 2 {
		return false
	}
	starts := make([]time.Time, len(attempts))
	for _, attempt := range attempts {
		start, _ := readTime(attempt.StartedAt)
		if attempt.Number < 1 || attempt.Number > len(starts) || start.IsZero() || !starts[attempt.Number-1].IsZero() {
			return conflictingConclusions
		}
		starts[attempt.Number-1] = start
	}
	type runEvidence struct {
		started, completed time.Time
		conclusion         string
	}
	seen := make(map[checkRunID]bool, len(runs))
	held := make([]runEvidence, len(starts))
	type observedAttempt struct{ placed, reported int }
	reported := map[observedAttempt]bool{}
	for _, run := range runs {
		if seen[run.CheckRunID] || (!conflictingConclusions && !ranSomething(run)) {
			continue
		}
		seen[run.CheckRunID] = true
		start, _ := readTime(run.StartedAt)
		completed, _ := readTime(run.CompletedAt)
		evidence := runEvidence{start.UTC(), completed.UTC(), run.Conclusion}
		placed := false
		for i, attemptStart := range starts {
			if start.IsZero() || start.Before(attemptStart) || (i+1 < len(starts) && !start.Before(starts[i+1])) {
				continue
			}
			observed := observedAttempt{i + 1, run.RunAttempt}
			if !held[i].started.IsZero() &&
				(held[i] != evidence || completed.IsZero() || (run.RunAttempt > 0 && reported[observed])) {
				return true
			}
			held[i], placed = evidence, true
			reported[observed] = true
			break
		}
		if !placed && conflictingConclusions {
			return true
		}
	}
	return false
}
