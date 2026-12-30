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
	*Check
	unresolved bool
	over       bool
	ended      bool
}

func (r projectedRun) holds() bool {
	return !r.over && !r.ended && unfinished(r.Check)
}

type runView struct {
	runs       []projectedRun
	superseded []checkRunID
	acrossRuns bool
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
	completed   time.Time
	known       bool
	whole       bool
	empty       bool
	doubted     bool
	lacks       bool
}

func (s actionsSuite) sourced() bool {
	return s.path != "" && s.event != ""
}

func (s actionsSuite) rerunEnded() bool {
	return s.attempt > 1 && s.whole && !s.lacks
}

func (s actionsSuite) follows(st State, run *Check) bool {
	if placedAttempt(st, run) > 0 {
		return true
	}
	at, read := readTime(cmp.Or(run.StartedAt, run.CompletedAt))
	return read && at.Before(s.began)
}

func (s actionsSuite) outlived(run *Check) bool {
	at, read := readTime(run.StartedAt)
	return s.empty && unfinished(run) && read && !at.After(s.completed)
}

func currentRuns(st State) []projectedRun {
	return projectRuns(st).runs
}

func projectRuns(st State) runView {
	return projectedOf(st, distinctRuns(st))
}

func observedRuns(st State, current []projectedRun) []projectedRun {
	runs, _ := observedAndLoose(st, current)
	return runs
}

func observedAndLoose(st State, current []projectedRun) (runs []projectedRun, loose bool) {
	if len(looseRuns(st)) == 0 {
		return current, false
	}
	return projectedOf(st, storedRuns(st)).runs, true
}

