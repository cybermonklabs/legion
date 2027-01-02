//go:build testhooks

// search_as_of_walk_rules_test.go holds the rules of the walk's acceptance by which a search at a
// past time is held to main's (cutWalkRules, cutStageProblems), over what each side gives a meaning
// arm, and the controls that plant each rule's fault on a copy of the head's side and require the
// rule's checker to find it (cutControl). The tests of search_as_of_oracle_test.go run them over
// each case.
package search_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
	"github.com/cybermonklabs/legion/internal/contracts"
)

type cutRuleProblem struct {
	rule int
	text string
}

const cutFixtureFault = 0

type cutWalkSide struct {
	rows            []string
	eligible        map[string]int
	representatives map[string]string
}

func (s cutWalkSide) clone() cutWalkSide {
	return cutWalkSide{rows: slices.Clone(s.rows), eligible: s.eligible, representatives: maps.Clone(s.representatives)}
}

func (s cutWalkSide) representativeRows() []string {
	rows := make([]string, 0, len(s.representatives))
	for _, owner := range slices.Sorted(maps.Keys(s.representatives)) {
		rows = append(rows, s.representatives[owner])
	}
	return rows
}

type cutWalkRun struct {
	members []string
	owners  map[string]int
	crosses bool
}

func cutWalkRules(kind string, limit int, head, main cutWalkSide) []cutRuleProblem {
	headRuns, mainRuns := cutWalkRuns(head, limit), cutWalkRuns(main, limit)
	distances := slices.Collect(maps.Keys(headRuns))
	for distance := range mainRuns {
		if _, held := headRuns[distance]; !held {
			distances = append(distances, distance)
		}
	}
	slices.Sort(distances)
	var problems []cutRuleProblem
	found := func(rule int, format string, args ...any) {
		problems = append(problems, cutRuleProblem{rule: rule, text: fmt.Sprintf(format, args...)})
	}
	for _, distance := range distances {
		headRun, mainRun := headRuns[distance], mainRuns[distance]
		headMembers, mainMembers := cutWalkCounts(headRun.members), cutWalkCounts(mainRun.members)
		onlyHead, onlyMain := cutWalkMissing(headMembers, mainMembers), cutWalkMissing(mainMembers, headMembers)
		differ := len(onlyHead) > 0 || len(onlyMain) > 0
		if len(headRun.members) != len(mainRun.members) {
			found(1, "rule 1: the %s arm keeps %d windows at distance %s on the head's side and %d on main's; only the head's side keeps %q, only main's %q",
				kind, len(headRun.members), distance, len(mainRun.members), onlyHead, onlyMain)
		}
		if mainRun.crosses && len(mainRun.owners) > 1 {
			found(cutFixtureFault, "fixture fault: main's %s arm keeps a run of %d windows of %d owners at distance %s that crosses the limit of %d, which rule 4 would judge by an accident of main's sort; its owners: %v",
				kind, len(mainRun.members), len(mainRun.owners), distance, limit, mainRun.owners)
		}
		if !headRun.crosses && !mainRun.crosses {
			if differ {
				found(2, "rule 2: the %s arm's run at distance %s does not cross the limit of %d and holds other windows on each side; only the head's side keeps %q, only main's %q",
					kind, distance, limit, onlyHead, onlyMain)
			}
			continue
		}
		if len(headRun.members) != len(mainRun.members) {
			found(3, "rule 3: the %s arm's run at distance %s crosses the limit of %d and keeps %d windows on the head's side and %d on main's",
				kind, distance, limit, len(headRun.members), len(mainRun.members))
		}
		if !differ {
			continue
		}
		owners := make(map[string]int)
		for _, run := range []cutWalkRun{headRun, mainRun} {
			for owner, count := range run.owners {
				owners[owner] += count
			}
		}
		if len(owners) > 1 {
			found(4, "rule 4: the %s arm's run at distance %s crosses the limit of %d, has %d owners and holds other windows on each side; only the head's side keeps %q, only main's %q",
				kind, distance, limit, len(owners), onlyHead, onlyMain)
			continue
		}
		for owner := range owners {
			if head.representatives[owner] != main.representatives[owner] {
				found(3, "rule 3: the %s arm's run at distance %s crosses the limit of %d with the one owner %s and holds other windows on each side (only the head's side keeps %q, only main's %q), and that owner's representative window differs: the head's %s, main's %s",
					kind, distance, limit, owner, onlyHead, onlyMain, head.representatives[owner], main.representatives[owner])
			}
		}
	}
	return problems
}

