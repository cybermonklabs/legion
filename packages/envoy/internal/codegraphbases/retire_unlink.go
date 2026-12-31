package codegraphbases

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

type retirementDirectoryInput struct {
	checkout            string
	checkoutDir         int
	name                string
	status              retirementStatus
	scope               map[string]retirementRemoval
	removal             retirementRemoval
	retry               retirementDirectoryRetry
	targets             retirementTargetClaims
	recorded            bool
	cancel              bool
	witnessedHistorical bool
	resume              *retirementCheckpoint
	remember            func(retirementRemoval) error
	admit               func(func() error) (context.Context, func(), error)
}

func (c Consumer) retireDirectory(ctx context.Context, in retirementDirectoryInput) error {
	removal, recorded, witnessedHistorical := in.removal, in.recorded, in.witnessedHistorical
	legacy := recorded && removal.legacyFormat()
	witnessed := len(removal.Files) != 0 && !legacy
	started := witnessed && (removal.Staging || removal.Aliased || removal.Marker != "" || removal.Restoring || removal.Canceled || removal.Complete)
	retrying := in.retry.Path != ""
	kind := retirementNewTarget
	savedAlias := removal.RequiredAlias
	requiredAlias := removal.requiredAlias()
	if recorded {
		kind = removal.identityKind(false)
	} else if retrying {
		kind = retirementTokenlessRetry
		savedAlias = in.retry.Alias
		if in.retry.Alias != filepath.Base(in.retry.Path) {
			requiredAlias = in.retry.Alias
		}
	}
	if in.cancel && !recorded {
		return nil
	}
	path, alias, err := retirementIndexPath(in.checkout, in.name, removal, recorded && !legacy)
	if retrying && (errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || err == nil && path != in.retry.Path) {
		return in.retry.changed(in.checkout)
	}
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: resolve pending index directory (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{filepath.Join(in.checkout, in.name)}), err)
	}
	canonical := filepath.Base(path)
	if in.cancel && !sameRetirementIndexPath(path, in.status.IndexPath) {
		return fmt.Errorf("%w: local status cannot cancel pending index %q (%s)", errRetirementUnknown, path, retirementPrivatePaths([]string{in.status.IndexPath}))
	}
	dir, err := unix.Openat(in.checkoutDir, canonical, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if retrying && (errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR)) {
		return in.retry.changed(in.checkout)
	}
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: open pending index directory %q: %v", errRetirementUnknown, path, err)
	}
	defer unix.Close(dir)
	directory, err := openIndexIdentity(in.checkoutDir, canonical, dir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	if retrying {
		if err := in.retry.checkDirectory(in.checkout, directory); err != nil {
			return err
		}
	}
	discovery := !recorded && !retrying
	if discovery {
		blocked, err := in.targets.observesRetry(in.checkout, in.checkoutDir, directory)
		if blocked || err != nil {
			return err
		}
	}
	token, stage, err := inspectRetirementDirectoryToken(dir)
	if owner, protected := in.targets.tokens[token]; protected && owner != in.name {
		if discovery {
			return nil
		}
		return fmt.Errorf("%w: retirement of %q shares the directory token of %q", errRetirementUnknown, path, filepath.Join(in.checkout, owner))
	}
	if recorded && !legacy && kind.decide(observeRetirementToken(removal.DirectoryToken, token, err)) == retirementRefuse ||
		err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: index directory token at %q could not be verified: %v", errRetirementUnknown, path, err)
	}
	checkDiscoveryAliases := func() error {
		if !discovery {
			return nil
		}
		return in.targets.checkDiscoveryAliases(in.checkoutDir, path, token, directory, false)
	}
	if err := checkDiscoveryAliases(); err != nil {
		return err
	}
	checkDirectoryPath := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, in.checkout, in.checkoutDir, unix.S_IFDIR); err != nil {
			return err
		}
		if err := checkOpenIndexEntry(in.checkoutDir, canonical, dir, unix.S_IFDIR); err != nil {
			return err
		}
		aliasAction := kind.decide(retirementAliasChanged)
		if aliasAction == retirementRestore || aliasAction == retirementRemoveRecoveryLinks {
			return nil
		}
		for i, spelling := range [...]string{alias, requiredAlias} {
			if i == 1 && (spelling == "" || spelling == alias) {
				continue
			}
			matches, err := retirementDirectoryEntryMatches(in.checkoutDir, spelling, directory, 0)
			switch kind.decide(observeRetirementAlias(matches, err)) {
			case retirementDropRetry:
				return in.retry.changed(in.checkout)
			case retirementRefuse:
				return fmt.Errorf("%w: index alias %q changed: %v", errRetirementUnknown, filepath.Join(in.checkout, spelling), err)
			}
		}
		return checkDiscoveryAliases()
	}
	persist := in.remember
	priorAliases := removal.Aliases
	witnessedAliases := sync.OnceValues(func() ([]string, error) {
		known := append(slices.Clone(priorAliases), in.name, alias)
		if requiredAlias != "" {
			known = append(known, requiredAlias)
		}
		return retirementDirectoryAliases(in.checkoutDir, canonical, directory, known)
	})
	tokenSynced := false
	remember := func(record retirementRemoval) error {
		if err := checkDiscoveryAliases(); err != nil {
			return err
		}
		aliases, err := witnessedAliases()
		if err != nil {
			return err
		}
		if !tokenSynced {
			if err := syncRetirementDirectoryToken(dir, token); err != nil {
				return fmt.Errorf("sync index directory token at %q: %w", path, err)
			}
			tokenSynced = true
		}
		record.Directory, record.DirectoryPath, record.DirectoryToken, record.Aliases = directory, path, token, aliases
		record.RequiredAlias = savedAlias
		if savedAlias != "" && requiredAlias == "" {
			record.RequiredAlias = canonical
		}
		return persist(record)
	}

	rememberTarget := func(cause error) error {
		if !recorded && !retrying && token != "" {
			if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
				return err
			}
			if err := remember(retirementRemoval{Directory: directory}); err != nil {
				return fmt.Errorf("record pending index after %v: %w", cause, err)
			}
		}
		return cause
	}
	var files []legacyFile
	if !removal.Released {
		files, err = legacyFiles(dir)
		if err != nil {
			return rememberTarget(fmt.Errorf("%w: enumerate legacy entries in %q: %v", errRetirementUnknown, path, err))
		}
		if len(files) == 0 && !recorded && !retrying {
			var stat unix.Stat_t
			if err := unix.Fstatat(dir, retirementMarker, &stat, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
	}
	observed := c.retirementNow()
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			busy := &retirementHolder{path: path, at: observed, err: fmt.Errorf("%w: canonical index directory %q", errLegacyBusy, path)}
			if token == "" && (retrying || in.status.Mode == "shared" && in.status.State == "ready") {
				if err := unix.Flock(dir, unix.LOCK_SH|unix.LOCK_NB); err != nil {
					if !errors.Is(err, unix.EWOULDBLOCK) {
						return fmt.Errorf("%w: cannot bind busy index directory %q: %v", errRetirementUnknown, path, err)
					}
					if err := checkDirectoryPath(); err != nil {
						return err
					}
					if recorded || retrying {
						return busy
					}
					if err := in.targets.checkDiscoveryAliases(in.checkoutDir, path, token, directory, true); err != nil {
						return err
					}
					return &retirementHolder{path: path, at: observed, err: &retirementDirectoryRetry{Path: path, Identity: directory, Alias: alias}}
				}
				if err := checkDirectoryPath(); err != nil {
					return err
				}
				if retrying {
					return busy
				}
				token, err = readRetirementDirectoryToken(dir)
				if errors.Is(err, os.ErrNotExist) {
					staged, stageErr := stageRetirementDirectoryToken(dir)
					if stageErr != nil {
						return fmt.Errorf("stage directory token at %q: %w", path, stageErr)
					}
					token, err = publishReaderHeldDirectoryToken(dir, staged)
				}
				if err != nil {
					return fmt.Errorf("bind reader-held index directory %q: %w", path, err)
				}
			}
			return rememberTarget(busy)
		}
		return rememberTarget(fmt.Errorf("%w: lock canonical index directory %q: %v", errRetirementUnknown, path, err))
	}
	if retrying || discovery {
		if err := checkDirectoryPath(); err != nil {
			return err
		}
	}
	oldLock := removal.Lock
	if legacy {
		observed, err := legacyFiles(dir)
		originals := removal.Files
		if err != nil || directory != removal.Directory || len(observed) == 0 || observed[0].Name != legacyDatabase ||
			len(originals) != 0 && !slices.EqualFunc(observed, originals, func(a, b legacyFile) bool {
				return sameLegacyFile(a, b) && a.Size == b.Size && a.Changed == b.Changed
			}) {
			return fmt.Errorf("%w: old retirement receipt for %q lacks an intact original set: %v", errRetirementUnknown, path, err)
		}
		if oldLock.Inode != 0 {
			liveLock, err := legacyFileAt(dir, legacyLock)
			if err != nil || liveLock.Identity != oldLock {
				return fmt.Errorf("%w: sidecar for old retirement receipt at %q differs from the witnessed inode: %v", errRetirementUnknown, path, err)
			}
		}
		if err := verifyRetirementLinks(dir, nil, false); err != nil {
			return err
		}
		if _, err := checkRetirementMarker(dir, ""); err != nil {
			return err
		}
		if _, err := legacyFileAt(dir, retirementMainStage); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: staged rollback main in %q cannot be ruled out: %v", errRetirementUnknown, path, err)
		}
		files, removal = observed, retirementRemoval{}
	}
	if stage != "" {
		if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
			return err
		}
	}
	if token == "" || stage != "" {
		current, err := ensureRetirementDirectoryToken(dir)
		if err != nil || token != "" && token != current {
			return fmt.Errorf("%w: publish index directory token at %q: %v", errRetirementUnknown, path, err)
		}
		token = current
	}
	if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
		return err
	}
	marked, err := checkRetirementMarker(dir, removal.Marker)
	if err != nil {
		return rememberTarget(err)
	}
	if recorded && !legacy {
		kind = removal.identityKind(marked)
	}
	checkLocation := func() error {
		if err := checkDirectoryPath(); err != nil {
			return err
		}
		witness, err := readRetirementDirectoryToken(dir)
		if kind.decide(observeRetirementToken(token, witness, err)) == retirementRefuse {
			return fmt.Errorf("%w: index directory token at %q changed: %v", errRetirementUnknown, path, err)
		}
		return nil
	}
	if err := checkLocation(); err != nil {
		return err
	}
	if retrying && in.scope != nil {
		witness := retirementRemoval{Directory: directory, DirectoryPath: path, DirectoryToken: token}
		if err := verifyIndependentRetirementTarget(in.checkout, in.checkoutDir, in.name, witness, in.scope); err != nil {
			return err
		}
	}
	refresh := func() error {
		if !recorded || legacy || (!witnessed && removal.Database == nil && !removal.Released) {
			return nil
		}
		oldPath := removal.DirectoryPath
		if oldPath == path && kind.decide(retirementIdentitySame) != retirementRemoveRecoveryLinks {
			return nil
		}
		if err := remember(removal); err != nil {
			return err
		}
		removal.Directory, removal.DirectoryPath, removal.DirectoryToken = directory, path, token
		if oldPath != path {
			c.log("retire-index: rebound pending index from %q to %q", oldPath, path)
		}
		return nil
	}
	if removal.Released {
		if !validReleasedRetirement(removal) {
			return fmt.Errorf("%w: released cancellation has no verified restored set for %q", errRetirementUnknown, path)
		}
		if !marked {
			removal.ReleasedFiles, err = bindRetirementFiles(ctx, dir, kind, removal.ReleasedFiles, true)
			if err != nil {
				return err
			}
			if err := refresh(); err != nil {
				return err
			}
			return c.finishReleasedRetirement(ctx, path, dir, removal, checkLocation)
		}
	}
	if in.cancel && !started && !marked && removal.Database == nil {
		return checkOpenIndexEntry(unix.AT_FDCWD, in.checkout, in.checkoutDir, unix.S_IFDIR)
	}
	hasDatabase := removal.Released || len(files) > 0 && files[0].Name == legacyDatabase
	lock, err := lockRetirementEntry(dir, legacyLock, hasDatabase && !witnessed && removal.Database == nil)
	if err != nil {
		if errors.Is(err, errLegacyBusy) {
			return rememberTarget(&retirementHolder{path: path, at: observed, err: err})
		}
		return err
	}
	defer unix.Close(lock)
	sidecar, err := openIndexIdentity(dir, legacyLock, lock, unix.S_IFREG)
	if err != nil {
		return err
	}
	if legacy && oldLock.Inode != 0 && oldLock != sidecar {
		return fmt.Errorf("%w: sidecar at %q changed during old receipt recovery", errRetirementUnknown, path)
	}
	if birth, err := retirementFileBirth(lock, legacyLock); err == nil {
		removal.LockBirth = &birth
	}
	removal.Lock = sidecar
	checkDirectory := func() error {
		if err := checkLocation(); err != nil {
			return err
		}
		return checkOpenIndexEntry(dir, legacyLock, lock, unix.S_IFREG)
	}
	if err := checkDirectory(); err != nil {
		return err
	}
	recordedUnlink := removal.Staging || witnessed || removal.Aliased || removal.Complete || removal.Canceled || removal.Restoring || removal.Marker != ""
	validFiles := validRetirementFiles(removal.Files)
	if removal.Staging {
		validFiles = removal.Marker == "" && !removal.Restoring && !removal.Complete && !removal.Canceled && !removal.Released &&
			removal.Database == nil && validStagedRetirementFiles(removal.Files)
	}
	if (recordedUnlink && !validFiles) ||
		(removal.Complete && (!removal.Aliased || removal.Canceled || removal.Restoring)) ||
		(removal.Restoring && (!removal.Aliased || removal.Canceled)) ||
		(!removal.Released && len(removal.ReleasedFiles) != 0) ||
		(removal.RetryAfterRollback && !removal.Restoring && !removal.Canceled) {
		return fmt.Errorf("%w: incomplete or conflicting unlink receipt for %q", errRetirementUnknown, path)
	}
	if recorded && savedAlias != "" && !witnessed && removal.Database == nil {
		return fmt.Errorf("%w: converted retirement retry at %q has no file witness", errRetirementUnknown, path)
	}
	if removal.Restoring && !marked {
		return fmt.Errorf("%w: rollback intent for %q has no durable retirement marker", errRetirementUnknown, path)
	}
	_, aliasErr := legacyFileAt(dir, retirementAlias)
	if aliasErr != nil && !errors.Is(aliasErr, os.ErrNotExist) {
		return rememberTarget(fmt.Errorf("%w: inspect database recovery link in %q: %v", errRetirementUnknown, path, aliasErr))
	}
	if removal.Complete && len(files) != 0 {
		return fmt.Errorf("%w: legacy entries were visible before locking completed retirement in %q", errRetirementUnknown, path)
	}
	if removal.Complete && errors.Is(aliasErr, os.ErrNotExist) {
		if err := refresh(); err != nil {
			return err
		}
		return c.confirmCompletedRetirement(ctx, path, dir, removal.Marker)
	}
	dbName := legacyDatabase
	if aliasErr == nil {
		if !witnessed {
			return fmt.Errorf("%w: unowned database recovery link in %q", errRetirementUnknown, path)
		}
		dbName = retirementAlias
	} else if !hasDatabase || removal.Aliased && !removal.Canceled {
		return rememberTarget(fmt.Errorf("%w: missing database recovery link in %q", errRetirementUnknown, path))
	}
	db, err := lockRetirementEntry(dir, dbName, false)
	if err != nil {
		if errors.Is(err, errLegacyBusy) {
			return rememberTarget(&retirementHolder{path: path, at: observed, err: err})
		}
		return err
	}
	defer unix.Close(db)
	check := func() error {
		if err := checkDirectory(); err != nil {
			return err
		}
		return checkOpenIndexEntry(dir, dbName, db, unix.S_IFREG)
	}
	dbIdentity, err := openIndexIdentity(dir, dbName, db, unix.S_IFREG)
	if err != nil {
		return err
	}
	if err := verifyRetirementFilesystem(dir, directory, dbIdentity); err != nil {
		return rememberTarget(fmt.Errorf("%q: %w", path, err))
	}
	if removal.Released {
		removal.ReleasedFiles, err = bindRetirementFiles(ctx, dir, kind, removal.ReleasedFiles, false)
		if err != nil {
			return err
		}
		restored, err := legacyFiles(dir)
		if err != nil {
			return fmt.Errorf("%w: enumerate released originals in %q: %v", errRetirementUnknown, path, err)
		}
		if err := verifyOriginals(dir, restored, removal.ReleasedFiles, true); err != nil {
			return err
		}
		if err := refresh(); err != nil {
			return err
		}
		return c.finishReleasedRetirement(ctx, path, dir, removal, check)
	}
	if started && !removal.Staging {
		removal.Files, err = bindRetirementFiles(ctx, dir, kind, removal.Files, false)
		if err != nil {
			return err
		}
		if removal.Files[0].Identity != dbIdentity {
			return fmt.Errorf("%w: database reached through %q differs from the unlink receipt", errRetirementUnknown, filepath.Join(path, dbName))
		}
	}
	if removal.Database != nil {
		if removal.Database.Name != legacyDatabase || !validRetirementFile(*removal.Database) {
			return fmt.Errorf("%w: incomplete reset receipt for %q", errRetirementUnknown, path)
		}
		bound, err := bindRetirementFiles(ctx, dir, kind, []legacyFile{*removal.Database}, false)
		if err != nil {
			return err
		}
		if bound[0].Identity != dbIdentity {
			return fmt.Errorf("%w: database reached through %q differs from the reset receipt", errRetirementUnknown, filepath.Join(path, dbName))
		}
		removal.Database = &bound[0]
	}
	if err := refresh(); err != nil {
		return err
	}
	finishRemoval := func() error {
		return c.finishRetirement(ctx, path, dir, removal, check, remember)
	}
	if kind.decide(retirementIdentitySame) == retirementRemoveRecoveryLinks {
		return finishRemoval()
	}
	mark := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if removal.Staging {
			current, err := legacyFiles(dir)
			if err != nil {
				return fmt.Errorf("%w: enumerate originals before marking %q: %v", errRetirementUnknown, path, err)
			}
			if !slices.EqualFunc(removal.Files, current, sameLegacyFile) {
				return fmt.Errorf("%w: original set changed before marking %q", errRetirementUnknown, path)
			}
			witnesses, err := witnessLegacyRetirementSet(ctx, dir, current)
			if err != nil {
				return err
			}
			if err := verifyRetirementLinks(dir, witnesses, false); err != nil {
				return err
			}
			if err := check(); err != nil {
				return err
			}
			removal.Files, removal.Staging = witnesses, false
		}
		if removal.Marker == "" {
			var token [16]byte
			if _, err := rand.Read(token[:]); err != nil {
				return err
			}
			removal.Marker = fmt.Sprintf("%x", token)
			if err := remember(removal); err != nil {
				return err
			}
		}
		return publishRetirementMarker(dir, removal.Marker)
	}
	conservative := removal.Marker != ""
	cancelRemoval := func() error {
		if !started {
			return nil
		}
		if removal.Aliased {
			if err := mark(); err != nil {
				return err
			}
			if !removal.Restoring {
				removal.Restoring = true
				removal.RetryAfterRollback = conservative
				if err := remember(removal); err != nil {
					return err
				}
			}
			if err := restoreRetirementFiles(ctx, dir, db, removal.Files, check); err != nil {
				return err
			}
		}
		restored, err := legacyFiles(dir)
		if err != nil {
			return fmt.Errorf("%w: enumerate restored legacy entries in %q: %v", errRetirementUnknown, path, err)
		}
		if err := verifyOriginals(dir, restored, removal.Files, true); err != nil {
			return err
		}
		if !removal.Aliased {
			if err := mark(); err != nil {
				return err
			}
		}
		removal.Restoring, removal.Canceled = false, true
		if err := remember(removal); err != nil {
			return err
		}
		return finishRemoval()
	}
	if kind.decide(retirementIdentitySame) == retirementRestore {
		return cancelRemoval()
	}
	if removal.Staging {
		if !hasDatabase {
			return fmt.Errorf("%w: original database is absent during link staging in %q", errRetirementUnknown, path)
		}
		observed, err := legacyFiles(dir)
		if err != nil || !slices.Equal(files, observed) {
			return fmt.Errorf("%w: cannot verify changed legacy inventory in %q: %v", errRetirementUnknown, path, err)
		}
		if dbIdentity != files[0].Identity {
			return fmt.Errorf("%w: a different database stands at %q", errRetirementUnknown, filepath.Join(path, legacyDatabase))
		}
		originalName := dbName
		dbName = legacyDatabase
		if err := check(); err != nil {
			return err
		}
		redundant, err := redundantRetirementLinks(dir, removal.Files, !removal.Aliased)
		if err != nil {
			return err
		}
		if removal.Aliased && slices.EqualFunc(redundant, observed, sameLegacyFile) {
			removal.Files = redundant
			dbName = originalName
		} else {
			if removal.Aliased {
				removal.Aliased = false
				if err := remember(removal); err != nil {
					return err
				}
			}
			if err := removeRetirementLinks(ctx, dir, redundant, check); err != nil {
				return err
			}
			fresh, err := legacyFiles(dir)
			if err != nil || !slices.EqualFunc(files, fresh, sameLegacyFile) {
				return fmt.Errorf("%w: cannot verify refreshed inventory in %q: %v", errRetirementUnknown, path, err)
			}
			files = fresh
			removal = retirementRemoval{Directory: directory, Lock: sidecar, LockBirth: removal.LockBirth}
			if savedAlias != "" {
				if removal.Files, err = witnessLegacyRetirementSet(ctx, dir, fresh); err != nil {
					return err
				}
			}
			if err := remember(removal); err != nil {
				return err
			}
			started = false
		}
	}
	if started {
		if err := verifyOriginals(dir, files, removal.Files, hasDatabase || !removal.Aliased); err != nil {
			return err
		}
	}
	if !recorded {
		removal = retirementRemoval{Directory: directory, DirectoryPath: path, DirectoryToken: token}
		if retrying || c.retirementMode == retirementEnqueue {
			current, err := legacyFiles(dir)
			if err != nil || !slices.Equal(files, current) {
				return fmt.Errorf("%w: legacy inventory changed while witnessing %q: %v", errRetirementUnknown, path, err)
			}
			removal.Files, err = witnessLegacyRetirementSet(ctx, dir, current)
			if err != nil {
				return err
			}
			if err := check(); err != nil {
				return err
			}
		}
		if err := remember(removal); err != nil {
			return err
		}
		recorded = true
		if retrying && in.name == ".codegraph-worktree-"+checkoutHash(in.checkout)[:24] {
			witnessedHistorical = true
		}
	}
	if in.cancel || conservative {
		return cancelRemoval()
	}

	target := ""
	if in.scope != nil {
		if err := verifyIndependentRetirementTarget(in.checkout, in.checkoutDir, in.name, removal, in.scope); err != nil {
			return err
		}
		target = path
	}
	if isHistoricalRetirementIndex(in.name) && !witnessedHistorical && !sameRetirementIndexPath(path, in.status.IndexPath) {
		target = path
	}
	if c.retirementMode.owner() && target == "" {
		target = in.status.IndexPath
	}
	ctx, releaseSlot, err := in.admit(func() error { return remember(removal) })
	if err != nil {
		return err
	}
	defer releaseSlot()
	if err := check(); err != nil {
		return rememberTarget(err)
	}
	verdict, err := c.verifyRetirementContent(ctx, in.checkout, in.checkoutDir, target, in.resume)
	if err != nil {
		return rememberTarget(err)
	}
	lockedFiles, err := legacyFiles(dir)
	if err != nil {
		return rememberTarget(fmt.Errorf("%w: enumerate locked legacy entries in %q: %v", errRetirementUnknown, path, err))
	}
	if len(files) > 0 && len(lockedFiles) == 0 {
		return rememberTarget(fmt.Errorf("%w: legacy files in %q disappeared during the locked enumeration", errRetirementUnknown, path))
	}
	if !slices.Equal(files, lockedFiles) {
		return rememberTarget(fmt.Errorf("%w: legacy files in %q changed during content verification", errRetirementUnknown, path))
	}
	if err := check(); err != nil {
		return err
	}
	if in.scope != nil {
		if err := verifyIndependentRetirementTarget(in.checkout, in.checkoutDir, in.name, removal, in.scope); err != nil {
			return err
		}
	}
	switch verdict.action {
	case retirementContractFault:
		c.log("retire-index %q: retirement coverage failure: contract fault: route %q %s (%s)",
			path, verdict.route, verdict.reason, verdict.detail)
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: the %s reader broke its contract, so the index stays", errRetirementIneligible, verdict.route)
	case retirementCancelLocal:
		if !sameRetirementIndexPath(path, verdict.indexPath) {
			return fmt.Errorf("%w: local status cannot cancel pending index %q (%s)", errRetirementUnknown, path, retirementPrivatePaths([]string{verdict.indexPath}))
		}
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: verified index at %q is local", errRetirementIneligible, path)
	case retirementKeepPending:
		return rememberTarget(&retirementCompletedUnknown{reason: verdict.reason, detail: verdict.detail})
	}
	expectedPath := in.status.IndexPath
	if target != "" {
		expectedPath = target
	}
	if !sameRetirementIndexPath(verdict.indexPath, expectedPath) {
		return rememberTarget(fmt.Errorf("%w: verified index path changed during retirement of %q (%s)", errRetirementUnknown,
			path, retirementPrivatePaths([]string{expectedPath, verdict.indexPath})))
	}
	if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
		return err
	}
	switch verdict.action {
	case retirementYield:
		checkpoint := *verdict.checkpoint
		checkpoint.DirectoryToken = token
		return &retirementVerificationYield{checkpoint: checkpoint}
	case retirementCancel:
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: shared index at %q has content check \"mismatch\"", errRetirementIneligible, path)
	case retirementRetire:
	default:
		return fmt.Errorf("%w: no retirement verdict for %q", errRetirementUnknown, path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !started {
		receipts := slices.Clone(lockedFiles)
		for i := range receipts {
			if receipts[i].Identity.Device != directory.Device {
				return rememberTarget(fmt.Errorf("%w: legacy entry %q is on a different device", errRetirementUnknown, receipts[i].Name))
			}
			receipts[i].Link = retirementLink(receipts[i].Name)
		}
		removal = retirementRemoval{Directory: directory, Lock: sidecar, LockBirth: removal.LockBirth, Files: receipts, Staging: true}
		if err := remember(removal); err != nil {
			return err
		}
	}
	if !removal.Aliased {
		if err := retainRetirementFiles(ctx, dir, removal.Files, check); err != nil {
			return err
		}
		removal.Aliased = true
		if err := remember(removal); err != nil {
			return err
		}
	}
	if err := verifyRetirementLinks(dir, removal.Files, false); err != nil {
		return err
	}
	dbName = retirementAlias
	lockedFiles, err = legacyFiles(dir)
	if err != nil {
		return fmt.Errorf("%w: enumerate retained legacy entries in %q: %v", errRetirementUnknown, path, err)
	}
	if err := verifyOriginals(dir, lockedFiles, removal.Files, hasDatabase); err != nil {
		return err
	}
	if err := mark(); err != nil {
		return err
	}
	if err := c.unlinkLegacyFiles(ctx, path, dir, db, lockedFiles, check); err != nil {
		return err
	}
	removal.Complete = true
	if err := remember(removal); err != nil {
		return err
	}
	return finishRemoval()
}

