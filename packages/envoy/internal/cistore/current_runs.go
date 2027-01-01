package cistore

import (
	"cmp"
	"hash"
	"iter"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type projectedRun struct {
	*Check
	unresolved bool
	over       bool
	ended      bool
	possible   []*Check
	undecided  *undecidedRun
}

type undecidedRun struct {
	listed  projectedRun
	current bool
}

func (r projectedRun) holds() bool {
	return !r.over && !r.ended && unfinished(r.Check)
}

type runView struct {
	runs              []projectedRun
	superseded        []checkRunID
	supersededActions map[checkRunID]bool
	acrossRuns        bool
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
	var undecided []*undecidedRun
	view := runView{}
	enter := func(possible []*Check, run projectedRun) {
		if len(possible) == 0 {
			selected = append(selected, run)
			return
		}
		run.possible = possible
		run.undecided = &undecidedRun{listed: run}
		undecided = append(undecided, run.undecided)
		for _, named := range possible {
			run.Check = named
			selected = append(selected, run)
		}
	}
	for _, run := range all {
		was, named := renamed[run.CheckRunID]
		if was.replaced {
			view.supersede(run)
			continue
		}
		if key, byName := replacementKey(run, run.Name); byName && !named {
			if i, held := newest[key]; held {
				view.supersede(selected[i].Check)
				selected[i].Check = run
				continue
			}
			newest[key] = len(selected)
		}
		if !jobRun(st, run) {
			enter(was.possible, projectedRun{Check: run, unresolved: was.conflicting || unlinkedRun(st, run)})
			continue
		}
		suite := suites[run.SuiteID]
		outside := suite.attempt > 1 && placedAttempt(st, run) != suite.attempt
		earlier := outside && suite.follows(st, run)
		if earlier && suite.whole {
			view.supersede(run)
			continue
		}
		over := suite.outlived(run) || earlier && unfinished(run)
		ended := !outside && suite.rerunEnded() && unfinished(run)
		enter(was.possible, projectedRun{Check: run, unresolved: outside || suite.doubted || over || was.conflicting, over: over, ended: ended})
	}
	sortRuns(selected)
	view.runs = selected[:0]
	for start := 0; start < len(selected); {
		end := start + 1
		for end < len(selected) && selected[end].Name == selected[start].Name {
			end++
		}
		current, replaced := currentOfName(suites, selected[start:end])
		for _, run := range current {
			if run.undecided == nil {
				view.runs = append(view.runs, run)
				continue
			}
			run.undecided.current = true
			run.undecided.listed.unresolved = run.undecided.listed.unresolved || run.unresolved
		}
		for _, run := range replaced {
			if run.undecided == nil {
				view.supersede(run.Check)
				view.acrossRuns = true
			}
		}
		start = end
	}
	for _, run := range undecided {
		if run.current {
			view.runs = append(view.runs, run.listed)
		} else {
			view.supersede(run.listed.Check)
			view.acrossRuns = true
		}
	}
	if len(undecided) > 0 {
		sortRuns(view.runs)
	}
	slices.Sort(view.superseded)
	return view
}

func (view *runView) supersede(run *Check) {
	view.superseded = append(view.superseded, run.CheckRunID)
	if run.AppID != contracts.GithubActionsAppID || run.CheckRunID == 0 {
		return
	}
	if view.supersededActions == nil {
		view.supersededActions = map[checkRunID]bool{}
	}
	view.supersededActions[run.CheckRunID] = true
}

func replacementKey(run *Check, name string) (key [3]string, byName bool) {
	if run.AppID == contracts.GithubActionsAppID {
		return [3]string{name, run.AppID, run.SuiteID}, postedRun(run) && run.SuiteID != ""
	}
	return [3]string{name, run.AppID}, run.AppID != ""
}

type renamedRun struct {
	conflicting bool
	replaced    bool
	possible    []*Check
}

func renamedRuns(st State, all []*Check) map[checkRunID]renamedRun {
	if len(all) == st.runCount() && !st.holdsRows() {
		return nil
	}
	copies := renamedCopies(st, all)
	if len(copies) == 0 {
		return nil
	}
	newest := map[[3]string]checkRunID{}
	for _, run := range all {
		if _, named := copies[run.CheckRunID]; named {
			continue
		}
		if key, byName := replacementKey(run, run.Name); byName {
			newest[key] = max(newest[key], run.CheckRunID)
		}
	}
	renamed := make(map[checkRunID]renamedRun, len(copies))
	for _, run := range all {
		held, named := copies[run.CheckRunID]
		if !named {
			continue
		}
		names := []string{run.Name}
		for _, copied := range held {
			if mayBeLastName(run, copied) && !slices.Contains(names, copied.Name) {
				names = append(names, copied.Name)
			}
		}
		was := renamedRun{
			conflicting: conflicting(held),
			replaced: !slices.ContainsFunc(names, func(name string) bool {
				key, byName := replacementKey(run, name)
				return !byName || newest[key] <= run.CheckRunID
			}),
		}
		if run.AppID == "" || mayBeJob(run) {
			for _, name := range names {
				was.possible = append(was.possible, underName(*run, held, name))
			}
		}
		renamed[run.CheckRunID] = was
	}
	return renamed
}

func underName(run Check, held []Check, name string) *Check {
	var named Check
	for _, copied := range held {
		if _, begun := startOf(&copied); begun && copied.Name == name && (named.StartedAt == "" || copyOrder(copied, named) > 0) {
			named = copied
		}
	}
	run.Name, run.StartedAt = name, cmp.Or(named.StartedAt, run.StartedAt)
	return &run
}

func conflicting(held []Check) bool {
	last := slices.MaxFunc(held, copyOrder)
	return slices.ContainsFunc(held, func(copied Check) bool {
		_, dated := readTime(copied.ObservedAt)
		return copied.Conclusion != last.Conclusion && (progressOrder(copied, last) == 0 || endUnknown(copied) || !dated && copied.Name != last.Name)
	})
}

func endUnknown(run Check) bool {
	return run.Status == "completed" && run.CompletedAt == "" && (run.ObservedAt == "" || sameInstant(run.ObservedAt, run.StartedAt))
}

func renamedCopies(st State, all []*Check) map[checkRunID][]Check {
	renamed := map[checkRunID][]Check{}
	for copied := range st.copies() {
		if run := runOf(all, copied.CheckRunID); run != nil && mayBeLastName(run, copied) {
			renamed[run.CheckRunID] = nil
		}
	}
	if len(renamed) == 0 {
		return nil
	}
	for copied := range st.copies() {
		if held, asked := renamed[copied.CheckRunID]; asked {
			renamed[copied.CheckRunID] = append(held, copied)
		}
	}
	return renamed
}

func mayBeLastName(run *Check, copied Check) bool {
	_, dated := readTime(copied.ObservedAt)
	return copied.Name != run.Name && (!dated || progressOrder(copied, *run) >= 0 || endUnknown(copied))
}

func (s State) copies() iter.Seq[Check] {
	return func(yield func(Check) bool) {
		for run := range s.eachRun() {
			if !yield(run) {
				return
			}
		}
		for name := range s.rowNames() {
			for _, run := range rowRuns(s, name) {
				if !yield(run) {
					return
				}
			}
		}
	}
}

func storedRuns(st State) []*Check {
	runs := distinctRuns(st)
	loose := looseAmong(st, runs)
	if len(loose) == 0 {
		return runs
	}
	runs = slices.DeleteFunc(runs, func(run *Check) bool {
		return slices.ContainsFunc(loose, func(newer Check) bool { return newer.CheckRunID == run.CheckRunID })
	})
	runs = append(runs, pointersTo(loose)...)
	slices.SortFunc(runs, checkOrderByID)
	return runs
}

func looseRuns(st State) []Check {
	if !st.holdsRows() {
		return nil
	}
	return looseAmong(st, distinctRuns(st))
}

func looseAmong(st State, listed []*Check) []Check {
	var rows []Check
	for name := range st.rowNames() {
		for _, run := range rowRuns(st, name) {
			if held := runOf(listed, run.CheckRunID); held != nil {
				if !newerResult(run, *held) {
					continue
				}
				run.MergeWindow, run.MergeBot = held.MergeWindow, held.MergeBot
				run = run.placedBy(*held)
			}
			rows = append(rows, run)
		}
	}
	slices.SortStableFunc(rows, func(a, b Check) int { return cmp.Compare(a.Name, b.Name) })
	var loose []Check
	for _, run := range rows {
		i := slices.IndexFunc(loose, func(kept Check) bool { return kept.CheckRunID == run.CheckRunID })
		if i < 0 {
			loose = append(loose, run)
			continue
		}
		if newerResult(run, loose[i]) {
			run, loose[i] = loose[i], run
		}
		loose[i] = loose[i].placedBy(run)
	}
	return loose
}

func runOf(runs []*Check, id checkRunID) *Check {
	i, found := slices.BinarySearchFunc(runs, id, func(run *Check, id checkRunID) int { return cmp.Compare(run.CheckRunID, id) })
	if !found || id == 0 {
		return nil
	}
	return runs[i]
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
	for _, run := range [2]CIOKRun{{ConcludedRun: check.Concluded}, check.BeforeCIOKEnd} {
		for i := range runs {
			if runs[i].CheckRunID == run.CheckRunID {
				runs[i].URL = cmp.Or(runs[i].URL, run.URL)
			}
		}
		if run.CheckRunID != 0 {
			runs = append(runs, Check{Name: name, CheckRunID: run.CheckRunID, URL: run.URL, Status: "completed", Conclusion: run.Conclusion, StartedAt: run.StartedAt, ObservedAt: run.ObservedAt})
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

func joinedCopies(copies []Check) []*Check {
	runs := pointersTo(copies)
	slices.SortFunc(runs, func(a, b *Check) int {
		if byID := checkOrderByID(a, b); byID != 0 {
			return byID
		}
		return cmp.Compare(a.Name, b.Name)
	})
	kept := runs[:0]
	for _, run := range runs {
		if n := len(kept); n > 0 && run.CheckRunID != 0 && kept[n-1].CheckRunID == run.CheckRunID {
			*kept[n-1] = kept[n-1].placedBy(*run)
		} else {
			kept = append(kept, run)
		}
	}
	return kept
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
	kept := joinedCopies(all)
	for name := range st.rowNames() {
		for _, row := range rowRuns(st, name) {
			if run := runOf(kept, row.CheckRunID); run != nil {
				*run = run.placedBy(row)
			}
		}
	}
	for _, run := range kept {
		if run.AppID == "" && knownJob(st, run) {
			run.AppID = contracts.GithubActionsAppID
		}
	}
	return kept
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
		if run.AppID == contracts.GithubActionsAppID && run.SuiteID != "" {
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

func currentOfName(suites map[string]actionsSuite, runs []projectedRun) (current, superseded []projectedRun) {
	if len(runs) == 1 {
		return runs, nil
	}
	groups := map[string][]int{}
	for i, run := range runs {
		if mayBeJob(run.Check) {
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
	for _, id := range replacedSuites(suites, starts) {
		for _, i := range groups[id] {
			replaced[i] = true
		}
	}
	current = make([]projectedRun, 0, len(runs))
	for i, run := range runs {
		if replaced[i] {
			superseded = append(superseded, run)
		} else {
			current = append(current, run)
		}
	}
	return current, superseded
}

func replacedSuites(suites map[string]actionsSuite, starts map[string]groupStarts) (replaced []string) {
	type workflow struct{ path, event string }
	type replacement struct{ began, latestFirst time.Time }
	replacements := map[workflow][]replacement{}
	for id, start := range starts {
		if suite := suites[id]; suite.whole && !suite.lacks && suite.sourced() && start.told && start.named && !start.skips {
			of := workflow{suite.path, suite.event}
			replacements[of] = append(replacements[of], replacement{suite.began, start.first})
		}
	}
	for _, next := range replacements {
		slices.SortFunc(next, func(a, b replacement) int { return b.began.Compare(a.began) })
		for i := 1; i < len(next); i++ {
			if next[i-1].latestFirst.After(next[i].latestFirst) {
				next[i].latestFirst = next[i-1].latestFirst
			}
		}
	}
	for id, start := range starts {
		suite := suites[id]
		if !start.told || !(suite.whole || suite.empty) || suite.lacks || suite.began.IsZero() {
			continue
		}
		next := replacements[workflow{suite.path, suite.event}]
		later, _ := slices.BinarySearchFunc(next, suite.began, func(run replacement, began time.Time) int { return began.Compare(run.began) })
		if later > 0 && next[later-1].latestFirst.After(start.last) {
			replaced = append(replaced, id)
		}
	}
	return replaced
}

type groupStarts struct {
	first, last time.Time
	told, skips bool
	named       bool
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
		starts.named = starts.named || runs[i].undecided == nil
	}
	return starts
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
	if run.Name != checknames.MergeWindowCheck && run.Name != checknames.MergeBotCheck {
		return false
	}
	if _, held := st.ChecksByApp[run.Name][run.AppID]; held || run.AppID == "" || run.AppID == st.Checks[run.Name].AppID {
		return false
	}
	stored, listed := st.listed(run.CheckRunID)
	return !listed || stored.AppID != ""
}

func hashedByName(st State, run *Check) bool {
	if st.Checks[run.Name].CheckRunID == run.CheckRunID {
		return true
	}
	held, found := st.ChecksByApp[run.Name][run.AppID]
	return found && run.AppID != contracts.GithubActionsAppID && held.CheckRunID == run.CheckRunID &&
		held.Status == run.Status && held.Conclusion == run.Conclusion
}
