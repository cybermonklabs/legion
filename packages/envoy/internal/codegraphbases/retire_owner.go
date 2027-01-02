package codegraphbases

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const retirementPoll = 250 * time.Millisecond
const retirementWarmBudget = 2 * time.Second
const retirementWarmRefresh = 10 * time.Second

var errRetirementDeferred = errors.New("retirement verification deferred")

// QueueRetirement discovers and records a checkout's eligible legacy targets.
func (c Consumer) QueueRetirement(ctx context.Context, checkout string) error {
	c.retirementEnqueueOnly = true
	return c.RetireIndex(ctx, checkout)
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
	var pinned, current unix.Statx_t
	const mask = unix.STATX_TYPE | unix.STATX_INO | unix.STATX_MNT_ID
	if err := unix.Statx(int(native.Root.Fd()), "", unix.AT_EMPTY_PATH, mask, &pinned); err != nil {
		return err
	}
	if err := unix.Statx(unix.AT_FDCWD, native.Path, unix.AT_SYMLINK_NOFOLLOW, mask, &current); err != nil {
		return err
	}
	if pinned.Mask&mask != mask || current.Mask&mask != mask || current.Mode&unix.S_IFMT != unix.S_IFDIR ||
		pinned.Ino != current.Ino || pinned.Mnt_id != current.Mnt_id ||
		pinned.Dev_major != current.Dev_major || pinned.Dev_minor != current.Dev_minor {
		return fmt.Errorf("%w: native checkout %q changed identity or mount", errRetirementUnknown, native.Path)
	}
	return nil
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
	var running sync.WaitGroup
	defer func() {
		cancel()
		running.Wait()
	}()
	c.retirementVerifier = workers.verify
	var mu sync.Mutex
	active := make(map[string]<-chan struct{})
	waiting := make(map[retirementRequest]time.Time)
	c.retirementHeld = func(checkout, index string) {
		watch.reader(index)
		mu.Lock()
		defer mu.Unlock()
		waiting[retirementRequest{Checkout: checkout, Directory: filepath.Base(index)}] = time.Now()
	}
	ticker := time.NewTicker(retirementPoll)
	defer ticker.Stop()
	warmed := make(map[retirementRequest]time.Time)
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
		version, err := retirementQueueVersion(dir)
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
					latest, err := retirementQueueVersion(dir)
					if err != nil || latest != version {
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
			probeWait := time.NewTimer(retirementPoll)
			select {
			case <-ctx.Done():
			case <-probed:
			case <-probeWait.C:
			}
			probeWait.Stop()
			latest, err := retirementQueueVersion(dir)
			if err != nil {
				return err
			}
			if latest != version {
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
			latest, err := retirementQueueVersion(dir)
			if err != nil {
				return err
			}
			if latest != version {
				continue
			}
			if !discovering {
				clear(hiddenInSweep)
			}
			clear(probedInSweep)
			sweepStart = time.Time{}
		}
		mu.Lock()
		for key, lastSeen := range waiting {
			if lastSeen.Before(snapshot.Add(-retirementWarmRefresh)) {
				delete(waiting, key)
				delete(warmed, key)
				continue
			}
			if lastSeen.Before(snapshot) || time.Since(warmed[key]) < retirementWarmRefresh {
				continue
			}
			slot, err := tryRetirementWorker(dir, retirementCheckoutWorkers)
			if errors.Is(err, errLegacyBusy) {
				break
			}
			if err != nil {
				mu.Unlock()
				return err
			}
			warmed[key] = time.Now()
			running.Go(func() {
				defer unix.Close(slot)
				warm, stop := context.WithTimeout(ctx, 2*retirementWarmBudget)
				defer stop()
				key.BudgetMS = retirementWarmBudget.Milliseconds()
				if _, err := workers.verify(warm, key); err != nil && ctx.Err() == nil {
					c.log("warm retirement proof for %q: %v", key.Checkout, err)
				}
				watch.signal()
			})
		}
		mu.Unlock()
		select {
		case <-ctx.Done():
		case <-watch.wake:
		case <-ticker.C:
		}
	}
	return nil
}

