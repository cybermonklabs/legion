package codegraphbases

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/sys/unix"
)

const retirementPoll = 250 * time.Millisecond
const retirementWarmBudget = 2 * time.Second
const retirementWarmRefresh = 10 * time.Second
const retirementHolderRefresh = time.Minute

const retirementRetryBackoff = retirementPoll

type retirementBackoff struct {
	at       time.Time
	wait     time.Duration
	revision uint64
}

var errRetirementDeferred = errors.New("retirement verification deferred")

// QueueRetirement discovers and records a checkout's eligible legacy targets.
func (c Consumer) QueueRetirement(ctx context.Context, checkout string) error {
	c.retirementMode = retirementEnqueue
	return c.retireRequestedIndex(ctx, checkout)
}

// NativeRetirementCheckout binds the approved mount view to one inherited checkout directory.
type NativeRetirementCheckout struct {
	Path string
	Root *os.File
}

func (native *NativeRetirementCheckout) check() error {
	if native.Root == nil || !filepath.IsAbs(native.Path) || filepath.Clean(native.Path) != native.Path {
		return fmt.Errorf("%w: missing native checkout directory", errRetirementUnknown)
	}
	identity, err := retirementCheckoutFileIdentity(native.Root)
	if err != nil {
		return fmt.Errorf("%w: inspect inherited checkout %q: %v", errRetirementUnknown, native.Path, err)
	}
	return identity.checkPath(native.Path)
}

type retirementCheckoutIdentity struct {
	device uint64
	inode  uint64
	mount  uint64
}

type retirementCheckoutBinding struct {
	root     *os.File
	identity retirementCheckoutIdentity
}

func retirementCheckoutMountID(fd int) (uint64, error) {
	var stat unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stat); err == nil &&
		stat.Mask&unix.STATX_MNT_ID != 0 && stat.Mnt_id != 0 {
		return stat.Mnt_id, nil
	}
	body, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(body)) {
		if value, found := strings.CutPrefix(line, "mnt_id:"); found {
			if mount, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil && mount != 0 {
				return mount, nil
			}
			break
		}
	}
	return 0, errors.New("no mount ID for the open directory")
}

func retirementCheckoutFileIdentity(file *os.File) (retirementCheckoutIdentity, error) {
	fd := int(file.Fd())
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return retirementCheckoutIdentity{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return retirementCheckoutIdentity{}, errors.New("descriptor is not a directory")
	}
	mount, err := retirementCheckoutMountID(fd)
	if err != nil {
		return retirementCheckoutIdentity{}, err
	}
	return retirementCheckoutIdentity{device: uint64(stat.Dev), inode: stat.Ino, mount: mount}, nil
}

