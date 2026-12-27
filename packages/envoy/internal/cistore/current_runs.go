package cistore

import (
	"cmp"
	"hash"
	"iter"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
)

type projectedRun struct {
	Check
	unresolved bool
}

type runView struct {
	runs       []projectedRun
	superseded []checkRunID
}

func (s State) holdsEveryRun() bool {
	return s.RunsWhole && len(looseRuns(s)) == 0
}

func observed(st State, view runView) runView {
	if st.holdsEveryRun() {
		return view
	}
	var runs []projectedRun
	for _, run := range storedRuns(st) {
		runs = append(runs, projectedRun{Check: run, unresolved: true})
	}
	sortRuns(runs)
	return runView{runs: runs}
}

type actionsSuite struct {
	path, event string
	attempt     int
	began       time.Time
	known       bool
	whole       bool
}

func (s actionsSuite) sourced() bool {
	return s.path != "" && s.event != ""
}

func (s actionsSuite) follows(st State, run Check) bool {
	if placedAttempt(st, run) > 0 {
		return true
	}
	at, read := readTime(cmp.Or(run.StartedAt, run.CompletedAt))
	return read && at.Before(s.began)
}

func currentRuns(st State) []projectedRun {
	return projectRuns(st).runs
}

func projectRuns(st State) runView {
	return projectedOf(st, distinctRuns(st))
}

func observedRuns(st State) []projectedRun {
	return projectedOf(st, storedRuns(st)).runs
}

func projectedOf(st State, all []Check) runView {
	suites := reportingSuites(st, all)
	selected := make([]projectedRun, 0, len(all))
	newest := map[[2]string]int{}
	var superseded []checkRunID
	for _, run := range all {
		if run.AppID == "" {
			selected = append(selected, projectedRun{Check: run})
			continue
		}
		if run.AppID != contracts.GithubActionsAppID {
			key := [2]string{run.Name, run.AppID}
			if i, held := newest[key]; held {
				superseded = append(superseded, selected[i].CheckRunID)
				selected[i].Check = run
				continue
			}
			newest[key] = len(selected)
			selected = append(selected, projectedRun{Check: run})
			continue
		}
		suite := suites[run.SuiteID]
		outside := suite.attempt > 1 && placedAttempt(st, run) != suite.attempt
		if outside && suite.whole && suite.follows(st, run) {
			superseded = append(superseded, run.CheckRunID)
			continue
		}
		selected = append(selected, projectedRun{Check: run, unresolved: outside})
	}
	sortRuns(selected)
	kept := selected[:0]
	for start := 0; start < len(selected); {
		end := start + 1
		for end < len(selected) && selected[end].Name == selected[start].Name {
			end++
		}
		current, replaced := currentOfName(suites, selected[start:end])
		kept, superseded = append(kept, current...), append(superseded, replaced...)
		start = end
	}
	slices.Sort(superseded)
	return runView{runs: kept, superseded: superseded}
}

func storedRuns(st State) []Check {
	loose := looseRuns(st)
	if len(loose) == 0 {
		return distinctRuns(st)
	}
	runs := slices.DeleteFunc(distinctRuns(st), func(run Check) bool {
		return slices.ContainsFunc(loose, func(newer Check) bool { return newer.CheckRunID == run.CheckRunID })
	})
	runs = append(runs, loose...)
	slices.SortFunc(runs, checkOrderByID)
	return runs
}

func looseRuns(st State) []Check {
	var loose []Check
	for name := range st.names() {
		for _, run := range rowRuns(st, name) {
			held, listed := st.listed(name, run.CheckRunID)
			if listed && !newerResult(run, held) || slices.ContainsFunc(loose, func(kept Check) bool { return kept.CheckRunID == run.CheckRunID }) {
				continue
			}
			run.MergeWindow, run.MergeBot = held.MergeWindow, held.MergeBot
			loose = append(loose, run.placedBy(held))
		}
	}
	return loose
}

func (s State) listed(name string, id checkRunID) (held Check, found bool) {
	if own := s.Checks[name]; own.CheckRunID == id {
		held, found = own, true
	}
	for _, run := range s.Runs[name] {
		if run.CheckRunID == id && (!found || newerResult(run, held)) {
			held, found = run, true
		}
	}
	return held, found
}

