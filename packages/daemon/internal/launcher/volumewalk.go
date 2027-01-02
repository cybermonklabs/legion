package launcher

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"iter"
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
	volumeWalkBudget     = time.Minute
	volumeWalkInterval   = time.Hour
	volumeSizeHour       = time.Hour
	volumeSizeDay        = 24 * time.Hour
	walkHardLinkMinBytes = 1 << 20
	walkHardLinkLimit    = 4096
)

type walkResult struct {
	Sizes          []shimwire.LauncherVolumeSize
	SizesOmitted   int
	PartlyOmitted  int
	At             time.Time
	Partial        bool
	Missing        []shimwire.LauncherVolumeMissing
	MissingOmitted int
	freeable       int
	listed         []walkTarget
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
	for at := least + 1; at < len(r.Sizes); at++ {
		if bySize(r.Sizes[at], r.Sizes[least]) < 0 {
			least = at
		}
	}
	dropped := size
	if bySize(size, r.Sizes[least]) > 0 {
		dropped = r.Sizes[least]
		r.Sizes = append(slices.Delete(r.Sizes, least, least+1), size)
	}
	r.SizesOmitted++
	if dropped.Refused != "" {
		r.PartlyOmitted++
	}
}

func bySize(a, b shimwire.LauncherVolumeSize) int {
	aCut, bCut := strings.HasPrefix(a.Refused, restUncounted), strings.HasPrefix(b.Refused, restUncounted)
	switch {
	case aCut && !bCut:
		return 1
	case bCut && !aCut:
		return -1
	}
	return cmp.Compare(a.Bytes, b.Bytes)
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

type walkTurn struct {
	context.Context
	of    *measuring
	yield func(struct{}) bool
}

func (t walkTurn) rest() {
	if t.of == nil {
		return
	}
	select {
	case <-t.of.share.Done():
		t.yield(struct{}{})
	default:
	}
}

type measuring struct {
	target walkTarget
	list   func(walkTurn)
	share  context.Context
	next   func() (struct{}, bool)
	stop   func()
	out    measured
	err    error
}

func measuringEach(targets []walkTarget) []*measuring {
	all := make([]*measuring, len(targets))
	for at, target := range targets {
		all[at] = &measuring{target: target}
	}
	return all
}

func (m *measuring) end() {
	if m.stop != nil {
		m.stop()
	}
}

func endEach(all []*measuring) {
	for _, m := range all {
		m.end()
	}
}

type sizeWalk struct {
	root     string
	freeable []walkTarget
	now      func() time.Time
	after    func(time.Duration) (<-chan time.Time, func())
	budget   time.Duration
	measure  func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured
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
	freeable := measuringEach(w.freeableThere(handle, &result))
	defer endEach(freeable)
	resting := w.round(ctx, handle, freeable, nil, 1, &result)
	var found []walkTarget
	listing := &measuring{list: func(turn walkTurn) { found = w.targets(turn, handle, &result) }}
	defer listing.end()
	for !w.turn(ctx, handle, listing, 1+len(resting), result.At) && ctx.Err() == nil {
		resting = w.round(ctx, handle, resting, nil, 1, &result)
	}
	listing.end()
	late, others := w.lateFirst(found)
	listed := measuringEach(slices.Concat(late, others))
	defer endEach(listed)
	resting = w.round(ctx, handle, listed, resting, 0, &result)
	for _, group := range w.freeableFirst(resting) {
		for len(group) > 0 && ctx.Err() == nil {
			group = w.round(ctx, handle, group, nil, 0, &result)
		}
	}
	w.keepEach(freeable, &result)
	w.keepEach(listed[:len(late)], &result)
	result.freeable = len(result.Sizes)
	w.keepEach(listed[len(late):], &result)
	return result
}

func (w sizeWalk) lateFirst(targets []walkTarget) (late, others []walkTarget) {
	for _, target := range targets {
		if slices.Contains(w.freeable, target) {
			late = append(late, target)
		} else {
			others = append(others, target)
		}
	}
	return late, others
}

func (w sizeWalk) freeableFirst(resting []*measuring) [2][]*measuring {
	var groups [2][]*measuring
	for _, m := range resting {
		at := 1
		if slices.Contains(w.freeable, m.target) {
			at = 0
		}
		groups[at] = append(groups[at], m)
	}
	return groups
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
			result.listed = append(result.listed, target)
		case info.IsDir():
			there = append(there, target)
		}
	}
	result.listed = append(result.listed, there...)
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

func (w sizeWalk) round(ctx context.Context, root *dirHandle, going, resting []*measuring, others int, result *walkResult) []*measuring {
	for at, m := range going {
		if ctx.Err() != nil {
			if m.next == nil {
				w.cut(result, targetsOf(going[at:]))
			}
			return nil
		}
		switch whole := w.turn(ctx, root, m, len(going)-at+len(resting)+others, result.At); {
		case whole && m.err != nil:
			result.miss(w.pathOf(m.target), unreadReason(m.err))
		case whole && m.out.unread != "":
			result.miss(w.pathOf(m.target), m.out.unread)
		case whole:
		case len(resting) < shimwire.VolumeReportSizes:
			resting = append(resting, m)
		default:
			m.end()
		}
	}
	return resting
}

func targetsOf(all []*measuring) []walkTarget {
	targets := make([]walkTarget, len(all))
	for at, m := range all {
		targets[at] = m.target
	}
	return targets
}