func (identity retirementCheckoutIdentity) checkPath(checkout string) error {
	fd, err := unix.Open(checkout, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open visible checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	live := os.NewFile(uintptr(fd), checkout)
	defer live.Close()
	current, err := retirementCheckoutFileIdentity(live)
	if err != nil {
		return fmt.Errorf("%w: identify visible checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	if current != identity {
		return fmt.Errorf("%w: checkout %q changed identity or mount", errRetirementUnknown, checkout)
	}
	return nil
}

func bindRetirementCheckout(checkout string, checkoutDir int) (*retirementCheckoutBinding, error) {
	fd, err := unix.Openat(checkoutDir, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: open bound checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	root := os.NewFile(uintptr(fd), checkout)
	identity, err := retirementCheckoutFileIdentity(root)
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("%w: identify bound checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	if err := identity.checkPath(checkout); err != nil {
		root.Close()
		return nil, err
	}
	return &retirementCheckoutBinding{root: root, identity: identity}, nil
}

// RunRetirementOwner serves one checkout mount view for the lifetime of its supervisor.
// All views of this store coordinate through the receipt and verifier-slot files.
func (c Consumer) RunRetirementOwner(ctx context.Context, view string, native *NativeRetirementCheckout) error {
	if native != nil {
		if err := native.check(); err != nil {
			return err
		}
	}
	queue := filepath.Join(c.Root, pendingDeletions)
	if err := os.MkdirAll(queue, 0700); err != nil {
		return err
	}
	dir, err := unix.Open(queue, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	lease, err := lockRetirementEntry(dir, "owner-"+checkoutHash(view)+".lock", true)
	if err != nil {
		return fmt.Errorf("claim retirement owner for %q: %w", view, err)
	}
	defer unix.Close(lease)
	for i := range retirementCheckoutWorkers {
		slot, err := lockRetirementWorkerSlot(dir, i)
		if errors.Is(err, errLegacyBusy) {
			continue
		}
		if err != nil {
			return err
		}
		if err := unix.Close(slot); err != nil {
			return err
		}
	}
	if c.Log != nil {
		c.Log = &retirementLog{Writer: c.Log}
	}
	watch := watchRetirementQueue(queue)
	defer watch.close()
	ctx, cancel := context.WithCancel(ctx)
	workers := verifierPool{ctx: ctx, consumer: c, native: native}
	defer workers.close()
	holds := make(map[string]*retirementHold)
	defer func() {
		for _, hold := range holds {
			hold.close()
		}
	}()
	var running sync.WaitGroup
	defer func() {
		cancel()
		running.Wait()
	}()
	c.retirementVerifier = workers.verify
	c.retirementMode = retirementOwner
	if native != nil {
		c.retirementMode = retirementMicroVMOwner
	}
	var mu sync.Mutex
	active := make(map[string]<-chan struct{})
	backoff := make(map[string]retirementBackoff)
	warmed := make(map[[2]string]time.Time)
	c.retirementHeld = func(checkout, index string, checkoutDir int) {
		watch.reader(index)
		request := retirementRequest{Checkout: checkout, Directory: filepath.Base(index), BudgetMS: retirementWarmBudget.Milliseconds()}
		key := [2]string{request.Checkout, request.Directory}
		mu.Lock()
		if time.Since(warmed[key]) < retirementWarmRefresh {
			mu.Unlock()
			return
		}
		slot, err := tryRetirementWorker(dir, retirementCheckoutWorkers)
		if err != nil {
			mu.Unlock()
			if !errors.Is(err, errLegacyBusy) {
				c.log("reserve warm retirement verifier for %q: %v", checkout, err)
			}
			return
		}
		warmed[key] = time.Now()
		mu.Unlock()
		binding, err := bindRetirementCheckout(checkout, checkoutDir)
		if err != nil {
			unix.Close(slot)
			c.log("bind warm retirement proof for %q: %v", checkout, err)
			return
		}
		if request.Route, err = c.retirementViewRoute(binding); err != nil {
			binding.root.Close()
			unix.Close(slot)
			c.log("route warm retirement proof for %q: %v", checkout, err)
			return
		}
		running.Go(func() {
			defer watch.signal()
			defer unix.Close(slot)
			defer binding.root.Close()
			warm, stop := context.WithTimeout(ctx, 2*retirementWarmBudget)
			defer stop()
			if _, err := workers.verify(warm, request, binding); err != nil && ctx.Err() == nil {
				c.log("warm retirement proof for %q: %v", checkout, err)
			}
		})
	}
	poll := c.retirementClock
	if poll == nil {
		poll = clock.Real()
	}
	ticker := clock.NewTicker(poll, retirementPoll, false)
	defer ticker.Stop()
	ticked := false
	probedInSweep := make(map[string]bool)
	hiddenInSweep := make(map[string]map[string]string)
	entryLogs := make(map[string]*retirementLogFilter)
	reported := make(map[string]string)
	listFailure := ""
	waiting := func(name string) bool {
		mu.Lock()
		probed := active[name]
		mu.Unlock()
		if probed == nil {
			return true
		}
		select {
		case <-probed:
			return false
		default:
			return true
		}
	}
	var sweepStart time.Time
	for ctx.Err() == nil {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, dir, unix.S_IFDIR); err != nil {
			return err
		}
		snapshot := time.Now()
		if sweepStart.IsZero() {
			sweepStart = snapshot
		}
		generation, err := retirementQueueGeneration(dir)
		if err != nil {
			return err
		}
		pending, err := c.listPendingRetirements(queue)
		failure := ""
		if err != nil {
			failure = err.Error()
		}
		if failure != "" && failure != listFailure {
			c.log("retirement owner for %q: %v", view, err)
		}
		listFailure = failure
		c.reportRetirementDeadlines(pending, waiting, reported)
		changed := false
		sweepComplete := true
		for _, entry := range pending {
			if ctx.Err() != nil {
				break
			}
			if probedInSweep[entry.name] {
				continue
			}
			logs := entryLogs[entry.name]
			if logs == nil {
				logs = &retirementLogFilter{out: c.Log}
				entryLogs[entry.name] = logs
			}
			attempter := c
			if c.Log != nil {
				attempter.Log = logs
			}
			mu.Lock()
			hold, idle := holds[entry.name], active[entry.name] == nil
			mu.Unlock()
			if hold != nil && idle && hold.probes != nil {
				held, err := c.observeRetirementHold(dir, entry.name, hold)
				if err != nil {
					attempter.log("pending retirement %q: %v", entry.checkout, err)
				}
				if held {
					probedInSweep[entry.name] = true
					hold.watch(watch)
					if hold.checkoutDir >= 0 && c.retirementHeld != nil {
						c.retirementHeld(hold.checkout, hold.index, hold.checkoutDir)
					}
					continue
				}
				hold.close()
			}
			mu.Lock()
			delay, delayed := backoff[entry.name]
			if delayed && delay.revision != entry.revision {
				delete(backoff, entry.name)
				delayed = false
			}
			mu.Unlock()
			if delayed && poll.Now().Before(delay.at) {
				probedInSweep[entry.name] = true
				continue
			}
			mu.Lock()
			if active[entry.name] == nil && len(active) > retirementCheckoutWorkers {
				mu.Unlock()
				sweepComplete = false
				break
			}
			probedInSweep[entry.name] = true
			if active[entry.name] != nil {
				mu.Unlock()
				continue
			}
			var seen time.Time
			if hold := holds[entry.name]; hold != nil {
				seen = hold.seen
				delete(holds, entry.name)
			}
			probed := make(chan struct{})
			active[entry.name] = probed
			mu.Unlock()
			hidden := hiddenInSweep[entry.name]
			if hidden == nil {
				hidden = make(map[string]string)
				hiddenInSweep[entry.name] = hidden
			}
			probeDone := sync.OnceFunc(func() { close(probed) })
			attemptSnapshot := sweepStart
			warm := retirementHold{checkoutDir: -1}
			if c.retirementHeld != nil {
				attempter.retirementHeld = func(checkout, index string, checkoutDir int) {
					c.retirementHeld(checkout, index, checkoutDir)
					if fd, err := unix.Openat(checkoutDir, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); err == nil {
						if warm.checkoutDir >= 0 {
							unix.Close(warm.checkoutDir)
						}
						warm = retirementHold{checkout: checkout, index: index, checkoutDir: fd}
					}
				}
			}
			running.Go(func() {
				defer probeDone()
				admitted, probing, refused := false, false, false
				defer func() {
					mu.Lock()
					delete(active, entry.name)
					mu.Unlock()
					if admitted || probing {
						watch.signal()
					}
				}()
				admit := func() (int, error) {
					slot, err := tryRetirementWorker(dir, retirementCheckoutWorkers)
					if err != nil {
						refused = true
						return -1, err
					}
					latest, err := retirementQueueGeneration(dir)
					if err != nil || latest != generation {
						unix.Close(slot)
						refused = true
						if err != nil {
							return -1, err
						}
						return -1, errLegacyBusy
					}
					admitted = true
					probeDone()
					return slot, nil
				}
				observation := &retirementObservation{hidden: hidden, holderSeen: seen}
				if err := attempter.retryRetirement(ctx, dir, entry.checkout, filepath.Join(queue, entry.name), attemptSnapshot, admit, observation); err != nil && ctx.Err() == nil {
					attempter.log("pending retirement %q: %v", entry.checkout, err)
				}
				if len(observation.held) != 0 && !admitted && ctx.Err() == nil {
					hold, err := openRetirementHold(dir, entry.name, observation.held)
					if err != nil {
						attempter.log("pending retirement %q: probe the index holder: %v", entry.checkout, err)
					} else {
						hold.checkout, hold.index, hold.checkoutDir = warm.checkout, warm.index, warm.checkoutDir
						warm.checkoutDir = -1
						hold.watch(watch)
						mu.Lock()
						holds[entry.name] = hold
						probing = true
						mu.Unlock()
					}
				}
				if ctx.Err() == nil {
					record, err := readJSONFile[pendingIndexDeletion](filepath.Join(queue, entry.name))
					mu.Lock()
					if probing || refused || err != nil {
						delete(backoff, entry.name)
					} else {
						wait := retirementRetryBackoff
						if previous := backoff[entry.name]; previous.wait != 0 {
							wait = min(2*previous.wait, retirementHolderRefresh)
						}
						backoff[entry.name] = retirementBackoff{at: poll.Now().Add(wait), wait: wait, revision: record.Revision}
					}
					mu.Unlock()
				}
				if warm.checkoutDir >= 0 {
					unix.Close(warm.checkoutDir)
				}
				logs.next()
			})
			probeWait := poll.NewTimer(retirementPoll)
			select {
			case <-ctx.Done():
			case <-probed:
			case <-probeWait.C():
			}
			probeWait.Stop()
			latest, err := retirementQueueGeneration(dir)
			if err != nil {
				return err
			}
			if latest != generation {
				changed = true
				break
			}
		}
		if changed {
			continue
		}
		discovering := false
		mu.Lock()
		for _, probed := range active {
			select {
			case <-probed:
			default:
				discovering = true
			}
		}
		mu.Unlock()
		if sweepComplete {
			latest, err := retirementQueueGeneration(dir)
			if err != nil {
				return err
			}
			if latest != generation {
				continue
			}
			if !discovering {
				clear(hiddenInSweep)
			}
			clear(probedInSweep)
			sweepStart = time.Time{}
			listed := make(map[string]bool, len(pending))
			for _, entry := range pending {
				listed[entry.name] = true
			}
			mu.Lock()
			for name, hold := range holds {
				if !listed[name] && active[name] == nil {
					hold.close()
					delete(holds, name)
				}
			}
			for name := range backoff {
				if !listed[name] {
					delete(backoff, name)
				}
			}
			mu.Unlock()
			for name := range entryLogs {
				if !listed[name] {
					delete(entryLogs, name)
				}
			}
			for name := range reported {
				if !listed[name] {
					delete(reported, name)
				}
			}
		}
		mu.Lock()
		for key, lastWarm := range warmed {
			if lastWarm.Before(snapshot.Add(-retirementWarmRefresh)) {
				delete(warmed, key)
			}
		}
		mu.Unlock()
		if ticked {
			ticker.Next()
			ticked = false
		}
		select {
		case <-ctx.Done():
		case <-watch.wake:
		case <-ticker.C():
			ticker.Took()
			ticked = true
		}
	}
	return nil
}

func retirementQueueGeneration(dir int) ([sha256.Size]byte, error) {
	fd, err := unix.Openat(dir, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	listing := os.NewFile(uintptr(fd), "retirement queue")
	defer listing.Close()
	names, err := listing.Readdirnames(-1)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	receipts := slices.DeleteFunc(names, func(name string) bool { return !retirementReceiptName(name) })
	slices.Sort(receipts)
	return sha256.Sum256([]byte(strings.Join(receipts, "\x00"))), nil
}

type retirementQueueWatch struct {
	file *os.File
	wake chan struct{}
	fd   int
}

func watchRetirementQueue(queue string) *retirementQueueWatch {
	watch := &retirementQueueWatch{wake: make(chan struct{}, 1)}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return watch
	}
	watch.file = os.NewFile(uintptr(fd), "retirement queue events")
	watch.fd = fd
	if _, err := unix.InotifyAddWatch(fd, queue, unix.IN_MOVED_TO|unix.IN_ONLYDIR); err != nil {
		watch.close()
		watch.file = nil
		return watch
	}
	go func(file *os.File) {
		var events [16 * 1024]byte
		for {
			if _, err := file.Read(events[:]); err != nil {
				return
			}
			watch.signal()
		}
	}(watch.file)
	return watch
}

func (w *retirementQueueWatch) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *retirementQueueWatch) reader(index string) {
	if w.file == nil {
		return
	}
	db := filepath.Join(index, legacyDatabase)
	_, _ = unix.InotifyAddWatch(w.fd, db, unix.IN_CLOSE|unix.IN_ONESHOT|unix.IN_DONT_FOLLOW)
}

func (w *retirementQueueWatch) close() {
	if w.file != nil {
		_ = w.file.Close()
	}
}

type retirementHold struct {
	revision        uint64
	seen, stored    time.Time
	probes          []retirementHoldProbe
	checkout, index string
	checkoutDir     int
}

type retirementHoldProbe struct {
	path          string
	device, inode uint64
	locks         []int
}

func openRetirementHold(queueDir int, name string, paths []string) (*retirementHold, error) {
	record, err := readJSONFile[pendingIndexDeletion](fmt.Sprintf("/proc/self/fd/%d/%s", queueDir, name))
	if err != nil {
		return nil, err
	}
	hold := &retirementHold{revision: record.Revision, seen: record.HolderObservedAt, stored: record.HolderObservedAt, checkoutDir: -1}
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		dir, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			hold.close()
			return nil, err
		}
		probe := retirementHoldProbe{path: path, locks: []int{dir}}
		hold.probes = append(hold.probes, probe)
		var stat unix.Stat_t
		if err := unix.Fstat(dir, &stat); err != nil {
			hold.close()
			return nil, err
		}
		probe.device, probe.inode = stat.Dev, stat.Ino
		for _, entry := range []string{legacyLock, legacyDatabase, retirementAlias} {
			if fd, err := unix.Openat(dir, entry, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0); err == nil {
				probe.locks = append(probe.locks, fd)
			}
		}
		hold.probes[len(hold.probes)-1] = probe
	}
	return hold, nil
}

