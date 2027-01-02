package issuelistseed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type treeShape struct {
	children               [][]int
	roots                  []int
	parented, crossProject int
}

func shapeOf(l *layout) treeShape {
	s := treeShape{children: make([][]int, len(l.issues))}
	for index, node := range l.issues {
		if node.parent < 0 {
			s.roots = append(s.roots, index)
			continue
		}
		s.children[node.parent] = append(s.children[node.parent], index)
		s.parented++
		if l.issues[node.parent].project != node.project {
			s.crossProject++
		}
	}
	return s
}

func (s treeShape) under(index int) (issues, depth int) {
	type step struct{ index, depth int }
	walk := []step{{index, 0}}
	for len(walk) > 0 {
		at := walk[len(walk)-1]
		walk = walk[:len(walk)-1]
		depth = max(depth, at.depth)
		for _, child := range s.children[at.index] {
			issues++
			walk = append(walk, step{child, at.depth + 1})
		}
	}
	return issues, depth
}

func (s treeShape) specialTrees() [][2]int {
	var trees [][2]int
	for _, root := range s.roots {
		if issues, depth := s.under(root); issues >= slices.Max(regularTreeSizes) {
			trees = append(trees, [2]int{issues, depth})
		}
	}
	slices.SortFunc(trees, func(a, b [2]int) int { return b[0] - a[0] })
	return trees
}

func indexOf(l *layout, key string) int {
	return slices.IndexFunc(l.issues, func(node issue) bool { return node.key == key })
}

