package codegraphbases

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

type retirementReceiptKind uint8

const (
	retirementNewTarget retirementReceiptKind = iota
	retirementDiscoveryWitness
	retirementConvertedRetry
	retirementTokenlessRetry
	retirementRequiredAlias
	retirementPartialUnlink
	retirementRollbackIntent
	retirementCancelledRemoval
	retirementCompletedRemoval
)

type retirementIdentityObservation uint8

const (
	retirementIdentitySame retirementIdentityObservation = iota
	retirementIdentityChanged
	retirementIdentityUnknown
	retirementIdentityDuplicate
	retirementAliasChanged
	retirementFileChanged
	retirementIdentityObservationCount
)

type retirementIdentityAction uint8

const (
	retirementRefuse retirementIdentityAction = iota
	retirementWitness
	retirementVerifyAndUnlink
	retirementRestore
	retirementRemoveRecoveryLinks
	retirementDropRetry
)

type retirementIdentityRule [retirementIdentityObservationCount]retirementIdentityAction

var retirementIdentityRules = [...]retirementIdentityRule{
	retirementNewTarget:        {retirementIdentitySame: retirementWitness},
	retirementDiscoveryWitness: {retirementIdentitySame: retirementVerifyAndUnlink},
	retirementConvertedRetry:   {retirementIdentitySame: retirementVerifyAndUnlink},
	retirementTokenlessRetry:   {retirementIdentitySame: retirementWitness, retirementIdentityChanged: retirementDropRetry, retirementAliasChanged: retirementDropRetry},
	retirementRequiredAlias:    {retirementIdentitySame: retirementVerifyAndUnlink},
	retirementPartialUnlink:    {retirementIdentitySame: retirementRestore, retirementAliasChanged: retirementRestore},
	retirementRollbackIntent:   {retirementIdentitySame: retirementRestore, retirementAliasChanged: retirementRestore},
	retirementCancelledRemoval: {retirementIdentitySame: retirementRemoveRecoveryLinks, retirementAliasChanged: retirementRemoveRecoveryLinks},
	retirementCompletedRemoval: {retirementIdentitySame: retirementRemoveRecoveryLinks, retirementAliasChanged: retirementRemoveRecoveryLinks},
}

func (kind retirementReceiptKind) decide(observation retirementIdentityObservation) retirementIdentityAction {
	return retirementIdentityRules[kind][observation]
}

func (r retirementRemoval) identityKind(marked bool) retirementReceiptKind {
	switch {
	case r.Complete:
		return retirementCompletedRemoval
	case r.Canceled:
		return retirementCancelledRemoval
	case r.Restoring:
		return retirementRollbackIntent
	case marked:
		return retirementPartialUnlink
	case r.requiredAlias() != "":
		return retirementRequiredAlias
	case r.RequiredAlias != "":
		return retirementConvertedRetry
	default:
		return retirementDiscoveryWitness
	}
}

func (r retirementRemoval) requiredAlias() string {
	if r.RequiredAlias == filepath.Base(r.DirectoryPath) {
		return ""
	}
	return r.RequiredAlias
}

func observeRetirementToken(expected, live string, err error) retirementIdentityObservation {
	switch {
	case err != nil:
		return retirementIdentityUnknown
	case live != expected:
		return retirementIdentityChanged
	default:
		return retirementIdentitySame
	}
}

func observeRetirementAlias(matches bool, err error) retirementIdentityObservation {
	switch {
	case err != nil:
		return retirementIdentityUnknown
	case !matches:
		return retirementAliasChanged
	default:
		return retirementIdentitySame
	}
}

type retirementTargetClaims struct {
	removals map[string]retirementRemoval
	tokens   map[string]string
	retries  map[retirementIdentity]retirementDirectoryRetry
}

func (c retirementTargetClaims) addRemoval(name string, removal retirementRemoval) error {
	token := removal.DirectoryToken
	if token == "" {
		return nil
	}
	if prior, ok := c.tokens[token]; ok && prior != name &&
		removal.identityKind(false).decide(retirementIdentityDuplicate) == retirementRefuse {
		return fmt.Errorf("%w: pending retirement targets share a directory token (%s)", errRetirementUnknown, retirementPrivatePaths([]string{prior, name}))
	}
	c.tokens[token] = name
	return nil
}