func (h *retirementHold) held() bool {
	for _, probe := range h.probes {
		var stat unix.Stat_t
		if err := unix.Lstat(probe.path, &stat); err != nil || stat.Dev != probe.device || stat.Ino != probe.inode {
			return false
		}
		locked, busy := 0, false
		for _, fd := range probe.locks {
			if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
				busy = errors.Is(err, unix.EWOULDBLOCK)
				break
			}
			locked++
		}
		for _, fd := range probe.locks[:locked] {
			_ = unix.Flock(fd, unix.LOCK_UN)
		}
		if busy {
			return true
		}
	}
	return false
}

func (h *retirementHold) watch(w *retirementQueueWatch) {
	for _, probe := range h.probes {
		w.reader(probe.path)
	}
}

func (h *retirementHold) close() {
	for _, probe := range h.probes {
		for _, fd := range probe.locks {
			unix.Close(fd)
		}
	}
	h.probes = nil
	if h.checkoutDir >= 0 {
		unix.Close(h.checkoutDir)
		h.checkoutDir = -1
	}
}

func (c Consumer) observeRetirementHold(queueDir int, name string, hold *retirementHold) (bool, error) {
	lock, err := lockRetirementEntry(queueDir, name+".lock", true)
	if errors.Is(err, errLegacyBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer unix.Close(lock)
	receipt := fmt.Sprintf("/proc/self/fd/%d/%s", queueDir, name)
	record, err := readJSONFile[pendingIndexDeletion](receipt)
	if err != nil || record.Revision != hold.revision {
		return false, nil
	}
	at := c.retirementNow()
	if !hold.held() {
		return false, nil
	}
	hold.seen = at
	if at.Sub(hold.stored) < retirementHolderRefresh || !record.observeHolder(at) {
		return true, nil
	}
	record.Revision++
	body, err := json.Marshal(record)
	if err == nil {
		err = atomicWriteInDirectory(receipt, append(body, '\n'), 0600)
	}
	if err != nil {
		return true, fmt.Errorf("record the observed holder of %q: %w", filepath.Join(pendingDeletions, name), err)
	}
	hold.revision, hold.stored = record.Revision, at
	return true, nil
}

type retirementLogFilter struct {
	mu                sync.Mutex
	out               io.Writer
	previous, current map[string]bool
}

func (f *retirementLogFilter) Write(body []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := string(body)
	repeated := f.previous[line] || f.current[line]
	if f.current == nil {
		f.current = make(map[string]bool)
	}
	f.current[line] = true
	if repeated {
		return len(body), nil
	}
	return f.out.Write(body)
}

func (f *retirementLogFilter) next() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.previous, f.current = f.current, nil
}