// The Tenfold profile lays out R7's corpus, which this test reads from the layout with no
// database: 163,710 issues, P01 of 75,580 and the other 24 projects production's sizes apportioned
// over the 88,130 left; production's priority lists and their open issues scaled by 163,710 over
// 17,502, the issues advancing none taking the rest, and the open issues production's share; the
// subtrees of 869 and 525 issues below their roots at 8,690 and 5,250, each as deep as
// production's, the parent of 20 and the tree 6 levels deep as production has them, and no issue
// deeper than production's deepest; in P01, enough issues for the busiest session's check-ins there
// to fill more than a page of 250 (WriteBoard); and the shares of the issues with a parent and of
// those with a parent in another project within 1% of Production's. The corpus names the largest subtree, the
// parent of 20, the tree 6 levels deep and a leaf, and no subtree of 869 or 525 issues, and its walk
// reader, LargestProjectReader, whom Seed lists on P01 alone. Its share of titles that hold a
// character outside ASCII is at least production's (843 of 28,591), and Production holds none.
func TestTheTenfoldProfileHoldsProductionsShapeAtTenTimes(t *testing.T) {
	t.Parallel()
	production, tenfold := productionLayout(), tenfoldLayout()
	production.count()
	tenfold.count()
	corpus := tenfold.corpus

	sizes := append([]int{75580}, apportion(163710-75580, productionSizes[1:])...)
	if len(tenfold.issues) != 163710 || corpus.Issues != 163710 || len(corpus.Projects) != len(productionSizes) {
		t.Fatalf("Tenfold lays out %d issues (the corpus says %d) in %d projects, want 163,710 in %d", len(tenfold.issues), corpus.Issues, len(corpus.Projects), len(productionSizes))
	}
	for index, want := range sizes {
		if p := corpus.Projects[index]; p.Key != fmt.Sprintf("P%02d", index+1) || p.Issues != want {
			t.Errorf("project %d is %s of %d issues, want P%02d of %d", index, p.Key, p.Issues, index+1, want)
		}
	}
	if corpus.LargestProjectReader != LargestProjectReader {
		t.Errorf("Tenfold names the walk reader %q, want %s", corpus.LargestProjectReader, LargestProjectReader)
	}
	if corpus.LargestProject != "P01" || corpus.Projects[0].Issues != 75580 {
		t.Errorf("the largest project is %s, want P01 of 75,580 issues", corpus.LargestProject)
	}
	if held := corpus.Projects[0].Issues / busiestCheckInEvery; held <= 250 {
		t.Errorf("WriteBoard gives %s about %d check-ins in P01, want more than the 250 issues of a page", CheckInSession, held)
	}
	if want := 163710 * productionOpen / productionIssues; corpus.Open != want {
		t.Errorf("%d issues are open, want %d (5,012 of 17,502 at 163,710)", corpus.Open, want)
	}

	var lists []PriorityList
	listed := 0
	for _, g := range productionGroups {
		if g.priority {
			lists = append(lists, PriorityList{ID: fmt.Sprintf("priority-%02d", len(lists)+1), Issues: 163710 * g.size / productionIssues, Open: 163710 * g.open / productionIssues})
			listed += 163710 * g.size / productionIssues
		}
	}
	if !slices.Equal(corpus.Priorities, lists) {
		t.Errorf("the priorities' lists are %+v, want production's scaled by 163,710 over 17,502: %+v", corpus.Priorities, lists)
	}
	advancing := 0
	for _, p := range tenfold.priorities {
		advancing += p.issues
	}
	if advancing != listed {
		t.Errorf("%d issues advance a priority, want the lists' %d and %d advancing none", advancing, listed, 163710-listed)
	}

	productionShape, tenfoldShape := shapeOf(production), shapeOf(tenfold)
	productionTrees, trees := productionShape.specialTrees(), tenfoldShape.specialTrees()
	if len(productionTrees) != 4 || productionTrees[0][0] != 869 || productionTrees[1][0] != 525 {
		t.Fatalf("Production's special trees (issues below the root, depth) are %v, want the subtrees of 869 and 525 issues, the tree 6 levels deep and the parent of 20", productionTrees)
	}
	wantTrees := [][2]int{{8690, productionTrees[0][1]}, {5250, productionTrees[1][1]}, productionTrees[2], productionTrees[3]}
	if !slices.Equal(trees, wantTrees) {
		t.Errorf("Tenfold's special trees (issues below the root, depth) are %v, Production's %v, want %v", trees, productionTrees, wantTrees)
	}
	deepest := func(l *layout) int {
		return slices.MaxFunc(l.issues, func(a, b issue) int { return a.depth - b.depth }).depth
	}
	if got, want := deepest(tenfold), deepest(production); got != want || want != 6 {
		t.Errorf("Tenfold's deepest issue is %d levels below its root, Production's %d, want both 6", got, want)
	}
	share := func(part, whole int) int { return part * 1000 / whole }
	parented := share(productionShape.parented, len(production.issues))
	within(t, "Tenfold's share of issues with a parent", share(tenfoldShape.parented, len(tenfold.issues)), parented-10, parented+10)
	cross := share(productionShape.crossProject, productionShape.parented)
	within(t, "Tenfold's share of parents in another project", share(tenfoldShape.crossProject, tenfoldShape.parented), cross-10, cross+10)
	nonASCII := func(l *layout) int {
		n := 0
		for _, node := range l.issues {
			if len(node.title) != utf8.RuneCountInString(node.title) {
				n++
			}
		}
		return n
	}
	if got, none := nonASCII(tenfold), nonASCII(production); got*28591 < 843*len(tenfold.issues) || none != 0 {
		t.Errorf("%d of Tenfold's %d titles and %d of Production's hold a character outside ASCII, want at least production's share (843 of 28,591) and none", got, len(tenfold.issues), none)
	}

	for _, named := range []struct {
		what          string
		key           string
		issues, depth int
	}{
		{"the largest subtree", corpus.LargestSubtree, 8690, wantTrees[0][1]},
		{"the parent of 20", corpus.ParentOf20, 20, 1},
		{"the tree 6 levels deep", corpus.DeepTree, productionTrees[2][0], 6},
		{"the leaf", corpus.Leaf, 0, 0},
	} {
		index := indexOf(tenfold, named.key)
		if index < 0 {
			t.Errorf("the corpus names %q as %s, which Tenfold does not hold", named.key, named.what)
			continue
		}
		if issues, depth := tenfoldShape.under(index); issues != named.issues || depth != named.depth {
			t.Errorf("%s %s has %d issues below it, the deepest %d levels down, want %d and %d", named.what, named.key, issues, depth, named.issues, named.depth)
		}
	}
	if corpus.LargestSubtreeIssues != 8690 || corpus.Subtree869 != "" || corpus.Subtree525 != "" {
		t.Errorf("the corpus names %d issues below its largest subtree and subtrees %q and %q of 869 and 525, want 8,690 and none", corpus.LargestSubtreeIssues, corpus.Subtree869, corpus.Subtree525)
	}
	t.Logf("Tenfold: %d issues (%d open), %d events, projects %v, priorities %v, special trees %v, %d‰ with a parent (Production %d‰), %d‰ of parents in another project (Production %d‰), the largest subtree %s, updated window %v, closed window %v",
		corpus.Issues, corpus.Open, corpus.Events, corpus.Projects, corpus.Priorities, trees, share(tenfoldShape.parented, len(tenfold.issues)), parented,
		share(tenfoldShape.crossProject, tenfoldShape.parented), cross, corpus.LargestSubtree, corpus.UpdatedWindow, corpus.ClosedWindow)
}