func newerResult(run, held Check) bool {
	return (run.Status != held.Status || run.Conclusion != held.Conclusion) &&
		observationMayReplace(run.ObservedAt, held.ObservedAt, run.Status, held.Status) &&
		!observationMayReplace(held.ObservedAt, run.ObservedAt, held.Status, run.Status)
}

func (s State) names() iter.Seq[string] {
	return func(yield func(string) bool) {
		for name := range s.Checks {
			if !yield(name) {
				return
			}
		}
		for name := range s.ChecksByApp {
			if _, held := s.Checks[name]; !held && !yield(name) {
				return
			}
		}
	}
}

func rowRuns(st State, name string) []Check {
	var runs []Check
	for app, run := range st.ChecksByApp[name] {
		if run.CheckRunID == 0 {
			continue
		}
		runs = append(runs, Check{Name: name, CheckRunID: run.CheckRunID, Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt, AppID: app})
	}
	check := st.Checks[name]
	for _, run := range [2]ConcludedRun{check.Concluded, check.BeforeCIOKEnd.ConcludedRun} {
		for i := range runs {
			if runs[i].CheckRunID == run.CheckRunID {
				runs[i].URL = cmp.Or(runs[i].URL, run.URL)
			}
		}
		if run.CheckRunID != 0 {
			runs = append(runs, Check{Name: name, CheckRunID: run.CheckRunID, URL: run.URL, Status: "completed", Conclusion: run.Conclusion, ObservedAt: run.ObservedAt})
		}
	}
	return runs
}

func sortRuns(runs []projectedRun) {
	slices.SortFunc(runs, func(a, b projectedRun) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.CheckRunID, b.CheckRunID))
	})
}

func distinctRuns(st State) []Check {
	count := len(st.Checks)
	for _, runs := range st.Runs {
		count += len(runs)
	}
	all := make([]Check, 0, count)
	for name, check := range st.Checks {
		check.Name = cmp.Or(check.Name, name)
		all = append(all, check)
	}
	for name, runs := range st.Runs {
		for _, run := range runs {
			if run.CheckRunID == 0 {
				continue
			}
			run.Name = cmp.Or(run.Name, name)
			all = append(all, run)
		}
	}
	slices.SortFunc(all, func(a, b Check) int {
		return cmp.Or(checkOrderByID(a, b), cmp.Compare(a.Name, b.Name))
	})
	return slices.CompactFunc(all, func(a, b Check) bool {
		return a.CheckRunID != 0 && a.CheckRunID == b.CheckRunID
	})
}

func checkOrderByID(a, b Check) int {
	return cmp.Or(cmp.Compare(a.CheckRunID, b.CheckRunID), checkOrder(b, a))
}

func reportingSuites(st State, all []Check) map[string]actionsSuite {
	runs := map[string][]Check{}
	for _, run := range all {
		if run.AppID == contracts.GithubActionsAppID {
			runs[run.SuiteID] = append(runs[run.SuiteID], run)
		}
	}
	suites := make(map[string]actionsSuite, len(runs))
	for id, members := range runs {
		facts := st.SuiteFacts[id]
		n := newestAttemptOf(st, id, members)
		known := n > 1 || len(facts.Attempts) > 0 ||
			slices.ContainsFunc(members, func(run Check) bool { return placedAttempt(st, run) > 0 })
		suite, held := st.Suites[id]
		began, _ := attemptStart(facts, n)
		suites[id] = actionsSuite{
			path: facts.Path, event: facts.Event, attempt: n, began: began, known: known,
			whole: known && held && suite.Status == "completed" && !suiteHolds(suite) && suite.LatestRuns > 0 &&
				(n == 1 || completionCurrent(st, suite, n, members)) &&
				heldInAttempt(st, id, n, members) >= suite.LatestRuns,
		}
	}
	return suites
}

