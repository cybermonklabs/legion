package daemon

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

type rankBotIssue struct {
	Name       string
	Project    string
	Level      int
	Place      int
	Pull       int
	WaitedOnBy string
}

type rankBotEdit struct {
	Name  string
	Level int
}

type rankBotFixture struct {
	Filed []rankBotIssue
	Want  []string
	Edits []rankBotEdit
}

var readersBotFixture = rankBotFixture{
	Filed: []rankBotIssue{
		{Name: "G2", Project: "A", Level: 1, Place: 20, Pull: 1},
		{Name: "E", Project: "B", Level: 2, Place: 90, Pull: 2, WaitedOnBy: "T"},
		{Name: "G3", Project: "B", Level: 2, Place: 30, Pull: 3},
		{Name: "G1", Project: "A", Level: 3, Place: 10, Pull: 4},
		{Name: "T", Project: "A", Level: 2, Place: 5},
	},
	Want:  []string{"E", "G1", "G2", "G3"},
	Edits: []rankBotEdit{{Name: "G1", Level: 1}, {Name: "G2", Level: 3}},
}

type rankBotRuleHit struct {
	Family, Tie, At string
}

func rankBotRules(fx rankBotFixture) []rankBotRuleHit {
	byName := map[string]rankBotIssue{}
	created, key := map[string]int{}, rankBotKeyNumbers(fx)
	var pulls, projects []string
	for i, issue := range fx.Filed {
		byName[issue.Name] = issue
		created[issue.Name] = i
		if !slices.Contains(projects, issue.Project) {
			projects = append(projects, issue.Project)
		}
		if issue.Pull != 0 {
			pulls = append(pulls, issue.Name)
		}
	}
	slices.Sort(projects)
	effective := maps.Clone(created)
	for _, issue := range fx.Filed {
		if issue.WaitedOnBy != "" {
			effective[issue.Name] = created[issue.WaitedOnBy]
		}
	}
	rank := map[string]int{}
	for i, name := range fx.Want {
		rank[name] = i
	}
	levels := map[string]int{}
	for _, issue := range fx.Filed {
		levels[issue.Name] = issue.Level
	}
	pull := func(n string) int { return byName[n].Pull }
	place := func(n string) int { return byName[n].Place }
	ties := []struct {
		name string
		of   func(string) int
	}{
		{"rank", func(n string) int { return rank[n] }},
		{"number+", pull},
		{"number-", func(n string) int { return -pull(n) }},
		{"created+", func(n string) int { return created[n] }},
		{"created-", func(n string) int { return -created[n] }},
		{"place", place},
	}
	keys := []struct {
		name string
		of   func(string) []int
	}{
		{"number", func(n string) []int { return []int{pull(n)} }},
		{"own-created", func(n string) []int { return []int{created[n]} }},
		{"eff-created", func(n string) []int { return []int{effective[n]} }},
		{"own-place", func(n string) []int { return []int{place(n)} }},
		{"key", func(n string) []int { return []int{slices.Index(projects, byName[n].Project), key[n]} }},
		{"key-number", func(n string) []int { return []int{key[n]} }},
		{"level", func(n string) []int { return []int{levels[n]} }},
	}
	sorted := func(by func(string) []int, dir int, tie func(string) int) []string {
		out := slices.Clone(pulls)
		slices.SortStableFunc(out, func(x, y string) int {
			bx, byY := by(x), by(y)
			for i := range bx {
				if c := dir*bx[i] - dir*byY[i]; c != 0 {
					return c
				}
			}
			return tie(x) - tie(y)
		})
		return out
	}
	turns := func(first int, tie func(string) int) []string {
		queues := make([][]string, len(projects))
		for i, p := range projects {
			for _, n := range pulls {
				if byName[n].Project == p {
					queues[i] = append(queues[i], n)
				}
			}
			slices.SortStableFunc(queues[i], func(x, y string) int { return tie(x) - tie(y) })
		}
		var out []string
		for len(out) < len(pulls) {
			for i := range projects {
				q := &queues[(first+i)%len(projects)]
				if len(*q) > 0 {
					out = append(out, (*q)[0])
					*q = (*q)[1:]
				}
			}
		}
		return out
	}
	sign := map[int]string{1: "+", -1: "-"}
	var hits []rankBotRuleHit
	check := func(at, family, tie string, order []string) {
		if slices.Equal(order, fx.Want) {
			hits = append(hits, rankBotRuleHit{Family: family, Tie: tie, At: at})
		}
	}
	raised := map[string]bool{}
	judge := func(at string, edited []rankBotEdit) {
		for _, t := range ties {
			for _, k := range keys {
				for _, dir := range []int{1, -1} {
					check(at, k.name+sign[dir], t.name, sorted(k.of, dir, t.of))
				}
			}
			for i, p := range projects {
				check(at, "project-"+p+"-first", t.name, sorted(func(n string) []int {
					if byName[n].Project == p {
						return []int{0}
					}
					return []int{1}
				}, 1, t.of))
				check(at, "project-turns-"+p, t.name, turns(i, t.of))
			}
		}
		for _, e := range edited {
			kind := "lowered"
			if raised[e.Name] {
				kind = "raised"
			}
			rest := slices.DeleteFunc(slices.Clone(fx.Want), func(n string) bool { return n == e.Name })
			check(at, kind+"-"+e.Name+"-first", "", append([]string{e.Name}, rest...))
			check(at, kind+"-"+e.Name+"-last", "", append(rest, e.Name))
		}
	}
	judge("the first group", nil)
	for i, e := range fx.Edits {
		raised[e.Name] = e.Level < levels[e.Name]
		levels[e.Name] = e.Level
		judge(fmt.Sprintf("after %s=P%d", e.Name, e.Level), fx.Edits[:i+1])
	}
	return hits
}

