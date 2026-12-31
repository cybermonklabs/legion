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

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	volumeWalkBudget   = time.Minute
	volumeWalkInterval = time.Hour
	volumeSizeHour     = time.Hour
	volumeSizeDay      = 24 * time.Hour
)

type walkResult struct {
	Sizes          []shimwire.LauncherVolumeSize
	SizesOmitted   int
	PartlyOmitted  int
	CutOmitted     int
	At             time.Time
	Partial        bool
	Missing        []shimwire.LauncherVolumeMissing
	MissingOmitted int
	freeable       int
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
	least := r.freeable
	for at := r.freeable; at < len(r.Sizes); at++ {
		if r.Sizes[at].Bytes <= r.Sizes[least].Bytes {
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
	if dropped.Cut {
		r.CutOmitted++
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
	root     string
	freeable []walkTarget
	now      func() time.Time
	after    func(time.Duration) (<-chan time.Time, func())
	budget   time.Duration
	measure  func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured
}

func freeableTargets(volumeRoot string, roots []ReclaimableRoot) []walkTarget {
	var targets []walkTarget
	for _, root := range roots {
		names := strings.SplitN(strings.TrimPrefix(root.Path, volumeRoot+"/"), "/", 3)
		if len(names) < 2 {
			continue
		}
		if target := (walkTarget{child: names[0], inside: names[1]}); !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	return targets
}

func (w sizeWalk) run(ctx context.Context) walkResult {
	ctx, stop := w.limit(ctx, w.budget)
	defer stop()
	result := walkResult{At: w.now()}
	handle, err := openVolumeDir(w.root)
	if err != nil {
		result.miss(w.root, unreadReason(err))
		return result
	}
	defer func() { _ = handle.Close() }()
	w.measureEach(ctx, handle, w.freeableThere(handle, &result), 1, &result)
	result.freeable = len(result.Sizes)
	w.measureEach(ctx, handle, w.targets(ctx, handle, &result), 0, &result)
	return result
}

func (w sizeWalk) limit(ctx context.Context, within time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	ended, stop := w.after(within)
	done := make(chan struct{})
	go func() {
		select {
		case <-ended:
			cancel()
		case <-done:
		}
	}()
	return ctx, func() {
		close(done)
		stop()
		cancel()
	}
}

func (w sizeWalk) freeableThere(handle *dirHandle, result *walkResult) []walkTarget {
	var there []walkTarget
	for _, target := range w.freeable {
		info, err := lstatInside(handle, target)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			result.miss(w.pathOf(target), unreadReason(err))
		case info.IsDir():
			there = append(there, target)
		}
	}
	return there
}

func lstatInside(root *dirHandle, target walkTarget) (os.FileInfo, error) {
	child, err := root.open(target.child)
	if err != nil {
		return nil, err
	}
	defer func() { _ = child.Close() }()
	return child.Lstat(target.inside)
}

func (w sizeWalk) measureEach(ctx context.Context, handle *dirHandle, targets []walkTarget, others int, result *walkResult) {
	for at, target := range targets {
		if ctx.Err() != nil {
			w.cut(result, targets[at:])
			return
		}
		one, err := w.measureTarget(ctx, handle, target, len(targets)-at+others, result.At)
		if err != nil {
			result.miss(w.pathOf(target), unreadReason(err))
			continue
		}
		if one.unread != "" {
			result.miss(w.pathOf(target), one.unread)
			continue
		}
		one.size.Path = w.pathOf(target)
		one.size.Cut = one.cut
		if one.refused > 0 {
			one.size.Refused = refusedPath(one.size.Path, one.refusedName, one.refusedDepth)
			one.size.Refusals = one.refused
		}
		result.keep(one.size)
	}
}

func (w sizeWalk) measureTarget(ctx context.Context, root *dirHandle, target walkTarget, shares int, at time.Time) (measured, error) {
	if shares > 1 {
		left := w.budget - w.now().Sub(at)
		share, stop := w.limit(ctx, max(left/time.Duration(shares), time.Nanosecond))
		defer stop()
		ctx = share
	}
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

const restUnlisted = "the walk ended before it listed what else is in it"

func (w sizeWalk) cut(result *walkResult, targets []walkTarget) {
	result.Partial = true
	for at, target := range targets {
		if len(result.Missing) >= shimwire.VolumeReportSizesMissing {
			result.MissingOmitted += len(targets) - at
			return
		}
		reason := ""
		if target.inside == "" {
			reason = w.reasonUnlisted(target.child)
		}
		result.miss(w.pathOf(target), reason)
	}
}

func (w sizeWalk) reasonUnlisted(child string) string {
	if slices.ContainsFunc(w.freeable, func(target walkTarget) bool { return child == "" || target.child == child }) {
		return restUnlisted
	}
	return ""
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

func (w sizeWalk) targets(ctx context.Context, handle *dirHandle, result *walkResult) []walkTarget {
	children, cut, err := readBatched(ctx, handle)
	switch {
	case cut:
		result.Partial = true
		result.miss(w.root, w.reasonUnlisted(""))
		return nil
	case err != nil:
		result.miss(w.root, unreadReason(err))
		return nil
	}
	var targets []walkTarget
	cutFrom := func(at int) []walkTarget {
		for _, unlisted := range children[at:] {
			targets = append(targets, walkTarget{child: unlisted.Name()})
		}
		w.cut(result, targets)
		return nil
	}
	for at, child := range children {
		if ctx.Err() != nil {
			return cutFrom(at)
		}
		if !child.IsDir() {
			targets = append(targets, walkTarget{child: child.Name()})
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
			targets = append(targets, walkTarget{child: child.Name()})
			continue
		}
		for _, entry := range inside {
			target := walkTarget{child: child.Name(), inside: entry.Name()}
			if (entry.IsDir() || entry.Type().IsRegular()) && !slices.Contains(w.freeable, target) {
				targets = append(targets, target)
			}
		}
	}
	return targets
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