func verifyOriginals(dir int, present, receipts []legacyFile, requireAll bool) error {
	if requireAll && len(present) != len(receipts) {
		return fmt.Errorf("%w: original legacy inventory differs from the unlink receipt", errRetirementUnknown)
	}
	for _, file := range present {
		index := slices.IndexFunc(receipts, func(receipt legacyFile) bool { return receipt.Name == file.Name })
		if index < 0 {
			return fmt.Errorf("%w: %q is absent from the unlink receipt", errRetirementUnknown, file.Name)
		}
		if err := verifyRetirementFile(dir, file.Name, receipts[index]); err != nil {
			return err
		}
	}
	return nil
}

func retirementLink(name string) string {
	return retirementAlias + strings.TrimPrefix(name, legacyDatabase)
}

func verifyRetirementLinks(dir int, receipts []legacyFile, allowMissing bool) error {
	for _, name := range legacyIndexNames {
		alias := retirementLink(name)
		index := slices.IndexFunc(receipts, func(file legacyFile) bool { return file.Name == name })
		if index < 0 {
			if _, err := legacyFileAt(dir, alias); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: cannot establish absence of unrecorded recovery link %q: %v", errRetirementUnknown, alias, err)
			}
			continue
		}
		if err := verifyRetirementFile(dir, alias, receipts[index]); err != nil && !(allowMissing && errors.Is(err, os.ErrNotExist)) {
			return err
		}
	}
	return nil
}

