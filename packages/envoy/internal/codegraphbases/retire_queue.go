package codegraphbases

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/sys/unix"
)

const retirementActivation = "activation.json"

const pendingIndexDeletionVersion = 1

type pendingIndexDeletion struct {
	Version                int                                 `json:"version,omitempty"`
	Revision               uint64                              `json:"revision,omitempty"`
	Checkout               string                              `json:"checkout"`
	CheckoutToken          string                              `json:"checkoutToken,omitempty"`
	ReceiptOrigin          string                              `json:"receiptOrigin,omitempty"`
	GitDirectory           string                              `json:"gitDirectory,omitempty"`
	CheckoutIdentity       *retirementIdentity                 `json:"checkoutIdentity,omitempty"`
	ConservativeRollbacks  int                                 `json:"conservativeRollbacks,omitempty"`
	QueuedAt               time.Time                           `json:"queuedAt,omitzero"`
	EligibleAt             time.Time                           `json:"eligibleAt,omitzero"`
	Deadline               time.Time                           `json:"deadline,omitzero"`
	VerificationCheckpoint *retirementCheckpoint               `json:"verificationCheckpoint,omitempty"`
	Removals               map[string]retirementRemoval        `json:"removals,omitempty"`
	RetryTargets           map[string]retirementDirectoryRetry `json:"retryTargets,omitempty"`
	UnwitnessedTargets     []string                            `json:"discovery,omitempty"`
}

// UnmarshalJSON decodes the versioned retirement receipt or a historical unversioned receipt.
func (r *pendingIndexDeletion) UnmarshalJSON(data []byte) error {
	type receipt pendingIndexDeletion
	var header struct {
		Version jsontext.Value `json:"version"`
	}
	if err := jsonv2.Unmarshal(data, &header); err != nil {
		return err
	}
	if len(header.Version) != 0 {
		var version int
		if err := jsonv2.Unmarshal(header.Version, &version); err != nil || version != pendingIndexDeletionVersion {
			return fmt.Errorf("%w: unsupported pending receipt version", errRetirementUnknown)
		}
	}
	var wire receipt
	if err := jsonv2.Unmarshal(data, &wire); err != nil {
		return err
	}
	decoded := pendingIndexDeletion(wire)
	if decoded.Version == pendingIndexDeletionVersion {
		if decoded.legacyCheckout() {
			return fmt.Errorf("%w: versioned pending receipt has a legacy checkout witness", errRetirementUnknown)
		}
		for _, removal := range decoded.Removals {
			if removal.legacyFormat() {
				return fmt.Errorf("%w: versioned pending receipt has a legacy index witness", errRetirementUnknown)
			}
		}
	}
	*r = decoded
	return nil
}

type retirementDirectoryRetry struct {
	Path     string             `json:"path"`
	Identity retirementIdentity `json:"identity"`
	Alias    string             `json:"alias"`
}

func (r *retirementDirectoryRetry) Error() string {
	return fmt.Sprintf("retirement needs to retry the exclusive holder at %q", r.Path)
}

type retirementRemoval struct {
	Directory          retirementIdentity `json:"directory"`
	DirectoryPath      string             `json:"directoryPath,omitempty"`
	DirectoryToken     string             `json:"directoryToken,omitempty"`
	DirectoryBirth     *retirementBirth   `json:"directoryBirth,omitempty"`
	Aliases            []string           `json:"aliases,omitempty"`
	RequiredAlias      string             `json:"requiredAlias,omitempty"`
	Database           *legacyFile        `json:"database,omitempty"`
	Lock               retirementIdentity `json:"lock"`
	LockBirth          *retirementBirth   `json:"lockBirth,omitempty"`
	Files              []legacyFile       `json:"files,omitempty"`
	Staging            bool               `json:"staging,omitempty"`
	Marker             string             `json:"marker,omitempty"`
	Restoring          bool               `json:"restoring,omitempty"`
	Canceled           bool               `json:"canceled,omitempty"`
	Aliased            bool               `json:"aliased,omitempty"`
	Complete           bool               `json:"complete,omitempty"`
	RetryAfterRollback bool               `json:"retryAfterRollback,omitempty"`
	Released           bool               `json:"released,omitempty"`
	ReleasedFiles      []legacyFile       `json:"releasedFiles,omitempty"`
}

func (c Consumer) reportRetirementRollbacks(checkout string, rollbacks int) {
	if rollbacks >= 2 {
		c.log("retire-index %q: one-hour retirement deadline at risk after %d consecutive conservative rollbacks", checkout, rollbacks)
	}
}

func (r *pendingIndexDeletion) startDeadline(now, closed time.Time) bool {
	if !r.EligibleAt.IsZero() {
		return false
	}
	r.EligibleAt = now
	if r.Deadline.IsZero() {
		r.Deadline = now.Add(retirementDeadline)
		if !closed.IsZero() && closed.Before(now) {
			r.Deadline = closed.Add(retirementDeadline)
		}
	}
	return true
}