func (c retirementTargetClaims) observesRetry(checkout string, checkoutDir int, live retirementIdentity) (bool, error) {
	if _, claimed := c.retries[live]; claimed {
		return true, nil
	}
	for _, retry := range c.retries {
		if filepath.Dir(retry.Path) != checkout {
			continue
		}
		matches, err := retirementDirectoryEntryMatches(checkoutDir, filepath.Base(retry.Path), live, unix.AT_SYMLINK_NOFOLLOW)
		if err != nil {
			return false, fmt.Errorf("%w: inspect retirement retry entry %q: %v", errRetirementUnknown, retry.Path, err)
		}
		if matches {
			return true, nil
		}
	}
	return false, nil
}

func (c retirementTargetClaims) checkDiscoveryAliases(checkoutDir int, path, token string, live retirementIdentity, tokenless bool) error {
	for _, removal := range c.removals {
		if token != "" && token == removal.DirectoryToken {
			continue
		}
		aliases := []string{removal.requiredAlias()}
		if tokenless {
			aliases = append(aliases, removal.Aliases...)
		}
		for _, alias := range aliases {
			if !validRetirementEntryName(alias) {
				continue
			}
			matches, err := retirementDirectoryEntryMatches(checkoutDir, alias, live, 0)
			if matches || err != nil {
				return fmt.Errorf("%w: cannot separate %q from pending retirement alias (%s): %v",
					errRetirementUnknown, path, retirementPrivatePaths([]string{alias}), err)
			}
		}
	}
	return nil
}

func excludeRetirementTokens(ctx context.Context, checkout string) error {
	common, err := retirementGitDirectory(ctx, checkout)
	if err != nil {
		return err
	}
	if err := appendRetirementTokenExcludes(common); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return fmt.Errorf("%w: ignore checkout token %q: %w", errRetirementUnknown, filepath.Join(checkout, retirementDirectoryToken), err)
	}
	return nil
}