const (
	retirementRouteSandbox    = "sandbox"
	retirementRouteMicroVM    = "microvm"
	retirementRouteNativeRunc = "native-runc"
)

func (c Consumer) retirementViewRoute(binding *retirementCheckoutBinding) (string, error) {
	if c.retirementMode == retirementMicroVMOwner {
		return retirementRouteMicroVM, nil
	}
	filesystem := c.retirementFilesystem
	if filesystem == nil {
		filesystem = retirementFilesystemType
	}
	kind, err := filesystem(binding.root)
	if err != nil {
		return "", fmt.Errorf("%w: identify the file system of checkout %q: %v", errRetirementUnknown, binding.root.Name(), err)
	}
	if kind == unix.V9FS_MAGIC {
		return retirementRouteSandbox, nil
	}
	return retirementRouteMicroVM, nil
}

func retirementFilesystemType(root *os.File) (int64, error) {
	var filesystem unix.Statfs_t
	err := unix.Fstatfs(int(root.Fd()), &filesystem)
	return int64(filesystem.Type), err
}

func retirementRoleMounts(checkout string) ([]string, error) {
	body, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("%w: read this process's mount view: %v", errRetirementUnknown, err)
	}
	mounts := []string{}
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return nil, fmt.Errorf("%w: malformed mount view line (%s)", errRetirementUnknown, retirementPrivateBytes([]byte(line)))
		}
		point, err := unescapeMountPath(fields[4])
		if err != nil {
			return nil, err
		}
		if relative, inside := strings.CutPrefix(point, checkout+"/"); inside && relative != "" && !slices.Contains(mounts, relative) {
			mounts = append(mounts, relative)
		}
	}
	slices.Sort(mounts)
	return mounts, nil
}

