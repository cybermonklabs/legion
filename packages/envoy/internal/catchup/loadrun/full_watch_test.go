//go:build catchupload

package loadrun

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// fullFiles is the block files of the mailbox on one server. It holds each open, so that it can say how
// much of them is in the machine's memory and ask for it to leave, and it notes each time that the server
// itself opens one to read it.
type fullFiles struct {
	dir    string
	notify *os.File

	mu    sync.Mutex
	files map[string]*fullFile
	own   map[string]int
	open  map[string]time.Time
	loads []fullLoad
	// blind says that the driver itself reads the files, so that an opening says nothing of the server, and
	// missed that the machine dropped openings, so that nothing can be counted any more.
	blind, missed bool
}

type fullFile struct {
	file   *os.File
	first  uint64
	synced time.Time
}

// fullLoad is one time that a server read a block of its mailbox from its file. A block that it wrote to
// last is not among them: that one it keeps open.
type fullLoad struct {
	block          string
	first          uint64
	opened, closed time.Time
}

func watchFiles(dir string) (*fullFiles, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("watch %s: %w", dir, err)
	}
	f := &fullFiles{dir: dir, notify: os.NewFile(uintptr(fd), "inotify"), files: map[string]*fullFile{}, own: map[string]int{}, open: map[string]time.Time{}}
	if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_OPEN|unix.IN_CLOSE_WRITE|unix.IN_CLOSE_NOWRITE|unix.IN_CREATE|unix.IN_DELETE); err != nil {
		return nil, fmt.Errorf("watch %s: %w", dir, err)
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.blk"))
	if err != nil {
		return nil, err
	}
	// The machine keeps only so many openings that nobody has asked for, and a full mailbox has as many blocks.
	go f.follow()
	for _, name := range names {
		f.hold(filepath.Base(name))
	}
	return f, nil
}

// hold opens a block's file for the driver, which the watch then sees as well.
func (f *fullFiles) hold(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files[name] != nil {
		return
	}
	f.own[name]++
	file, err := os.Open(filepath.Join(f.dir, name))
	if err != nil {
		f.own[name]--
		return
	}
	f.files[name] = &fullFile{file: file}
}

func (f *fullFiles) follow() {
	buffer := make([]byte, 1<<16)
	for {
		n, err := f.notify.Read(buffer)
		if err != nil {
			return
		}
		now := time.Now()
		for at := 0; at+16 <= n; {
			mask, length := binary.NativeEndian.Uint32(buffer[at+4:]), int(binary.NativeEndian.Uint32(buffer[at+12:]))
			name := strings.TrimRight(string(buffer[at+16:at+16+length]), "\x00")
			at += 16 + length
			if mask&unix.IN_Q_OVERFLOW != 0 {
				f.mu.Lock()
				f.missed = f.missed || !f.blind
				f.mu.Unlock()
				names, _ := filepath.Glob(filepath.Join(f.dir, "*.blk"))
				for _, name := range names {
					f.hold(filepath.Base(name))
				}
			}
			if strings.HasSuffix(name, ".blk") {
				f.seen(name, mask, now)
			}
		}
	}
}

func (f *fullFiles) seen(name string, mask uint32, now time.Time) {
	if mask&unix.IN_CREATE != 0 {
		f.hold(name)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case mask&unix.IN_DELETE != 0:
		if held := f.files[name]; held != nil {
			_ = held.file.Close()
			delete(f.files, name)
		}
	case mask&unix.IN_OPEN != 0:
		if f.own[name] > 0 {
			f.own[name]--
		} else if !f.blind {
			f.open[name] = now
		}
	case mask&unix.IN_CLOSE_WRITE != 0:
		delete(f.open, name)
	case mask&unix.IN_CLOSE_NOWRITE != 0:
		if opened, ok := f.open[name]; ok {
			delete(f.open, name)
			f.loads = append(f.loads, fullLoad{block: name, first: f.firstOf(name), opened: opened, closed: now})
		}
	}
}

// firstOf is the number that a block begins with. The caller holds f.mu.
func (f *fullFiles) firstOf(name string) uint64 {
	held := f.files[name]
	if held == nil {
		return 0
	}
	if held.first == 0 {
		var head [12]byte
		if _, err := held.file.ReadAt(head[:], 0); err == nil {
			held.first = binary.LittleEndian.Uint64(head[4:]) &^ (3 << 62)
		}
	}
	return held.first
}

