package codesurvival

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// synthetic is a long branch built in memory, for the tests that need more history than a git
// fixture holds: one to four commits a day that insert, remove and replace lines of a few files
// and now and then make, rename or delete a file, three in five of them tracked, and about one in
// twenty dated before the commit before it. Its hunks are the zero-context hunks git writes, kept
// consistent with each file's length. The same seed builds the same branch.
type synthetic struct {
	replayed
	track []int
}

func syntheticBranch(seed uint64, days int) synthetic {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	lengths := map[string]int{}
	var live []string
	made := 0
	var out synthetic
	newFile := func() string {
		made++
		return fmt.Sprintf("dir%d/file-%d.txt", made%3, made)
	}
	var last time.Time
	for d := range days {
		count := 1 + rng.IntN(4)
		var stamps []time.Time
		for range count {
			stamps = append(stamps, day(d).Add(time.Duration(rng.IntN(24*60))*time.Minute))
		}
		slices.SortFunc(stamps, time.Time.Compare)
		for _, stamp := range stamps {
			if !last.IsZero() && rng.IntN(20) == 0 {
				stamp = last.Add(-time.Duration(1+rng.IntN(20*60)) * time.Minute)
			}
			last = stamp
			var files []FileDiff
			touched := map[string]bool{}
			for range 1 + rng.IntN(3) {
				action := rng.IntN(20)
				if len(live) < 3 || (action == 0 && len(live) < 12) {
					path := newFile()
					size := rng.IntN(21)
					file := FileDiff{NewPath: path, Status: StatusAdded}
					if size > 0 {
						file.Hunks = []Hunk{{OldStart: 1, NewStart: 1, Added: size}}
					}
					files = append(files, file)
					lengths[path] = size
					live = append(live, path)
					touched[path] = true
					continue
				}
				index := rng.IntN(len(live))
				path := live[index]
				if touched[path] {
					continue
				}
				touched[path] = true
				switch {
				case action == 1 && len(live) > 3:
					file := FileDiff{OldPath: path, Status: StatusRemoved}
					if lengths[path] > 0 {
						file.Hunks = []Hunk{{OldStart: 1, Removed: lengths[path], NewStart: 1}}
					}
					files = append(files, file)
					delete(lengths, path)
					live = slices.Delete(live, index, index+1)
				case action == 2:
					renamed := newFile()
					file := FileDiff{OldPath: path, NewPath: renamed, Status: StatusRenamed}
					if rng.IntN(2) == 0 {
						file.Hunks, lengths[renamed] = edit(rng, lengths[path])
					} else {
						lengths[renamed] = lengths[path]
					}
					files = append(files, file)
					delete(lengths, path)
					live[index] = renamed
					touched[renamed] = true
				default:
					hunks, length := edit(rng, lengths[path])
					files = append(files, FileDiff{OldPath: path, NewPath: path, Status: StatusModified, Hunks: hunks})
					lengths[path] = length
				}
			}
			if rng.IntN(5) < 3 {
				out.track = append(out.track, len(out.chain))
			}
			out.chain = append(out.chain, Commit{SHA: fmt.Sprintf("%040x", len(out.chain)+1), CommittedAt: stamp})
			out.patches = append(out.patches, files)
		}
	}
	return out
}

// edit is one to three hunks of a file of length lines, apart from each other, each removing up to
// six lines and adding up to five, and the file's length after them.
func edit(rng *rand.Rand, length int) ([]Hunk, int) {
	var hunks []Hunk
	at, delta := 1, 0
	for range 1 + rng.IntN(3) {
		if at > length+1 {
			break
		}
		start := min(at+rng.IntN((length+1-at)/2+1), length+1)
		removed := 0
		if left := length - start + 1; left > 0 {
			removed = rng.IntN(min(left, 6) + 1)
		}
		added := rng.IntN(6)
		if removed == 0 && added == 0 {
			added = 1
		}
		hunks = append(hunks, Hunk{OldStart: start, Removed: removed, NewStart: start + delta, Added: added})
		delta += added - removed
		at = start + removed + 1
	}
	return hunks, length + delta
}

// everyLine is what Measure answers for track, read by a replay of another shape: it holds every
// line of every file, tracked or not, as a list in file order, so a line's place is its index and
// no place is shifted by a delta. A removal counts where counts says so. It fails the test on a
// hunk that reaches past its file, which a consistent patch never holds.
func everyLine(t *testing.T, r replayed, track []int, counts func(by, adder int) bool) []Result {
	t.Helper()
	type held struct{ origin, id int }
	files := map[string][]held{}
	added := map[int]int{}
	removed := map[int]map[int]int{}
	remove := func(by int, line held) {
		if removed[line.origin] == nil {
			removed[line.origin] = map[int]int{}
		}
		removed[line.origin][by]++
	}
	for by, patch := range r.patches {
		for _, file := range patch {
			oldPath, newPath := file.OldPath, file.NewPath
			if newPath == "" {
				for _, line := range files[oldPath] {
					remove(by, line)
				}
				delete(files, oldPath)
				continue
			}
			current := files[oldPath]
			delete(files, oldPath)
			var next []held
			at := 0
			for _, hunk := range file.Hunks {
				if hunk.OldStart-1 < at || hunk.OldStart-1+hunk.Removed > len(current) {
					t.Fatalf("commit %d: the hunk %+v reaches past %s's %d lines", by, hunk, oldPath, len(current))
				}
				next = append(next, current[at:hunk.OldStart-1]...)
				for _, line := range current[hunk.OldStart-1 : hunk.OldStart-1+hunk.Removed] {
					remove(by, line)
				}
				for offset := range hunk.Added {
					next = append(next, held{origin: by, id: hunk.NewStart + offset})
				}
				added[by] += hunk.Added
				at = hunk.OldStart - 1 + hunk.Removed
			}
			files[newPath] = append(next, current[at:]...)
		}
	}
	var out []Result
	for _, index := range track {
		result := Result{Index: index, Added: added[index], Standing: added[index]}
		for by := index + 1; by < len(r.chain); by++ {
			if lines := removed[index][by]; lines > 0 && counts(by, index) {
				result.Standing -= lines
				result.Removals = append(result.Removals, Removal{By: by, Lines: lines})
			}
		}
		out = append(out, result)
	}
	return out
}