func retainRetirementFiles(ctx context.Context, dir int, files []legacyFile, check func() error) error {
	if err := verifyRetirementLinks(dir, files, true); err != nil {
		return err
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		if err := linkRetirementFile(dir, file.Name, file.Link, file); err != nil {
			return err
		}
	}
	return unix.Fsync(dir)
}

func linkRetirementFile(dir int, source, target string, file legacyFile) error {
	if err := verifyRetirementFile(dir, target, file); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fd, err := unix.Openat(dir, source, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%w: open source for recovery link %q: %v", errRetirementUnknown, source, err)
	}
	defer unix.Close(fd)
	if err := checkOpenRetirementFile(dir, source, fd, file); err != nil {
		return err
	}
	if err := unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), dir, target, unix.AT_SYMLINK_FOLLOW); err != nil {
		return fmt.Errorf("link held legacy entry to %q: %w", target, err)
	}
	return checkOpenIndexEntry(dir, target, fd, unix.S_IFREG)
}

func checkRetirementMarker(dir int, owner string) (bool, error) {
	fd, err := unix.Openat(dir, retirementMarker, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: open retirement marker %q: %v", errRetirementUnknown, retirementMarker, err)
	}
	file := os.NewFile(uintptr(fd), retirementMarker)
	defer file.Close()
	if err := checkOpenIndexEntry(dir, retirementMarker, fd, unix.S_IFREG); err != nil {
		return false, err
	}
	body, err := io.ReadAll(io.LimitReader(file, int64(len(owner)+2)))
	if err != nil {
		return false, fmt.Errorf("%w: read retirement marker %q: %v", errRetirementUnknown, retirementMarker, err)
	}
	if owner == "" || string(body) != owner+"\n" {
		return false, fmt.Errorf("%w: retirement marker %q does not belong to this pending receipt", errRetirementUnknown, retirementMarker)
	}
	return true, nil
}