func retirementLastClose(dir int) time.Time {
	var directory unix.Stat_t
	if err := unix.Fstat(dir, &directory); err != nil {
		return time.Time{}
	}
	closed := time.Unix(directory.Mtim.Unix())
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", dir))
	if err != nil {
		return time.Time{}
	}
	database := false
	for _, entry := range entries {
		var stat unix.Stat_t
		if err := unix.Fstatat(dir, entry.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return time.Time{}
		}
		changed := time.Unix(stat.Ctim.Unix())
		switch entry.Name() {
		case legacyDatabase + "-wal", legacyDatabase + "-shm":
			return time.Time{}
		case legacyDatabase:
			database = stat.Mode&unix.S_IFMT == unix.S_IFREG && !changed.After(closed)
			if !database {
				return time.Time{}
			}
		default:
			if !changed.Before(closed) {
				return time.Time{}
			}
		}
	}
	if !database {
		return time.Time{}
	}
	return closed
}

func lockRetirementEntry(dir int, name string, create bool) (int, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Openat(dir, name, flags, 0600)
	if err != nil {
		return -1, fmt.Errorf("open retirement lock %q: %w", name, err)
	}
	if err = checkOpenIndexEntry(dir, name, fd, unix.S_IFREG); err == nil {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	}
	if err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return -1, fmt.Errorf("%w: %q", errLegacyBusy, name)
		}
		return -1, err
	}
	return fd, nil
}

func removeRetirementReceipt(dir int, pending string) error {
	name := filepath.Base(pending)
	var failures []error
	for _, entry := range []string{name, name + ".attempt"} {
		if err := unix.Unlinkat(dir, entry, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("remove retirement queue entry %q: %w", entry, err))
		}
	}
	return errors.Join(errors.Join(failures...), unix.Fsync(dir))
}

func (c Consumer) collectPendingRetirements(ctx context.Context, workers int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Join(c.Root, pendingDeletions)
	lock, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open pending retirement queue %q: %w", dir, err)
	}
	defer unix.Close(lock)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, dir, lock, unix.S_IFDIR); err != nil {
		return err
	}
	if err := c.activateRetirementQueue(lock); err != nil {
		c.log("retire-index: record activation of %q: %v", dir, err)
	}
	snapshot := time.Now()
	pending, scanErr := c.listPendingRetirements(dir)
	failures := []error{scanErr}
	if c.Log != nil {
		c.Log = &retirementLog{Writer: c.Log}
	}
	var queueMu sync.Mutex
	popOldest := func() (pendingRetirement, bool) {
		queueMu.Lock()
		defer queueMu.Unlock()
		if len(pending) == 0 {
			return pendingRetirement{}, false
		}
		entry := pending[0]
		pending = pending[1:]
		return entry, true
	}
	slots := c.retirementSlots
	if slots == 0 {
		slots = retirementCheckoutWorkers
	}
	var running sync.WaitGroup
	for range min(workers, len(pending)) {
		running.Go(func() {
			for ctx.Err() == nil {
				dispatch, err := waitRetirementLock(ctx, func() (int, error) {
					return lockRetirementEntry(lock, "collection-dispatch.lock", true)
				})
				if err != nil {
					queueMu.Lock()
					failures = append(failures, err)
					queueMu.Unlock()
					return
				}
				releaseDispatch := sync.OnceFunc(func() { unix.Close(dispatch) })
				entry, ok := popOldest()
				if !ok {
					releaseDispatch()
					return
				}
				admit := func() (int, error) {
					slot, err := lockRetirementWorker(ctx, lock, slots)
					releaseDispatch()
					return slot, err
				}
				err = c.retryRetirement(ctx, lock, entry.checkout, filepath.Join(dir, entry.name), snapshot, admit, nil)
				releaseDispatch()
				if err != nil {
					queueMu.Lock()
					failures = append(failures, fmt.Errorf("pending retirement %q: %w", entry.checkout, err))
					queueMu.Unlock()
				}
			}
		})
	}
	running.Wait()
	return errors.Join(errors.Join(failures...), ctx.Err())
}

type pendingRetirement struct {
	name     string
	checkout string
	queued   time.Time
	deadline time.Time
}

func (p pendingRetirement) due() time.Time {
	if !p.deadline.IsZero() {
		return p.deadline
	}
	return p.queued.Add(retirementDeadline)
}

func retirementReceiptName(name string) bool {
	hash, ok := strings.CutSuffix(name, ".json")
	return ok && ValidEngineHash(hash)
}

