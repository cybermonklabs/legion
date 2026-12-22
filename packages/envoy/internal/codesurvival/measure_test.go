package codesurvival

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"
	"weak"
)

func addedPatch(path string, count int) []FileDiff {
	return []FileDiff{{NewPath: path, Status: StatusAdded, Hunks: []Hunk{{OldStart: 1, NewStart: 1, Added: count}}}}
}

func removedPatch(path string, from, count int) []FileDiff {
	return []FileDiff{{OldPath: path, NewPath: path, Status: StatusModified,
		Hunks: []Hunk{{OldStart: from, Removed: count, NewStart: from}}}}
}

type step struct {
	at    time.Time
	patch []FileDiff
}

func chainOf(steps ...step) replayed {
	var r replayed
	for index, step := range steps {
		r.chain = append(r.chain, Commit{SHA: fmt.Sprintf("%040x", index+1), CommittedAt: step.at})
		r.patches = append(r.patches, step.patch)
	}
	return r
}

func TestARemovalAtTheMarkCountsAndOneAfterDoesNot(t *testing.T) {
	t.Parallel()
	added := at(0, 12, 0)
	mark := Mark(added)
	if want := at(30, 12, 0); !mark.Equal(want) {
		t.Fatalf("the mark of a commit at %s is %s, want %s", added, mark, want)
	}
	steps := []step{
		{added, addedPatch("x.txt", 10)},
		{at(5, 0, 0), addedPatch("y.txt", 1)},
		{mark, removedPatch("x.txt", 1, 2)},
		{mark, removedPatch("x.txt", 1, 1)},
		{mark.Add(time.Second), removedPatch("x.txt", 1, 3)},
		{mark.Add(time.Second), removedPatch("x.txt", 1, 1)},
	}
	want := []Result{{Index: 0, Added: 10, Standing: 7, Removals: []Removal{{By: 2, Lines: 2}, {By: 3, Lines: 1}}}}
	if got := chainOf(steps...).measure(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v: the removals at the mark alone", got, want)
	}

	// The negative control: the same removal dated at the mark rather than a second after it counts.
	steps[4].at = mark
	want = []Result{{Index: 0, Added: 10, Standing: 4,
		Removals: []Removal{{By: 2, Lines: 2}, {By: 3, Lines: 1}, {By: 4, Lines: 3}}}}
	if got := chainOf(steps...).measure(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("with the removal at the mark read %+v, want %+v", got, want)
	}
}

func TestEveryRemoverIsARemovalWhetherTrackedOrNot(t *testing.T) {
	t.Parallel()
	r := chainOf(
		step{at(0, 9, 0), addedPatch("x.txt", 5)},
		step{at(0, 10, 0), addedPatch("y.txt", 4)},
		step{at(3, 10, 0), removedPatch("y.txt", 2, 1)},
		step{at(4, 10, 0), removedPatch("x.txt", 1, 2)},
		step{at(5, 10, 0), removedPatch("x.txt", 1, 1)},
	)
	want := []Result{
		{Index: 0, Added: 5, Standing: 2, Removals: []Removal{{By: 3, Lines: 2}, {By: 4, Lines: 1}}},
		{Index: 1, Added: 4, Standing: 3, Removals: []Removal{{By: 2, Lines: 1}}},
		{Index: 4},
	}
	if got := r.measure(t, 0, 1, 4); !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v: a removal by a tracked commit and by an untracked one alike", got, want)
	}
}

func TestACommitOutOfOrderCountsByItsOwnTime(t *testing.T) {
	t.Parallel()
	// The chain holds a removal after the mark before the two at or before it, so a reading that
	// stopped at the first removal past the mark would miss them.
	r := chainOf(
		step{at(0, 10, 0), addedPatch("x.txt", 6)},
		step{at(31, 5, 0), removedPatch("x.txt", 6, 1)},
		step{at(30, 9, 0), removedPatch("x.txt", 2, 2)},
		step{at(29, 0, 0), removedPatch("x.txt", 1, 1)},
		step{at(31, 0, 0), removedPatch("x.txt", 1, 1)},
	)
	want := []Result{{Index: 0, Added: 6, Standing: 3, Removals: []Removal{{By: 2, Lines: 2}, {By: 3, Lines: 1}}}}
	if got := r.measure(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v: the removals dated at or before the mark, wherever the chain holds them", got, want)
	}
}

