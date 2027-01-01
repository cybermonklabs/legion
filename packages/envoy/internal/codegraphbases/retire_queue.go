package codegraphbases

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/sys/unix"
)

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
	Holders                map[string]retirementIndexHolder    `json:"holders,omitempty"`
	VerificationCheckpoint *retirementCheckpoint               `json:"verificationCheckpoint,omitempty"`
	Removals               map[string]retirementRemoval        `json:"removals,omitempty"`
	RetryTargets           map[string]retirementDirectoryRetry `json:"retryTargets,omitempty"`
	UnwitnessedTargets     []string                            `json:"discovery,omitempty"`
}

type retirementIndexHolder struct {
	ObservedAt time.Time `json:"observedAt,omitzero"`
	Held       bool      `json:"held,omitempty"`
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

type retirementHolder struct {
	path string
	at   time.Time
	err  error
}

func (h *retirementHolder) Error() string {
	return h.err.Error()
}

func (h *retirementHolder) Unwrap() error {
	return h.err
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

func (r pendingIndexDeletion) indexes() []string {
	names := slices.Concat(slices.Collect(maps.Keys(r.Removals)), slices.Collect(maps.Keys(r.RetryTargets)), r.UnwitnessedTargets)
	slices.Sort(names)
	return slices.Compact(names)
}

func (r pendingIndexDeletion) indexDeadline(name string) time.Time {
	start := r.QueuedAt
	if observed := r.Holders[name].ObservedAt; observed.After(start) {
		start = observed
	}
	if start.IsZero() {
		return time.Time{}
	}
	return start.Add(retirementDeadline)
}

func (r pendingIndexDeletion) deadlines() (earliest, running time.Time) {
	names := r.indexes()
	if len(names) == 0 {
		deadline := r.indexDeadline("")
		return deadline, deadline
	}
	held := r.heldIndexes()
	for _, name := range names {
		deadline := r.indexDeadline(name)
		if deadline.IsZero() {
			continue
		}
		if earliest.IsZero() || deadline.Before(earliest) {
			earliest = deadline
		}
		target, confirmable := held[name]
		if (!confirmable || !target.present()) && (running.IsZero() || deadline.Before(running)) {
			running = deadline
		}
	}
	return earliest, running
}

func (t retirementHoldTarget) present() bool {
	dir, err := unix.Open(t.path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(dir)
	var stat unix.Stat_t
	return unix.Fstat(dir, &stat) == nil && (retirementIdentity{uint64(stat.Dev), stat.Ino}) == t.identity
}

func (r pendingIndexDeletion) deadline() time.Time {
	earliest, _ := r.deadlines()
	return earliest
}

func (r *pendingIndexDeletion) observeHolder(name string, at time.Time, held bool) bool {
	previous := r.Holders[name]
	next := retirementIndexHolder{ObservedAt: previous.ObservedAt, Held: held}
	if at.After(next.ObservedAt) {
		next.ObservedAt = at
	}
	if next == previous {
		return false
	}
	if r.Holders == nil {
		r.Holders = make(map[string]retirementIndexHolder)
	}
	r.Holders[name] = next
	return true
}

func (r *pendingIndexDeletion) pruneHolders() {
	for name := range r.Holders {
		_, removal := r.Removals[name]
		_, retry := r.RetryTargets[name]
		if !removal && !retry {
			delete(r.Holders, name)
		}
	}
	if len(r.Holders) == 0 {
		r.Holders = nil
	}
}

func (r pendingIndexDeletion) content() [sha256.Size]byte {
	r.Revision, r.Holders = 0, nil
	body, err := json.Marshal(r)
	if err != nil {
		body = []byte(err.Error())
	}
	return sha256.Sum256(body)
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
	remaining, _ := c.listPendingRetirements(dir)
	c.reportRetirementDeadlines(remaining, nil, nil)
	return errors.Join(errors.Join(failures...), ctx.Err())
}

type pendingRetirement struct {
	name     string
	checkout string
	queued   time.Time
	deadline time.Time
	running  time.Time
	content  [sha256.Size]byte
}

func (c Consumer) reportRetirementDeadlines(pending []pendingRetirement, waiting func(string) bool, reported map[string]string) {
	now := c.retirementNow()
	for i, entry := range pending {
		state := ""
		switch {
		case entry.running.IsZero():
		case !entry.running.After(now):
			state = "overdue"
		case (waiting == nil || waiting(entry.name)) && entry.running.Sub(now) < retirementReadWindow+retirementReportAllowance:
			state = "at risk"
		}
		if reported != nil {
			key := state + " " + entry.running.Format(time.RFC3339Nano)
			if reported[entry.name] == key {
				continue
			}
			reported[entry.name] = key
		}
		deadline := entry.running.UTC().Format(time.RFC3339)
		switch state {
		case "overdue":
			c.log("retire-index %q: still pending past its retirement deadline %s, queue position %d of %d", entry.checkout, deadline, i+1, len(pending))
		case "at risk":
			c.log("retire-index %q: one-hour retirement deadline at risk: deadline %s, queue position %d of %d", entry.checkout, deadline, i+1, len(pending))
		}
	}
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
		earliest, running := record.deadlines()
		pending = append(pending, pendingRetirement{entry.Name(), record.Checkout, record.QueuedAt, earliest, running, record.content()})
	}
	slices.SortFunc(pending, func(a, b pendingRetirement) int {
		return cmp.Or(a.deadline.Compare(b.deadline), a.queued.Compare(b.queued), strings.Compare(a.name, b.name))
	})
	return pending, errors.Join(failures...)
}

func (c Consumer) retirementNow() time.Time {
	if c.retirementClock != nil {
		return c.retirementClock.Now()
	}
	return time.Now()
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

func (c Consumer) retryRetirement(ctx context.Context, queueDir int, checkout, pending string, snapshot time.Time, admit func() (int, error), observation *retirementObservation) error {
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
	if observation != nil && observation.probeHolders != nil {
		held, err := observation.probeHolders()
		if err != nil {
			c.log("pending retirement %q: probe the index holder: %v", checkout, err)
		} else if held {
			return nil
		}
	}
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
	if observation == nil {
		observation = new(retirementObservation)
	}
	observation.admitVerifier = func(context.Context) (context.Context, func(), error) {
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