func (c Consumer) listPendingRetirements(dir string) ([]pendingRetirement, error) {
	entries, err := listDirs(dir)
	if err != nil {
		return nil, err
	}
	var failures []error
	for _, name := range entries.names {
		if retirementReceiptName(name) {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filepath.Join(dir, name)))
		}
	}
	var pending []pendingRetirement
	for _, entry := range entries.skipped {
		if !retirementReceiptName(entry.Name()) {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filename))
			continue
		}
		record, err := readJSONFile[pendingIndexDeletion](filename)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, filename, privateRetirementError(err)))
			}
			continue
		}
		if !record.validName(entry.Name()) {
			failures = append(failures, fmt.Errorf("pending retirement %q does not match its checkout (%s)", filename, retirementPrivatePaths([]string{record.Checkout})))
			continue
		}
		pending = append(pending, pendingRetirement{entry.Name(), record.Checkout, record.QueuedAt, record.Deadline})
	}
	slices.SortFunc(pending, func(a, b pendingRetirement) int {
		return cmp.Or(a.due().Compare(b.due()), a.queued.Compare(b.queued), strings.Compare(a.name, b.name))
	})
	now := c.retirementNow()
	for _, entry := range pending {
		if !entry.deadline.IsZero() && !entry.deadline.After(now) {
			c.log("retire-index %q: still pending past its retirement deadline %s", entry.checkout, entry.deadline.UTC().Format(time.RFC3339))
		}
	}
	return pending, errors.Join(failures...)
}

func (c Consumer) retirementNow() time.Time {
	if c.retirementClock != nil {
		return c.retirementClock.Now()
	}
	return time.Now()
}

type retirementActivationRecord struct {
	ActivatedAt    time.Time `json:"activatedAt"`
	FilesystemTime time.Time `json:"filesystemTime"`
}