func currentOfName(suites map[string]actionsSuite, runs []projectedRun) (current []projectedRun, superseded []checkRunID) {
	if len(runs) == 1 {
		return runs, nil
	}
	groups := map[string][]int{}
	for i, run := range runs {
		if run.AppID == contracts.GithubActionsAppID {
			groups[run.SuiteID] = append(groups[run.SuiteID], i)
		}
	}
	unsourced := false
	unknownApp := false
	for i, run := range runs {
		if run.AppID == "" {
			unknownApp = true
			runs[i].unresolved = true
		}
	}
	for id := range groups {
		unsourced = unsourced || !suites[id].sourced()
	}
	for id, members := range groups {
		if unknownApp || (len(groups) > 1 && unsourced) || (len(members) > 1 && !suites[id].known) {
			for _, i := range members {
				runs[i].unresolved = true
			}
		}
	}
	replaced := make([]bool, len(runs))
	for oldID, old := range groups {
		for nextID, next := range groups {
			if oldID == nextID || !replaces(suites[nextID], suites[oldID]) || !startsAfter(runs, next, old) {
				continue
			}
			for _, i := range old {
				replaced[i] = true
			}
		}
	}
	current = make([]projectedRun, 0, len(runs))
	for i, run := range runs {
		if replaced[i] {
			superseded = append(superseded, run.CheckRunID)
		} else {
			current = append(current, run)
		}
	}
	return current, superseded
}

func replaces(next, old actionsSuite) bool {
	return next.whole && old.whole && next.sourced() && next.path == old.path && next.event == old.event
}

func startsAfter(runs []projectedRun, next, old []int) bool {
	var last time.Time
	for _, i := range old {
		start, begun := startOf(runs[i].Check)
		if !begun || runs[i].unresolved {
			return false
		}
		if start.After(last) {
			last = start
		}
	}
	for _, i := range next {
		start, begun := startOf(runs[i].Check)
		if !begun || runs[i].unresolved || classify(runs[i].Check) == catSkipped || !start.After(last) {
			return false
		}
	}
	return true
}

func startOf(run Check) (time.Time, bool) {
	if classify(run) == catQueued {
		return time.Time{}, false
	}
	return readTime(run.StartedAt)
}

func waitsOnRun(runs []projectedRun) bool {
	return slices.ContainsFunc(runs, func(run projectedRun) bool {
		category := classify(run.Check)
		return category == catRunning || category == catQueued
	})
}

func hasCheckRunID(runs []projectedRun) bool {
	return slices.ContainsFunc(runs, func(run projectedRun) bool { return run.CheckRunID > 0 })
}

func hashCurrentRuns(h hash.Hash, st State, runs []projectedRun) {
	for _, run := range runs {
		if mergeRun(st, run.Check) || (!run.unresolved && hashedByName(st, run.Check)) {
			continue
		}
		disposition := dispositionCurrent
		if run.unresolved {
			disposition = dispositionUnresolved
		}
		h.Write([]byte("current run\x00" + run.Name + "\x00" + strconv.FormatUint(uint64(run.CheckRunID), 10) + "\x00" + run.Status + "\x00" + run.Conclusion + "\x00" + disposition + "\x01"))
	}
}

func mergeRun(st State, run Check) bool {
	if run.MergeWindow || run.MergeBot {
		return true
	}
	if run.Name != checknames.MergeWindowCheck && run.Name != checknames.MergeBotCheck || run.AppID == "" || run.AppID == contracts.GithubActionsAppID {
		return false
	}
	_, held := st.ChecksByApp[run.Name][run.AppID]
	return !held && run.CheckRunID != st.Checks[run.Name].CheckRunID
}

func hashedByName(st State, run Check) bool {
	if st.Checks[run.Name].CheckRunID == run.CheckRunID {
		return true
	}
	held, found := st.ChecksByApp[run.Name][run.AppID]
	return found && run.AppID != contracts.GithubActionsAppID && held.CheckRunID == run.CheckRunID &&
		held.Status == run.Status && held.Conclusion == run.Conclusion
}

func supersededActionRuns(st State, reported map[checkRunID]bool) map[checkRunID]bool {
	var superseded map[checkRunID]bool
	for run := range st.eachRun() {
		if run.AppID == contracts.GithubActionsAppID && run.CheckRunID > 0 && !reported[run.CheckRunID] {
			if superseded == nil {
				superseded = map[checkRunID]bool{}
			}
			superseded[run.CheckRunID] = true
		}
	}
	return superseded
}
