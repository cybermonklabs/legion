package launcher

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const (
	volumeWalkBudget   = time.Minute
	volumeWalkInterval = time.Hour
	volumeSizeHour     = time.Hour
	volumeSizeDay      = 24 * time.Hour
)

const (
	volumeScratchDir = "scratch"
	volumeGoDir      = "go"
)

const (
	walkGroupScratch = iota
	walkGroupGo
	walkGroupRest
	walkGroups
)

type walkResult struct {
	Sizes          []shimwire.LauncherVolumeSize
	SizesOmitted   int
	PartlyOmitted  int
	At             time.Time
	Partial        bool
	Missing        []shimwire.LauncherVolumeMissing
	MissingOmitted int
}

func (r *walkResult) miss(path, reason string) {
	if len(r.Missing) >= shimwire.VolumeReportSizesMissing {
		r.MissingOmitted++
		return
	}
	r.Missing = append(r.Missing, shimwire.LauncherVolumeMissing{Path: path, Reason: reason})
}

func (r *walkResult) keep(size shimwire.LauncherVolumeSize) {
	if len(r.Sizes) < shimwire.VolumeReportSizes {
		r.Sizes = append(r.Sizes, size)
		return
	}
	least := 0
	for at, kept := range r.Sizes {
		if kept.Bytes <= r.Sizes[least].Bytes {
			least = at
		}
	}
	dropped := size
	if size.Bytes > r.Sizes[least].Bytes {
		dropped = r.Sizes[least]
		r.Sizes = append(slices.Delete(r.Sizes, least, least+1), size)
	}
	r.SizesOmitted++
	if dropped.Refused != "" {
		r.PartlyOmitted++
	}
}

type measured struct {
	size         shimwire.LauncherVolumeSize
	cut          bool
	unread       string
	refused      int
	refusedName  string
	refusedDepth int
	depth        int
}

type walkTarget struct {
	child  string
	inside string
}

type sizeWalk struct {
	root    string
	now     func() time.Time
	after   func(time.Duration) (<-chan time.Time, func())
	budget  time.Duration
	measure func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured
}

func (w sizeWalk) run(ctx context.Context) walkResult {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	budget, stopBudget := w.after(w.budget)
	defer stopBudget()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-budget:
			cancel()
		case <-done:
		}
	}()

	handle, err := openVolumeDir(w.root)
	if err != nil {
		result := walkResult{At: w.now()}
		result.miss(w.root, unreadReason(err))
		return result
	}
	defer func() { _ = handle.Close() }()
	targets, result := w.targets(ctx, handle)
	result.At = w.now()
	if result.Partial {
		return result
	}

	for from, target := range targets {
		if ctx.Err() != nil {
			w.cut(&result, targets[from:])
			return result
		}
		one, err := w.measureTarget(ctx, handle, target, result.At)
		if err != nil {
			result.miss(w.pathOf(target), unreadReason(err))
			continue
		}
		if one.cut {
			w.cut(&result, targets[from:])
			return result
		}
		if one.unread != "" {
			result.miss(w.pathOf(target), one.unread)
			continue
		}
		one.size.Path = w.pathOf(target)
		if one.refused > 0 {
			one.size.Refused = refusedPath(one.size.Path, one.refusedName, one.refusedDepth)
			one.size.Refusals = one.refused
		}
		result.keep(one.size)
	}
	return result
}

func (w sizeWalk) measureTarget(ctx context.Context, root *dirHandle, target walkTarget, at time.Time) (measured, error) {
	if target.inside == "" {
		return w.measure(ctx, root, target.child, at), nil
	}
	child, err := root.open(target.child)
	if err != nil {
		return measured{}, err
	}
	defer func() { _ = child.Close() }()
	return w.measure(ctx, child, target.inside, at), nil
}

func (w sizeWalk) pathOf(target walkTarget) string {
	return filepath.Join(w.root, target.child, target.inside)
}

func (w sizeWalk) cut(result *walkResult, targets []walkTarget) {
	result.Partial = true
	for at, target := range targets {
		if len(result.Missing) >= shimwire.VolumeReportSizesMissing {
			result.MissingOmitted += len(targets) - at
			return
		}
		result.miss(w.pathOf(target), "")
	}
}

func unreadReason(err error) string {
	op := ""
	var quoted *quotedPathError
	var failed *fs.PathError
	switch {
	case errors.As(err, &quoted):
		op = quoted.op
	case errors.As(err, &failed):
		op = failed.Op
	}
	var errno syscall.Errno
	if op == "" || !errors.As(err, &errno) {
		return err.Error()
	}
	return op + ": " + errno.Error()
}