func TestTheCorpusWritesTheServersVocabulary(t *testing.T) {
	t.Parallel()
	if !slices.Equal(inFlightStatuses, model.IssueStatusesInFlight) {
		t.Errorf("the corpus's in-flight statuses are %v, the server's %v", inFlightStatuses, model.IssueStatusesInFlight)
	}
	for _, share := range openStatusShares {
		if !slices.Contains(model.IssueStatuses, share.status) {
			t.Errorf("the corpus writes the status %q, which the server's lifecycle does not hold", share.status)
		}
	}
	for _, encoded := range slices.Concat(userActors, sessionActors) {
		decoder := json.NewDecoder(bytes.NewReader([]byte(encoded)))
		decoder.DisallowUnknownFields()
		var actor model.Actor
		if err := decoder.Decode(&actor); err != nil {
			t.Fatalf("the corpus's actor %s does not decode as the server's: %v", encoded, err)
		}
		again, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		if string(again) != encoded {
			t.Errorf("the corpus writes the actor %s, which the server writes as %s", encoded, again)
		}
	}
}

// ProductionAt lays out Tenfold's subtrees and board from Tenfold's size on, and Production's
// below it: at 178,440 issues the largest subtree holds 8,690 issues below its root and P01 more
// than 250 open issues whose number writeBoard gives an open ask, one page of the continued list;
// at 35,004 the largest subtree is Production's of 869, with no board.
func TestTheProductionAtProfileTakesTenfoldsTreesAndBoardAtItsSize(t *testing.T) {
	t.Parallel()
	small := productionAtLayout(35004)
	small.count()
	if small.board || small.corpus.LargestSubtreeIssues != 869 {
		t.Errorf("ProductionAt(35004) writes a board (%t) and its largest subtree holds %d issues below its root, want no board and 869", small.board, small.corpus.LargestSubtreeIssues)
	}
	large := productionAtLayout(178440)
	large.count()
	if !large.board || large.corpus.LargestSubtreeIssues != 8690 {
		t.Errorf("ProductionAt(178440) writes a board (%t) and its largest subtree holds %d issues below its root, want a board and 8,690", large.board, large.corpus.LargestSubtreeIssues)
	}
	asked := 0
	for _, node := range large.issues {
		if node.project == 0 && node.open && node.number%85 == 7 {
			asked++
		}
	}
	if asked <= 250 {
		t.Errorf("%d of ProductionAt(178440)'s open P01 issues hold an open ask, want more than one page of 250", asked)
	}
	t.Logf("ProductionAt(178440): %d open P01 issues hold an open ask; the largest subtree is %s's", asked, large.corpus.LargestSubtree)
}