func unescapeMountPath(field string) (string, error) {
	var path strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] != '\\' {
			path.WriteByte(field[i])
			continue
		}
		code, err := strconv.ParseUint(field[min(i+1, len(field)):min(i+4, len(field))], 8, 8)
		if err != nil || i+4 > len(field) {
			return "", fmt.Errorf("%w: malformed mount path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{field}))
		}
		path.WriteByte(byte(code))
		i += 3
	}
	return path.String(), nil
}

type retirementRequest struct {
	Checkout    string                 `json:"checkout"`
	Directory   string                 `json:"directory,omitempty"`
	Cursor      string                 `json:"cursor,omitempty"`
	BudgetMS    int64                  `json:"budgetMS"`
	Route       string                 `json:"route"`
	Paths       []string               `json:"paths,omitzero"`
	RoleMounts  []string               `json:"roleMounts,omitzero"`
	FinalPass   bool                   `json:"finalPass,omitempty"`
	Records     []json.RawMessage      `json:"records,omitzero"`
	Publication *retirementPublication `json:"publication,omitempty"`
}

type retirementPublication struct {
	BaseGeneration  string `json:"baseGeneration"`
	OverlayRevision int64  `json:"overlayRevision"`
	OverlayDigest   string `json:"overlayDigest"`
	ScopeDigest     string `json:"scopeDigest"`
}