func (f *fullFiles) setBlind(blind bool) {
	// What the driver opened until now has been seen once this has passed.
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blind = blind
	clear(f.open)
}

// loadsBetween is every block that the server read then, and whether that is all of them.
func (f *fullFiles) loadsBetween(from, until time.Time) (loads []fullLoad, all bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, each := range f.loads {
		if !each.opened.Before(from) && each.opened.Before(until) {
			loads = append(loads, each)
		}
	}
	return loads, !f.missed
}

func (f *fullFiles) held() []*fullFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := make([]*fullFile, 0, len(f.files))
	for _, each := range f.files {
		held = append(held, each)
	}
	return held
}

// inMemory counts the pages of the files that lie in the machine's memory, and all of them.
func (f *fullFiles) inMemory() (resident, pages uint64, err error) {
	size := int64(os.Getpagesize())
	var seen []byte
	for _, each := range f.held() {
		stat, statErr := each.file.Stat()
		if statErr != nil || stat.Size() == 0 {
			continue
		}
		mapped, mapErr := unix.Mmap(int(each.file.Fd()), 0, int(stat.Size()), unix.PROT_READ, unix.MAP_SHARED)
		if mapErr != nil {
			err = errors.Join(err, mapErr)
			continue
		}
		count := int((stat.Size() + size - 1) / size)
		if cap(seen) < count {
			seen = make([]byte, count)
		}
		seen = seen[:count]
		if _, _, code := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&mapped[0])), uintptr(len(mapped)), uintptr(unsafe.Pointer(&seen[0]))); code != 0 {
			err = errors.Join(err, code)
		} else {
			pages += uint64(count)
			for _, page := range seen {
				resident += uint64(page & 1)
			}
		}
		_ = unix.Munmap(mapped)
	}
	return resident, pages, err
}

// leaveMemory asks the machine to give up the pages of the files. It keeps those that are not on the disk
// yet, so with sync the files that were written to go there first.
func (f *fullFiles) leaveMemory(sync bool) (err error) {
	for _, each := range f.held() {
		if sync {
			if stat, statErr := each.file.Stat(); statErr == nil && !stat.ModTime().Before(each.synced) {
				each.synced = time.Now()
				err = errors.Join(err, each.file.Sync())
			}
		}
		if adviseErr := unix.Fadvise(int(each.file.Fd()), 0, 0, unix.FADV_DONTNEED); adviseErr != nil && !errors.Is(adviseErr, unix.EBADF) {
			err = errors.Join(err, adviseErr)
		}
	}
	return err
}

func (f *fullFiles) close() {
	_ = f.notify.Close()
	for _, each := range f.held() {
		_ = each.file.Close()
	}
}

// fullShareInMemory is which share of the mailbox's files of all three servers lies in the machine's memory.
func (r *fullRun) shareInMemory() (float64, error) {
	var resident, pages uint64
	for _, files := range r.files {
		some, all, err := files.inMemory()
		if err != nil {
			return 0, err
		}
		resident, pages = resident+some, pages+all
	}
	if pages == 0 {
		return 0, errors.New("the mailbox has no file")
	}
	return float64(resident) / float64(pages), nil
}

// fullAlike is how many times what a server says of its resident memory the program may measure for it, and the other way
// round. Both are the kernel's number for one process, read one after the other, and between the two a server does not
// double by the blocks that it loads. The copy of the test binary that starts one holds a tenth of what the smallest does.
const fullAlike = 2

// startPart has no result where the program measures another process than a server itself, or where a server has not the
// processors of the configuration, also in a part that has to see a planted fault. It has the mailbox's files
// leave the machine's memory.
func (r *fullRun) startPart(phase string, judged bool) {
	r.t.Helper()
	r.judgeMeasured(phase)
	r.outOfMemory(phase, judged)
}