func rankBotKeyNumbers(fx rankBotFixture) map[string]int {
	numbers, perProject := map[string]int{}, map[string]int{}
	for _, issue := range fx.Filed {
		perProject[issue.Project]++
		numbers[issue.Name] = perProject[issue.Project]
	}
	return numbers
}

func rankBotFamilies(hits []rankBotRuleHit) []string {
	families := map[string]bool{}
	for _, h := range hits {
		families[h.Family] = true
	}
	return slices.Sorted(maps.Keys(families))
}

// TestRankBotFixtureDefeatsEverySimpleRule fails when a simple rule over what the merge bot can read
// orders the c-rank-readers-bot step's pull requests as Dispatch does, at the first group or after an
// edit: a bot that sorted by that rule would pass the step.
func TestRankBotFixtureDefeatsEverySimpleRule(t *testing.T) {
	t.Parallel()
	if hits := rankBotRules(readersBotFixture); len(hits) > 0 {
		t.Fatalf("these rules order the step's pull requests as Dispatch does, so a bot that sorts by any of them passes c-rank-readers-bot: %+v", hits)
	}
}

// TestRankBotRulesFindPlantedFixtures runs rankBotRules over three planted fixtures, each of which
// some simple rules order as Want, and requires exactly the families each lets through. Each has G1,
// G2 and G3 at places 10, 20 and 30, and E at place 90, waited on by T of A at place 5, filed last.
func TestRankBotRulesFindPlantedFixtures(t *testing.T) {
	t.Parallel()
	alternating := []rankBotIssue{
		{Name: "G2", Project: "B", Level: 1, Place: 20, Pull: 1},
		{Name: "E", Project: "B", Level: 2, Place: 90, Pull: 2, WaitedOnBy: "T"},
		{Name: "G3", Project: "A", Level: 2, Place: 30, Pull: 3},
		{Name: "G1", Project: "A", Level: 3, Place: 10, Pull: 4},
		{Name: "T", Project: "A", Level: 2, Place: 5},
	}
	for _, c := range []struct {
		name string
		fx   rankBotFixture
		want []string
	}{
		{"descending sorts", rankBotFixture{
			Filed: []rankBotIssue{
				{Name: "G3", Project: "A", Level: 1, Place: 30, Pull: 1},
				{Name: "G2", Project: "B", Level: 2, Place: 20, Pull: 2},
				{Name: "G1", Project: "A", Level: 3, Place: 10, Pull: 3},
				{Name: "E", Project: "B", Level: 3, Place: 90, Pull: 4, WaitedOnBy: "T"},
				{Name: "T", Project: "A", Level: 2, Place: 5},
			},
			Want: []string{"E", "G1", "G2", "G3"},
		}, []string{"eff-created-", "key-number-", "level-", "number-", "own-created-", "project-turns-B"}},
		{"edits at the ends", rankBotFixture{
			Filed: alternating,
			Want:  []string{"E", "G1", "G2", "G3"},
			Edits: []rankBotEdit{{Name: "G3", Level: 1}, {Name: "E", Level: 3}},
		}, []string{"key-number-", "level-", "lowered-E-first", "project-turns-B", "raised-G3-last"}},
		{"alternating projects", rankBotFixture{
			Filed: alternating,
			Want:  []string{"E", "G1", "G2", "G3"},
			Edits: []rankBotEdit{{Name: "G1", Level: 1}, {Name: "G2", Level: 3}},
		}, []string{"key-number-", "project-turns-B"}},
	} {
		if got := rankBotFamilies(rankBotRules(c.fx)); !slices.Equal(got, c.want) {
			t.Errorf("the %s fixture lets through %v, want %v", c.name, got, c.want)
		}
	}
}