func cutWalkAsCounted(t testing.TB, head, main cutWalkSide) cutWalkSide {
	t.Helper()
	const floor = 1 - searchkit.SearchMeaningFloorForTest
	read := func(text string) float64 {
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("read the distance %q: %v", text, err)
		}
		return value
	}
	margin := read(searchkit.SearchCopiedMarginForTest)
	exact, nearest := make(map[string]string, len(main.rows)), make(map[string]float64)
	for _, row := range main.rows {
		identity, distance := cutWalkWindow(row)
		exact[identity] = distance
		owner, at := cutWalkOwner(identity), read(distance)
		if held, ok := nearest[owner]; !ok || at < held {
			nearest[owner] = at
		}
	}
	best := math.Inf(1)
	if items := slices.Sorted(maps.Values(nearest)); len(items) >= contracts.SearchKindDepth {
		best = items[contracts.SearchKindDepth-1]
	}
	byCopy := func(copied, exact float64) bool { return exact > best && math.Abs(copied-exact) < margin }
	counted, held := head.clone(), make(map[string]bool, len(head.rows))
	for at, row := range counted.rows {
		identity, distance := cutWalkWindow(row)
		held[identity] = true
		if of, kept := exact[identity]; kept && byCopy(read(distance), read(of)) {
			counted.rows[at] = identity + ":" + of
		}
	}
	for _, row := range main.rows {
		if identity, distance := cutWalkWindow(row); !held[identity] && read(distance) > floor {
			counted.rows = append(counted.rows, row)
		}
	}
	for owner, row := range main.representatives {
		if own, kept := counted.representatives[owner]; kept && byCopy(1-cutWalkSimilarity(t, own), 1-cutWalkSimilarity(t, row)) {
			counted.representatives[owner] = row
		}
	}
	return counted
}

func cutWalkSimilarity(t testing.TB, representative string) float64 {
	t.Helper()
	var row struct {
		R float64 `json:"r"`
	}
	if err := json.Unmarshal([]byte(representative), &row); err != nil {
		t.Fatalf("read the similarity of %s: %v", representative, err)
	}
	return row.R
}

func TestAWindowThatOnlyCountsMayCarryTheDistanceOfItsCopy(t *testing.T) {
	t.Parallel()
	const windows, past, under = contracts.SearchKindDepth + 20, contracts.SearchKindDepth + 10, contracts.SearchKindDepth + 15
	distance := func(at int) float64 {
		if at >= under {
			return 0.8 + float64(at)/1000
		}
		return 0.1 + float64(at)/1000
	}
	side := func(moved map[int]float64, without ...int) cutWalkSide {
		made := cutWalkSide{eligible: map[string]int{}, representatives: map[string]string{}}
		for at := range windows {
			if slices.Contains(without, at) {
				continue
			}
			owner, d := fmt.Sprintf("message/%03d", at), distance(at)+moved[at]
			made.rows = append(made.rows, fmt.Sprintf("%s#b1:{b1}:%v", owner, d))
			if at < under {
				made.representatives[owner] = fmt.Sprintf(`{"id": %q, "r": %v}`, owner, 1-d)
			}
		}
		return made
	}
	main := side(nil)
	for _, c := range []struct {
		name  string
		head  cutWalkSide
		holds bool
	}{
		{"every window by its full vector", side(nil), true},
		{"a window past the best by its copy", side(map[int]float64{past: 0.001}), true},
		{"no window below the floor", side(nil, under, under+1, under+2, under+3, under+4), true},
		{"a window among the best by its copy", side(map[int]float64{50: 0.001}), false},
		{"a window past the best that is wrong by more than a copy", side(map[int]float64{past: 0.002}), false},
		{"a window above the floor left out", side(nil, past), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			counted := cutWalkAsCounted(t, c.head, main)
			problems := append(cutWalkRules("message", searchkit.SearchWindowCandidatesForTest, counted, main),
				cutStageProblems("representative windows", counted.representativeRows(), main.representativeRows())...)
			if (len(problems) == 0) != c.holds {
				t.Errorf("the rules hold: %t, want %t: %v", len(problems) == 0, c.holds, problems)
			}
		})
	}
}

func cutWalkRuns(side cutWalkSide, limit int) map[string]cutWalkRun {
	runs := make(map[string]cutWalkRun)
	for _, row := range side.rows {
		identity, distance := cutWalkWindow(row)
		run := runs[distance]
		if run.owners == nil {
			run.owners = make(map[string]int)
		}
		run.members = append(run.members, identity)
		run.owners[cutWalkOwner(identity)]++
		runs[distance] = run
	}
	full := len(side.rows) == limit
	for distance, run := range runs {
		run.crosses = full && len(run.members) < side.eligible[distance]
		runs[distance] = run
	}
	return runs
}