func (r *fullRun) judgeMeasured(phase string) {
	r.t.Helper()
	for server, member := range r.cluster.running() {
		if member == nil {
			continue
		}
		var said struct {
			Memory uint64 `json:"mem"`
			Procs  int    `json:"gomaxprocs"`
		}
		err := fullMonitored(r.cluster.monitor[server], "/varz", &said)
		_, measured := member.usage()
		if err != nil || measured == 0 || measured > fullAlike*said.Memory || said.Memory > fullAlike*measured {
			r.noResult("%s: the program measures %.3f GiB of resident memory for %s, which says that it has %.3f: %v", phase, float64(measured)/(1<<30), plainMember(server), float64(said.Memory)/(1<<30), err)
			continue
		}
		if said.Procs != r.c.ServerProcs {
			r.noResult("%s: %s was to use %d processors and says %d", phase, plainMember(server), r.c.ServerProcs, said.Procs)
		}
		r.report("store", fmt.Sprintf("%s: resident memory of %s at its start, where it says itself that it has %.3f GiB", phase, plainMember(server), float64(said.Memory)/(1<<30)), float64(measured)/(1<<30), "GiB")
	}
}

// outOfMemory has the mailbox's files leave the machine's memory before a part, and says how much is left.
func (r *fullRun) outOfMemory(part string, judged bool) {
	r.t.Helper()
	for _, files := range r.files {
		if err := files.leaveMemory(true); err != nil {
			r.event("%s: ask the mailbox's files to leave the memory: %v", part, err)
		}
	}
	share, err := r.shareInMemory()
	switch {
	case err != nil:
		r.lacks(r.c.Scale == 1, "%s: nobody can tell how much of the mailbox lies in the machine's memory: %v", part, err)
		return
	case judged && share > 0.01:
		r.lacks(r.c.Scale == 1 || r.tellsMemory, "%s starts with %.2f%% of the mailbox's files in the machine's memory, and at most 1%% may be", part, 100*share)
	}
	r.report("store", part+": share of the mailbox's files in the machine's memory at its start", 100*share, "%")
}

// keepOutOfMemory asks the files to leave every so often until ctx ends.
func (r *fullRun) keepOutOfMemory(ctx context.Context) {
	ticker := time.NewTicker(r.c.Drop)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, files := range r.files {
				_ = files.leaveMemory(false)
			}
		}
	}
}

// startWatching notes, each second, what every process has used, and each minute what each stream's files
// are and how much of the mailbox lies in memory, until the run ends.
func (r *fullRun) startWatching() {
	r.t.Helper()
	for server := range 3 {
		files, err := watchFiles(r.blocksDir(server, plainMail))
		if err != nil {
			r.t.Fatal(err)
		}
		r.t.Cleanup(files.close)
		r.files = append(r.files, files)
	}
	// A machine whose answer does not change when a page is given up cannot be asked.
	_ = r.files[0].leaveMemory(true)
	resident, pages, err := r.files[0].inMemory()
	r.tellsMemory = err == nil && pages != 0 && resident < pages/2
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		looked := time.Now().Add(-time.Hour)
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
			}
			r.look()
			if time.Since(looked) >= 10*time.Second {
				looked = time.Now()
				r.lookAtStores()
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
			}
			if share, err := r.shareInMemory(); err == nil {
				r.currentRows().row("memory", time.Now(), *r.phase.Load(), fmt.Sprintf("%.6f", share))
			}
		}
	}()
	for server := range 3 {
		go r.probeDisk(server)
	}
	go func() {
		// How late the driver itself is woken, which is in each of its times.
		for r.ctx.Err() == nil {
			before := time.Now()
			time.Sleep(20 * time.Millisecond)
			if late := time.Since(before) - 20*time.Millisecond; late > 5*time.Millisecond {
				r.currentRows().row("driver-late", before, int64(late))
			}
		}
	}()
}

// probeDisk writes to the disk under a server's store as one of its synced writes does, until the run ends.
func (r *fullRun) probeDisk(server int) {
	file, err := os.CreateTemp(r.cluster.roots[server], "probe-")
	if err != nil {
		r.event("the disk of %s cannot be probed: %v", plainMember(server), err)
		return
	}
	defer func() { _ = file.Close() }()
	block := make([]byte, 4096)
	for r.ctx.Err() == nil {
		began := time.Now()
		_, err := file.WriteAt(block, 0)
		if err == nil {
			err = file.Sync()
		}
		if err != nil {
			r.event("the disk of %s cannot be probed: %v", plainMember(server), err)
			return
		}
		r.currentRows().row("disk-probe", began, plainMember(server), int64(time.Since(began)))
		time.Sleep(200 * time.Millisecond)
	}
}