func projectedOf(st State, all []*Check) runView {
	suites := reportingSuites(st, all)
	selected := make([]projectedRun, 0, len(all))
	newest := map[[3]string]int{}
	renamed := renamedRuns(st, all)
	var superseded []checkRunID
	acrossRuns := false
	for _, run := range all {
		was, named := renamed[run.CheckRunID]
		if was.replaced {
			superseded = append(superseded, run.CheckRunID)
			continue
		}
		if run.AppID == "" || named {
			selected = append(selected, projectedRun{Check: run, unresolved: was.conflicting})
			continue
		}
		if key, byName := replacementKey(run); byName {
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
		earlier := outside && suite.follows(st, run)
		if earlier && suite.whole {
			superseded = append(superseded, run.CheckRunID)
			continue
		}
		over := suite.outlived(run) || earlier && unfinished(run)
		ended := !outside && suite.rerunEnded() && unfinished(run)
		selected = append(selected, projectedRun{Check: run, unresolved: outside || suite.doubted || over, over: over, ended: ended})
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
		acrossRuns = acrossRuns || len(replaced) > 0
		start = end
	}
	slices.Sort(superseded)
	return runView{runs: kept, superseded: superseded, acrossRuns: acrossRuns}
}

func replacementKey(run *Check) (key [3]string, byName bool) {
	posted := postedRun(run)
	if run.AppID == "" || run.AppID == contracts.GithubActionsAppID && !posted {
		return key, false
	}
	key = [3]string{run.Name, run.AppID}
	if posted {
		key[2] = run.SuiteID
	}
	return key, true
}

type renamedRun struct {
	conflicting bool
	replaced    bool
}

func renamedRuns(st State, all []*Check) map[checkRunID]renamedRun {
	if len(all) == st.runCount() && !st.holdsRows() {
		return nil
	}
	copies := renamedCopies(st)
	if len(copies) == 0 {
		return nil
	}
	newest := map[[3]string]checkRunID{}
	for _, run := range all {
		if _, named := copies[run.CheckRunID]; named {
			continue
		}
		if key, byName := replacementKey(run); byName {
			newest[key] = max(newest[key], run.CheckRunID)
		}
	}
	renamed := make(map[checkRunID]renamedRun, len(copies))
	for id, held := range copies {
		last := slices.MaxFunc(held, copyOrder)
		renamed[id] = renamedRun{
			conflicting: slices.ContainsFunc(held, func(run Check) bool {
				return run.Conclusion != last.Conclusion && progressOrder(run, last) == 0
			}),
			replaced: !slices.ContainsFunc(held, func(run Check) bool {
				key, byName := replacementKey(&run)
				return !byName || newest[key] <= id
			}),
		}
	}
	return renamed
}

func renamedCopies(st State) map[checkRunID][]Check {
	names := map[checkRunID]string{}
	renamed := map[checkRunID][]Check{}
	for run := range st.copies() {
		if first, held := names[run.CheckRunID]; !held {
			names[run.CheckRunID] = run.Name
		} else if first != run.Name {
			renamed[run.CheckRunID] = nil
		}
	}
	if len(renamed) == 0 {
		return nil
	}
	for run := range st.copies() {
		if held, named := renamed[run.CheckRunID]; named {
			renamed[run.CheckRunID] = append(held, run)
		}
	}
	for id, held := range renamed {
		var known Check
		for _, run := range held {
			known = known.placedBy(run)
		}
		if known.AppID == contracts.GithubActionsAppID && !postedRun(&known) {
			delete(renamed, id)
			continue
		}
		for i, run := range held {
			held[i] = run.placedBy(known)
		}
	}
	return renamed
}

func (s State) copies() iter.Seq[Check] {
	return func(yield func(Check) bool) {
		each := func(run Check) bool {
			job := run.AppID == contracts.GithubActionsAppID && run.URL != "" && !postedRun(&run)
			return run.CheckRunID == 0 || job || yield(run)
		}
		for run := range s.eachRun() {
			if !each(run) {
				return
			}
		}
		for name := range s.rowNames() {
			for _, run := range rowRuns(s, name) {
				if !each(run) {
					return
				}
			}
		}
	}
}

func storedRuns(st State) []*Check {
	loose := looseRuns(st)
	if len(loose) == 0 {
		return distinctRuns(st)
	}
	runs := slices.DeleteFunc(distinctRuns(st), func(run *Check) bool {
		return slices.ContainsFunc(loose, func(newer Check) bool { return newer.CheckRunID == run.CheckRunID })
	})
	runs = append(runs, pointersTo(loose)...)
	slices.SortFunc(runs, checkOrderByID)
	return runs
}

func looseRuns(st State) []Check {
	var rows []Check
	for name := range st.rowNames() {
		for _, run := range rowRuns(st, name) {
			held, listed := st.listed(run.CheckRunID)
			if listed && !newerResult(run, held) {
				continue
			}
			run.MergeWindow, run.MergeBot = held.MergeWindow, held.MergeBot
			rows = append(rows, run.placedBy(held))
		}
	}
	slices.SortStableFunc(rows, func(a, b Check) int { return cmp.Compare(a.Name, b.Name) })
	var loose []Check
	for _, run := range rows {
		i := slices.IndexFunc(loose, func(kept Check) bool { return kept.CheckRunID == run.CheckRunID })
		if i < 0 {
			loose = append(loose, run)
		} else if newerResult(run, loose[i]) {
			loose[i] = run
		}
	}
	return loose
}

func (s State) listed(id checkRunID) (held Check, found bool) {
	for run := range s.eachRun() {
		if run.CheckRunID == id && (!found || copyOrder(run, held) > 0) {
			held, found = run, true
		}
	}
	return held, found
}

func newerResult(run, held Check) bool {
	return (run.Status != held.Status || run.Conclusion != held.Conclusion || run.Name != held.Name) &&
		observationMayReplace(run.ObservedAt, held.ObservedAt, run.Status, held.Status) &&
		!observationMayReplace(held.ObservedAt, run.ObservedAt, held.Status, run.Status)
}

func (s State) rowNames() iter.Seq[string] {
	return func(yield func(string) bool) {
		for name, check := range s.Checks {
			rows := len(s.ChecksByApp[name]) > 0 || check.Concluded.CheckRunID != 0 || check.BeforeCIOKEnd.CheckRunID != 0
			if rows && !yield(name) {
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

func (s State) holdsRows() bool {
	for range s.rowNames() {
		return true
	}
	return false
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

func (s State) runCount() int {
	count := len(s.Checks)
	for _, runs := range s.Runs {
		count += len(runs)
	}
	return count
}

func pointersTo(runs []Check) []*Check {
	pointers := make([]*Check, len(runs))
	for i := range runs {
		pointers[i] = &runs[i]
	}
	return pointers
}

func distinctRuns(st State) []*Check {
	all := make([]Check, 0, st.runCount())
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
	runs := pointersTo(all)
	slices.SortFunc(runs, func(a, b *Check) int {
		if byID := checkOrderByID(a, b); byID != 0 {
			return byID
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return slices.CompactFunc(runs, func(a, b *Check) bool {
		return a.CheckRunID != 0 && a.CheckRunID == b.CheckRunID
	})
}

func checkOrderByID(a, b *Check) int {
	if byID := cmp.Compare(a.CheckRunID, b.CheckRunID); byID != 0 {
		return byID
	}
	return copyOrder(*b, *a)
}

func copyOrder(a, b Check) int {
	return cmp.Or(progressOrder(a, b), boolOrder(failedCheck(a), failedCheck(b)), checkOrder(a, b))
}

func progressOrder(a, b Check) int {
	return cmp.Or(observedOrder(a.ObservedAt, b.ObservedAt), cmp.Compare(CheckRunProgressRank(a.Status), CheckRunProgressRank(b.Status)))
}

func failedCheck(run Check) bool {
	category := classify(run)
	return category == catFailed || category == catCancelled
}

func reportingSuites(st State, all []*Check) map[string]actionsSuite {
	runs := map[string][]*Check{}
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
			slices.ContainsFunc(members, func(run *Check) bool { return placedAttempt(st, run) > 0 })
		suite, held := st.Suites[id]
		began, _ := readTime(attemptOf(facts, n).StartedAt)
		completed, _ := readTime(suite.ObservedAt)
		state, empty := completionUnknown, false
		if held && suite.Status == "completed" {
			state, empty = completionOf(st, suite, members), countedEmpty(st, suite, members)
		}
		suites[id] = actionsSuite{
			path: facts.Path, event: facts.Event, attempt: n, began: began, completed: completed, known: known,
			whole:   known && state == completionOwn && !suiteHolds(suite) && suite.LatestRuns > 0 && heldInAttempt(st, id, n, members) >= suite.LatestRuns,
			empty:   empty && state != completionUnknown,
			doubted: state == completionLater,
			lacks:   held && lacksAttempt(st, suite, members),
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
		if run.AppID == contracts.GithubActionsAppID && !postedRun(run.Check) {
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
	starts := make(map[string]groupStarts, len(groups))
	for id, members := range groups {
		starts[id] = startsOf(runs, members)
	}
	replaced := make([]bool, len(runs))
	for oldID, old := range groups {
		for nextID := range groups {
			if oldID == nextID || !starts[nextID].after(starts[oldID]) || !replaces(suites[nextID], suites[oldID]) {
				continue
			}
			for _, i := range old {
				replaced[i] = true
			}
			break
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
	return next.whole && (old.whole || old.empty) && !next.lacks && !old.lacks && next.sourced() && next.path == old.path && next.event == old.event &&
		!old.began.IsZero() && next.began.After(old.began)
}

type groupStarts struct {
	first, last time.Time
	told, skips bool
}

func startsOf(runs []projectedRun, members []int) groupStarts {
	starts := groupStarts{told: true}
	for n, i := range members {
		start, begun := startOf(runs[i].Check)
		if !begun || runs[i].unresolved {
			return groupStarts{}
		}
		if n == 0 || start.Before(starts.first) {
			starts.first = start
		}
		if n == 0 || start.After(starts.last) {
			starts.last = start
		}
		starts.skips = starts.skips || classify(*runs[i].Check) == catSkipped
	}
	return starts
}

func (next groupStarts) after(old groupStarts) bool {
	return next.told && old.told && !next.skips && next.first.After(old.last)
}

func startOf(run *Check) (time.Time, bool) {
	if classify(*run) == catQueued {
		return time.Time{}, false
	}
	return readTime(run.StartedAt)
}

func waitsOnRun(runs []projectedRun) bool {
	return slices.ContainsFunc(runs, func(run projectedRun) bool { return !run.over && unfinished(run.Check) })
}

func lacksAResult(runs []projectedRun) bool {
	return slices.ContainsFunc(runs, func(run projectedRun) bool { return run.ended })
}

func unfinished(run *Check) bool {
	category := classify(*run)
	return category == catRunning || category == catQueued
}

func hasCheckRunID(runs []projectedRun) bool {
	return slices.ContainsFunc(runs, func(run projectedRun) bool { return run.CheckRunID > 0 })
}

func hashCurrentRuns(h hash.Hash, st State, runs []projectedRun) {
	for _, run := range runs {
		if hiddenMergeRun(st, run.Check) || (!run.unresolved && hashedByName(st, run.Check)) {
			continue
		}
		disposition := dispositionCurrent
		if run.unresolved {
			disposition = dispositionUnresolved
		}
		h.Write([]byte("current run\x00" + run.Name + "\x00" + strconv.FormatUint(uint64(run.CheckRunID), 10) + "\x00" + run.Status + "\x00" + run.Conclusion + "\x00" + disposition + "\x01"))
	}
}

func hiddenMergeRun(st State, run *Check) bool {
	if run.MergeWindow || run.MergeBot {
		return true
	}
	if run.Name != checknames.MergeWindowCheck && run.Name != checknames.MergeBotCheck || run.AppID == "" || run.AppID == st.Checks[run.Name].AppID {
		return false
	}
	_, held := st.ChecksByApp[run.Name][run.AppID]
	return !held
}

func hashedByName(st State, run *Check) bool {
	if st.Checks[run.Name].CheckRunID == run.CheckRunID {
		return true
	}
	held, found := st.ChecksByApp[run.Name][run.AppID]
	return found && run.AppID != contracts.GithubActionsAppID && held.CheckRunID == run.CheckRunID &&
		held.Status == run.Status && held.Conclusion == run.Conclusion
}

func supersededActionRuns(st State, view runView) map[checkRunID]bool {
	if len(view.superseded) == 0 {
		return nil
	}
	superseded := map[checkRunID]bool{}
	for run := range st.eachRun() {
		if run.AppID != contracts.GithubActionsAppID || run.CheckRunID == 0 {
			continue
		}
		if _, replaced := slices.BinarySearch(view.superseded, run.CheckRunID); replaced {
			superseded[run.CheckRunID] = true
		}
	}
	return superseded
}