func appendRetirementTokenExcludes(common string) error {
	git, err := os.OpenRoot(common)
	if err != nil {
		return err
	}
	defer git.Close()
	if err := git.Mkdir("info", 0777); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := git.OpenRoot("info")
	if err != nil {
		return err
	}
	defer info.Close()
	exclude, err := info.OpenFile("exclude", os.O_RDWR|os.O_APPEND|os.O_CREATE|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0666)
	if err != nil {
		return err
	}
	defer exclude.Close()
	stat, err := exclude.Stat()
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() {
		return errors.New("Git info/exclude is not a regular file")
	}
	if err := unix.Flock(int(exclude.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	body, err := io.ReadAll(exclude)
	if err != nil {
		return err
	}
	rules := retirementDirectoryToken + "\n" + retirementDirectoryToken + ".*.tmp\n"
	if strings.HasSuffix("\n"+string(body), "\n"+rules) {
		return nil
	}
	if len(body) != 0 && body[len(body)-1] != '\n' {
		rules = "\n" + rules
	}
	if _, err := exclude.WriteString(rules); err != nil {
		return err
	}
	if err := exclude.Sync(); err != nil {
		return err
	}
	dir, err := info.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return err
	}
	return syncDirectory(common)
}

func witnessLegacyRetirementSet(ctx context.Context, dir int, files []legacyFile) ([]legacyFile, error) {
	witnesses := make([]legacyFile, 0, len(files))
	for _, file := range files {
		if file.Identity.Device != files[0].Identity.Device {
			return nil, fmt.Errorf("%w: legacy entry %q is on a different device", errRetirementUnknown, file.Name)
		}
		witness, err := witnessRetirementFile(ctx, dir, file)
		if err != nil {
			return nil, err
		}
		witness.Link = retirementLink(file.Name)
		witnesses = append(witnesses, witness)
	}
	return witnesses, nil
}

func validRetirementDirectoryToken(token string) bool {
	return len(token) == 32 && strings.IndexFunc(token, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}

func readRetirementDirectoryToken(dir int) (string, error) {
	token, _, err := inspectRetirementDirectoryToken(dir)
	return token, err
}

func inspectRetirementDirectoryToken(dir int) (string, string, error) {
	return inspectRetirementDirectoryTokenFile(dir, false)
}

func inspectRetirementDirectoryTokenFile(dir int, syncFile bool) (string, string, error) {
	fd, err := unix.Openat(dir, retirementDirectoryToken, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", "", err
	}
	file := os.NewFile(uintptr(fd), retirementDirectoryToken)
	defer file.Close()
	reachRetirementEntryOpened(fd)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return "", "", err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(os.Geteuid()) ||
		stat.Size != 32 || (stat.Nlink != 1 && stat.Nlink != 2) || stat.Mode&0400 == 0 || stat.Mode&0022 != 0 {
		return "", "", errors.New("invalid CodeGraph directory token file")
	}
	body, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil {
		return "", "", err
	}
	if !validRetirementDirectoryToken(string(body)) {
		return "", "", errors.New("invalid CodeGraph directory token contents")
	}
	if syncFile {
		if err := file.Sync(); err != nil {
			return "", "", err
		}
	}
	if err := checkOpenIndexEntry(dir, retirementDirectoryToken, fd, unix.S_IFREG); err != nil {
		return "", "", err
	}
	token := string(body)
	if stat.Nlink == 1 {
		return token, "", nil
	}
	stage := retirementDirectoryTokenStage(token)
	var staged unix.Stat_t
	if err := unix.Fstatat(dir, stage, &staged, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if err := unix.Fstat(fd, &staged); err == nil && staged.Nlink == 1 {
				return token, "", checkOpenIndexEntry(dir, retirementDirectoryToken, fd, unix.S_IFREG)
			}
		}
		return "", "", fmt.Errorf("%w: inspect CodeGraph directory token stage %q: %v", errRetirementUnknown, stage, err)
	}
	if staged.Dev == stat.Dev && staged.Ino == stat.Ino && staged.Nlink == 1 {
		return token, "", checkOpenIndexEntry(dir, retirementDirectoryToken, fd, unix.S_IFREG)
	}
	if staged.Dev != stat.Dev || staged.Ino != stat.Ino || staged.Nlink != stat.Nlink {
		return "", "", fmt.Errorf("CodeGraph directory token stage %q names a different file", stage)
	}
	return token, stage, nil
}

func retirementDirectoryTokenStage(token string) string {
	return retirementDirectoryToken + "." + token + ".tmp"
}

// The caller holds the directory flock. Existing tokens belong to the fork.
func ensureRetirementDirectoryToken(dir int) (string, error) {
	token, stage, err := inspectRetirementDirectoryToken(dir)
	if err == nil && stage != "" {
		if err := unix.Unlinkat(dir, stage, 0); err != nil {
			return "", err
		}
		if err := unix.Fsync(dir); err != nil {
			return "", err
		}
		current, remaining, err := inspectRetirementDirectoryToken(dir)
		if err != nil || current != token || remaining != "" {
			return "", fmt.Errorf("CodeGraph directory token changed after removing stage %q: %v", stage, err)
		}
		return current, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return token, err
	}
	stage, err = stageRetirementDirectoryToken(dir)
	if err != nil {
		return "", err
	}
	defer unix.Unlinkat(dir, stage, 0)
	if err := publishRetirementEntry(dir, stage, retirementDirectoryToken); err != nil {
		return "", err
	}
	return readRetirementDirectoryToken(dir)
}

func stageRetirementDirectoryToken(dir int) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := fmt.Sprintf("%x", random)
	stage := retirementDirectoryTokenStage(token)
	fd, err := unix.Openat(dir, stage, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(fd), stage)
	_, err = file.WriteString(token)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		unix.Unlinkat(dir, stage, 0)
		return "", err
	}
	return stage, nil
}

func publishReaderHeldDirectoryToken(dir int, stage string) (string, error) {
	defer unix.Unlinkat(dir, stage, 0)
	if err := unix.Linkat(dir, stage, dir, retirementDirectoryToken, 0); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := unix.Unlinkat(dir, stage, 0); err != nil {
		return "", err
	}
	return readRetirementDirectoryToken(dir)
}