// fullBefore is how long before the load the disks are looked at. The servers have just begun anew on full
// stores then, so what this shows has no limit.
const fullBefore = 5 * time.Minute

// reportBefore says how long the driver's own synced writes to each disk took between from and until.
func (r *fullRun) reportBefore(phase string, from, until time.Time) {
	r.t.Helper()
	took := r.probesOf(from, until)
	for server := range 3 {
		name, times := plainMember(server), took[plainMember(server)]
		var disk plainDisk
		if server < len(r.disks) {
			disk = r.disks[server]
		}
		p99, longest := math.Inf(1), math.Inf(1)
		if len(times) != 0 {
			p99, longest = measure(slices.Clone(times), 0, nil).P99Seconds, slices.Max(times)
		}
		r.currentRows().row("disk-before", name, disk.Path, disk.Device, from, until, len(times), fullNumberOf(p99*1000), fullNumberOf(longest*1000))
		r.report("store", fmt.Sprintf("%s: p99 of %d bare synced writes to the disk of %s (%s) in the %s before", phase, len(times), name, disk.Device, until.Sub(from).Round(time.Second)), p99*1000, "ms")
	}
}

// probesOf is how long the driver's synced writes to each server's disk took between from and until.
func (r *fullRun) probesOf(from, until time.Time) map[string][]float64 {
	r.t.Helper()
	r.currentRows().flush()
	took := map[string][]float64{}
	if err := fullEachRow(r.rowsDir, "disk-probe", func(_ string, row fullCells) {
		if at := row.time("at"); !at.Before(from) && !at.After(until) {
			took[row.text("server")] = append(took[row.text("server")], float64(row.number("took_ns"))/1e9)
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	return took
}

// reportDisks says how long the disks took for a synced write while a part ran, what each disk wrote then for
// everybody, and what each server itself read and wrote.
func (r *fullRun) reportDisks(question, phase string, from, until time.Time) {
	r.t.Helper()
	took := r.probesOf(from, until)
	type stretch struct{ last, sum fullOwn }
	own, device := map[string]*stretch{}, map[string]*stretch{}
	each := func(table string, into map[string]*stretch, of func(row fullCells) fullOwn) {
		if err := fullEachRow(r.rowsDir, table, func(_ string, row fullCells) {
			if at := row.time("at"); at.Before(from) || at.After(until) {
				return
			}
			now, server := of(row), row.text("server")
			s := into[server]
			if s == nil {
				s = &stretch{last: now}
				into[server] = s
			}
			s.sum, s.last = s.sum.plus(now.since(s.last)), now
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	each("disk-own", own, func(row fullCells) fullOwn {
		return fullOwn{read: row.number("read_bytes"), written: row.number("write_bytes"), faults: row.number("major_faults"), calls: row.number("write_calls")}
	})
	each("disks", device, func(row fullCells) fullOwn { return fullOwn{written: row.number("bytes"), calls: row.number("writes")} })
	seconds := until.Sub(from).Seconds()
	for server := range 3 {
		if a, b := own[plainMember(server)], device[plainMember(server)]; a != nil && b != nil {
			r.report(question, fmt.Sprintf("%s: read by %s from its disk", phase, plainMember(server)), float64(a.sum.read)/seconds/1e6, "MB a second")
			r.report(question, fmt.Sprintf("%s: major faults of %s", phase, plainMember(server)), float64(a.sum.faults), "faults")
			r.report(question, fmt.Sprintf("%s: written by %s, while its disk wrote %.1f MB a second for everybody", phase, plainMember(server), float64(b.sum.written)/seconds/1e6), float64(a.sum.written)/seconds/1e6, "MB a second")
			r.report(question, fmt.Sprintf("%s: writes that the disk of %s completed for everybody", phase, plainMember(server)), float64(b.sum.calls)/seconds, "a second")
			r.report(question, fmt.Sprintf("%s: calls of %s to write to anything", phase, plainMember(server)), float64(a.sum.calls)/seconds, "a second")
		}
		times := took[plainMember(server)]
		r.report(question, fmt.Sprintf("%s: p99 of %d synced writes of the driver to the disk of %s", phase, len(times), plainMember(server)), measure(slices.Clone(times), 0, nil).P99Seconds, "s")
		r.report(question, fmt.Sprintf("%s: longest of them", phase), longestOf(times), "s")
	}
}

// fullOwn is what a process has read from its disk and written to it, its major faults and its calls to write.
type fullOwn struct{ read, written, faults, calls uint64 }

// since is what came to before until o. The kernel counts for each process from nothing, so where a number has fallen a
// new process has taken the place of the one before.
func (o fullOwn) since(before fullOwn) fullOwn {
	if o.read < before.read || o.written < before.written || o.faults < before.faults || o.calls < before.calls {
		return o
	}
	return fullOwn{o.read - before.read, o.written - before.written, o.faults - before.faults, o.calls - before.calls}
}

func (o fullOwn) plus(more fullOwn) fullOwn {
	return fullOwn{o.read + more.read, o.written + more.written, o.faults + more.faults, o.calls + more.calls}
}

func fullOwnDisk(pid int) fullOwn {
	usage, _ := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return fullOwnOf(string(usage), string(stat))
}

func fullOwnOf(usage, stat string) (own fullOwn) {
	for line := range strings.Lines(usage) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
		number, _ := strconv.ParseUint(value, 10, 64)
		switch name {
		case "read_bytes":
			own.read = number
		case "write_bytes":
			own.written = number
		case "syscw":
			own.calls = number
		}
	}
	if fields := strings.Fields(stat[strings.LastIndex(stat, ")")+1:]); len(fields) > 9 {
		own.faults, _ = strconv.ParseUint(fields[9], 10, 64)
	}
	return own
}

func (r *fullRun) look() {
	now, phase, rows := time.Now(), *r.phase.Load(), r.currentRows()
	sample := plainSample{at: now, phase: phase}
	note := func(name string, seconds float64, resident uint64) {
		rows.row("processes", now, phase, name, strconv.FormatFloat(seconds, 'f', 2, 64), resident)
	}
	for i, member := range r.cluster.running() {
		sample.disk[i] = r.cluster.disk(i)
		rows.row("disks", now, phase, plainMember(i), sample.disk[i].Writes, sample.disk[i].Bytes, sample.disk[i].Flushes)
		if member != nil {
			sample.cpu[i], sample.resident[i] = member.usage()
			note(plainMember(i), sample.cpu[i], sample.resident[i])
			own := fullOwnDisk(member.pid())
			rows.row("disk-own", now, phase, plainMember(i), own.read, own.written, own.faults, own.calls)
		}
	}
	r.replicasMu.Lock()
	others := append([]*plainProcess(nil), r.replicas...)
	r.replicasMu.Unlock()
	r.missingMu.Lock()
	others = append(others, r.writers...)
	if r.reader != nil {
		others = append(others, r.reader)
	}
	r.missingMu.Unlock()
	for _, process := range others {
		seconds, resident := process.usage()
		note(process.name, seconds, resident)
	}
	sample.driver, sample.memory = processUsage(os.Getpid())
	note("driver", sample.driver, sample.memory)
	r.samplesMu.Lock()
	r.samples = append(r.samples, sample)
	r.samplesMu.Unlock()
}

// fullStoreLook is what a stream is made of at one moment.
type fullStoreLook struct {
	at          time.Time
	stream      string
	blocks      [3]int
	bytes       [3]uint64
	first, last uint64
	messages    uint64
	held        uint64
}

func (r *fullRun) lookAtStores() {
	for _, stream := range []string{plainMail, plainPosition, fullFanout, plainMessages} {
		look := fullStoreLook{at: time.Now(), stream: stream}
		for server := range 3 {
			_ = filepath.WalkDir(r.blocksDir(server, stream), func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return nil
				}
				if info, err := entry.Info(); err == nil {
					look.bytes[server] += uint64(info.Size())
					if strings.HasSuffix(path, ".blk") {
						look.blocks[server]++
					}
				}
				return nil
			})
		}
		if info, err := r.info(stream); err == nil {
			look.first, look.last, look.messages, look.held = info.State.FirstSeq, info.State.LastSeq, info.State.Msgs, info.State.Bytes
		}
		rows := r.currentRows()
		for server := range 3 {
			rows.row("stores", look.at, *r.phase.Load(), stream, plainMember(server), look.blocks[server], look.bytes[server], look.first, look.last, look.messages, look.held)
		}
		r.samplesMu.Lock()
		r.storeLooks = append(r.storeLooks, look)
		r.samplesMu.Unlock()
	}
}