func (p *retirementPublication) complete() bool {
	return p != nil && ValidGeneration(p.BaseGeneration) && p.OverlayRevision >= 0 && ValidEngineHash(p.OverlayDigest) && ValidEngineHash(p.ScopeDigest)
}

func (r retirementRequest) target() string {
	if r.Directory == "" {
		return ""
	}
	return filepath.Join(r.Checkout, r.Directory)
}

type retirementNativeReader func(context.Context, retirementRequest, *retirementCheckoutBinding) (retirementStatus, error)

type verifierProcess struct {
	checkout  string
	directory string
	busy      bool
	root      *os.File
	identity  retirementCheckoutIdentity
	cmd       *exec.Cmd
	input     io.WriteCloser
	reply     io.ReadCloser
	output    *bufio.Scanner
	stderr    retirementOutputDigest
}

var retirementVerifierArgs = []string{"retirement-verifier", "--native-root-fd", "3"}

type verifierPool struct {
	ctx       context.Context
	consumer  Consumer
	native    *NativeRetirementCheckout
	mu        sync.Mutex
	processes []*verifierProcess
}

func (p *verifierPool) borrow(request retirementRequest, binding *retirementCheckoutBinding) (*verifierProcess, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var available, sameCheckout, replace *verifierProcess
	for _, worker := range p.processes {
		if worker.busy {
			continue
		}
		if worker.checkout != request.Checkout || worker.identity != binding.identity {
			replace = worker
			continue
		}
		if worker.directory == request.Directory {
			available = worker
			break
		}
		sameCheckout = worker
	}
	if available == nil {
		if sameCheckout == nil && replace != nil && len(p.processes) == retirementCheckoutWorkers {
			p.stop(replace)
			p.processes = slices.DeleteFunc(p.processes, func(worker *verifierProcess) bool { return worker == replace })
		}
		if len(p.processes) < retirementCheckoutWorkers {
			worker, err := p.start(request.Checkout, binding)
			if err != nil {
				return nil, err
			}
			available = worker
			p.processes = append(p.processes, worker)
		} else {
			available = sameCheckout
		}
	}
	if available == nil {
		return nil, errRetirementDeferred
	}
	available.busy = true
	available.directory = request.Directory
	return available, nil
}

