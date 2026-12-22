package repocache

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// verifiedHistoryFile is where the cache keeps, on its own volume beside lastRepackFile and outside
// the clone, so /tar never streams it, the last snapshot of its clone whose history it checked
// whole (verifiedHistory, as JSON), which names the directory that keeps that snapshot's files
// (verifiedSnapshotPrefix): a cache pod is replaced at every image change, and a record kept in
// memory alone would cost each new pod a whole `git fsck` before its first stream could be vouched
// for. It is written whole or not at all (writeVerified).
const verifiedHistoryFile = ".legion-verified-history"

// historyCheckPrefix begins the name of the directory, on the cache's volume beside the clone, that
// holds the repository each check of the history runs in (streamedRepository). A check that passes
// keeps it as the snapshot /tar streams (keepRepository); one that fails removes it, and a process
// killed during a check leaves one, which the next process removes before it serves (loadVerified).
const historyCheckPrefix = ".legion-history-check-"

// verifiedSnapshotPrefix begins the name of the directory, on the cache's volume beside the clone,
// that keeps the files of the snapshot whose history the cache checked last: the repository that
// check ran in, renamed once it passed, "<prefix><the digest's hex>", holding a repository
// "repo.git". /tar streams those files, naming the digest, until a check of a newer snapshot
// passes, so no issue pod checks a history while the cache checks it. The packs and indexes are
// links to the clone's, so they cost the volume no room until a repack replaces the clone's, and
// then only until the next check passes or the repack after it (dropUnheldLocked).
const verifiedSnapshotPrefix = ".legion-verified-snapshot-"

// verifyTimeout bounds one check of the clone's history, in place of the runner's five-minute
// slow-command budget: a whole `git fsck --connectivity-only` follows the history's size, as a
// repack does.
var verifyTimeout = 2 * time.Hour

// verifiedHistory is one snapshot of the clone whose history the cache checked whole: every object
// the refs /tar streams reach is in the packs /tar streams. Digest is the snapshot's
// workspace.HistoryDigest, which /tar sends in workspace.VerifiedHistoryHeader on a stream of
// exactly that snapshot; HashSize is the length of the clone's object names, which the checksums
// Digest reads have; Packs is each of its packs, as "<name> <trailing checksum>", and Tips the
// object each of its refs names, which the next check starts from where the clone still holds
// every one of those packs, by name and trailing checksum (historyChecked). dir, never written to
// verifiedHistoryFile, is the repository that keeps the snapshot's files (verifiedSnapshotPrefix),
// which /tar streams, or "" where the cache keeps none: /tar then streams the clone itself, and
// vouches for it only while it is this snapshot.
type verifiedHistory struct {
	Digest   string   `json:"digest"`
	HashSize int      `json:"hashSize"`
	Packs    []string `json:"packs"`
	Tips     []string `json:"tips"`
	dir      string
}

// check is why v, read back from verifiedHistoryFile, is not a record keepVerified writes, or nil
// when it is: the hash size of an object format (commitid.FormatOfSize), a "sha256:" digest of 64
// hex digits, each tip an object name of that format, and each pack "<pack name> <its checksum>".
func (v verifiedHistory) check() error {
	hexOf := func(text string, digits int) bool {
		return len(text) == digits && strings.Trim(text, "0123456789abcdef") == ""
	}
	format, ok := commitid.FormatOfSize(v.HashSize)
	if !ok {
		return fmt.Errorf("it names the hash size %d", v.HashSize)
	}
	if digest, ok := strings.CutPrefix(v.Digest, "sha256:"); !ok || !hexOf(digest, 64) {
		return fmt.Errorf("it names the digest %q", v.Digest)
	}
	for _, tip := range v.Tips {
		if !hexOf(tip, format.HexLength()) {
			return fmt.Errorf("it names the tip %q", tip)
		}
	}
	for _, pack := range v.Packs {
		name, sum, ok := strings.Cut(pack, " ")
		if !ok || !strings.HasSuffix(name, ".pack") || !workspace.CacheEntry(name, false) || !hexOf(sum, format.HexLength()) {
			return fmt.Errorf("it names the pack %q", pack)
		}
	}
	return nil
}