func (w sizeWalk) targets(ctx context.Context, handle *dirHandle) ([]walkTarget, walkResult) {
	result := walkResult{}
	children, cut, err := readBatched(ctx, handle)
	switch {
	case cut:
		result.Partial = true
		result.miss(w.root, "")
		return nil, result
	case err != nil:
		result.miss(w.root, unreadReason(err))
		return nil, result
	}
	groups := make([][]walkTarget, walkGroups)
	listed := func() []walkTarget {
		var targets []walkTarget
		for _, group := range groups {
			targets = append(targets, group...)
		}
		return targets
	}
	cutFrom := func(at int) ([]walkTarget, walkResult) {
		rest := listed()
		for _, unlisted := range children[at:] {
			rest = append(rest, walkTarget{child: unlisted.Name()})
		}
		w.cut(&result, rest)
		return nil, result
	}
	for at, child := range children {
		if ctx.Err() != nil {
			return cutFrom(at)
		}
		group := walkGroupRest
		switch child.Name() {
		case volumeScratchDir:
			group = walkGroupScratch
		case volumeGoDir:
			group = walkGroupGo
		}
		if !child.IsDir() {
			groups[group] = append(groups[group], walkTarget{child: child.Name()})
			continue
		}
		inside, cut, err := w.readChild(ctx, handle, child.Name())
		if cut {
			return cutFrom(at)
		}
		if err != nil {
			result.miss(w.pathOf(walkTarget{child: child.Name()}), unreadReason(err))
			continue
		}
		holdsDirs := slices.ContainsFunc(inside, func(entry os.DirEntry) bool { return entry.IsDir() })
		if !holdsDirs {
			groups[group] = append(groups[group], walkTarget{child: child.Name()})
			continue
		}
		for _, entry := range inside {
			if entry.IsDir() || entry.Type().IsRegular() {
				groups[group] = append(groups[group], walkTarget{child: child.Name(), inside: entry.Name()})
			}
		}
	}
	return listed(), result
}

func (w sizeWalk) readChild(ctx context.Context, handle *dirHandle, name string) (entries []os.DirEntry, cut bool, err error) {
	child, err := handle.open(name)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = child.Close() }()
	return readBatched(ctx, child)
}

func readBatched(ctx context.Context, dir *dirHandle) (entries []os.DirEntry, cut bool, err error) {
	listing, err := dir.root.Open(".")
	if err != nil {
		return nil, false, dir.named(err, "")
	}
	defer func() { _ = listing.Close() }()
	for batch := 0; ; batch++ {
		if batch > 0 && ctx.Err() != nil {
			return nil, true, nil
		}
		names, read := listing.ReadDir(walkEntriesBatch)
		entries = append(entries, names...)
		switch {
		case errors.Is(read, io.EOF):
			slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			return entries, false, nil
		case read != nil:
			return nil, false, dir.named(read, "")
		}
	}
}

func measureTree(ctx context.Context, dir *dirHandle, name string, at time.Time) measured {
	out := measured{}
	hour, day := at.Add(-volumeSizeHour), at.Add(-volumeSizeDay)
	info, err := dir.Lstat(name)
	if err != nil {
		out.fail(err, name)
		return out
	}
	if !info.IsDir() {
		countFile(&out, info, hour, day)
		return out
	}
	measureUnder(ctx, dir, name, hour, day, &out)
	return out
}

func measureUnder(ctx context.Context, dir *dirHandle, name string, hour, day time.Time, out *measured) {
	under, err := dir.open(name)
	if err != nil {
		out.fail(err, name)
		return
	}
	defer func() { _ = under.Close() }()
	listing, err := under.root.Open(".")
	if err != nil {
		out.fail(err, name)
		return
	}
	defer func() { _ = listing.Close() }()
	for {
		entries, read := nextBatch(listing)
		for _, entry := range entries {
			select {
			case <-ctx.Done():
				out.cut = true
				return
			default:
			}
			if entry.IsDir() {
				if out.depth+1 > volumeWalkDepth {
					out.refuse(errWalkTooDeep, entry.Name(), out.depth+1)
					continue
				}
				out.depth++
				measureUnder(ctx, under, entry.Name(), hour, day, out)
				out.depth--
				if out.cut {
					return
				}
				continue
			}
			info, err := entry.Info()
			if err != nil {
				out.refuse(err, entry.Name(), out.depth+1)
				continue
			}
			countFile(out, info, hour, day)
		}
		switch {
		case errors.Is(read, io.EOF):
			return
		case read != nil:
			out.fail(read, name)
			return
		}
	}
}

const volumeWalkDepth = 64

var errWalkTooDeep = errors.New("deeper than the walk descends")

func (out *measured) fail(err error, name string) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case out.depth == 0:
		out.unread = unreadReason(err)
	default:
		out.refuse(err, name, out.depth)
	}
}

func (out *measured) refuse(err error, name string, depth int) {
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if out.refused == 0 {
		out.refusedName, out.refusedDepth = name, depth
	}
	out.refused++
}

func refusedPath(dir, name string, depth int) string {
	if depth == 1 {
		return dir + "/" + name
	}
	return dir + "/.../" + name + " (depth " + strconv.Itoa(depth) + ")"
}

func countFile(out *measured, info os.FileInfo, hour, day time.Time) {
	if !info.Mode().IsRegular() {
		return
	}
	size := info.Size()
	out.size.Bytes += size
	if info.ModTime().Before(hour) {
		out.size.BytesOverHour += size
	}
	if info.ModTime().Before(day) {
		out.size.BytesOverDay += size
	}
}