func (p *verifierPool) start(checkout string, binding *retirementCheckoutBinding) (*verifierProcess, error) {
	fd, err := unix.FcntlInt(binding.root.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: retain verifier checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	root := os.NewFile(uintptr(fd), checkout)
	started := false
	defer func() {
		if !started {
			root.Close()
		}
	}()
	cmd := p.consumer.command(p.ctx, retirementVerifierArgs...)
	cmd.ExtraFiles = []*os.File{root}
	cmd.Env = append(cmd.Environ(), "CODEGRAPH_SHARED_CONFIG="+filepath.Join(p.consumer.Root, "shared.json"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = retirementReportAllowance
	worker := &verifierProcess{checkout: checkout, root: root, identity: binding.identity, cmd: cmd}
	cmd.Stderr = &worker.stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		output.Close()
		return nil, err
	}
	started = true
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 32*1024), 4*1024*1024)
	worker.input, worker.reply, worker.output = input, output, scanner
	return worker, nil
}

func (p *verifierPool) verify(ctx context.Context, request retirementRequest, binding *retirementCheckoutBinding) (retirementStatus, error) {
	if err := ctx.Err(); err != nil {
		return retirementStatus{}, err
	}
	if request.Route != retirementRouteMicroVM && (request.Route != retirementRouteSandbox || p.native != nil) {
		return retirementStatus{}, fmt.Errorf("%w: this process's verifier cannot answer the requested route (%s)", errRetirementUnknown, retirementPrivateBytes([]byte(request.Route)))
	}
	check := func() error {
		if p.native != nil && p.native.Path == request.Checkout {
			identity, err := retirementCheckoutFileIdentity(p.native.Root)
			if err != nil || identity != binding.identity {
				return fmt.Errorf("%w: checkout %q disagrees with the inherited native mount: %v", errRetirementUnknown, request.Checkout, err)
			}
		}
		return binding.identity.checkPath(request.Checkout)
	}
	if err := check(); err != nil {
		return retirementStatus{}, err
	}
	worker, err := p.borrow(request, binding)
	if err != nil {
		return retirementStatus{}, err
	}
	var success bool
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if success {
			worker.busy = false
			return
		}
		p.stop(worker)
		p.processes = slices.DeleteFunc(p.processes, func(w *verifierProcess) bool { return w == worker })
	}()
	killed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = worker.cmd.Process.Kill()
		_ = worker.input.Close()
		_ = worker.reply.Close()
		close(killed)
	})
	defer func() {
		if !stop() {
			<-killed
			success = false
		}
	}()
	if err := json.NewEncoder(worker.input).Encode(request); err != nil {
		return retirementStatus{}, errors.Join(ctx.Err(), err)
	}
	if !worker.output.Scan() {
		return retirementStatus{}, errors.Join(ctx.Err(), worker.output.Err(), io.ErrUnexpectedEOF)
	}
	if err := ctx.Err(); err != nil {
		return retirementStatus{}, err
	}
	if err := check(); err != nil {
		return retirementStatus{}, err
	}
	status, err := decodeRetirementStatus(worker.output.Bytes(), request.Checkout, request.target())
	if err != nil {
		return retirementStatus{}, err
	}
	success = true
	return status, nil
}