func syncRetirementDirectoryToken(dir int, expected string) error {
	token, _, err := inspectRetirementDirectoryTokenFile(dir, true)
	if err != nil {
		return err
	}
	if retirementDiscoveryWitness.decide(observeRetirementToken(expected, token, nil)) == retirementRefuse {
		return errors.New("CodeGraph directory token changed before syncing the directory")
	}
	return syncDirectory(fmt.Sprintf("/proc/self/fd/%d", dir))
}

type observedRetirementDirectory struct {
	path     string
	token    string
	identity retirementIdentity
	gitDir   string
}

func observeRetirementDirectory(path string) (observedRetirementDirectory, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return observedRetirementDirectory{}, err
	}
	dir, err := unix.Open(canonical, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return observedRetirementDirectory{}, err
	}
	defer unix.Close(dir)
	reachRetirementEntryOpened(dir)
	identity, err := openIndexIdentity(unix.AT_FDCWD, canonical, dir, unix.S_IFDIR)
	if err != nil {
		return observedRetirementDirectory{}, err
	}
	token, err := readRetirementDirectoryToken(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return observedRetirementDirectory{}, err
	}
	return observedRetirementDirectory{path: canonical, token: token, identity: identity}, nil
}

func retirementDirectoryCandidates(parent string) ([]string, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			paths = append(paths, filepath.Join(parent, entry.Name()))
		}
	}
	return paths, nil
}

func retirementDirectorySymlinkLoop(path string, err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return false
	}
	// EvalSymlinks can report a loop without wrapping the kernel error.
	var stat unix.Stat_t
	return errors.Is(unix.Stat(path, &stat), unix.ELOOP)
}

func retirementCandidateHoldsNoToken(path string) bool {
	var stat unix.Stat_t
	err := unix.Lstat(filepath.Join(path, retirementDirectoryToken), &stat)
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || err == nil && stat.Nlink == 0
}

// A match is unique only among the live directories in this view. Aliases
// resolving to the same live device and inode are one directory.
func matchRetirementDirectory(token string, paths []string) (observedRetirementDirectory, error) {
	if !validRetirementDirectoryToken(token) {
		return observedRetirementDirectory{}, fmt.Errorf("%w: missing or invalid directory token", errRetirementUnknown)
	}
	seen := make(map[string]bool, len(paths))
	var match observedRetirementDirectory
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		observed, err := observeRetirementDirectory(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
			continue
		}
		if err != nil {
			if retirementDirectorySymlinkLoop(path, err) || retirementCandidateHoldsNoToken(path) {
				continue
			}
			return observedRetirementDirectory{}, fmt.Errorf("%w: inspect possible directory alias (%s): %w",
				errRetirementUnknown, retirementPrivatePaths([]string{path}), privateRetirementError(err))
		}
		if retirementDiscoveryWitness.decide(observeRetirementToken(token, observed.token, nil)) == retirementRefuse {
			continue
		}
		if match.path != "" && match.identity != observed.identity &&
			retirementDiscoveryWitness.decide(retirementIdentityDuplicate) == retirementRefuse {
			return observedRetirementDirectory{}, fmt.Errorf("%w: duplicate directory token at two directories (%s)",
				errRetirementUnknown, retirementPrivatePaths([]string{match.path, observed.path}))
		}
		if match.path == "" {
			match = observed
		}
	}
	if match.path == "" {
		return observedRetirementDirectory{}, os.ErrNotExist
	}
	return match, nil
}

func (r pendingIndexDeletion) validName(name string) bool {
	origin := r.ReceiptOrigin
	if origin == "" {
		origin = r.Checkout
	}
	return filepath.IsAbs(origin) && filepath.Clean(origin) == origin &&
		filepath.IsAbs(r.Checkout) && filepath.Clean(r.Checkout) == r.Checkout &&
		name == checkoutHash(origin)+".json"
}