func publishRetirementEntry(dir int, source, target string) error {
	if err := unix.Linkat(dir, source, dir, target, 0); err != nil {
		return err
	}
	if err := unix.Unlinkat(dir, source, 0); err != nil {
		return err
	}
	return unix.Fsync(dir)
}

func publishRetirementMarker(dir int, owner string) error {
	present, err := checkRetirementMarker(dir, owner)
	if err != nil {
		return err
	}
	if !present {
		file, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", dir), retirementMarkerStagePrefix)
		if err != nil {
			return fmt.Errorf("stage retirement marker: %w", err)
		}
		defer os.Remove(file.Name())
		if _, err = file.WriteString(owner + "\n"); err == nil {
			err = file.Sync()
		}
		if err := errors.Join(err, file.Close()); err != nil {
			return fmt.Errorf("write retirement marker: %w", err)
		}
		if err := publishRetirementEntry(dir, filepath.Base(file.Name()), retirementMarker); err != nil {
			return fmt.Errorf("%w: publish retirement marker %q without replacement: %v", errRetirementUnknown, retirementMarker, err)
		}
		return nil
	}
	return unix.Fsync(dir)
}

func clearRetirementMarker(dir int, owner string) error {
	present, err := checkRetirementMarker(dir, owner)
	if err != nil {
		return err
	}
	if _, err := legacyFileAt(dir, retirementMainStage); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: staged rollback main %q cannot be ruled out: %v", errRetirementUnknown, retirementMainStage, err)
	}
	if present {
		if err := clearPublishedMarkerStages(dir); err != nil {
			return err
		}
		if err := unix.Unlinkat(dir, retirementMarker, 0); err != nil {
			return fmt.Errorf("clear verified retirement marker %q: %w", retirementMarker, err)
		}
	}
	return unix.Fsync(dir)
}

