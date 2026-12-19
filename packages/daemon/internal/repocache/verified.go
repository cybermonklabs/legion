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
// whole (verifiedHistory, as JSON): a cache pod is replaced at every image change, and a record
// kept in memory alone would cost each new pod a whole `git fsck` before its first stream could be
// vouched for.
const verifiedHistoryFile = ".legion-verified-history"

// historyCheckPrefix begins the name of the directory, on the cache's volume beside the clone, that
// holds the repository each check of the history runs in (streamedRepository). A process killed
// during a check leaves one, which the next process removes before it serves (loadVerified).
const historyCheckPrefix = ".legion-history-check-"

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
// every one of those packs, by name and trailing checksum (historyChecked).
type verifiedHistory struct {
	Digest   string   `json:"digest"`
	HashSize int      `json:"hashSize"`
	Packs    []string `json:"packs"`
	Tips     []string `json:"tips"`
}

// check is why v, read back from verifiedHistoryFile, is not a record keepVerified writes, or nil
// when it is: a hash size of 20 or 32, a "sha256:" digest of 64 hex digits, each tip an object name
// of that hash, and each pack "<pack name> <its checksum>".
func (v verifiedHistory) check() error {
	hexOf := func(text string, size int) bool {
		return len(text) == 2*size && strings.Trim(text, "0123456789abcdef") == ""
	}
	if v.HashSize != 20 && v.HashSize != 32 {
		return fmt.Errorf("it names the hash size %d", v.HashSize)
	}
	if digest, ok := strings.CutPrefix(v.Digest, "sha256:"); !ok || !hexOf(digest, 32) {
		return fmt.Errorf("it names the digest %q", v.Digest)
	}
	for _, tip := range v.Tips {
		if !hexOf(tip, v.HashSize) {
			return fmt.Errorf("it names the tip %q", tip)
		}
	}
	for _, pack := range v.Packs {
		name, sum, ok := strings.Cut(pack, " ")
		if !ok || !strings.HasSuffix(name, ".pack") || !workspace.CacheEntry(name, false) || !hexOf(sum, v.HashSize) {
			return fmt.Errorf("it names the pack %q", pack)
		}
	}
	return nil
}

// loadVerified reads verifiedHistoryFile into verified, and removes each check directory a killed
// process left (historyCheckPrefix), which Serve does before its listener serves. A record it
// cannot read or parse is logged and ignored, so the next check reads the clone's whole history; no
// file is no record.
func (c *cache) loadVerified() {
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
	body, err := os.ReadFile(filepath.Join(c.opts.Root, verifiedHistoryFile))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var record verifiedHistory
	if err == nil {
		err = json.Unmarshal(body, &record)
	}
	if err == nil {
		err = record.check()
	}
	if err != nil {
		c.opts.Log("read the verified history, ignoring it: " + oneLine(err))
		return
	}
	c.verified.Store(&record)
}

// checkHistory runs verifyHistory holding maint, so no fetch or repack changes the clone while it
// reads and checks it, and reaps what git left as refresh does. Serve runs it after each refresh,
// and after the first refresh has published the clone, so a check of the whole history, which
// takes minutes on a large clone, never holds back the cache's readiness: until it ends, /tar
// vouches for no history and each issue pod checks the history itself.
func (c *cache) checkHistory(ctx context.Context) {
	c.maint.Lock()
	defer c.maint.Unlock()
	defer reapOrphans(c.opts.Log)
	c.verifyHistory(ctx)
}

// verifyHistory checks that every object the refs /tar streams reach is in the packs /tar streams,
// and records the snapshot it checked (verifiedHistory), whose streams /tar then vouches for. Its
// caller holds maint; it holds no lock a tar takes while git runs. A snapshot already recorded
// needs no check. Any other is checked in a repository of exactly the files /tar streams
// (streamedRepository), so no loose object of the clone and no ref /tar leaves out can make a
// history whole that a pod would receive broken. A check that fails drops the record, so /tar
// vouches for nothing and each issue pod checks the history itself, and it is logged; so is a check
// that succeeds. One the cache's end cut short changes no record.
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
	snapshot, how, err := c.historyChecked(ctx, recorded)
	if err != nil {
		if ctx.Err() == nil {
			c.opts.Log(fmt.Sprintf("the history of %s is not checked whole, so /tar vouches for none: %s", c.dir, oneLine(err)))
			c.dropVerified()
		}
		return
	}
	if how == "" {
		return
	}
	c.keepVerified(snapshot)
	c.opts.Log(fmt.Sprintf("checked the history of %s whole (%s) in %s: %s", c.dir, how, time.Since(started).Round(time.Millisecond), snapshot.Digest))
}