func (r pendingIndexDeletion) legacyCheckout() bool {
	if r.CheckoutIdentity == nil || r.CheckoutToken != "" || r.ReceiptOrigin != "" || r.GitDirectory != "" ||
		r.ConservativeRollbacks != 0 || !r.QueuedAt.IsZero() || !r.EligibleAt.IsZero() ||
		!r.Deadline.IsZero() || r.VerificationCheckpoint != nil || len(r.UnwitnessedTargets) != 0 {
		return false
	}
	for _, removal := range r.Removals {
		if !removal.legacyFormat() {
			return false
		}
	}
	return true
}

func (r retirementRemoval) legacyFormat() bool {
	if r.Directory.Inode == 0 || r.DirectoryToken != "" || r.DirectoryPath != "" || r.DirectoryBirth != nil ||
		len(r.Aliases) != 0 || r.Database != nil || r.LockBirth != nil || r.Staging || r.Marker != "" ||
		r.Restoring || r.Canceled || r.Aliased || r.Complete || r.RetryAfterRollback || r.Released || len(r.ReleasedFiles) != 0 {
		return false
	}
	for _, file := range r.Files {
		if file.Link != "" || file.Digest != "" || file.Birth != nil {
			return false
		}
	}
	return true
}

func pendingRetirementAt(queue, checkout string) (string, error) {
	pending := filepath.Join(queue, checkoutHash(checkout)+".json")
	if _, err := os.Lstat(pending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	target, err := observeRetirementDirectory(checkout)
	if err != nil || target.token == "" {
		return pending, err
	}
	entries, err := os.ReadDir(queue)
	if errors.Is(err, os.ErrNotExist) {
		return pending, nil
	}
	if err != nil {
		return "", err
	}
	var match string
	for _, entry := range entries {
		hash, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !ValidEngineHash(hash) || !entry.Type().IsRegular() {
			continue
		}
		name := filepath.Join(queue, entry.Name())
		record, err := readRetirementReceiptRoute(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("%w: inspect pending receipt %q: %v", errRetirementUnknown, name, privateRetirementError(err))
		}
		if retirementDiscoveryWitness.decide(observeRetirementToken(target.token, record.CheckoutToken, nil)) == retirementRefuse {
			continue
		}
		if !record.validName(entry.Name()) {
			return "", fmt.Errorf("%w: invalid pending receipt %q for %q", errRetirementUnknown, name, checkout)
		}
		if match != "" {
			return "", fmt.Errorf("%w: multiple pending receipts %q and %q for %q", errRetirementUnknown, match, name, checkout)
		}
		match = name
	}
	if match != "" {
		return match, nil
	}
	return pending, nil
}

func readRetirementReceiptRoute(path string) (pendingIndexDeletion, error) {
	fields, err := readJSONFile[map[string]json.RawMessage](path)
	if err != nil {
		return pendingIndexDeletion{}, err
	}
	var route pendingIndexDeletion
	for name, dest := range map[string]*string{
		"checkout": &route.Checkout, "checkoutToken": &route.CheckoutToken, "receiptOrigin": &route.ReceiptOrigin,
	} {
		if value, ok := fields[name]; ok {
			if err := json.Unmarshal(value, dest); err != nil {
				return pendingIndexDeletion{}, fmt.Errorf("decode receipt routing field %q: %w", name, err)
			}
		}
	}
	if route.Checkout == "" || route.CheckoutToken != "" && !validRetirementDirectoryToken(route.CheckoutToken) {
		return pendingIndexDeletion{}, errors.New("missing checkout or invalid receipt routing token")
	}
	return route, nil
}

func (r pendingIndexDeletion) resolveCheckout(ctx context.Context, proposed string) (observedRetirementDirectory, error) {
	paths := []string{r.Checkout, proposed}
	for _, parent := range slices.Compact([]string{filepath.Dir(r.Checkout), filepath.Dir(proposed)}) {
		children, err := retirementDirectoryCandidates(parent)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return observedRetirementDirectory{}, fmt.Errorf("%w: enumerate checkout aliases in %q: %v", errRetirementUnknown, parent, err)
		}
		paths = append(paths, children...)
	}
	match, err := matchRetirementDirectory(r.CheckoutToken, paths)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return observedRetirementDirectory{}, err
	}
	initial := match
	common := r.GitDirectory
	if match.path != "" {
		common, err = retirementGitDirectory(ctx, match.path)
		if err != nil {
			return observedRetirementDirectory{}, err
		}
	}
	if common == "" {
		return observedRetirementDirectory{}, fmt.Errorf("%w: no visible checkout matches pending directory %q", errRetirementUnknown, r.Checkout)
	}
	for _, registry := range slices.Compact([]string{common, r.GitDirectory}) {
		if registry == "" {
			continue
		}
		// Moving a standalone checkout can remove its old embedded registry.
		if registry != common && registry == filepath.Join(r.Checkout, ".git") {
			if _, err := os.Lstat(r.Checkout); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		worktrees, err := retirementGitWorktrees(ctx, registry)
		if err != nil {
			return observedRetirementDirectory{}, err
		}
		paths = append(paths, worktrees...)
	}
	match, err = matchRetirementDirectory(r.CheckoutToken, paths)
	if errors.Is(err, os.ErrNotExist) {
		return observedRetirementDirectory{}, fmt.Errorf("%w: no visible checkout matches pending directory %q", errRetirementUnknown, r.Checkout)
	}
	if err != nil {
		return observedRetirementDirectory{}, err
	}
	if match.path != initial.path || match.identity != initial.identity {
		current, err := retirementGitDirectory(ctx, match.path)
		if err != nil {
			return observedRetirementDirectory{}, err
		}
		if current != common {
			return observedRetirementDirectory{}, fmt.Errorf("%w: Git common directory for %q changed during checkout discovery", errRetirementUnknown, match.path)
		}
	}
	match.gitDir = common
	return match, nil
}