func (w sizeWalk) turn(ctx context.Context, root *dirHandle, m *measuring, shares int, at time.Time) (whole bool) {
	m.share = ctx
	if shares > 1 {
		left := w.budget - w.now().Sub(at)
		share, stop := w.limit(ctx, max(left/time.Duration(shares), time.Nanosecond))
		defer stop()
		m.share = share
	}
	if m.next == nil {
		w.begin(ctx, root, m, at)
	}
	_, rests := m.next()
	return !rests
}

func (w sizeWalk) begin(ctx context.Context, root *dirHandle, m *measuring, at time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	next, stop := iter.Pull(func(yield func(struct{}) bool) {
		turn := walkTurn{Context: ctx, of: m, yield: yield}
		if m.list != nil {
			m.list(turn)
			return
		}
		m.out, m.err = w.measureTarget(turn, root, m.target, at)
	})
	m.next = next
	m.stop = func() {
		cancel()
		stop()
	}
}

func (w sizeWalk) measureTarget(ctx walkTurn, root *dirHandle, target walkTarget, at time.Time) (measured, error) {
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

const restUncounted = "what was left when its time was over"

func (w sizeWalk) keepEach(all []*measuring, result *walkResult) {
	endEach(all)
	for _, m := range all {
		if m.next == nil || m.err != nil || m.out.unread != "" {
			continue
		}
		size := m.out.size
		size.Path = w.pathOf(m.target)
		if m.out.refused > 0 {
			size.Refused, size.Refusals = refusedPath(size.Path, m.out.refusedName, m.out.refusedDepth), m.out.refused
		}
		if m.out.cut {
			size.Refusals++
			if size.Refused != "" {
				size.Refused = ", and " + size.Refused
			}
			size.Refused = restUncounted + size.Refused
		}
		result.keep(size)
	}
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

func (w sizeWalk) targets(ctx walkTurn, handle *dirHandle, result *walkResult) []walkTarget {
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
		ctx.rest()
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
			if (entry.IsDir() || entry.Type().IsRegular()) && !slices.Contains(result.listed, target) {
				targets = append(targets, target)
			}
		}
	}
	return targets
}

func (w sizeWalk) readChild(ctx walkTurn, handle *dirHandle, name string) (entries []os.DirEntry, cut bool, err error) {
	child, err := handle.open(name)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = child.Close() }()
	return readBatched(ctx, child)
}

func readBatched(ctx walkTurn, dir *dirHandle) (entries []os.DirEntry, cut bool, err error) {
	listing, err := dir.root.Open(".")
	if err != nil {
		return nil, false, dir.named(err, "")
	}
	defer func() { _ = listing.Close() }()
	for batch := 0; ; batch++ {
		if batch > 0 {
			ctx.rest()
			if ctx.Err() != nil {
				return nil, true, nil
			}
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

type walkInode struct {
	dev uint64
	ino uint64
}

type walkStat struct {
	lstat func(*dirHandle, string) (os.FileInfo, error)
	info  func(os.DirEntry) (os.FileInfo, error)
}

func measureTree(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
	stat := walkStat{lstat: (*dirHandle).Lstat, info: os.DirEntry.Info}
	return stat.measure(ctx, dir, name, at)
}

func (stat walkStat) measure(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
	out := measured{}
	hour, day := at.Add(-volumeSizeHour), at.Add(-volumeSizeDay)
	info, err := stat.lstat(dir, name)
	if err != nil {
		out.fail(err, name)
		return out
	}
	if !info.IsDir() {
		if err := countFile(&out, info, hour, day, nil); err != nil {
			out.fail(err, name)
		}
		return out
	}
	stat.measureUnder(ctx, dir, name, hour, day, &out, make(map[walkInode]struct{}))
	return out
}

func (stat walkStat) measureUnder(ctx walkTurn, dir *dirHandle, name string, hour, day time.Time, out *measured, seen map[walkInode]struct{}) {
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
			ctx.rest()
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
				stat.measureUnder(ctx, under, entry.Name(), hour, day, out, seen)
				out.depth--
				if out.cut {
					return
				}
				continue
			}
			info, err := stat.info(entry)
			if err == nil {
				err = countFile(out, info, hour, day, seen)
			}
			if err != nil {
				out.refuse(err, entry.Name(), out.depth+1)
			}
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

var errMissingAllocationStat = errors.New("file allocation stat unavailable")

func countFile(out *measured, info os.FileInfo, hour, day time.Time, seen map[walkInode]struct{}) error {
	if !info.Mode().IsRegular() {
		return nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return errMissingAllocationStat
	}
	const statBlockBytes = 512
	size := stat.Blocks * statBlockBytes
	if seen != nil && stat.Nlink > 1 && size >= walkHardLinkMinBytes {
		inode := walkInode{dev: uint64(stat.Dev), ino: stat.Ino}
		if _, counted := seen[inode]; counted {
			return nil
		}
		if len(seen) >= walkHardLinkLimit {
			out.size.HardLinkLimitReached = true
		} else {
			seen[inode] = struct{}{}
		}
	}
	out.size.Bytes += size
	if info.ModTime().Before(hour) {
		out.size.BytesOverHour += size
	}
	if info.ModTime().Before(day) {
		out.size.BytesOverDay += size
	}
	return nil
}