func cutWalkCrossing(side cutWalkSide, limit int) (string, cutWalkRun, bool) {
	runs := cutWalkRuns(side, limit)
	for _, distance := range slices.Sorted(maps.Keys(runs)) {
		if run := runs[distance]; run.crosses && len(run.owners) == 1 {
			return distance, run, true
		}
	}
	return "", cutWalkRun{}, false
}

func cutStageProblems(stage string, head, main []string) []cutRuleProblem {
	differ, first := 0, -1
	for at := range max(len(head), len(main)) {
		if cutRowAt(head, at) != cutRowAt(main, at) {
			differ++
			if first < 0 {
				first = at
			}
		}
	}
	if differ == 0 {
		return nil
	}
	return []cutRuleProblem{{rule: 5, text: fmt.Sprintf("rule 5: %s differs at %d rows, of %d on the head's side and %d on main's, the first at row %d: the head's %s, main's %s",
		stage, differ, len(head), len(main), first, cutRowAt(head, first), cutRowAt(main, first))}}
}

func cutRowAt(rows []string, at int) string {
	if at < len(rows) {
		return rows[at]
	}
	return "(end)"
}

func cutWalkWindow(row string) (identity, distance string) {
	at := strings.LastIndexByte(row, ':')
	if at < 0 {
		return row, ""
	}
	return row[:at], row[at+1:]
}

func cutWalkOwner(identity string) string {
	window, _, _ := strings.Cut(identity, ":")
	owner, _, _ := strings.Cut(window, "#")
	return owner
}

func cutWalkCounts(members []string) map[string]int {
	counts := make(map[string]int, len(members))
	for _, member := range members {
		counts[member]++
	}
	return counts
}

func cutWalkDistances(rows []string) map[string]int {
	counts := make(map[string]int)
	for _, row := range rows {
		_, distance := cutWalkWindow(row)
		counts[distance]++
	}
	return counts
}

func cutWalkMissing(want, got map[string]int) []string {
	var missing []string
	for _, member := range slices.Sorted(maps.Keys(want)) {
		switch short := want[member] - got[member]; {
		case short == 1:
			missing = append(missing, member)
		case short > 1:
			missing = append(missing, fmt.Sprintf("%s (%d times)", member, short))
		}
	}
	return missing
}

func cutWalkOrderBreaks(rows []string) []string {
	var breaks []string
	previous, previousText := math.Inf(-1), ""
	for at, row := range rows {
		_, text := cutWalkWindow(row)
		distance, _ := strconv.ParseFloat(text, 64)
		if distance < previous {
			breaks = append(breaks, fmt.Sprintf("row %d at %s after %s", at, text, previousText))
		}
		previous, previousText = distance, text
	}
	return breaks
}

type cutWalkArm struct {
	kind       string
	limit      int
	head, main cutWalkSide
	unlimited  []string
}

func cutStageHolds(t *testing.T, stage string, head, main []string) {
	t.Helper()
	problems := cutStageProblems(stage, head, main)
	for _, problem := range problems {
		t.Errorf("%s", problem.text)
	}
	if len(problems) > 0 {
		t.Logf("%s on the head's side: %s", stage, apitest.AsJSON(t, head))
		t.Logf("%s on main's side: %s", stage, apitest.AsJSON(t, main))
	}
}

func cutControl(t *testing.T, rule int, plant string, problems []cutRuleProblem) {
	t.Helper()
	found := make([]string, len(problems))
	for at, problem := range problems {
		if problem.rule == rule {
			t.Logf("the control of rule %d planted %s, and the checker found it: %s", rule, plant, problem.text)
			return
		}
		found[at] = problem.text
	}
	t.Errorf("the control of rule %d planted %s, and the checker found no problem of rule %d; it found %q", rule, plant, rule, found)
}