// loadVerified reads verifiedHistoryFile into verified, with the repository that keeps the files of
// the snapshot it records (verifiedSnapshotPrefix), and removes each check directory a killed
// process left (historyCheckPrefix) and each kept snapshot the record does not name, which Serve
// does before its listener serves. A kept snapshot whose files are not the recorded one's is logged
// and removed. Where none is kept, as on a volume a cache of an earlier release checked, and the
// clone holds exactly the recorded snapshot, the clone's files are kept now (keepClone). A record it
// cannot read or parse is logged and ignored, so the next check reads the clone's whole history; no
// file is no record.
func (c *cache) loadVerified(ctx context.Context) {
	// The root is listed, not globbed: a root whose name holds a pattern's characters (cache[1])
	// would otherwise match a sibling and miss its own.
	entries, _ := os.ReadDir(c.opts.Root)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), historyCheckPrefix) {
			continue
		}
		dir := filepath.Join(c.opts.Root, entry.Name())
		if err := os.RemoveAll(dir); err != nil {
			c.opts.Log("remove the history check a killed process left at " + dir + ": " + oneLine(err))
		}
	}
	record, err := c.readVerified()
	if err != nil {
		c.opts.Log("read the verified history, ignoring it: " + oneLine(err))
	}
	kept := ""
	if record != nil {
		kept = c.keptDir(record.Digest)
	}
	for _, entry := range entries {
		dir := filepath.Join(c.opts.Root, entry.Name())
		if !strings.HasPrefix(entry.Name(), verifiedSnapshotPrefix) || dir == kept {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			c.opts.Log("remove the snapshot kept at " + dir + ", which no record names: " + oneLine(err))
		}
	}
	if record == nil {
		return
	}
	gitDir := filepath.Join(kept, "repo.git")
	if err := sameHistory(gitDir, *record); err == nil {
		record.dir = gitDir
	} else {
		if !errors.Is(err, fs.ErrNotExist) {
			c.opts.Log("the snapshot kept at " + kept + " is not the one recorded, so it is removed: " + oneLine(err))
		}
		c.removeKept(gitDir)
		record.dir = c.keepClone(ctx, *record)
	}
	c.verified.Store(record)
	// A process killed between its fetch of a rewritten default branch and its drop left the
	// snapshot of the old history kept: it goes before the listener serves. A volume that holds no
	// clone has nothing to ask yet; the fetch that fills it asks before the cache serves.
	if present, err := pathExists(c.dir); err != nil || present {
		c.removeKept(c.dropUnreachedLocked(ctx))
	}
}