func retirementGitDirectory(ctx context.Context, checkout string) (string, error) {
	body, err := gitCommand(ctx, checkout, "rev-parse", "--path-format=absolute", "--show-cdup", "--git-common-dir").Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	common, atRoot := strings.CutPrefix(strings.TrimSuffix(string(body), "\n"), "\n")
	if err != nil || !atRoot || !filepath.IsAbs(common) || filepath.Clean(common) != common {
		return "", fmt.Errorf("%w: resolve the Git common directory for %q: %v", errRetirementUnknown, checkout, err)
	}
	return common, nil
}

func retirementGitWorktrees(ctx context.Context, common string) ([]string, error) {
	body, err := gitCommand(ctx, "/", "--git-dir="+common, "worktree", "list", "--porcelain", "-z").Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: enumerate Git worktrees (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{common}), privateRetirementError(err))
	}
	var paths []string
	for _, line := range strings.Split(string(body), "\x00") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			if !filepath.IsAbs(path) || filepath.Clean(path) != path {
				return nil, fmt.Errorf("%w: invalid Git worktree path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{path}))
			}
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%w: no Git worktrees returned (%s)", errRetirementUnknown, retirementPrivatePaths([]string{common}))
	}
	return paths, nil
}

func isHistoricalRetirementIndex(name string) bool {
	hash, ok := strings.CutPrefix(name, ".codegraph-worktree-")
	return ok && len(hash) == 24 && strings.IndexFunc(hash, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}

func validRetirementEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name
}

func retirementDirectoryEntryMatches(dir int, name string, identity retirementIdentity, flags int) (bool, error) {
	var current unix.Stat_t
	if err := unix.Fstatat(dir, name, &current, flags); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return false, nil
		}
		return false, err
	}
	return current.Mode&unix.S_IFMT == unix.S_IFDIR && (retirementIdentity{uint64(current.Dev), current.Ino}) == identity, nil
}

func (r retirementDirectoryRetry) changed(checkout string) error {
	return fmt.Errorf("%w: %w at %q via %q", errRetirementUnknown, errRetirementRetryTargetChanged, r.Path, filepath.Join(checkout, r.Alias))
}

func (r retirementDirectoryRetry) checkDirectory(checkout string, live retirementIdentity) error {
	if r.Identity != live && retirementTokenlessRetry.decide(retirementIdentityChanged) == retirementDropRetry {
		return r.changed(checkout)
	}
	return nil
}