// historyChecked answers the snapshot of what /tar streams of the clone, checked whole, and how it
// was checked: "" where it is the recorded one and needed no check. Where the repository of what
// /tar streams holds every pack of the recorded snapshot, by name and trailing checksum, the check
// is `git rev-list --objects` from its refs with the recorded refs' history taken as there: it
// reads every object the new refs reach and the recorded ones do not, and fails on the first that
// is missing, as git's own check of a fetch does: "since <digest>". Otherwise, or where that check
// fails, `git fsck --connectivity-only` checks the whole history, as an issue pod does: "the whole
// history".
func (c *cache) historyChecked(ctx context.Context, recorded *verifiedHistory) (verifiedHistory, string, error) {
	hash, err := workspace.ObjectHash(ctx, c.opts.Run, c.dir)
	if err != nil {
		return verifiedHistory{}, "", err
	}
	snapshot := verifiedHistory{HashSize: hash().Size()}
	// The clone's streamed files (HistoryOf walks them as /tar does) are the snapshot; the repository
	// the check runs in holds exactly those files, and no fetch or repack runs while maint is held.
	files, err := workspace.HistoryOf(c.dir, snapshot.HashSize)
	if err != nil {
		return verifiedHistory{}, "", err
	}
	if snapshot.Digest = workspace.HistoryDigest(files); recorded != nil && recorded.Digest == snapshot.Digest {
		return *recorded, "", nil
	}
	for _, file := range files {
		if workspace.IsPackEntry(file.Name) && strings.HasSuffix(file.Name, ".pack") {
			snapshot.Packs = append(snapshot.Packs, file.Name+" "+file.Sum)
		}
	}
	dir, gitDir, err := c.streamedRepository(ctx, snapshot.HashSize)
	if err != nil {
		return verifiedHistory{}, "", err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			c.opts.Log("remove the history check at " + dir + ": " + oneLine(err))
		}
	}()
	listed, err := workspace.CacheGit(ctx, c.opts.Run, gitDir, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return verifiedHistory{}, "", err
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
		return verifiedHistory{}, "", err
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
			return snapshot, "since " + recorded.Digest, nil
		}
		if ctx.Err() != nil {
			return verifiedHistory{}, "", err
		}
		c.opts.Log("the check of the history of " + c.dir + " since the one checked before failed, so it is checked whole: " + oneLine(err))
	}
	if _, err := workspace.CacheGitWithin(ctx, c.opts.Run, gitDir, verifyTimeout, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"); err != nil {
		return verifiedHistory{}, "", err
	}
	return snapshot, "the whole history", nil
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
	var format commitid.Format
	for f := range commitid.Formats() {
		if f.HexLength() == 2*hashSize {
			format = f
		}
	}
	if format.Name() == "" {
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
// verifiedHistoryFile, logging a write that fails: a lost or torn record costs the next pod of the
// cache one whole check (loadVerified).
func (c *cache) keepVerified(snapshot verifiedHistory) {
	c.verified.Store(&snapshot)
	body, err := json.Marshal(snapshot)
	if err == nil {
		err = os.WriteFile(filepath.Join(c.opts.Root, verifiedHistoryFile), body, 0o644)
	}
	if err != nil {
		c.opts.Log("record the verified history: " + oneLine(err))
	}
}

// dropVerified forgets the clone's checked history, in memory and in verifiedHistoryFile, logging a
// removal that fails other than for a file that is not there.
func (c *cache) dropVerified() {
	c.verified.Store(nil)
	if err := os.Remove(filepath.Join(c.opts.Root, verifiedHistoryFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.opts.Log("remove the verified history: " + oneLine(err))
	}
}

// vouchedHistory is the digest /tar sends in workspace.VerifiedHistoryHeader on a stream of
// entries: the recorded snapshot's, where entries are exactly that snapshot, and "" otherwise. It
// reads the refs' bytes the snapshot holds and the checksum at the end of each pack and index it
// opened, so it describes the bytes the stream sends, whatever a repack did to the clone after the
// snapshot was taken.
func (c *cache) vouchedHistory(entries []tarEntry) string {
	recorded := c.verified.Load()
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