func cutControlTies(t *testing.T, arm cutWalkArm) {
	t.Helper()
	least, tie := math.Inf(1), ""
	for _, row := range arm.head.rows {
		_, text := cutWalkWindow(row)
		if distance, _ := strconv.ParseFloat(text, 64); distance < least {
			least, tie = distance, text
		}
	}
	if len(cutWalkRuns(arm.head, arm.limit)[tie].members) < 2 {
		t.Errorf("the %s arm's list on the head's side holds no tie group at its least distance %s: the controls of rules 1 and 2 have nothing to plant on", arm.kind, tie)
		return
	}
	member, beyond := -1, -1
	for at, row := range arm.head.rows {
		switch _, distance := cutWalkWindow(row); {
		case distance == tie && member < 0:
			member = at
		case distance != tie && beyond < 0:
			beyond = at
		}
	}
	if beyond < 0 {
		t.Errorf("the %s arm's list on the head's side holds no window beyond its tie group at %s: the controls of rules 1 and 2 have nothing to plant on", arm.kind, tie)
		return
	}
	memberIdentity, _ := cutWalkWindow(arm.head.rows[member])
	beyondIdentity, beyondDistance := cutWalkWindow(arm.head.rows[beyond])

	moved := arm.head.clone()
	moved.rows[member] = memberIdentity + ":" + beyondDistance
	cutControl(t, 1, fmt.Sprintf("the %s arm's window %s moved from distance %s to %s on the head's side", arm.kind, memberIdentity, tie, beyondDistance),
		cutWalkRules(arm.kind, arm.limit, moved, arm.main))

	swapped := arm.head.clone()
	swapped.rows[member], swapped.rows[beyond] = beyondIdentity+":"+tie, memberIdentity+":"+beyondDistance
	cutControl(t, 2, fmt.Sprintf("the %s arm's window %s of the tie group at distance %s swapped with %s at %s on the head's side", arm.kind, memberIdentity, tie, beyondIdentity, beyondDistance),
		cutWalkRules(arm.kind, arm.limit, swapped, arm.main))
}

func cutControlCrossing(t *testing.T, arm cutWalkArm) {
	t.Helper()
	distance, run, crossing := cutWalkCrossing(arm.head, arm.limit)
	if !crossing {
		t.Errorf("the %s arm's list on the head's side holds no run of one owner that crosses the limit of %d: the controls of rules 3 and 4 have nothing to plant on", arm.kind, arm.limit)
		return
	}
	owner, members := cutWalkOwner(run.members[0]), cutWalkCounts(run.members)
	kept := make(map[string]bool, len(arm.head.rows)+len(arm.main.rows))
	for _, row := range slices.Concat(arm.head.rows, arm.main.rows) {
		identity, _ := cutWalkWindow(row)
		kept[identity] = true
	}
	var substitute, stranger string
	for _, row := range arm.unlimited {
		identity, at := cutWalkWindow(row)
		if substitute == "" && at == distance && members[identity] == 0 {
			substitute = identity
		}
		if stranger == "" && !kept[identity] && cutWalkOwner(identity) != owner {
			stranger = identity
		}
	}
	if substitute == "" || stranger == "" {
		t.Errorf("main's %s arm without its limit holds no window at distance %s that the head's side does not keep (%q), or none that neither side keeps of an owner other than %s (%q): the controls of rules 3 and 4 have nothing to plant",
			arm.kind, distance, substitute, owner, stranger)
		return
	}
	first := slices.IndexFunc(arm.head.rows, func(row string) bool {
		_, at := cutWalkWindow(row)
		return at == distance
	})
	replaced, _ := cutWalkWindow(arm.head.rows[first])

	moved := arm.head.clone()
	moved.rows[first] = substitute + ":" + distance
	representative := moved.representatives[owner]
	var shown struct {
		WindowID string `json:"window_id"`
	}
	if err := json.Unmarshal([]byte(representative), &shown); err != nil {
		t.Fatalf("read the representative window of %s, %q: %v", owner, representative, err)
	}
	window, _, _ := strings.Cut(substitute, ":")
	moved.representatives[owner] = strings.Replace(representative, `"`+shown.WindowID+`"`, `"`+window+`"`, 1)
	if moved.representatives[owner] == representative {
		t.Errorf("the representative window of %s, %s, does not move to %s: the control of rule 3 plants nothing", owner, representative, window)
		return
	}
	cutControl(t, 3, fmt.Sprintf("the %s arm's window %s, which the head's side does not keep, in place of %s at distance %s, and %s's representative window moved to it, on the head's side",
		arm.kind, substitute, replaced, distance, owner), cutWalkRules(arm.kind, arm.limit, moved, arm.main))

	mixed := arm.head.clone()
	mixed.rows[first] = stranger + ":" + distance
	cutControl(t, 4, fmt.Sprintf("the %s arm's window %s, of another owner, in place of %s at distance %s on the head's side", arm.kind, stranger, replaced, distance),
		cutWalkRules(arm.kind, arm.limit, mixed, arm.main))
}

func cutControlPage(t *testing.T, page cutRoutedPage) {
	t.Helper()
	if len(page.head.Results) == 0 {
		t.Errorf("the %s holds no result on the head's side: the control of rule 5 has nothing to plant on", page.stage)
		return
	}
	planted := page.head
	planted.Results = slices.Clone(page.head.Results)
	planted.Results[0].Rank = math.Nextafter(planted.Results[0].Rank, math.Inf(1))
	cutControl(t, 5, fmt.Sprintf("the rank of the first result of the %s one float64 step higher on the head's side", page.stage),
		cutStageProblems(page.stage, cutResponseRows(t, planted), cutResponseRows(t, page.main)))
}