func (r retirementDirectoryRetry) check(checkout string, dir int) error {
	if filepath.Dir(r.Path) != checkout {
		return r.changed(checkout)
	}
	canonical := filepath.Base(r.Path)
	for i, name := range [...]string{canonical, r.Alias} {
		flags := unix.AT_SYMLINK_NOFOLLOW
		if i == 1 {
			if name == canonical {
				continue
			}
			flags = 0
		}
		matches, err := retirementDirectoryEntryMatches(dir, name, r.Identity, flags)
		switch retirementTokenlessRetry.decide(observeRetirementAlias(matches, err)) {
		case retirementRefuse:
			return fmt.Errorf("%w: inspect retirement retry entry %q: %v", errRetirementUnknown, filepath.Join(checkout, name), err)
		case retirementDropRetry:
			return r.changed(checkout)
		}
	}
	return nil
}

func retirementIndexPath(checkout, name string, removal retirementRemoval, recorded bool) (string, string, error) {
	names := []string{name}
	if recorded {
		if !completeRetirementDirectoryIdentity(removal) {
			return "", "", fmt.Errorf("%w: directory %q lacks a canonical path and token", errRetirementUnknown, name)
		}
		if filepath.Dir(removal.DirectoryPath) == checkout {
			names = append(names, filepath.Base(removal.DirectoryPath))
		}
		names = append(names, removal.Aliases...)
		names = append(names, ".codegraph")
	}
	var mismatched string
	for _, candidate := range names {
		if candidate == "" || candidate == "." || candidate == ".." || filepath.Base(candidate) != candidate {
			return "", "", fmt.Errorf("%w: invalid index alias (%s)", errRetirementUnknown, retirementPrivatePaths([]string{candidate}))
		}
		path := filepath.Join(checkout, candidate)
		observed, err := observeRetirementDirectory(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if recorded && retirementDirectorySymlinkLoop(path, err) {
				continue
			}
			return "", "", fmt.Errorf("inspect index alias (%s): %w", retirementPrivatePaths([]string{candidate}), privateRetirementError(err))
		}
		if recorded && removal.identityKind(false).decide(observeRetirementToken(removal.DirectoryToken, observed.token, nil)) == retirementRefuse {
			mismatched = path
			continue
		}
		if filepath.Dir(observed.path) != checkout {
			return "", "", fmt.Errorf("%w: index alias resolves outside the checkout's index directories (%s)",
				errRetirementUnknown, retirementPrivatePaths([]string{path, observed.path}))
		}
		return observed.path, candidate, nil
	}
	if recorded {
		candidates, err := retirementDirectoryCandidates(checkout)
		if err != nil {
			return "", "", err
		}
		match, err := matchRetirementDirectory(removal.DirectoryToken, candidates)
		if err == nil {
			if filepath.Dir(match.path) != checkout {
				return "", "", fmt.Errorf("%w: witnessed index resolves outside the checkout's index directories (%s)",
					errRetirementUnknown, retirementPrivatePaths([]string{match.path}))
			}
			return match.path, filepath.Base(match.path), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	if mismatched != "" {
		return "", "", fmt.Errorf("%w: directory token differs from the pending retirement (%s)",
			errRetirementUnknown, retirementPrivatePaths([]string{mismatched, removal.DirectoryPath}))
	}
	return "", "", os.ErrNotExist
}

func verifyRetirementIndexToken(checkout, path, token string, identity retirementIdentity, recordedPath string) error {
	candidates, err := retirementDirectoryCandidates(checkout)
	if err != nil {
		return fmt.Errorf("%w: enumerate index aliases in %q: %v", errRetirementUnknown, checkout, err)
	}
	candidates = append(candidates, path)
	if recordedPath != "" {
		candidates = append(candidates, recordedPath)
	}
	match, err := matchRetirementDirectory(token, candidates)
	if err != nil {
		return err
	}
	if match.identity != identity {
		return fmt.Errorf("%w: index directory %q changed during alias discovery", errRetirementUnknown, path)
	}
	return nil
}

func sameRetirementIndexPath(first, second string) bool {
	if first == second {
		return true
	}
	a, err := os.Stat(first)
	if err != nil {
		return false
	}
	b, err := os.Stat(second)
	return err == nil && a.IsDir() && b.IsDir() && os.SameFile(a, b)
}
