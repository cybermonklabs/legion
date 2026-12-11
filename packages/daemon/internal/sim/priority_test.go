package sim

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// place is one issue of a line as these tests write it: its key, the priority admission reads
// for it, its own board rank, the tree root standing above it with that root's rank, whether
// its work came back to the line and the moment its next start fell due, and the issues whose
// start waits on it, each of them a place of its own.
type place struct {
	key      string
	priority string
	rank     string
	root     string
	rootRank string
	returned bool
	due      string
	blocking []place
}

// state is the place as a priority rule reads it: an issue of the project its key names,
// standing in a tree of its own where the place names no other root.
func (p place) state(t *testing.T) IssueState {
	t.Helper()
	root, rootRank := p.root, p.rootRank
	if root == "" {
		root, rootRank = p.key, p.rank
	}
	state := IssueState{
		Key: p.key, Project: projectOf(p.key), Priority: p.priority, Rank: p.rank,
		Root: root, RootRank: rootRank, Returned: p.returned, Due: moment(t, p.due),
	}
	for _, waiter := range p.blocking {
		state.Blocking = append(state.Blocking, waiter.state(t))
	}
	return state
}

// projectOf is the project of an issue key: what stands before its number.
func projectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

// requireOrder fails t where the rule that name picks does not put the line in the order want
// gives, naming both orders.
func requireOrder(t *testing.T, name string, line []place, want []string) {
	t.Helper()
	rule, err := Pick[PriorityRule](Rules, Priority, name)
	if err != nil {
		t.Fatalf("the priority rule %s: %v", name, err)
	}
	states := make([]IssueState, 0, len(line))
	for _, each := range line {
		states = append(states, each.state(t))
	}
	got := make([]string, 0, len(states))
	for _, state := range rule.Order(states) {
		got = append(got, state.Key)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s puts the line in the order %v; want %v", name, got, want)
	}
}

// The `rank` rule is the line of the recorded releases, which bands no priority: the work that
// came back stands first, oldest first, and the work that never started after it, by its tree
// root's board rank and then by its own.
func TestTheRankRuleIsTheRecordedReleasesLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		line []place
		want []string
	}{
		{
			name: "the work that came back stands before work that never started",
			line: []place{
				{key: "ACME-1", rank: "a"},
				{key: "ACME-2", rank: "z", returned: true, due: "10:00"},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			name: "the work that came back stands oldest first, a tie falling to the key",
			line: []place{
				{key: "ACME-1", rank: "a", returned: true, due: "11:00"},
				{key: "ACME-2", rank: "z", returned: true, due: "09:30"},
				{key: "ACME-3", rank: "m", returned: true, due: "09:30"},
			},
			want: []string{"ACME-2", "ACME-3", "ACME-1"},
		},
		{
			name: "work that never started stands by its tree root's rank and then its own",
			line: []place{
				{key: "ACME-1", rank: "b", root: "ACME-9", rootRank: "z"},
				{key: "ACME-2", rank: "y", root: "ACME-8", rootRank: "a"},
				{key: "ACME-3", rank: "a", root: "ACME-9", rootRank: "z"},
			},
			want: []string{"ACME-2", "ACME-3", "ACME-1"},
		},
		{
			name: "no priority bands the line",
			line: []place{
				{key: "ACME-1", priority: "P3", rank: "a"},
				{key: "ACME-2", priority: "P0", rank: "b"},
			},
			want: []string{"ACME-1", "ACME-2"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOrder(t, "rank", row.line, row.want)
		})
	}
}