func (p *verifierPool) close() {
	for _, worker := range p.processes {
		p.stop(worker)
	}
}

func (p *verifierPool) stop(w *verifierProcess) {
	_ = w.input.Close()
	_ = w.reply.Close()
	_ = w.cmd.Process.Kill()
	_ = w.cmd.Wait()
	_ = w.root.Close()
	if w.stderr.bytes != 0 {
		p.consumer.log("codegraph retirement-verifier stderr %s", &w.stderr)
	}
}

type retirementOutputDigest struct {
	hash  hash.Hash
	bytes int64
}

func (d *retirementOutputDigest) Write(body []byte) (int, error) {
	if d.hash == nil {
		d.hash = sha256.New()
	}
	n, err := d.hash.Write(body)
	d.bytes += int64(n)
	return n, err
}

func (d *retirementOutputDigest) String() string {
	if d.hash == nil {
		return retirementPrivateBytes(nil)
	}
	return fmt.Sprintf("bytes=%d sha256=%x", d.bytes, d.hash.Sum(nil))
}

func validRetirementScope(name string) bool {
	return name != "" && filepath.Base(name) == name && name != "." &&
		strings.Trim(strings.TrimSpace(name), "\ufeff") == name &&
		!strings.Contains(name, "..") && !strings.ContainsRune(name, '\\')
}