func retirementQueueVersion(dir int) ([2]unix.Timespec, error) {
	var info unix.Stat_t
	if err := unix.Fstat(dir, &info); err != nil {
		return [2]unix.Timespec{}, err
	}
	return [2]unix.Timespec{info.Mtim, info.Ctim}, nil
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

type retirementRequest struct {
	Checkout  string `json:"checkout"`
	Directory string `json:"directory,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	BudgetMS  int64  `json:"budgetMS"`
}

type verifierProcess struct {
	checkout  string
	directory string
	busy      bool
	native    bool
	cmd       *exec.Cmd
	input     io.WriteCloser
	output    *bufio.Scanner
}

type verifierPool struct {
	ctx       context.Context
	consumer  Consumer
	native    *NativeRetirementCheckout
	mu        sync.Mutex
	processes []*verifierProcess
}

func (p *verifierPool) borrow(request retirementRequest) (*verifierProcess, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	native := p.native != nil && p.native.Path == request.Checkout
	if native {
		if err := p.native.check(); err != nil {
			return nil, err
		}
	}
	var available, replace *verifierProcess
	for _, worker := range p.processes {
		if worker.busy {
			continue
		}
		if worker.native != native {
			replace = worker
			continue
		}
		if worker.checkout == request.Checkout && worker.directory == request.Directory {
			available = worker
			break
		}
		if available == nil {
			available = worker
		}
	}
	if available == nil && replace != nil && len(p.processes) == retirementCheckoutWorkers {
		replace.stop()
		p.processes = slices.DeleteFunc(p.processes, func(worker *verifierProcess) bool { return worker == replace })
	}
	if (available == nil || available.checkout != request.Checkout || available.directory != request.Directory) &&
		len(p.processes) < retirementCheckoutWorkers {
		worker, err := p.start(native)
		if err != nil {
			return nil, err
		}
		available = worker
		p.processes = append(p.processes, worker)
	}
	if available == nil {
		return nil, errRetirementDeferred
	}
	available.busy = true
	available.checkout, available.directory = request.Checkout, request.Directory
	return available, nil
}

func (p *verifierPool) start(native bool) (*verifierProcess, error) {
	cmd := p.consumer.command(p.ctx, "retirement-verifier")
	if native {
		cmd = p.consumer.command(p.ctx, "retirement-verifier", "--native-root-fd", "3")
		cmd.ExtraFiles = []*os.File{p.native.Root}
	}
	cmd.Env = append(cmd.Environ(), "CODEGRAPH_SHARED_CONFIG="+filepath.Join(p.consumer.Root, "shared.json"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stderr = p.consumer.Log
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
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 32*1024), 4*1024*1024)
	return &verifierProcess{native: native, cmd: cmd, input: input, output: scanner}, nil
}

func (p *verifierPool) verify(ctx context.Context, request retirementRequest) (retirementStatus, error) {
	worker, err := p.borrow(request)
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
		worker.stop()
		p.processes = slices.DeleteFunc(p.processes, func(w *verifierProcess) bool { return w == worker })
	}()
	stop := context.AfterFunc(ctx, func() { _ = worker.cmd.Process.Kill() })
	defer stop()
	if err := json.NewEncoder(worker.input).Encode(request); err != nil {
		return retirementStatus{}, errors.Join(ctx.Err(), err)
	}
	if !worker.output.Scan() {
		return retirementStatus{}, errors.Join(ctx.Err(), worker.output.Err(), io.ErrUnexpectedEOF)
	}
	if err := ctx.Err(); err != nil {
		return retirementStatus{}, err
	}
	if worker.native {
		if err := p.native.check(); err != nil {
			return retirementStatus{}, err
		}
	}
	target := ""
	if request.Directory != "" {
		target = filepath.Join(request.Checkout, request.Directory)
	}
	status, err := decodeRetirementStatus(worker.output.Bytes(), request.Checkout, target)
	if err != nil {
		return retirementStatus{}, err
	}
	success = true
	return status, nil
}

func (p *verifierPool) close() {
	for _, worker := range p.processes {
		worker.stop()
	}
}

func (w *verifierProcess) stop() {
	_ = w.input.Close()
	_ = w.cmd.Process.Kill()
	_ = w.cmd.Wait()
}

func validRetirementScope(name string) bool {
	return name != "" && filepath.Base(name) == name && name != "." &&
		strings.Trim(strings.TrimSpace(name), "\ufeff") == name &&
		!strings.Contains(name, "..") && !strings.ContainsRune(name, '\\')
}
