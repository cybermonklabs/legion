package codesurvival

import "strings"

// replay applies a branch's first-parent patches in chain order and carries the lines of the
// commits it tracks as places, each shifted by the hunks after it; the commit whose hunk drops a
// line's place removed it. A line's place moves only by the hunks of later commits, so the lines
// of commits it does not track need not be held, no tree is needed, and its memory grows with the
// tracked lines alone.
type replay struct {
	track   map[string]struct{}
	index   map[string]int32
	origins []origin
	paths   map[string]*pathLines
	applied int
}

type origin struct {
	added    int
	removals []Removal
}

// pathLines is held by pointer so that a change of its lines leaves the map's key, a string of the
// replay's own, in place.
type pathLines struct{ lines []line }

// line is a tracked line: its place in its file now, its commit (an index of origins) and its line
// number in that commit's own patch.
type line struct{ at, origin, id int32 }

func newReplay() *replay {
	return &replay{track: map[string]struct{}{}, index: map[string]int32{}, paths: map[string]*pathLines{}}
}

func (r *replay) trackSHA(shas ...string) {
	for _, sha := range shas {
		r.track[sha] = struct{}{}
	}
}

// apply replays one commit's file diffs in their order. A binary file and a submodule hold no line:
// a binary change removes, as this commit's, every line the text it replaces held, and git's patch
// gives no line of a binary change's new side, text or not; a copy adds its new path; a delete
// removes every line its path holds; a rename moves its old path's lines to its new path, and the
// lines the new path held, which git never gives a rename's target, are dropped with no removal.
// Each hunk removes the tracked lines of its removed range and shifts the lines after it by its
// delta. A commit's index for its removals is the number of commits applied before it.
func (r *replay) apply(sha string, files []FileDiff) {
	by := r.applied
	r.applied++
	from := int32(-1)
	if _, ok := r.track[sha]; ok {
		delete(r.track, sha)
		from = int32(len(r.origins))
		r.index[sha] = from
		r.origins = append(r.origins, origin{})
	}
	for index := range files {
		r.applyFile(by, from, &files[index])
	}
}

// applyFile replays one file diff of the commit at chain index by, whose lines are origin from, or
// -1 for a commit not tracked.
func (r *replay) applyFile(by int, from int32, file *FileDiff) {
	if file.Submodule {
		return
	}
	oldPath, newPath := file.OldPath, file.NewPath
	if file.Status == StatusCopied {
		oldPath = ""
	}
	if file.Binary {
		if oldPath != "" {
			r.drop(by, oldPath)
		}
		if newPath != "" {
			r.take(newPath)
		}
		return
	}
	if newPath == "" {
		if oldPath != "" {
			r.drop(by, oldPath)
		}
		return
	}
	inPlace := oldPath == "" || oldPath == newPath
	var held *pathLines
	if inPlace {
		held = r.paths[newPath]
	} else {
		held = r.take(oldPath)
		r.take(newPath)
	}
	if len(file.Hunks) == 0 {
		if !inPlace && held != nil {
			r.paths[strings.Clone(newPath)] = held
		}
		return
	}
	var lines []line
	if held != nil {
		lines = held.lines
	}
	if len(lines) == 0 && from < 0 {
		return
	}
	// A commit not tracked adds no line, so its lines are written over the ones they were read
	// from, never ahead of them.
	out := lines[:0]
	if from >= 0 {
		added := 0
		for _, hunk := range file.Hunks {
			added += hunk.Added
		}
		out = make([]line, 0, len(lines)+added)
	}
	next, delta := 0, int32(0)
	for _, hunk := range file.Hunks {
		start, end := int32(hunk.OldStart), int32(hunk.OldStart+hunk.Removed)
		for ; next < len(lines) && lines[next].at < start; next++ {
			shifted := lines[next]
			shifted.at += delta
			out = append(out, shifted)
		}
		for ; next < len(lines) && lines[next].at < end; next++ {
			r.remove(by, lines[next].origin)
		}
		if from >= 0 {
			for offset := range hunk.Added {
				at := int32(hunk.NewStart + offset)
				out = append(out, line{at: at, origin: from, id: at})
			}
			r.origins[from].added += hunk.Added
		}
		delta += int32(hunk.Added - hunk.Removed)
	}
	for ; next < len(lines); next++ {
		shifted := lines[next]
		shifted.at += delta
		out = append(out, shifted)
	}
	switch {
	case len(out) == 0:
		if inPlace && held != nil {
			delete(r.paths, newPath)
		}
	case held == nil:
		r.paths[strings.Clone(newPath)] = &pathLines{lines: out}
	case inPlace:
		held.lines = out
	default:
		held.lines = out
		r.paths[strings.Clone(newPath)] = held
	}
}

func (r *replay) take(path string) *pathLines {
	held, ok := r.paths[path]
	if ok {
		delete(r.paths, path)
	}
	return held
}

// drop takes path's lines away and records each as removed by the commit at chain index by.
func (r *replay) drop(by int, path string) {
	if held := r.take(path); held != nil {
		for _, tracked := range held.lines {
			r.remove(by, tracked.origin)
		}
	}
}

// remove records that the commit at chain index by removed one line of origin from. A commit's
// removals of one origin all fall within its own apply, so they count into one Removal.
func (r *replay) remove(by int, from int32) {
	removals := r.origins[from].removals
	if last := len(removals) - 1; last >= 0 && removals[last].By == by {
		removals[last].Lines++
	} else {
		r.origins[from].removals = append(removals, Removal{By: by, Lines: 1})
	}
}

func (r *replay) added(sha string) int {
	if at, ok := r.index[sha]; ok {
		return r.origins[at].added
	}
	return 0
}

// removals is every removal of sha's lines, in the order of their removers.
func (r *replay) removals(sha string) []Removal {
	if at, ok := r.index[sha]; ok {
		return r.origins[at].removals
	}
	return nil
}