func clearPublishedMarkerStages(dir int) error {
	var marker unix.Stat_t
	if err := unix.Fstatat(dir, retirementMarker, &marker, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("%w: inspect owned retirement marker during stage cleanup: %v", errRetirementUnknown, err)
	}
	if marker.Nlink == 1 {
		return nil
	}
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", dir))
	if err != nil {
		return fmt.Errorf("%w: enumerate retirement marker stages: %v", errRetirementUnknown, err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), retirementMarkerStagePrefix) {
			continue
		}
		var stage unix.Stat_t
		if err := unix.Fstatat(dir, entry.Name(), &stage, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("%w: inspect possible retirement marker stage (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{entry.Name()}), err)
		}
		if stage.Dev == marker.Dev && stage.Ino == marker.Ino {
			if err := unix.Unlinkat(dir, entry.Name(), 0); err != nil {
				return fmt.Errorf("remove verified retirement marker stage %q: %w", entry.Name(), err)
			}
		}
	}
	return unix.Fsync(dir)
}

func restoreRetirementMain(dir, db int, file legacyFile) error {
	main, err := legacyFileAt(dir, legacyDatabase)
	switch {
	case err == nil && file.Identity == main.Identity:
		if err := checkOpenIndexEntry(dir, legacyDatabase, db, unix.S_IFREG); err != nil {
			return err
		}
		if err := verifyRetirementFile(dir, retirementMainStage, file); err == nil {
			return unix.Unlinkat(dir, retirementMainStage, 0)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w: inspect original main during rollback: %v", errRetirementUnknown, err)
	}
	if err := linkRetirementFile(dir, retirementAlias, retirementMainStage, file); err != nil {
		return err
	}
	if err := publishRetirementEntry(dir, retirementMainStage, legacyDatabase); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return errors.Join(
				fmt.Errorf("%w: original main name %q is occupied during rollback, preserving the complete recovery set", errRetirementUnknown, legacyDatabase),
				unix.Unlinkat(dir, retirementMainStage, 0), unix.Fsync(dir))
		}
		return fmt.Errorf("publish rollback main without replacing an existing file: %w", err)
	}
	return checkOpenIndexEntry(dir, legacyDatabase, db, unix.S_IFREG)
}

