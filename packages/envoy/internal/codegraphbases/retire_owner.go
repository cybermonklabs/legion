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
	if err := c.activateRetirementQueue(dir); err != nil {
		c.log("retire-index: record activation of %q: %v", queue, err)
	}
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
		if err != nil {
			c.log("retirement owner for %q: %v", view, err)
		}
		changed := false
		sweepComplete := true
		for _, entry := range pending {
			if ctx.Err() != nil {
				break
			}
			if probedInSweep[entry.name] {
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
			running.Go(func() {
				defer probeDone()
				admitted := false
				defer func() {
					mu.Lock()
					delete(active, entry.name)
					mu.Unlock()
					if admitted {
						watch.signal()
					}
				}()
				admit := func() (int, error) {
					slot, err := tryRetirementWorker(dir, retirementCheckoutWorkers)
					if err != nil {
						return -1, err
					}
					latest, err := retirementQueueGeneration(dir)
					if err != nil || latest != generation {
						unix.Close(slot)
						if err != nil {
							return -1, err
						}
						return -1, errLegacyBusy
					}
					admitted = true
					probeDone()
					return slot, nil
				}
				if err := c.retryRetirement(ctx, dir, entry.checkout, filepath.Join(queue, entry.name), attemptSnapshot, admit, hidden); err != nil && ctx.Err() == nil {
					c.log("pending retirement %q: %v", entry.checkout, err)
				}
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

// Retirement reader routes (rulings 189 and 189b). A route names whose view the
// reader reads: the gVisor sandbox's own 9p view, the caller's own native view,
// or a reader pod's view of another pod's claim. Only the native runc reader
// may reply sandbox-required.
const (
	retirementRouteSandbox    = "sandbox"
	retirementRouteMicroVM    = "microvm"
	retirementRouteNativeRunc = "native-runc"
)

// retirementViewRoute picks the route from the caller's own view of the
// checkout's mount (ruling 189b item 2): gVisor's 9p view is the sandbox, and
// any native view, the microVM role owner's included, is microvm.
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

// retirementRoleMounts lists the checkout-relative mount points that this
// process's own mount view has inside the checkout (amendment 185b item 5).
// The list is never nil, so a native-runc request always carries it.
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

// unescapeMountPath undoes the kernel's octal escapes (\040 for a space) in
// a /proc/self/mountinfo path.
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
	Checkout  string `json:"checkout"`
	Directory string `json:"directory,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	BudgetMS  int64  `json:"budgetMS"`
	Route     string `json:"route"`
	// Paths is the path filter. Absent (nil) means the whole scope; an empty
	// list is sent as [] and means no named path (S1's contract).
	Paths []string `json:"paths,omitzero"`
	// RoleMounts is required on every native-runc request ([] for none).
	RoleMounts []string `json:"roleMounts,omitzero"`
	// FinalPass asks the native reader for its terminal verdict over Records,
	// its own first-read records (ruling 189a item 1).
	FinalPass   bool                   `json:"finalPass,omitempty"`
	Records     []json.RawMessage      `json:"records,omitempty"`
	Publication *retirementPublication `json:"publication,omitempty"`
}

// retirementPublication names the one authenticated snapshot that a reader
// checks against (ruling 189a item 2, spec line 669).
type retirementPublication struct {
	BaseGeneration  string `json:"baseGeneration"`
	OverlayRevision int64  `json:"overlayRevision"`
	OverlayDigest   string `json:"overlayDigest"`
	ScopeDigest     string `json:"scopeDigest"`
}

func (p *retirementPublication) complete() bool {
	return p != nil && ValidGeneration(p.BaseGeneration) && p.OverlayRevision >= 0 && ValidEngineHash(p.OverlayDigest) && ValidEngineHash(p.ScopeDigest)
}

// target is the index directory that a scoped request names, or "" for the
// checkout's own index.
func (r retirementRequest) target() string {
	if r.Directory == "" {
		return ""
	}
	return filepath.Join(r.Checkout, r.Directory)
}

// retirementNativeReader is the native runc reader of a Legion issue pod (spec
// lines 681-683). A first-pass reply of sandbox-required leaves the paths it
// cannot prove to the in-sandbox reader; after that reader's final pass, the
// owner sends a final-pass request with the first reply's records (ruling 189a).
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
	cmd := p.consumer.command(p.ctx, "retirement-verifier", "--native-root-fd", "3")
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
	// The local verifier reads this process's own view: never another pod's
	// claim, and never the sandbox route from a native owner.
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
