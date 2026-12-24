package codesurvival

import "strings"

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

type pathLines struct{ lines []line }

type line struct{ at, origin, id int32 }

func newReplay() *replay {
	return &replay{track: map[string]struct{}{}, index: map[string]int32{}, paths: map[string]*pathLines{}}
}

func (r *replay) trackSHA(shas ...string) {
	for _, sha := range shas {
		r.track[sha] = struct{}{}
	}
}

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

func (r *replay) drop(by int, path string) {
	if held := r.take(path); held != nil {
		for _, tracked := range held.lines {
			r.remove(by, tracked.origin)
		}
	}
}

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

func (r *replay) removals(sha string) []Removal {
	if at, ok := r.index[sha]; ok {
		return r.origins[at].removals
	}
	return nil
}