// Measure carries only the tracked commits' lines, as places shifted by deltas; everyLine holds
// every line as a list, so the two share no arithmetic of places.
func TestStandingIsAddedLessTheRemovalsAtTheMark(t *testing.T) {
	t.Parallel()
	for _, seed := range []uint64{1, 2, 3} {
		h := syntheticBranch(seed, 90)
		atMark := func(by, adder int) bool {
			return !h.chain[by].CommittedAt.After(h.chain[adder].CommittedAt.Add(30 * 24 * time.Hour))
		}
		want := everyLine(t, h.replayed, h.track, atMark)
		got := h.measure(t, h.track...)
		if !reflect.DeepEqual(got, want) {
			for index := range min(len(got), len(want)) {
				if !reflect.DeepEqual(got[index], want[index]) {
					t.Errorf("seed %d: commit %d reads %+v, the replay of every line %+v", seed, want[index].Index, got[index], want[index])
					break
				}
			}
			t.Errorf("seed %d: %d results, the replay of every line %d", seed, len(got), len(want))
		}

		// The negative controls: the branch holds removals after a mark, so a Measure that ignored the
		// mark would differ from everyLine, and removals by a commit dated before the commit the chain
		// holds before it, so the comparison reads out-of-order commits too.
		late, early, standing := 0, 0, 0
		for _, result := range everyLine(t, h.replayed, h.track, func(int, int) bool { return true }) {
			for _, removal := range result.Removals {
				switch {
				case !atMark(removal.By, result.Index):
					late++
				case h.chain[removal.By].CommittedAt.Before(h.chain[removal.By-1].CommittedAt):
					early++
				}
			}
			standing += result.Standing
		}
		if len(want) < 100 || late == 0 || early == 0 || standing == 0 {
			t.Errorf("seed %d: %d tracked commits, %d removals after a mark, %d by a commit out of order, %d lines standing: too little to compare",
				seed, len(want), late, early, standing)
		}
	}
}