// The `priority-first` rule bands that line by the priority admission reads of each issue — the
// one Dispatch resolves for it, else its own — P0 first and the issues with none last, and
// keeps the recorded releases' line within each band.
func TestThePriorityFirstRuleBandsByResolvedPriority(t *testing.T) {
	t.Parallel()
	t.Run("the bands", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name string
			line []place
			want []string
		}{
			{
				name: "P0 stands first and the issues with no priority last",
				line: []place{
					{key: "ACME-1", rank: "a"},
					{key: "ACME-2", priority: "P3", rank: "b"},
					{key: "ACME-3", priority: "P0", rank: "c"},
					{key: "ACME-4", priority: "P2", rank: "d"},
					{key: "ACME-5", priority: "P1", rank: "e"},
				},
				want: []string{"ACME-3", "ACME-5", "ACME-4", "ACME-2", "ACME-1"},
			},
			{
				name: "within a band the recorded releases' line stands",
				line: []place{
					{key: "ACME-1", priority: "P1", rank: "z"},
					{key: "ACME-2", priority: "P1", rank: "a", returned: true, due: "10:00"},
					{key: "ACME-3", priority: "P0", rank: "y"},
					{key: "ACME-4", priority: "P1", rank: "b"},
				},
				want: []string{"ACME-3", "ACME-2", "ACME-4", "ACME-1"},
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				requireOrder(t, "priority-first", row.line, row.want)
			})
		}
	})

	// The band is the priority admission reads, which is the one Dispatch resolved for the
	// issue where the window holds one: ACME-2 carries no priority of its own and Dispatch
	// resolved P0 for it, so it starts before ACME-1, whose own priority is P1, though the
	// board ranks the other way. Under `rank`, which bands no priority, the board decides.
	t.Run("the priority the line reads", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			rule string
			want map[string]IssueResult
		}{
			{
				rule: "priority-first",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
					"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
				},
			},
			{
				rule: "rank",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
					"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
				},
			},
		} {
			t.Run(row.rule, func(t *testing.T) {
				t.Parallel()
				own := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00"))
				own.Priority = []window.PriorityAt{{At: at(t, "09:00"), Priority: "P1"}}
				own.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "a"}}
				resolved := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
				resolved.ResolvedPriority = []window.ResolvedAt{{At: at(t, "09:00"), Priority: "P0", Recorded: true}}
				resolved.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "b"}}
				// Release 20.42.5's rule started no issue outside the cap, so the cap of one
				// decides which of the two starts first and the line's order alone moves it.
				got := runFixture(t, fixtureWindow(t, 1, own, resolved), Options{
					Admission: "legion-v20.42.5+cap=1", Merge: "recorded", Priority: row.rule, Seed: 1,
				})
				requireIssues(t, got, row.want)
			})
		}
	})
}

// The delivery rank rules model the decision Dispatch makes for the daemon's waiting line. The
// daemon's module cannot import the package that makes it, so the simulator holds a model of
// its own, ported from `packages/envoy/internal/dispatch/deliveryrank` of cybermonklabs/legion
// at commit 2317e7a5be98f74b7e1dfda216e598eb761801f3 and at commit
// 4c2702990d0b1e1e46245da8c437d565a51ac9f4, the head of that work when this was written: the
// package stands unchanged between the two commits, each of its files one and the same blob, so
// the port follows both. Each row of that package's own tests is ported below, named by the
// row it ports, except these:
//
//   - "same issue" of TestCompare, an issue read against itself, which a line holding one
//     entry of each issue never holds.
//   - "board-only lender does not raise band" of TestBandOf, the `BOARD-1` rank of
//     TestStartOrderExactSubset and the `incomparable` and `betterOther` ranks of
//     TestNormalizeAndAbove: each is a rank of a project that ranks by board rank alone beside
//     a subject whose project ranks by priority first. A window records no project's setting,
//     so the simulator reads the project it runs under the setting the run's rule names and
//     every other project under priority first, the setting of a project that never set one
//     (the delivery rank setting's spec, version 8, R5). Each of those rows that needs a rank
//     with no order against another is ported with a rank of another project at the same
//     priority, which the same rules leave incomparable; and the fact of "one rank must
//     outrank every member", that a rank above one member of a set does not put its issue
//     above the set, is held by the rows porting TestStartOrderExactSubset.
//
// TestParseSetting is held by the rule names themselves, which the registry refuses outside
// the list it holds.