func restoreRetirementFiles(ctx context.Context, dir, db int, files []legacyFile, check func() error) error {
	if err := verifyRetirementLinks(dir, files, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	for _, file := range files {
		if err := verifyRetirementFile(dir, file.Name, file); err != nil && !errors.Is(err, os.ErrNotExist) {
			if file.Name == legacyDatabase {
				return fmt.Errorf("%w: original main name %q is occupied during rollback, preserving the complete recovery set", errRetirementUnknown, file.Name)
			}
			return fmt.Errorf("%w: original name %q cannot be restored without replacement: %v", errRetirementUnknown, file.Name, err)
		}
	}
	if err := restoreRetirementMain(dir, db, files[0]); err != nil {
		return err
	}
	for _, file := range files[1:] {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		if err := checkOpenIndexEntry(dir, legacyDatabase, db, unix.S_IFREG); err != nil {
			return err
		}
		if err := linkRetirementFile(dir, file.Link, file.Name, file); err != nil {
			return err
		}
	}
	return unix.Fsync(dir)
}

func (c Consumer) completedLegacyInventory(dir int, path string) error {
	files, err := legacyFiles(dir)
	if err != nil {
		return fmt.Errorf("%w: enumerate completed retirement in %q: %v", errRetirementUnknown, path, err)
	}
	if len(files) != 0 {
		return fmt.Errorf("%w: legacy entries remain after recorded completion in %q", errRetirementUnknown, path)
	}
	switch _, err := legacyFileAt(dir, retirementDirectoryToken); {
	case err == nil:
		c.log("retire-index %q: cleanup inventory retained 1 known CodeGraph directory token", path)
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w: enumerate retained directory token in %q: %v", errRetirementUnknown, path, err)
	}
	return nil
}

func (c Consumer) confirmCompletedRetirement(ctx context.Context, path string, dir int, marker string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.completedLegacyInventory(dir, path); err != nil {
		return err
	}
	if err := verifyRetirementLinks(dir, nil, false); err != nil {
		return err
	}
	if err := clearRetirementMarker(dir, marker); err != nil {
		return err
	}
	c.log("retire-index %q: clearing completed receipt after verifying an empty legacy inventory and absent recovery links", path)
	return nil
}

func (c Consumer) finishRetirement(ctx context.Context, path string, dir int, removal retirementRemoval, check func() error, remember func(retirementRemoval) error) error {
	if removal.Complete {
		if err := c.completedLegacyInventory(dir, path); err != nil {
			return err
		}
		if err := removeRetirementLinks(ctx, dir, removal.Files, check); err != nil {
			return err
		}
		return clearRetirementMarker(dir, removal.Marker)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	files, err := legacyFiles(dir)
	if err != nil {
		return fmt.Errorf("%w: enumerate restored legacy entries in %q: %v", errRetirementUnknown, path, err)
	}
	if err := verifyOriginals(dir, files, removal.Files, true); err != nil {
		return err
	}
	removal.Released = true
	removal.ReleasedFiles = slices.Clone(removal.Files)
	if err := remember(removal); err != nil {
		return err
	}
	return c.finishReleasedRetirement(ctx, path, dir, removal, check)
}

func validReleasedRetirement(removal retirementRemoval) bool {
	if !removal.Canceled || removal.Complete || removal.Restoring || removal.Staging || removal.Database != nil || removal.Marker == "" ||
		!completeRetirementDirectoryIdentity(removal) ||
		!validRetirementFiles(removal.Files) || !validRetirementFiles(removal.ReleasedFiles) {
		return false
	}
	return slices.EqualFunc(removal.Files, removal.ReleasedFiles, func(a, b legacyFile) bool {
		return a.Name == b.Name && a.Link == b.Link && a.Size == b.Size && a.Digest == b.Digest
	})
}

func (c Consumer) finishReleasedRetirement(ctx context.Context, path string, dir int, removal retirementRemoval, check func() error) error {
	if err := removeRetirementLinks(ctx, dir, removal.ReleasedFiles, check); err != nil {
		return err
	}
	if err := clearRetirementMarker(dir, removal.Marker); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.log("retire-index %q: clearing canceled receipt using the durable restored inventory", path)
	if removal.RetryAfterRollback {
		return errRetirementRolledBack
	}
	return nil
}

func removeRetirementLinks(ctx context.Context, dir int, files []legacyFile, check func() error) error {
	if err := verifyRetirementLinks(dir, files, true); err != nil {
		return err
	}
	for _, file := range slices.Backward(files) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		alias := file.Link
		if err := verifyRetirementFile(dir, alias, file); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := unix.Unlinkat(dir, alias, 0); err != nil {
			return fmt.Errorf("remove recovery link %q: %w", alias, err)
		}
	}
	return unix.Fsync(dir)
}

func sameLegacyFile(a, b legacyFile) bool {
	return a.Name == b.Name && a.Identity == b.Identity
}

func (c Consumer) unlinkLegacyFiles(ctx context.Context, path string, dir, db int, files []legacyFile, check func() error) (err error) {
	var bytes int64
	unlinked := 0
	defer func() {
		if unlinked > 0 {
			c.log("retire-index %s: %d bytes unlinked (logical file sizes, disk space returned is measured separately)", path, bytes)
		}
		if unlinked > 0 || err == nil {
			err = errors.Join(err, unix.Fsync(dir))
		}
	}()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		if file.Name == legacyDatabase {
			if err := checkOpenIndexEntry(dir, file.Name, db, unix.S_IFREG); err != nil {
				return err
			}
		} else if _, err := legacyFileAt(dir, legacyDatabase); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: cannot verify the database in %q is absent before removing %q", errRetirementUnknown, path, file.Name)
		}
		if current, err := legacyFileAt(dir, file.Name); err != nil || current != file {
			return fmt.Errorf("%w: legacy entry %q changed before unlink", errRetirementUnknown, filepath.Join(path, file.Name))
		}
		if err := unix.Unlinkat(dir, file.Name, 0); err != nil {
			return fmt.Errorf("remove %q: %w", file.Name, err)
		}
		unlinked++
		bytes += file.Size
	}
	remaining, err := legacyFiles(dir)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return fmt.Errorf("%w: legacy files appeared in %q during unlink", errRetirementUnknown, path)
	}
	return nil
}