// readVerified is the record verifiedHistoryFile holds, nil where there is no file, or why it is no
// record keepVerified writes.
func (c *cache) readVerified() (*verifiedHistory, error) {
	body, err := os.ReadFile(filepath.Join(c.opts.Root, verifiedHistoryFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var record verifiedHistory
	if err == nil {
		err = json.Unmarshal(body, &record)
	}
	if err == nil {
		err = record.check()
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// checkHistory runs verifyHistory holding maint, so no fetch or repack changes the clone while it
// reads and checks it, and reaps what git left as refresh does. Serve runs it after each refresh,
// and after the first refresh has published the clone, so a check of the whole history, which
// takes minutes on a large clone, never holds back the cache's readiness: until it ends, /tar
// streams the snapshot checked before, with its digest, where the cache keeps one, and otherwise
// the clone itself, vouching for none of it, so each issue pod checks the history itself.
func (c *cache) checkHistory(ctx context.Context) {
	c.maint.Lock()
	defer c.maint.Unlock()
	defer reapOrphans(c.opts.Log)
	c.verifyHistory(ctx)
}

// verifyHistory checks that every object the refs /tar streams reach is in the packs /tar streams,
// and records the snapshot it checked (verifiedHistory), keeping the repository the check ran in as
// the files /tar streams from then on (keepVerified). Its caller holds maint; it holds no lock a
// tar takes while git runs. A snapshot already recorded needs no check. Any other is checked in a
// repository of exactly the files /tar streams (streamedRepository), so no loose object of the
// clone and no ref /tar leaves out can make a history whole that a pod would receive broken. A
// check that fails records nothing and drops nothing: /tar goes on streaming the snapshot checked
// before, where the cache keeps one, and otherwise vouches for none, so each issue pod checks the
// history itself; the failure is logged, and so is a check that succeeds. One the cache's end cut
// short changes no record.
func (c *cache) verifyHistory(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	c.lock.RLock()
	narrowed := c.narrowed
	c.lock.RUnlock()
	if !narrowed {
		return
	}
	recorded := c.verified.Load()
	started := time.Now()
	snapshot, how, checked, err := c.historyChecked(ctx, recorded)
	if err != nil {
		if ctx.Err() == nil {
			serves := "vouches for none"
			if recorded != nil && recorded.dir != "" {
				serves = "keeps streaming the snapshot checked before, " + recorded.Digest
			}
			c.opts.Log(fmt.Sprintf("the history of %s is not checked whole, so /tar %s: %s", c.dir, serves, oneLine(err)))
		}
		return
	}
	if how == "" {
		if recorded.dir != "" {
			if err := sameHistory(recorded.dir, *recorded); err != nil {
				c.keepCloneAgain(ctx, *recorded, err)
			}
		}
		return
	}
	if c.keepVerified(snapshot, checked) {
		c.opts.Log(fmt.Sprintf("checked the history of %s whole (%s) in %s: %s", c.dir, how, time.Since(started).Round(time.Millisecond), snapshot.Digest))
	}
}

// historyChecked answers the snapshot of what /tar streams of the clone, checked whole, how it was
// checked, "" where it is the recorded one and needed no check, and the directory of the repository
// the check ran in (streamedRepository), which its caller keeps or removes, "" where none was made.
// Where the repository of what /tar streams holds every pack of the recorded snapshot, by name and
// trailing checksum, the check is `git rev-list --objects` from its refs with the recorded refs'
// history taken as there: it reads every object the new refs reach and the recorded ones do not,
// and fails on the first that is missing, as git's own check of a fetch does: "since <digest>".
// Otherwise, or where that check fails, `git fsck --connectivity-only` checks the whole history, as
// an issue pod does: "the whole history". A check that fails removes its directory.
func (c *cache) historyChecked(ctx context.Context, recorded *verifiedHistory) (verifiedHistory, string, string, error) {
	hash, err := workspace.ObjectHash(ctx, c.opts.Run, c.dir)
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	snapshot := verifiedHistory{HashSize: hash().Size()}
	// The clone's streamed files (HistoryOf walks them as /tar does) are the snapshot; the repository
	// the check runs in holds exactly those files, and no fetch or repack runs while maint is held.
	files, err := workspace.HistoryOf(c.dir, snapshot.HashSize)
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	if snapshot.Digest = workspace.HistoryDigest(files); recorded != nil && recorded.Digest == snapshot.Digest {
		return *recorded, "", "", nil
	}
	for _, file := range files {
		if workspace.IsPackEntry(file.Name) && strings.HasSuffix(file.Name, ".pack") {
			snapshot.Packs = append(snapshot.Packs, file.Name+" "+file.Sum)
		}
	}
	dir, gitDir, err := c.streamedRepository(ctx, snapshot.HashSize)
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	checked := ""
	defer func() {
		if checked != "" {
			return
		}
		if err := os.RemoveAll(dir); err != nil {
			c.opts.Log("remove the history check at " + dir + ": " + oneLine(err))
		}
	}()
	listed, err := workspace.CacheGit(ctx, c.opts.Run, gitDir, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	resolved := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(listed.Stdout), "\n") {
		if name, tip, ok := strings.Cut(line, " "); ok {
			resolved[name] = true
			snapshot.Tips = append(snapshot.Tips, tip)
		}
	}
	// for-each-ref leaves out a ref it cannot resolve (a symbolic ref to a ref that is not there), so
	// a check from its tips alone would pass a ref git fsck refuses: such a history is checked whole.
	names, err := refNames(gitDir)
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	unresolved := slices.ContainsFunc(names, func(name string) bool { return !resolved[name] })
	if recorded != nil && !unresolved && containsAll(snapshot.Packs, recorded.Packs) {
		// Each recorded tip is read from the volume: --end-of-options and its ^ keep any one of them
		// from reading as an option.
		args := slices.Concat([]string{"rev-list", "--objects", "--quiet", "--end-of-options"}, snapshot.Tips)
		for _, tip := range recorded.Tips {
			args = append(args, "^"+tip)
		}
		_, err := workspace.CacheGitWithin(ctx, c.opts.Run, gitDir, verifyTimeout, args...)
		if err == nil {
			checked = dir
			return snapshot, "since " + recorded.Digest, checked, nil
		}
		if ctx.Err() != nil {
			return verifiedHistory{}, "", "", err
		}
		c.opts.Log("the check of the history of " + c.dir + " since the one checked before failed, so it is checked whole: " + oneLine(err))
	}
	if _, err := workspace.CacheGitWithin(ctx, c.opts.Run, gitDir, verifyTimeout, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"); err != nil {
		return verifiedHistory{}, "", "", err
	}
	checked = dir
	return snapshot, "the whole history", checked, nil
}

func containsAll(packs, of []string) bool {
	for _, pack := range of {
		if !slices.Contains(packs, pack) {
			return false
		}
	}
	return true
}

// refNames is the name of every ref the git directory gitDir holds: each regular file under refs and
// each ref packed-refs names.
func refNames(gitDir string) ([]string, error) {
	var names []string
	err := filepath.WalkDir(filepath.Join(gitDir, "refs"), func(file string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		relative, err := filepath.Rel(gitDir, file)
		if err == nil {
			names = append(names, filepath.ToSlash(relative))
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	packed, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, line := range strings.Split(string(packed), "\n") {
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
			continue
		}
		if _, name, ok := strings.Cut(line, " "); ok {
			names = append(names, name)
		}
	}
	return names, nil
}

// streamedRepository makes, in a directory of its own on the cache's volume beside the clone
// (historyCheckPrefix), a bare repository of exactly the files /tar streams of the clone (walk):
// each ref, HEAD and packed-refs copied, and each pack and index linked, since a pack never
// changes once written. It answers that directory, which the caller removes, and the repository in
// it, in the object format whose names are hashSize bytes long.
func (c *cache) streamedRepository(ctx context.Context, hashSize int) (string, string, error) {
	format, ok := commitid.FormatOfSize(hashSize)
	if !ok {
		return "", "", fmt.Errorf("no object format names its objects in %d bytes", hashSize)
	}
	dir, err := os.MkdirTemp(c.opts.Root, historyCheckPrefix)
	if err != nil {
		return "", "", err
	}
	gitDir := filepath.Join(dir, "repo.git")
	err = os.Mkdir(gitDir, 0o755)
	if err == nil {
		_, err = workspace.CacheGit(ctx, c.opts.Run, gitDir, "init", "--bare", "--quiet", "--object-format="+format.Name())
	}
	if err == nil {
		err = c.walk(func(name string, entry fs.DirEntry, _ fs.FileInfo) error {
			source, target := filepath.Join(c.dir, filepath.FromSlash(name)), filepath.Join(gitDir, filepath.FromSlash(name))
			switch {
			case entry.IsDir():
				return os.MkdirAll(target, 0o755)
			case workspace.IsPackEntry(name):
				// A volume that takes no hard link takes a symbolic one, which git follows.
				if err := os.Link(source, target); err != nil {
					return os.Symlink(source, target)
				}
				return nil
			}
			body, err := os.ReadFile(source)
			if err != nil {
				return err
			}
			return os.WriteFile(target, body, 0o644)
		})
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", "", fmt.Errorf("make the repository of what /tar streams of %s: %w", c.dir, err)
	}
	return dir, gitDir, nil
}

// keepVerified records snapshot as the clone's checked history, in memory and in
// verifiedHistoryFile, with checked, the directory of the repository its check ran in, kept as the
// files /tar streams from then on (keepRepository), and removes the files kept of the snapshot it
// replaces. The switch takes the write lock, so each tar takes the files of one snapshot or the
// other whole, and the stream of the one before goes on reading the files it opened. Where the
// record cannot be written (a full volume, say), it switches nothing and removes the files it kept,
// logged: memory then names what the record on the volume names, so every rule that drops a kept
// snapshot sees each one the volume holds, /tar goes on streaming the snapshot checked before, and
// the next check checks the new one again. It answers whether it switched.
func (c *cache) keepVerified(snapshot verifiedHistory, checked string) bool {
	snapshot.dir = c.keepRepository(checked, snapshot)
	if err := c.writeVerified(snapshot); err != nil {
		c.opts.Log(fmt.Sprintf("record the verified history %s, so /tar keeps streaming the snapshot checked before and the next check checks it again: %s", snapshot.Digest, oneLine(err)))
		c.removeKept(snapshot.dir)
		return false
	}
	c.lock.Lock()
	previous := c.verified.Swap(&snapshot)
	c.lock.Unlock()
	if previous != nil && previous.dir != snapshot.dir {
		c.removeKept(previous.dir)
	}
	return true
}

// keepCloneAgain keeps the clone's files again as recorded's (keepClone), whose kept files are gone
// or are not its own (why, logged): no check since found the clone other than recorded, so it is
// still that snapshot. Until it has kept them, /tar streams the clone itself, which it vouches for
// while the clone is recorded's.
func (c *cache) keepCloneAgain(ctx context.Context, recorded verifiedHistory, why error) {
	c.opts.Log("the snapshot kept at " + filepath.Dir(recorded.dir) + " is not the one recorded, so the clone's files are kept again: " + oneLine(why))
	unkept := recorded
	unkept.dir = ""
	c.lock.Lock()
	c.verified.Store(&unkept)
	c.lock.Unlock()
	c.removeKept(recorded.dir)
	if dir := c.keepClone(ctx, unkept); dir != "" {
		kept := unkept
		kept.dir = dir
		c.lock.Lock()
		c.verified.Store(&kept)
		c.lock.Unlock()
	}
}

// keepRepository keeps checked, the directory of a repository of exactly the files /tar streams of
// snapshot (streamedRepository), as the files /tar streams of it: renamed to its digest's name
// (verifiedSnapshotPrefix), once its files are found to be the snapshot's. It answers the
// repository kept, or "" where it keeps none, logged, having removed checked: a volume that takes no
// hard link holds the packs through symbolic links, which a repack of the clone would break, so
// /tar then streams the clone itself and vouches for it only while it is the snapshot.
func (c *cache) keepRepository(checked string, snapshot verifiedHistory) string {
	kept := c.keptDir(snapshot.Digest)
	err := linkedPacks(filepath.Join(checked, "repo.git"))
	if err == nil {
		err = sameHistory(filepath.Join(checked, "repo.git"), snapshot)
	}
	if err == nil {
		err = os.Rename(checked, kept)
	}
	if err != nil {
		c.opts.Log(fmt.Sprintf("keep the snapshot of %s checked whole, so /tar streams the clone itself and vouches for it only while it is %s: %s", c.dir, snapshot.Digest, oneLine(err)))
		if err := os.RemoveAll(checked); err != nil {
			c.opts.Log("remove the history check at " + checked + ": " + oneLine(err))
		}
		return ""
	}
	return filepath.Join(kept, "repo.git")
}

// keepClone keeps the clone's own files as the snapshot record names (keepRepository), where the
// clone holds exactly that history still, and answers the repository that keeps them, or "" where it
// keeps none: a volume a cache of an earlier release checked holds the record and no kept snapshot.
func (c *cache) keepClone(ctx context.Context, record verifiedHistory) string {
	if sameHistory(c.dir, record) != nil {
		return ""
	}
	checked, _, err := c.streamedRepository(ctx, record.HashSize)
	if err != nil {
		c.opts.Log(fmt.Sprintf("keep the snapshot of %s checked whole, so /tar streams the clone itself and vouches for it only while it is %s: %s", c.dir, record.Digest, oneLine(err)))
		return ""
	}
	return c.keepRepository(checked, record)
}

// sameHistory is nil where the git directory gitDir holds exactly the history of snapshot, as /tar
// streams it (workspace.HistoryOf), and otherwise why not: HistoryOf's error, or the history it holds.
func sameHistory(gitDir string, snapshot verifiedHistory) error {
	files, err := workspace.HistoryOf(gitDir, snapshot.HashSize)
	if err != nil {
		return err
	}
	if digest := workspace.HistoryDigest(files); digest != snapshot.Digest {
		return fmt.Errorf("%s holds the history %s", gitDir, digest)
	}
	return nil
}

// linkedPacks is nil where each pack and index of the git directory gitDir is a regular file, and
// otherwise names one that is not: on a volume that takes no hard link, streamedRepository links the
// clone's packs symbolically, and a repack of the clone would break a snapshot kept of them.
func linkedPacks(gitDir string) error {
	entries, err := os.ReadDir(filepath.Join(gitDir, "objects", "pack"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("the volume took no hard link, so objects/pack/%s is a symbolic link to the clone's, which a repack of the clone would break", entry.Name())
		case !entry.Type().IsRegular():
			return fmt.Errorf("objects/pack/%s is no regular file", entry.Name())
		}
	}
	return nil
}

// keptDir is the directory that keeps the files of the snapshot of digest (verifiedSnapshotPrefix).
func (c *cache) keptDir(digest string) string {
	return filepath.Join(c.opts.Root, verifiedSnapshotPrefix+strings.TrimPrefix(digest, "sha256:"))
}

// writeVerified writes snapshot to verifiedHistoryFile through a temporary file renamed over it, so
// the file holds one record whole whatever moment the process ends at.
func (c *cache) writeVerified(snapshot verifiedHistory) error {
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(c.opts.Root, verifiedHistoryFile+".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(body)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), filepath.Join(c.opts.Root, verifiedHistoryFile))
	}
	return err
}

// removeKept removes the directory that keeps the repository gitDir (verifiedSnapshotPrefix),
// logging a removal that fails; "" is no repository.
func (c *cache) removeKept(gitDir string) {
	if gitDir == "" {
		return
	}
	if err := os.RemoveAll(filepath.Dir(gitDir)); err != nil {
		c.opts.Log("remove the snapshot kept at " + filepath.Dir(gitDir) + ": " + oneLine(err))
	}
}

// The rules by which the cache drops the snapshot it keeps (dropVerifiedLocked), each named in the
// line the drop logs, `by the <rule> rule`: until the next check passes, /tar vouches for no
// history and each issue pod checks the history itself, so those lines count the windows the drops
// cost.
const (
	// dropRewritten: the clone's default branch no longer reaches the snapshot's refs, a force-push
	// or a default branch renamed to another history (dropUnreachedLocked).
	dropRewritten = "rewritten"
	// dropUnreadable: git cannot tell whether the clone's default branch reaches them
	// (dropUnreachedLocked).
	dropUnreadable = "unreadable"
	// dropOutOfSpace: the clone was removed because its narrowing repack ran out of space
	// (removeCloneAfterNarrowingOutOfSpace), and the snapshot's links would hold the room freed.
	dropOutOfSpace = "out-of-space"
	// dropUnheld: the snapshot holds packs the clone no longer does, before a repack, which would
	// hold a third set on the volume, or after a fetch that failed for lack of space (dropUnheldLocked).
	dropUnheld = "unheld"
)

// dropVerifiedLocked forgets the snapshot the cache checked last, in memory and in
// verifiedHistoryFile, logging the rule that drops it and why, and answers the repository that
// keeps its files, "" for none, for its caller to remove (removeKept): /tar then streams the clone
// itself, vouching for none of it, until a check passes. Its caller holds the write lock, so no tar
// is taking the files once it returns; a stream that took them goes on reading the files it opened,
// so the caller may remove them after it lets the lock go, as the daily repack does, since
// unlinking a set of packs takes time a tar would wait out.
func (c *cache) dropVerifiedLocked(rule, why string) string {
	previous := c.verified.Swap(nil)
	if previous == nil {
		return ""
	}
	if err := os.Remove(filepath.Join(c.opts.Root, verifiedHistoryFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.opts.Log("remove the verified history: " + oneLine(err))
	}
	c.opts.Log(fmt.Sprintf("dropped the snapshot of %s checked whole, %s, by the %s rule, since %s: /tar vouches for none until a check passes", c.dir, previous.Digest, rule, why))
	return previous.dir
}

// dropUnreachedLocked drops the snapshot the cache checked last (dropVerifiedLocked) where the
// clone's default branch (HEAD) does not reach each ref it held: a force-push, or a default branch
// GitHub renamed to another history, whose old history /tar must stop streaming, as /packs stops
// answering a set made before the narrowing that follows. It asks the clone as it stands, not the
// head a fetch began from, so the start of the cache (loadVerified) finds a rewrite that a process
// before it fetched and was killed before it dropped, and each fetch finds one it brought. A check
// git cannot answer drops it, as one of history the clone no longer holds does. One the cache's
// end cut short forgets it in memory alone, so no tar of this ending process streams it, and keeps
// the record and the files for the next process, which checks them again before it serves. It
// answers the repository to remove, as dropVerifiedLocked does.
func (c *cache) dropUnreachedLocked(ctx context.Context) string {
	recorded := c.verified.Load()
	if recorded == nil {
		return ""
	}
	// Each tip is read from the volume: --end-of-options keeps any one of them from reading as an
	// option.
	args := slices.Concat([]string{"rev-list", "--max-count=1", "--end-of-options"}, recorded.Tips, []string{"^HEAD"})
	unreached, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, args...)
	switch {
	case err != nil && ctx.Err() != nil:
		c.verified.Store(nil)
		return ""
	case err != nil:
		return c.dropVerifiedLocked(dropUnreadable, "the clone's default branch cannot be read against it: "+oneLine(err))
	case strings.TrimSpace(unreached.Stdout) != "":
		return c.dropVerifiedLocked(dropRewritten, "the clone's default branch no longer reaches it")
	}
	return ""
}

// dropUnheldLocked drops the snapshot the cache keeps (dropVerifiedLocked) where it holds a pack or
// an index file the clone does not: a repack replaced the clone's since the last check that passed.
// A repack, the daily one or the narrowing's, runs it first, since it writes its packs beside the
// clone's, and a kept snapshot would hold a third set on the volume through it: so the snapshot
// before a repack whose check failed is kept until the next repack, and no longer. Its caller holds
// the write lock. It answers the repository to remove, as dropVerifiedLocked does.
func (c *cache) dropUnheldLocked() string {
	recorded := c.verified.Load()
	if recorded == nil || recorded.dir == "" {
		return ""
	}
	kept := filepath.Join(recorded.dir, "objects", "pack")
	entries, err := os.ReadDir(kept)
	if err != nil {
		return c.dropVerifiedLocked(dropUnheld, "its packs cannot be read: "+oneLine(err))
	}
	for _, entry := range entries {
		ours, err := os.Lstat(filepath.Join(kept, entry.Name()))
		if err != nil {
			return c.dropVerifiedLocked(dropUnheld, "its packs cannot be read: "+oneLine(err))
		}
		clones, err := os.Lstat(filepath.Join(c.dir, "objects", "pack", entry.Name()))
		if err != nil || !os.SameFile(ours, clones) {
			return c.dropVerifiedLocked(dropUnheld, "it holds objects/pack/"+entry.Name()+", which the clone does not, so it holds room on the volume beside the clone's packs")
		}
	}
	return ""
}

// vouchedHistory is the digest /tar sends in workspace.VerifiedHistoryHeader on a stream of
// entries: recorded's, where entries are exactly that snapshot, and "" otherwise. It reads the
// refs' bytes the snapshot holds and the checksum at the end of each pack and index it opened, so it
// describes the bytes the stream sends, whatever a repack did to the clone after the snapshot was
// taken.
func vouchedHistory(entries []tarEntry, recorded *verifiedHistory) string {
	if recorded == nil {
		return ""
	}
	files := make([]workspace.HistoryFile, 0, len(entries))
	for _, entry := range entries {
		if entry.header.Typeflag == tar.TypeDir {
			continue
		}
		sum := workspace.RefSum(entry.body)
		if workspace.IsPackEntry(entry.header.Name) {
			if entry.file == nil {
				return ""
			}
			var err error
			if sum, err = workspace.TrailingSum(entry.file, entry.header.Size, recorded.HashSize); err != nil {
				return ""
			}
		}
		files = append(files, workspace.HistoryFile{Name: entry.header.Name, Sum: sum})
	}
	if workspace.HistoryDigest(files) != recorded.Digest {
		return ""
	}
	return recorded.Digest
}
