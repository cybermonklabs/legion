package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

const pendingDeletions = "pending-index-deletions"
const legacyDatabase = "codegraph.db"
const legacyLock = legacyDatabase + ".flock"
const retirementAlias = ".codegraph.db.retiring"
const retirementMarker = legacyDatabase + ".retirement"
const retirementMarkerStagePrefix = ".codegraph-retirement-marker-"
const retirementMainStage = ".codegraph.db.restore-main"
const retirementDirectoryToken = ".codegraph-directory-id"

const retirementCheckoutWorkers = 16
const retirementDeadline = time.Hour
const retirementReadWindow = 50 * time.Minute
const retirementReportAllowance = 10 * time.Second

var legacyIndexNames = [...]string{legacyDatabase, legacyDatabase + "-wal", legacyDatabase + "-shm"}

var retirementDiscoveryTimeout = 5 * time.Minute
var retirementCheckoutTimeout = 5 * time.Minute
var retirementRecoveryAllowance = 30 * time.Second

var errLegacyBusy = errors.New("retirement lock is held")
var errRetirementIneligible = errors.New("legacy index retirement skipped")
var errRetirementUnknown = errors.New("UNKNOWN legacy index retirement")
var errRetirementRolledBack = errors.New("interrupted legacy retirement was rolled back")
var errRetirementRetryTargetChanged = errors.New("retirement retry directory changed")

type retirementMode int

const (
	retirementDirect retirementMode = iota + 1
	retirementEnqueue
	retirementCollector
	retirementOwner
	retirementMicroVMOwner
)

func (m retirementMode) owner() bool {
	return m == retirementOwner || m == retirementMicroVMOwner
}

type retirementObservation struct {
	opaque        bool
	hidden        map[string]string
	held          map[string]time.Time
	holderSeen    map[string]time.Time
	probeHolders  func() (bool, error)
	admitVerifier func(context.Context) (context.Context, func(), error)
}

// RetireIndex removes a checkout's legacy index after verifying the shared replacement.
func (c Consumer) RetireIndex(ctx context.Context, checkout string) error {
	c.retirementMode = retirementDirect
	return c.retireRequestedIndex(ctx, checkout)
}

func (c Consumer) retireRequestedIndex(ctx context.Context, checkout string) error {
	root, err := c.retirementCheckoutRoot(ctx, checkout)
	if err != nil {
		return err
	}
	queue := filepath.Join(c.Root, pendingDeletions)
	token, err := c.checkoutRetirementToken(ctx, root, filepath.Join(queue, checkoutHash(root)+".json"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(queue, 0700); err != nil {
		return err
	}
	queueDir, err := unix.Open(queue, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open pending retirement directory %q: %w", queue, err)
	}
	defer unix.Close(queueDir)
	retry := time.NewTicker(25 * time.Millisecond)
	defer retry.Stop()
	for ctx.Err() == nil {
		owner, err := lockRetirementEntry(queueDir, "checkout-"+token+".lock", true)
		if err == nil {
			defer unix.Close(owner)
			current, err := observeRetirementDirectory(root)
			if err != nil || current.token != token || current.path != root {
				return fmt.Errorf("%w: checkout %q changed while claiming retirement: %v", errRetirementUnknown, root, err)
			}
			if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
				return err
			}
			pending, err := pendingRetirementAt(queue, root)
			if err != nil {
				return err
			}
			return c.retireIndexAt(ctx, root, pending, queueDir, token)
		}
		if !errors.Is(err, errLegacyBusy) {
			return err
		}
		pending, err := pendingRetirementAt(queue, root)
		if err != nil {
			return err
		}
		record, err := readJSONFile[pendingIndexDeletion](pending)
		if err == nil && record.CheckoutToken == token && record.validName(filepath.Base(pending)) {
			c.log("retire-index %q: another process owns retirement receipt %q", root, pending)
			return nil
		}
		select {
		case <-ctx.Done():
		case <-retry.C:
		}
	}
	return ctx.Err()
}

func retirementPrivateBytes(body []byte) string {
	return fmt.Sprintf("bytes=%d sha256=%x", len(body), sha256.Sum256(body))
}

func retirementPrivatePaths(paths []string) string {
	return fmt.Sprintf("count=%d sha256=%s", len(paths), retirementScopeDigest(paths))
}

type retirementPrivateError struct {
	cause   error
	summary string
}

func (e retirementPrivateError) Error() string {
	return e.summary
}

func (e retirementPrivateError) Unwrap() error {
	return e.cause
}

func privateRetirementError(err error) error {
	return retirementPrivateError{cause: err, summary: retirementPrivateBytes([]byte(err.Error()))}
}

func (c Consumer) retireIndexAt(ctx context.Context, checkout, pending string, queueDir int, tokenGuard string) error {
	queue := filepath.Dir(pending)
	queueLock, err := waitRetirementLock(ctx, func() (int, error) {
		return lockRetirementEntry(queueDir, filepath.Base(pending)+".lock", true)
	})
	if err != nil {
		return err
	}
	defer unix.Close(queueLock)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
		return err
	}
	return c.retireCheckedOutIndex(ctx, checkout, pending, queueDir, tokenGuard, nil)
}