func TestMeasureAsksForEachPatchOnceInOrderAndKeepsNone(t *testing.T) {
	t.Parallel()
	h := syntheticBranch(11, 60)
	var calls []int
	var held []weak.Pointer[FileDiff]
	reachable := func() []int {
		runtime.GC()
		var out []int
		for index, pointer := range held {
			if pointer.Value() != nil {
				out = append(out, index)
			}
		}
		return out
	}
	results, err := Measure(Input{Chain: h.chain, Track: h.track, Patch: func(i int) ([]FileDiff, error) {
		if still := reachable(); len(still) > 0 {
			t.Errorf("asked for patch %d while the patches %v are still reachable", i, still)
		}
		calls = append(calls, i)
		files := slices.Clone(h.patches[i])
		for index := range files {
			files[index].Hunks = slices.Clone(files[index].Hunks)
		}
		var pointer weak.Pointer[FileDiff]
		if len(files) > 0 {
			pointer = weak.Make(&files[0])
		}
		held = append(held, pointer)
		return files, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := make([]int, len(h.chain))
	for index := range want {
		want[index] = index
	}
	if len(h.chain) < 60 || !slices.Equal(calls, want) {
		t.Errorf("the patches were asked for in the order %v, want each of the chain's %d once, in order", calls, len(h.chain))
	}
	if len(results) != len(h.track) {
		t.Errorf("measured %d commits, want the %d tracked", len(results), len(h.track))
	}
	watched := 0
	for _, pointer := range held {
		if pointer != (weak.Pointer[FileDiff]{}) {
			watched++
		}
	}
	if watched < 60 {
		t.Errorf("watched %d patches with a file, want the chain's", watched)
	}
	if still := reachable(); len(still) > 0 {
		t.Errorf("after the measurement the patches %v are still reachable", still)
	}
}

func TestMeasureRefusesBadInput(t *testing.T) {
	t.Parallel()
	chain := chainOf(step{at(0, 9, 0), addedPatch("x.txt", 1)}, step{at(1, 9, 0), addedPatch("y.txt", 1)}).chain
	for name, in := range map[string]Input{
		"no patch":                   {Chain: chain, Track: []int{0}},
		"a negative index":           {Chain: chain, Track: []int{-1}},
		"an index past the chain":    {Chain: chain, Track: []int{0, 2}},
		"an index twice":             {Chain: chain, Track: []int{1, 1}},
		"indexes out of chain order": {Chain: chain, Track: []int{1, 0}},
	} {
		asked := 0
		if in.Patch == nil && name != "no patch" {
			in.Patch = func(int) ([]FileDiff, error) { asked++; return nil, nil }
		}
		if results, err := Measure(in); err == nil || results != nil || asked != 0 {
			t.Errorf("%s: read %+v, %v, after %d patches; want an error before any patch", name, results, err, asked)
		}
	}

	// The negative control: the same chain with its indexes in order is measured.
	good := Input{Chain: chain, Track: []int{0, 1}, Patch: func(i int) ([]FileDiff, error) {
		return addedPatch(fmt.Sprintf("%d.txt", i), 1), nil
	}}
	want := []Result{{Index: 0, Added: 1, Standing: 1}, {Index: 1, Added: 1, Standing: 1}}
	if got, err := Measure(good); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the good input reads %+v, %v; want %+v", got, err, want)
	}
}

func TestMeasureStopsAtAPatchItCannotRead(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("the patch is unreadable")
	var asked []int
	r := chainOf(step{at(0, 9, 0), nil}, step{at(1, 9, 0), nil}, step{at(2, 9, 0), nil})
	results, err := Measure(Input{Chain: r.chain, Track: []int{0}, Patch: func(i int) ([]FileDiff, error) {
		asked = append(asked, i)
		if i == 1 {
			return nil, unreadable
		}
		return nil, nil
	}})
	if !errors.Is(err, unreadable) || results != nil || !slices.Equal(asked, []int{0, 1}) {
		t.Errorf("read %+v, %v after the patches %v; want the patch's error after patches 0 and 1", results, err, asked)
	}
}

// binaryContent is content git's diff reads as binary: it holds a NUL byte.
var binaryContent = []byte{0x89, 'P', 'N', 'G', 0, 1, 2, '\n'}

// A text file replaced by binary content before its adder's mark holds no line after it: the
// commit that made it binary removed both of the adder's lines. The control: the file left as text
// keeps them.
func TestATextFileReplacedByBinaryContentLosesItsLines(t *testing.T) {
	t.Parallel()
	build := func(binary bool) replayed {
		repo := newGitRepo(t)
		repo.write("f.txt", lines("text line", 2))
		repo.commit("two lines of text", at(0, 9, 0))
		if binary {
			repo.writeBytes("f.txt", binaryContent)
		} else {
			repo.write("other.txt", lines("other line", 1))
		}
		repo.commit("binary content, or another file", at(2, 9, 0))
		return readChain(t, repo, LogArgs)
	}
	r := build(true)
	if file := r.patches[1][0]; !file.Binary || file.OldPath != "f.txt" || file.NewPath != "f.txt" {
		t.Fatalf("the second commit's patch is %+v, want f.txt's binary change", file)
	}
	want := []Result{{Index: 0, Added: 2, Standing: 0, Removals: []Removal{{By: 1, Lines: 2}}}}
	if got := r.measure(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v: the binary change removed both lines", got, want)
	}
	if held := heldLines(r.replayOf(0), "f.txt"); held != 0 {
		t.Errorf("f.txt holds %d tracked lines as binary content, want 0", held)
	}
	want = []Result{{Index: 0, Added: 2, Standing: 2}}
	if got := build(false).measure(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("control: with f.txt left as text read %+v, want %+v", got, want)
	}
}

// Binary content replaced by text again: git's patch gives none of the text's lines, so the commit
// adds no line the replay counts, and the lines of the text before the binary content stay gone. A
// later commit's lines are placed in the text as it stands, and the removals after them are read
// against those places: the deletion of the first two lines of the new text removes nothing
// tracked, and the deletion of the last line removes one of the later commit's.
func TestTextAfterBinaryContentPlacesLaterLinesInTheNewText(t *testing.T) {
	t.Parallel()
	repo := newGitRepo(t)
	repo.write("f.txt", lines("first text", 2))
	repo.commit("two lines of text", at(0, 9, 0))
	repo.writeBytes("f.txt", binaryContent)
	repo.commit("binary content", at(2, 9, 0))
	repo.write("f.txt", lines("second text", 3))
	repo.commit("three lines of text again", at(4, 9, 0))
	repo.write("f.txt", lines("second text", 3)+lines("appended", 2))
	repo.commit("two lines appended", at(6, 9, 0))
	repo.write("f.txt", "second text 2\n"+lines("appended", 2))
	repo.commit("the first two lines deleted", at(8, 9, 0))
	repo.write("f.txt", "second text 2\nappended 0\n")
	repo.commit("the last line deleted", at(9, 9, 0))
	r := readChain(t, repo, LogArgs)
	if file := r.patches[2][0]; !file.Binary || len(file.Hunks) != 0 {
		t.Fatalf("the third commit's patch is %+v, want a binary change with no hunk", file)
	}
	want := []Result{
		{Index: 0, Added: 2, Standing: 0, Removals: []Removal{{By: 1, Lines: 2}}},
		{Index: 2, Added: 0, Standing: 0},
		{Index: 3, Added: 2, Standing: 1, Removals: []Removal{{By: 5, Lines: 1}}},
	}
	if got := r.measure(t, 0, 2, 3); !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v", got, want)
	}
	if held, ids := heldLines(r.replayOf(0, 2, 3), "f.txt"), heldIDs(r.replayOf(0, 2, 3), "f.txt", r.chain[3].SHA); held != 1 || !slices.Equal(ids, []int{4}) {
		t.Errorf("f.txt holds %d tracked lines, the appending commit's %v, want its first line, 4, alone", held, ids)
	}
}