func (c Consumer) activateRetirementQueue(queueDir int) error {
	var current unix.Stat_t
	if err := unix.Fstatat(queueDir, retirementActivation, &current, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", queueDir), atomicWritePrefix+"*")
	if err != nil {
		return err
	}
	stage := filepath.Base(file.Name())
	defer unix.Unlinkat(queueDir, stage, 0)
	var created unix.Stat_t
	err = unix.Fstat(int(file.Fd()), &created)
	var body []byte
	if err == nil {
		body, err = json.Marshal(retirementActivationRecord{ActivatedAt: c.retirementNow(), FilesystemTime: time.Unix(created.Mtim.Unix())})
	}
	if err == nil {
		_, err = file.Write(append(body, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := unix.Linkat(queueDir, stage, queueDir, retirementActivation, 0); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return unix.Fsync(queueDir)
}

func (c Consumer) retirementCloseTime(queueDir int, closed time.Time) time.Time {
	if closed.IsZero() {
		return time.Time{}
	}
	fd, err := unix.Openat(queueDir, retirementActivation, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	var record retirementActivationRecord
	if err == nil {
		file := os.NewFile(uintptr(fd), retirementActivation)
		var body []byte
		body, err = io.ReadAll(io.LimitReader(file, 4096))
		file.Close()
		if err == nil {
			err = decodeStoreRecord(body, &record)
		}
	}
	if err == nil && (record.ActivatedAt.IsZero() || record.FilesystemTime.IsZero()) {
		err = errors.New("incomplete record")
	}
	if err != nil {
		c.log("retire-index: activation record %q is unreadable, so the deadline starts at first eligibility: %v",
			filepath.Join(c.Root, pendingDeletions, retirementActivation), err)
		return time.Time{}
	}
	if !closed.After(record.FilesystemTime) {
		return time.Time{}
	}
	return record.ActivatedAt.Add(closed.Sub(record.FilesystemTime))
}

func lockRetirementWorker(ctx context.Context, dir, slots int) (int, error) {
	return waitRetirementLock(ctx, func() (int, error) { return tryRetirementWorker(dir, slots) })
}

func waitRetirementLock(ctx context.Context, acquire func() (int, error)) (int, error) {
	retry := time.NewTicker(100 * time.Millisecond)
	defer retry.Stop()
	for ctx.Err() == nil {
		fd, err := acquire()
		if !errors.Is(err, errLegacyBusy) {
			return fd, err
		}
		select {
		case <-ctx.Done():
		case <-retry.C:
		}
	}
	return -1, ctx.Err()
}

func lockRetirementWorkerSlot(dir, slot int) (int, error) {
	return lockRetirementEntry(dir, fmt.Sprintf("collection-worker-%d.lock", slot), true)
}

func tryRetirementWorker(dir, slots int) (int, error) {
	for i := range slots {
		fd, err := lockRetirementWorkerSlot(dir, i)
		if !errors.Is(err, errLegacyBusy) {
			return fd, err
		}
	}
	return -1, errLegacyBusy
}

type retirementLog struct {
	mu sync.Mutex
	io.Writer
}

func (w *retirementLog) Write(body []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Writer.Write(body)
}

type retirementAttempt struct {
	At       time.Time `json:"at"`
	Revision uint64    `json:"revision"`
}

func readRetirementAttempt(path string) (retirementAttempt, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return retirementAttempt{}, nil
	}
	if err != nil {
		return retirementAttempt{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return retirementAttempt{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 128 {
		return retirementAttempt{}, fmt.Errorf("invalid retirement attempt entry %q", path)
	}
	body, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil {
		return retirementAttempt{}, err
	}
	var stamp retirementAttempt
	err = decodeStoreRecord(body, &stamp)
	return stamp, err
}

func (c Consumer) retryRetirement(ctx context.Context, queueDir int, checkout, pending string, snapshot time.Time, admit func() (int, error), hidden map[string]string) error {
	attemptClock := c.retirementClock
	if attemptClock == nil {
		attemptClock = clock.Real()
	}
	started := attemptClock.Now()
	bounded, cancel := attemptClock.WithTimeout(ctx, retirementDiscoveryTimeout)
	defer func() { cancel() }()
	lockName := filepath.Base(pending) + ".lock"
	lock, err := lockRetirementEntry(queueDir, lockName, true)
	switch {
	case errors.Is(err, errLegacyBusy):
		c.log("retire-index %q: another process holds the pending retirement lock %q", checkout, pending+".lock")
		return nil
	case err != nil:
		return err
	}
	defer unix.Close(lock)
	attemptPath := pending + ".attempt"
	last, stampReadErr := readRetirementAttempt(attemptPath)
	if stampReadErr != nil {
		stampReadErr = fmt.Errorf("%w: read completed attempt %q: %v", errRetirementUnknown, attemptPath, privateRetirementError(stampReadErr))
	}
	if stampReadErr == nil && !last.At.IsZero() && !last.At.Before(snapshot) && !last.At.After(time.Now()) {
		current, err := readJSONFile[pendingIndexDeletion](pending)
		if errors.Is(err, os.ErrNotExist) || err == nil && current.Revision == last.Revision {
			return nil
		}
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, filepath.Dir(pending), queueDir, unix.S_IFDIR); err != nil {
		return errors.Join(err, stampReadErr)
	}

	verificationBudget := retirementCheckoutTimeout
	if c.retirementMode.owner() {
		verificationBudget = retirementReadWindow + retirementReportAllowance
	}
	verificationStarted := false
	observation := &retirementObservation{
		hidden: hidden,
		admitVerifier: func(context.Context) (context.Context, func(), error) {
			slot, err := admit()
			if errors.Is(err, errLegacyBusy) {
				return nil, nil, errRetirementDeferred
			}
			if err != nil {
				return nil, nil, fmt.Errorf("acquire retirement verifier slot: %w", err)
			}
			if !verificationStarted {
				cancel()
				bounded, cancel = attemptClock.WithTimeout(ctx, verificationBudget)
				verificationStarted = true
			}
			return bounded, func() { unix.Close(slot) }, nil
		},
	}
	err = c.retireCheckedOutIndex(bounded, checkout, pending, queueDir, "", observation)
	if errors.Is(err, errRetirementUnknown) {
		c.log("pending retirement %q: %v", pending, err)
		return stampReadErr
	}
	if errors.Is(err, errRetirementRolledBack) {
		cancel()
		if attemptClock.Now().Sub(started) > retirementRecoveryAllowance {
			c.log("retire-index %q: one-hour retirement deadline at risk, rollback exceeded the %s recovery allowance; deferring fresh verification", checkout, retirementRecoveryAllowance)
			return stampReadErr
		}
		retryBounded, retryCancel := attemptClock.WithTimeout(ctx, retirementDiscoveryTimeout)
		defer retryCancel()
		bounded, cancel = retryBounded, retryCancel
		verificationStarted = false
		err = c.retireCheckedOutIndex(bounded, checkout, pending, queueDir, "", observation)
	}
	if (!verificationStarted || observation.opaque) && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return errors.Join(err, stampReadErr)
	}
	observed := !observation.opaque && (err == nil || errors.Is(err, context.DeadlineExceeded))
	err = errors.Join(err, stampReadErr)
	if ctx.Err() != nil || !observed {
		return err
	}
	current, readErr := readJSONFile[pendingIndexDeletion](pending)
	if errors.Is(readErr, os.ErrNotExist) {
		return err
	} else if readErr != nil {
		return errors.Join(err, fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, pending, privateRetirementError(readErr)))
	}
	if stampErr := writeJSONFile(attemptPath, retirementAttempt{At: time.Now(), Revision: current.Revision}); stampErr != nil {
		err = errors.Join(err, fmt.Errorf("record completed attempt in %q: %w", attemptPath, stampErr))
	}
	return err
}