// A start prerequisite — the target of a `blocked_by` link — ranks at least as high as each
// issue it blocks, through every unfinished link of the chain, and its own rank never falls.
func TestADeliveryRankPrerequisiteTakesTheRankOfTheIssuesItBlocks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		line []place
		want []string
	}{
		{
			// Ports "foreign priority raises band" of TestBandOf: the P1 rank of the issue
			// waiting on ACME-1 bands it P1, above the P2 issue it would otherwise stand under.
			name: "a prerequisite stands in the band of the work it blocks",
			line: []place{
				{key: "ACME-1", priority: "P3", rank: "a", blocking: []place{{key: "OTHERA-1", priority: "P1", rank: "a"}}},
				{key: "ACME-2", priority: "P2", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "with nothing waiting on it the prerequisite keeps its own band",
			line: []place{
				{key: "ACME-1", priority: "P3", rank: "a"},
				{key: "ACME-2", priority: "P2", rank: "a"},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			// Ports "transitive inheritance and duplicates" of TestNormalizeAndAbove: ACME-1
			// takes ACME-3's P1 rank through ACME-2, and holds it once.
			name: "the rank passes through every unfinished link of a chain",
			line: []place{
				{key: "ACME-1", priority: "P3", rank: "a", blocking: []place{
					{key: "ACME-2", priority: "P2", rank: "b", blocking: []place{{key: "ACME-3", priority: "P1", rank: "c"}}},
				}},
				{key: "ACME-4", priority: "P2", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-4"},
		},
		{
			// Ports "cross-project higher priority" of TestCompare: the higher priority of
			// another project's issue ranks above, whatever the board ranks say.
			name: "a rank of another project at a higher priority raises the prerequisite",
			line: []place{
				{key: "ACME-1", priority: "P2", rank: "a"},
				{key: "ACME-2", priority: "P2", rank: "z", blocking: []place{{key: "OTHERA-1", priority: "P0", rank: "z"}}},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			// Ports "cross-project priority above none" of TestCompare, through a lent rank: a
			// priority of another project stands above an issue Dispatch resolves none for.
			name: "a rank of another project stands above an issue with no priority",
			line: []place{
				{key: "ACME-1", rank: "a"},
				{key: "ACME-2", rank: "z", blocking: []place{{key: "OTHERA-1", priority: "P3", rank: "z"}}},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			name: "a lent rank never lowers the prerequisite's own",
			line: []place{
				{key: "ACME-1", priority: "P0", rank: "z", blocking: []place{{key: "ACME-2", priority: "P3", rank: "a"}}},
				{key: "ACME-3", priority: "P1", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-3"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOrder(t, "delivery-rank", row.line, row.want)
		})
	}
}

// Under the delivery rank decision each new start takes its own board place, never its tree
// root's, and where no effective rank stands above another the own board place and then the
// issue key decide.
func TestADeliveryRankChildWaitsByItsOwnBoardPlace(t *testing.T) {
	t.Parallel()
	children := []place{
		{key: "ACME-1", priority: "P1", rank: "z", root: "ACME-8", rootRank: "a"},
		{key: "ACME-2", priority: "P1", rank: "a", root: "ACME-9", rootRank: "z"},
	}
	for _, row := range []struct {
		name string
		rule string
		line []place
		want []string
	}{
		{
			name: "a child stands by its own board place",
			rule: "delivery-rank", line: children,
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			name: "the recorded releases' line stands by the tree root's place instead",
			rule: "rank", line: children,
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			// Ports the `priority_first` row of TestBuildAnswer: the work that came back stands
			// first in each band, in the line's own order, and the new starts by board place.
			name: "each band holds the work that came back and then the new starts",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-1", priority: "P1", rank: "a", returned: true, due: "10:00"},
				{key: "ACME-2", priority: "P1", rank: "e"},
				{key: "ACME-3", priority: "P1", rank: "b", returned: true, due: "09:00"},
				{key: "ACME-4", priority: "P0", rank: "c"},
				{key: "ACME-5", priority: "P1", rank: "d"},
				{key: "ACME-6", priority: "P3", rank: "f", returned: true, due: "09:30"},
				{key: "ACME-7", rank: "g"},
			},
			want: []string{"ACME-4", "ACME-3", "ACME-1", "ACME-5", "ACME-2", "ACME-6", "ACME-7"},
		},
		{
			// Ports "numeric suffix within same prefix" of TestStartOrderKeyTieBreak.
			name: "keys of one project with one board place stand by their numbers",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-100", priority: "P1", rank: "a"},
				{key: "ACME-11", priority: "P1", rank: "a"},
				{key: "ACME-2", priority: "P1", rank: "a"},
			},
			want: []string{"ACME-2", "ACME-11", "ACME-100"},
		},
		{
			// Ports "whole key across prefixes" of TestStartOrderKeyTieBreak, and
			// "cross-project equal priority" of TestCompare: two projects at one priority have
			// no order, so the whole key in byte order decides.
			name: "keys of two projects stand by the whole key",
			rule: "delivery-rank",
			line: []place{
				{key: "OTHERA-1", priority: "P1", rank: "a"},
				{key: "ACME-10", priority: "P1", rank: "z"},
			},
			want: []string{"ACME-10", "OTHERA-1"},
		},
		{
			// Ports "cross-project equal priority" of TestCompare through a lent rank: the rank
			// ACME-1 takes from another project at its own priority puts it above nothing, so
			// ACME-2's better board place stands first.
			name: "a lent rank with no order puts its prerequisite above nothing",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-1", priority: "P2", rank: "z", blocking: []place{{key: "OTHERA-1", priority: "P2", rank: "a"}}},
				{key: "ACME-2", priority: "P2", rank: "m"},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			// Ports the "full set" row of TestStartOrderExactSubset, with ACME-3's incomparable
			// rank taken from another project at its own priority: ACME-1 stands above ACME-2
			// alone, and ACME-3, which nothing stands above and whose own board place is the
			// best of the two left, goes first.
			name: "a rank that outranks one member of a set does not outrank the set",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-1", priority: "P2", rank: "z", blocking: []place{{key: "ACME-4", priority: "P2", rank: "A"}}},
				{key: "ACME-2", priority: "P2", rank: "a"},
				{key: "ACME-3", priority: "P2", rank: "m", blocking: []place{{key: "OTHERA-1", priority: "P2", rank: "a"}}},
			},
			want: []string{"ACME-3", "ACME-1", "ACME-2"},
		},
		{
			// Ports the "without X" row of the same test, its negative control: the same two
			// issues without ACME-1 stand in the other order, so the order of a set is the
			// set's own and not a filtering of the whole board.
			name: "the same set without the issue that outranks one of them",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-2", priority: "P2", rank: "a"},
				{key: "ACME-3", priority: "P2", rank: "m", blocking: []place{{key: "OTHERA-1", priority: "P2", rank: "a"}}},
			},
			want: []string{"ACME-2", "ACME-3"},
		},
		{
			// Ports "priority before board" of TestCompare.
			name: "the priority stands before the board place",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-1", priority: "P0", rank: "z"},
				{key: "ACME-2", priority: "P1", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			// Ports "board breaks equal priority" of TestCompare.
			name: "the board place breaks one priority",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-1", priority: "P2", rank: "A"},
				{key: "ACME-2", priority: "P2", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			// Ports "none below priority" of TestCompare.
			name: "an issue with no priority stands below P3",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-1", rank: "a"},
				{key: "ACME-2", priority: "P3", rank: "z"},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			// Ports "same rank" of TestCompare: two ranks that compare the same put neither
			// issue above the other, so the keys decide.
			name: "two issues of one rank stand by their keys",
			rule: "delivery-rank",
			line: []place{
				{key: "ACME-2", rank: "a"},
				{key: "ACME-1", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			// Ports "cross-project both without priority" of TestCompare.
			name: "two projects with no priority stand by their keys",
			rule: "delivery-rank",
			line: []place{
				{key: "OTHERA-1", rank: "a"},
				{key: "ACME-10", rank: "z"},
			},
			want: []string{"ACME-10", "OTHERA-1"},
		},
		{
			// Ports "empty input has no bands" of TestBuildAnswer.
			name: "a line of no issues stands empty",
			rule: "delivery-rank",
			want: nil,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOrder(t, row.rule, row.line, row.want)
		})
	}
}

// Board rank alone puts every issue in one band, so the line stands by each issue's own board
// place and no priority of its own or of another project's issue moves it.
func TestBoardRankAloneOrdersTheLineApartFromPriority(t *testing.T) {
	t.Parallel()
	apart := []place{
		{key: "ACME-1", rank: "a"},
		{key: "ACME-2", priority: "P0", rank: "z"},
	}
	for _, row := range []struct {
		name string
		rule string
		line []place
		want []string
	}{
		{
			// Ports "board alone ignores priority" of TestCompare.
			name: "the board place decides against a priority",
			rule: "board-rank-alone", line: apart,
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "the delivery rank decision bands the same line by priority",
			rule: "delivery-rank", line: apart,
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			// Ports "board rank alone has one band" of TestBandOf.
			name: "one band holds every issue, whatever its priority",
			rule: "board-rank-alone",
			line: []place{
				{key: "ACME-1", priority: "P3", rank: "a"},
				{key: "ACME-2", rank: "b"},
				{key: "ACME-3", priority: "P0", rank: "c"},
			},
			want: []string{"ACME-1", "ACME-2", "ACME-3"},
		},
		{
			// Ports "cross-project board alone" of TestCompare: a rank of a project that ranks
			// by priority first has no order against a project that ranks by board rank alone,
			// so the P0 rank ACME-1 takes from another project lends it nothing.
			name: "a rank of another project gives no order",
			rule: "board-rank-alone",
			line: []place{
				{key: "ACME-1", rank: "z", blocking: []place{{key: "OTHERA-1", priority: "P0", rank: "a"}}},
				{key: "ACME-2", rank: "m"},
			},
			want: []string{"ACME-2", "ACME-1"},
		},
		{
			// Ports "numeric suffix within same prefix" of TestStartOrderKeyTieBreak, which
			// reads board rank alone, with a priority on each issue that moves nothing.
			name: "keys with one board place stand by their numbers",
			rule: "board-rank-alone",
			line: []place{
				{key: "ACME-100", priority: "P1", rank: "a"},
				{key: "ACME-11", priority: "P0", rank: "a"},
				{key: "ACME-2", priority: "P3", rank: "a"},
			},
			want: []string{"ACME-2", "ACME-11", "ACME-100"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOrder(t, row.rule, row.line, row.want)
		})
	}
}

// Under board rank alone the one band still holds the work that came back first, oldest first,
// and a start prerequisite still takes the board place of the work it blocks.
func TestBoardRankAloneKeepsReturnedWorkFirstAndThePrerequisitesRank(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		line []place
		want []string
	}{
		{
			// Ports the `board_rank_alone` row of TestBuildAnswer, on the issues of that row:
			// the work that came back stands in the line's own order and the new starts by
			// board place, in one band.
			name: "the one band holds the work that came back and then the new starts",
			line: []place{
				{key: "ACME-1", priority: "P1", rank: "a", returned: true, due: "10:00"},
				{key: "ACME-2", priority: "P1", rank: "e"},
				{key: "ACME-3", priority: "P1", rank: "b", returned: true, due: "09:00"},
				{key: "ACME-4", priority: "P0", rank: "c"},
				{key: "ACME-5", priority: "P1", rank: "d"},
				{key: "ACME-6", priority: "P3", rank: "f", returned: true, due: "09:30"},
				{key: "ACME-7", rank: "g"},
			},
			want: []string{"ACME-3", "ACME-6", "ACME-1", "ACME-4", "ACME-5", "ACME-2", "ACME-7"},
		},
		{
			name: "work that came back stands first whatever the board places",
			line: []place{
				{key: "ACME-1", rank: "z", returned: true, due: "10:00"},
				{key: "ACME-2", rank: "a"},
			},
			want: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "a prerequisite takes the board place of the work it blocks",
			line: []place{
				{key: "ACME-1", rank: "z", blocking: []place{{key: "ACME-2", rank: "a"}}},
				{key: "ACME-3", rank: "m"},
			},
			want: []string{"ACME-1", "ACME-3"},
		},
		{
			name: "with nothing waiting on it the prerequisite keeps its own board place",
			line: []place{
				{key: "ACME-1", rank: "z"},
				{key: "ACME-3", rank: "m"},
			},
			want: []string{"ACME-3", "ACME-1"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOrder(t, "board-rank-alone", row.line, row.want)
		})
	}
}

// R4's "priority taken by holders" reads the place of each holder and of each issue waiting for
// a slot in the line's own order under the rule the run names, never through the record's own
// line. A window the record holds from before priority banding is read in both orders, side by
// side: under `rank`, the order those releases ran, the holder ACME-1 stands above both issues
// waiting for a slot and no pair counts; under `priority-first` it stands below ACME-2, the one
// pair that takes a waiting issue's priority.
func TestAWindowBeforePriorityBandingIsReadInBothOrders(t *testing.T) {
	t.Parallel()
	line := []place{
		{key: "ACME-1", priority: "P3", rank: "a", returned: true, due: "10:00"},
		{key: "ACME-2", priority: "P0", rank: "b"},
		{key: "ACME-3", priority: "P3", rank: "c"},
	}
	states := make([]IssueState, 0, len(line))
	for _, each := range line {
		states = append(states, each.state(t))
	}
	for _, row := range []struct {
		rule string
		want map[string]int
	}{
		{rule: "rank", want: map[string]int{"ACME-1": 0, "ACME-2": 1, "ACME-3": 2}},
		{rule: "priority-first", want: map[string]int{"ACME-2": 0, "ACME-1": 1, "ACME-3": 2}},
	} {
		t.Run(row.rule, func(t *testing.T) {
			t.Parallel()
			rule, err := Pick[PriorityRule](Rules, Priority, row.rule)
			if err != nil {
				t.Fatalf("the priority rule %s: %v", row.rule, err)
			}
			if got := places(rule, states); !reflect.DeepEqual(got, row.want) {
				t.Errorf("%s places the line %v; want %v", row.rule, show(got), show(row.want))
			}
		})
	}
}

// show is a line's places on one line, in the order they stand in.
func show(order map[string]int) string {
	keys := slices.SortedFunc(maps.Keys(order), func(a, b string) int { return order[a] - order[b] })
	return strings.Join(keys, " ")
}

func TestSharedRankUsesOneBoardAcrossProjectsAndCreationTies(t *testing.T) {
	t.Parallel()
	line := []IssueState{
		{Key: "OTHER-2", Project: "OTHER", Rank: "b", Priority: "P0", Created: at(t, "09:00")},
		{Key: "ACME-20", Project: "ACME", Rank: "a", Priority: "P3", Created: at(t, "09:30")},
		{Key: "OTHER-1", Project: "OTHER", Rank: "a", Created: at(t, "09:00")},
		{Key: "ACME-10", Project: "ACME", Rank: "a", Created: at(t, "09:30")},
	}
	rule := &sharedRankRule{}
	var got []string
	for _, state := range rule.Order(line) {
		got = append(got, state.Key)
	}
	want := []string{"OTHER-1", "ACME-10", "ACME-20", "OTHER-2"}
	if rule.err != nil || !slices.Equal(got, want) {
		t.Fatalf("order=%v err=%v; want %v", got, rule.err, want)
	}
}

func TestSharedRankDoesNotInventMissingCreationTimes(t *testing.T) {
	t.Parallel()
	for _, tied := range []bool{false, true} {
		rule := &sharedRankRule{}
		line := []IssueState{{Key: "ACME-1", Rank: "a"}, {Key: "OTHER-1", Rank: "b"}}
		if tied {
			line[1].Rank = "a"
		}
		rule.Order(line)
		if (rule.err != nil) != tied {
			t.Fatalf("tied=%t: error=%v; missing creation matters only for a board-place tie", tied, rule.err)
		}
	}
}

// The kept reader must drop transitive borrowed rank when either edge disappears. This drives
// the existing run's cached line, rather than constructing an already ordered answer.
func TestSharedRankDropsTransitiveInheritanceWhenTheLinkEnds(t *testing.T) {
	t.Parallel()
	for _, ends := range []bool{false, true} {
		holder := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "12:00"))
		fresh := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
		prerequisite := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "12:00"))
		rank(t, holder, "", "0")
		rank(t, fresh, "P0", "b")
		rank(t, prerequisite, "P3", "z")
		middle := &window.Issue{Key: "OTHER-1", Project: "OTHER",
			Status:    []window.StatusAt{{At: at(t, "09:00"), Status: "in_progress"}},
			Rank:      []window.RankAt{{At: at(t, "09:00"), Rank: "m"}},
			BlockedBy: []window.BlockLink{{Blocker: prerequisite.Key, From: at(t, "09:00")}}}
		top := &window.Issue{Key: "THIRD-1", Project: "THIRD",
			Status:    []window.StatusAt{{At: at(t, "09:00"), Status: "in_progress"}},
			Rank:      []window.RankAt{{At: at(t, "09:00"), Rank: "a"}},
			BlockedBy: []window.BlockLink{{Blocker: middle.Key, From: at(t, "09:00")}}}
		if ends {
			top.BlockedBy[0].To = at(t, "11:30")
		}
		got := runFixture(t, fixtureWindow(t, 1, holder, fresh, prerequisite, middle, top),
			Options{Admission: "main", Merge: "recorded", Priority: "shared-rank", Seed: 1})
		first := prerequisite.Key
		if ends {
			first = fresh.Key
		}
		if !got.Issues[first].FirstStart.Equal(at(t, "12:00")) {
			t.Fatalf("link ends=%t: %s starts at %s; want 12:00", ends, first, got.Issues[first].FirstStart)
		}
	}
}