func (c Consumer) retireCheckedOutIndex(ctx context.Context, checkout, pending string, queueDir int, tokenGuard string, observation *retirementObservation) error {
	var requested bool
	switch c.retirementMode {
	case retirementDirect, retirementEnqueue:
		requested = true
	case retirementCollector, retirementOwner, retirementMicroVMOwner:
	default:
		return fmt.Errorf("retirement mode %d is not set", c.retirementMode)
	}
	queue := filepath.Dir(pending)
	receiptPath := fmt.Sprintf("/proc/self/fd/%d/%s", queueDir, filepath.Base(pending))
	if observation == nil {
		observation = new(retirementObservation)
	}
	markOpaque := func() { observation.opaque = true }

	persisted, err := os.ReadFile(receiptPath)
	var record pendingIndexDeletion
	if err == nil {
		err = decodeStoreRecord(persisted, &record)
	}
	newReceipt := errors.Is(err, os.ErrNotExist)
	dirty := newReceipt
	if dirty {
		record = pendingIndexDeletion{Version: pendingIndexDeletionVersion, Checkout: checkout, QueuedAt: c.retirementNow()}
	} else if err != nil {
		return fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, pending, privateRetirementError(err))
	} else if !record.validName(filepath.Base(pending)) {
		return fmt.Errorf("%w: pending retirement %q does not match checkout %q", errRetirementUnknown, pending, checkout)
	}
	holderPending := false
	c.reportRetirementRollbacks(checkout, record.ConservativeRollbacks)
	if len(record.UnwitnessedTargets) != 0 {
		markOpaque()
		c.log("pending retirement %q: %v: no saved directory witness (%s)", pending, errRetirementUnknown, retirementPrivatePaths(record.UnwitnessedTargets))
	}
	unwitnessed := !dirty && len(record.Removals) == 0 && len(record.RetryTargets) == 0
	legacy := record.legacyCheckout()
	witnessed := !dirty && !unwitnessed && !legacy
	if !requested && (record.CheckoutToken == "" || unwitnessed) {
		markOpaque()
		c.log("pending retirement %q: %v: no original checkout and index identities could be verified", pending, errRetirementUnknown)
		return nil
	}
	if legacy && record.Checkout != checkout {
		return fmt.Errorf("%w: old retirement receipt %q needs its original checkout path %q", errRetirementUnknown, pending, record.Checkout)
	}
	var resolvedIdentity retirementIdentity
	var gitDir string
	if witnessed {
		resolved, err := record.resolveCheckout(ctx, c, checkout)
		if err != nil {
			markOpaque()
			return err
		}
		if requested && checkout != resolved.path {
			current, err := observeRetirementDirectory(checkout)
			if retirementDiscoveryWitness.decide(observeRetirementToken(resolved.token, current.token, err)) == retirementRefuse || current.identity != resolved.identity {
				return fmt.Errorf("%w: requested checkout %q does not resolve to pending directory %q: %v", errRetirementUnknown, checkout, resolved.path, err)
			}
		}
		resolvedIdentity = resolved.identity
		gitDir = resolved.gitDir
		checkout = resolved.path
	}
	checkoutDir, err := unix.Open(checkout, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	defer unix.Close(checkoutDir)
	identity, err := openIndexIdentity(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	if legacy && *record.CheckoutIdentity != identity {
		return fmt.Errorf("%w: original checkout identity at %q differs from the old retirement receipt", errRetirementUnknown, checkout)
	}
	checkoutToken, checkoutStage, err := inspectRetirementDirectoryToken(checkoutDir)
	if tokenGuard != "" && retirementDiscoveryWitness.decide(observeRetirementToken(tokenGuard, checkoutToken, err)) == retirementRefuse {
		return fmt.Errorf("%w: checkout %q changed under its retirement lock: %v", errRetirementUnknown, checkout, err)
	}
	if checkoutStage != "" && !witnessed {
		unbound := pendingIndexDeletion{Checkout: checkout, CheckoutToken: checkoutToken}
		if _, err := unbound.resolveCheckout(ctx, c, checkout); err != nil {
			return err
		}
	}
	if checkoutStage != "" || errors.Is(err, os.ErrNotExist) && !witnessed {
		if err := unix.Flock(checkoutDir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return fmt.Errorf("%w: lock checkout %q for its directory token: %v", errRetirementUnknown, checkout, err)
		}
		publishErr := c.excludeRetirementTokens(ctx, checkout)
		var token string
		if publishErr == nil {
			token, publishErr = ensureRetirementDirectoryToken(checkoutDir)
		}
		if unlockErr := errors.Join(publishErr, unix.Flock(checkoutDir, unix.LOCK_UN)); unlockErr != nil {
			return fmt.Errorf("%w: publish checkout directory token at %q: %v", errRetirementUnknown, checkout, unlockErr)
		}
		checkoutToken = token
		err = nil
	}
	if err != nil || witnessed && (retirementDiscoveryWitness.decide(observeRetirementToken(record.CheckoutToken, checkoutToken, nil)) == retirementRefuse || identity != resolvedIdentity) {
		markOpaque()
		return fmt.Errorf("%w: checkout directory token for %q differs from the receipt or could not be verified: %v", errRetirementUnknown, checkout, err)
	}
	if legacy && tokenGuard == "" {
		owner, err := lockRetirementEntry(queueDir, "checkout-"+checkoutToken+".lock", true)
		if errors.Is(err, errLegacyBusy) {
			markOpaque()
			return nil
		}
		if err != nil {
			return err
		}
		defer unix.Close(owner)
	}
	if !witnessed {
		unbound := pendingIndexDeletion{Checkout: checkout, CheckoutToken: checkoutToken}
		resolved, err := unbound.resolveCheckout(ctx, c, checkout)
		if err != nil {
			return err
		}
		if resolved.identity != identity || resolved.path != checkout {
			return fmt.Errorf("%w: checkout %q changed during retirement discovery", errRetirementUnknown, checkout)
		}
		gitDir = resolved.gitDir
	}
	var recovery []string
	if record.Removals == nil {
		record.Removals = make(map[string]retirementRemoval)
	}
	targets := retirementTargetClaims{
		removals: record.Removals,
		tokens:   make(map[string]string),
		retries:  make(map[retirementIdentity]retirementDirectoryRetry),
	}
	for name, removal := range record.Removals {
		if !validRetirementEntryName(name) || removal.RequiredAlias != "" && !validRetirementEntryName(removal.RequiredAlias) {
			return fmt.Errorf("%w: invalid pending retirement directory or alias (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name, removal.RequiredAlias}))
		}
		if removal.RequiredAlias != "" && !completeRetirementDirectoryIdentity(removal) {
			return fmt.Errorf("%w: pending retirement alias lacks a directory witness (%s)", errRetirementUnknown, retirementPrivatePaths([]string{removal.RequiredAlias}))
		}
		if err := targets.addRemoval(name, removal); err != nil {
			return err
		}
		if removal.Released && !validReleasedRetirement(removal) {
			markOpaque()
			c.log("retire-index %q: %v: released cancellation has no verified restored set for %q",
				checkout, errRetirementUnknown, filepath.Join(checkout, name))
			return nil
		}
		if removal.Marker != "" || removal.Restoring || removal.Complete || removal.Canceled {
			recovery = append(recovery, name)
		}
	}
	for name, retry := range record.RetryTargets {
		if !validRetirementEntryName(name) || !validRetirementEntryName(retry.Alias) || filepath.Base(retry.Path) != name ||
			!filepath.IsAbs(retry.Path) || filepath.Clean(retry.Path) != retry.Path || retry.Identity.Inode == 0 {
			return fmt.Errorf("%w: invalid retirement retry (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name, retry.Path, retry.Alias}))
		}
		targets.retries[retry.Identity] = retry
	}
	slices.Sort(recovery)
	if record.Removals == nil {
		record.Removals = make(map[string]retirementRemoval)
	}
	queueSynced := false
	originalCheckout := record.Checkout
	save := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
			return err
		}
		record.pruneHolders()
		body, err := json.Marshal(record)
		if err != nil {
			return err
		}
		body = append(body, '\n')
		if !queueSynced {
			if err := syncDirectory(filepath.Dir(queue)); err != nil {
				return err
			}
		}
		if !bytes.Equal(persisted, body) {
			record.Revision++
			if body, err = json.Marshal(record); err != nil {
				return err
			}
			body = append(body, '\n')
			if err := atomicWriteInDirectory(receiptPath, body, 0600); err != nil {
				persisted = nil
				return err
			}
			persisted = body
		} else if !queueSynced {
			if err := syncDirectory(filepath.Dir(receiptPath)); err != nil {
				return err
			}
		}
		queueSynced = true
		dirty = false
		return nil
	}
	var failures []error
	keep := false
	var cancellation error
	countedRollback := false
	yielded := false
	rememberReceipt := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
			return err
		}
		token, err := readRetirementDirectoryToken(checkoutDir)
		if retirementDiscoveryWitness.decide(observeRetirementToken(checkoutToken, token, err)) == retirementRefuse {
			return fmt.Errorf("%w: checkout directory token for %q changed: %v", errRetirementUnknown, checkout, err)
		}
		if record.ReceiptOrigin == "" && originalCheckout != checkout {
			record.ReceiptOrigin = originalCheckout
		}
		previous := record.Checkout
		record.Checkout, record.CheckoutToken, record.CheckoutIdentity = checkout, checkoutToken, &identity
		record.GitDirectory = gitDir
		unwitnessed = false
		if err := save(); err != nil {
			return err
		}
		if previous != checkout {
			c.log("retire-index: rebound pending checkout from %q to %q", previous, checkout)
		}
		return nil
	}
	attempt := func(name string, status retirementStatus, scope map[string]retirementRemoval) bool {
		remember := func(removal retirementRemoval) error {
			if err := targets.addRemoval(name, removal); err != nil {
				return err
			}
			record.Removals[name] = removal
			delete(record.RetryTargets, name)
			return rememberReceipt()
		}
		removal, recorded := record.Removals[name]
		retry, retrying := record.RetryTargets[name]
		if !requested && !recorded && !retrying {
			return true
		}
		if !requested && recorded && !completeRetirementDirectoryIdentity(removal) {
			markOpaque()
			keep = true
			c.log("retire-index %q: %v: pending index directory has no saved token", filepath.Join(checkout, name), errRetirementUnknown)
			return false
		}
		if !recorded && len(record.UnwitnessedTargets) != 0 {
			if requested {
				failures = append(failures, fmt.Errorf("%w: pending directory %q has no saved witness", errRetirementUnknown, filepath.Join(checkout, name)))
			}
			return true
		}
		origin := record.ReceiptOrigin
		if origin == "" {
			origin = originalCheckout
		}
		witnessedHistorical := recorded && completeRetirementDirectoryIdentity(removal) &&
			name == ".codegraph-worktree-"+checkoutHash(origin)[:24]
		resume := record.VerificationCheckpoint
		if !resume.valid() || resume.Directory != name || resume.DirectoryToken != removal.DirectoryToken {
			resume = nil
		}
		var progress *retirementVerificationYield
		admit := func(persist func() error) (context.Context, func(), error) {
			if record.Holders[name].Held && record.observeHolder(name, observation.holderSeen[name], false) {
				holderPending = true
			}
			if holderPending {
				if err := persist(); err != nil {
					return nil, nil, err
				}
				holderPending = false
			}
			if c.retirementMode == retirementEnqueue {
				return nil, nil, errRetirementDeferred
			}
			if observation.admitVerifier != nil {
				verifyCtx, release, err := observation.admitVerifier(ctx)
				if err == nil {
					ctx = verifyCtx
				}
				return verifyCtx, release, err
			}
			return ctx, func() {}, nil
		}
		err := c.retireDirectory(ctx, retirementDirectoryInput{
			checkout: checkout, checkoutDir: checkoutDir, name: name, status: status, scope: scope,
			removal: removal, retry: retry, targets: targets, recorded: recorded,
			cancel: scope == nil && cancellation != nil, witnessedHistorical: witnessedHistorical,
			resume: resume, remember: remember, admit: admit,
		})
		var holder *retirementHolder
		newlyHeld := false
		if errors.As(err, &holder) {
			index := name
			var retry *retirementDirectoryRetry
			if errors.As(err, &retry) {
				index = filepath.Base(retry.Path)
			}
			wasHeld := record.Holders[index].Held
			if !wasHeld || !c.retirementMode.owner() {
				dirty = record.observeHolder(index, holder.at, true) || dirty
			}
			if observation.held == nil {
				observation.held = make(map[string]time.Time)
			}
			observation.held[index] = holder.at
			newlyHeld = !wasHeld
		}
		var deferRetry *retirementDirectoryRetry
		switch {
		case errors.As(err, &deferRetry):
			if record.RetryTargets == nil {
				record.RetryTargets = make(map[string]retirementDirectoryRetry)
			}
			canonical := filepath.Base(deferRetry.Path)
			record.RetryTargets[canonical] = *deferRetry
			targets.retries[deferRetry.Identity] = *deferRetry
			if err := rememberReceipt(); err != nil {
				failures = append(failures, err)
			}
			keep = true
			return false
		case errors.Is(err, errRetirementRetryTargetChanged):
			c.log("retire-index %q: %v", checkout, err)
			markOpaque()
			if _, pending := record.RetryTargets[name]; pending {
				delete(record.RetryTargets, name)
				dirty = true
			}
			if requested {
				failures = append(failures, err)
				return false
			}
		case errors.As(err, &progress):
			markOpaque()
			keep, yielded = true, true
			checkpoint := progress.checkpoint
			checkpoint.Directory = name
			record.VerificationCheckpoint = &checkpoint
			if err := save(); err != nil {
				failures = append(failures, err)
			}
			return false
		case errors.Is(err, errRetirementDeferred):
			markOpaque()
			keep = true
			return false
		case errors.Is(err, errLegacyBusy):
			c.log("retire-index %q: %v", filepath.Join(checkout, name), err)
			if retrying {
				markOpaque()
			}
			if c.retirementHeld != nil && status.Mode == "shared" && status.State == "ready" &&
				status.IndexPath != "" && completeRetirementDirectoryIdentity(record.Removals[name]) {
				markOpaque()
				if newlyHeld {
					c.retirementHeld(checkout, record.Removals[name].DirectoryPath, checkoutDir)
				}
			}
			keep = true
			return false
		case errors.Is(err, errRetirementIneligible):
			if scope == nil {
				cancellation = err
			} else {
				c.log("retire-index %q: %v", filepath.Join(checkout, name), err)
			}
			delete(record.Removals, name)
			delete(record.RetryTargets, name)
			dirty = true
			if resume != nil {
				record.VerificationCheckpoint = nil
			}
		case errors.Is(err, errRetirementRolledBack):
			keep = true
			if resume != nil {
				record.VerificationCheckpoint = nil
			}
			receipt := record.Removals[name]
			reset := retirementRemoval{Directory: receipt.Directory, DirectoryPath: receipt.DirectoryPath, DirectoryToken: receipt.DirectoryToken, DirectoryBirth: receipt.DirectoryBirth, Aliases: receipt.Aliases, RequiredAlias: receipt.RequiredAlias}
			if receipt.RequiredAlias != "" {
				reset.Files = receipt.ReleasedFiles
			}
			record.Removals[name] = reset
			if !countedRollback {
				record.ConservativeRollbacks++
				countedRollback = true
				c.reportRetirementRollbacks(checkout, record.ConservativeRollbacks)
			}
			dirty = true
		case errors.Is(err, errRetirementUnknown):
			var completed *retirementCompletedUnknown
			if resume != nil && errors.As(err, &completed) {
				record.VerificationCheckpoint = nil
				dirty = true
			}
			markOpaque()
			c.log("retire-index %q: %v", checkout, err)
			if c.retirementMode == retirementEnqueue && status.Mode == "shared" && status.State == "ready" &&
				!completeRetirementDirectoryIdentity(record.Removals[name]) {
				failures = append(failures, err)
			}
			keep = true
			return false
		case err != nil:
			failures = append(failures, fmt.Errorf("retire-index %q: %w", checkout, err))
			keep = true
			return false
		default:
			if retrying {
				delete(record.RetryTargets, name)
				dirty = true
			}
			if _, exists := record.Removals[name]; exists {
				delete(record.Removals, name)
				dirty = true
			}
			if resume != nil {
				record.VerificationCheckpoint = nil
				dirty = true
			}
		}
		return true
	}
	finish := func() error {
		if err := ctx.Err(); err != nil {
			return errors.Join(errors.Join(failures...), err)
		}
		if len(record.UnwitnessedTargets) != 0 || len(record.RetryTargets) != 0 || len(record.Removals) != 0 {
			if dirty {
				return errors.Join(errors.Join(failures...), save())
			}
			return errors.Join(failures...)
		}
		if keep {
			if newReceipt && len(persisted) == 0 {
				return errors.Join(failures...)
			}
			if witnessed {
				return errors.Join(errors.Join(failures...), removeRetirementReceipt(queueDir, pending))
			}
			if !dirty {
				return errors.Join(failures...)
			}
			return errors.Join(errors.Join(failures...), save())
		}
		if unwitnessed {
			c.log("pending retirement %q: %v: no original index directory could be verified", pending, errRetirementUnknown)
			return nil
		}
		if cancellation != nil {
			c.log("retire-index %q: %v", checkout, cancellation)
		}
		return errors.Join(errors.Join(failures...), removeRetirementReceipt(queueDir, pending))
	}
	discardedRetry := false
	for name, retry := range record.RetryTargets {
		if cause := retry.check(checkout, checkoutDir); errors.Is(cause, errRetirementRetryTargetChanged) {
			c.log("retire-index %q: %v", checkout, cause)
			if requested {
				failures = append(failures, cause)
			}
			markOpaque()
			delete(record.RetryTargets, name)
			dirty, discardedRetry = true, true
		}
	}
	if discardedRetry && !requested && len(record.RetryTargets) == 0 && len(record.Removals) == 0 {
		return finish()
	}
	onlyRecovery := !requested && len(recovery) > 0 && len(recovery) == len(record.Removals) && len(record.RetryTargets) == 0
	blockedRecovery := false
	hidden := make(map[string]retirementRemoval)
	for _, name := range recovery {
		if discardedRetry && c.retirementMode == retirementEnqueue {
			continue
		}
		removal := record.Removals[name]
		_, _, indexErr := retirementIndexPath(checkout, name, removal, true)
		if removal.Marker != "" && indexErr != nil && retirementIndexInvisible(checkout, checkoutDir, name, removal) {
			hidden[name] = removal
			markOpaque()
			keep = true
			if observation.hidden[name] != removal.Marker {
				if observation.hidden == nil {
					observation.hidden = make(map[string]string)
				}
				observation.hidden[name] = removal.Marker
				record.ConservativeRollbacks++
				dirty = true
				c.log("retire-index %q: one-hour retirement deadline at risk: %v: marked index invisible in this view",
					filepath.Join(checkout, name), errRetirementUnknown)
				c.reportRetirementRollbacks(checkout, record.ConservativeRollbacks)
			}
			continue
		}
		if !attempt(name, retirementStatus{}, nil) {
			blockedRecovery = true
			markOpaque()
		}
	}
	if countedRollback && !requested && !blockedRecovery && ctx.Err() == nil {
		if err := finish(); err != nil {
			return err
		}
		return errRetirementRolledBack
	}
	if onlyRecovery || blockedRecovery || countedRollback || ctx.Err() != nil {
		return finish()
	}
	if len(hidden) != 0 {
		names := slices.AppendSeq(slices.Collect(maps.Keys(record.Removals)), maps.Keys(record.RetryTargets))
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			if !slices.Contains(recovery, name) {
				attempt(name, retirementStatus{IndexPath: filepath.Join(checkout, name)}, hidden)
				if yielded {
					break
				}
			}
		}
		return finish()
	}
	if len(recovery) > 0 && dirty && len(record.Removals) > 0 {
		if err := save(); err != nil {
			return err
		}
	}
	status, err := c.retirementStatus(ctx, checkout)
	switch {
	case errors.Is(err, errRetirementUnknown):
		markOpaque()
		c.log("retire-index %q: %v", checkout, err)
		keep = true
		return finish()
	case err != nil:
		failures = append(failures, err)
		keep = true
		return finish()
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
		return err
	}
	names := []string{".codegraph", ".codegraph-worktree-" + checkoutHash(checkout)[:24]}
	switch status.Mode {
	case "shared":
		names = append(names, filepath.Base(status.IndexPath))
		var gitLink unix.Stat_t
		gitErr := unix.Fstatat(checkoutDir, ".git", &gitLink, unix.AT_SYMLINK_NOFOLLOW)
		if gitErr != nil && !errors.Is(gitErr, os.ErrNotExist) {
			return fmt.Errorf("%w: inspect worktree registry link in %q: %v", errRetirementUnknown, checkout, gitErr)
		}
		if requested && gitLink.Mode&unix.S_IFMT == unix.S_IFREG {
			entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", checkoutDir))
			if err != nil {
				return fmt.Errorf("%w: enumerate checkout %q for legacy index directories: %v", errRetirementUnknown, checkout, err)
			}
			for _, entry := range entries {
				if isHistoricalRetirementIndex(entry.Name()) {
					names = append(names, entry.Name())
				}
			}
		}
	case "local":
		cancellation = fmt.Errorf("%w: index mode is %q", errRetirementIneligible, status.Mode)
	default:
		c.log("retire-index %q: %v: unrecognized index mode (%s)", checkout, errRetirementUnknown, retirementPrivateBytes([]byte(status.Mode)))
		markOpaque()
		keep = true
		return finish()
	}
	for name, removal := range record.Removals {
		if !slices.Contains(names, name) && !slices.Contains(recovery, name) {
			if cancellation == nil && !completeRetirementDirectoryIdentity(removal) && !removal.legacyFormat() {
				keep = true
				failures = append(failures, fmt.Errorf("%w: pending retirement directory %q is outside current index targets", errRetirementUnknown, filepath.Join(checkout, name)))
				continue
			}
			names = append(names, name)
		}
	}
	for name := range record.RetryTargets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if !slices.Contains(recovery, name) {
			attempt(name, status, nil)
			if yielded {
				break
			}
		}
	}
	return finish()
}

func (c Consumer) retryPendingRetirements(ctx context.Context) error {
	c.retirementMode = retirementCollector
	workers := c.retirementSlots
	if workers == 0 {
		workers = retirementCheckoutWorkers
	}
	return c.collectPendingRetirements(ctx, workers)
}
