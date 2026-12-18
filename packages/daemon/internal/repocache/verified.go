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

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// verifiedHistoryFile is where the cache keeps, on its own volume beside lastRepackFile and outside
// the clone, so /tar never streams it, the last snapshot of its clone whose history it checked
// whole (verifiedHistory, as JSON): a cache pod is replaced at every image change, and a record
// kept in memory alone would cost each new pod a whole `git fsck` before its first stream could be
// vouched for.
const verifiedHistoryFile = ".legion-verified-history"

// verifyTimeout bounds one check of the clone's history, in place of the runner's five-minute
// slow-command budget: a whole `git fsck --connectivity-only` follows the history's size, as a
// repack does, and an issue pod of a 9 GB clone ran that check for 4 to 15 minutes.
var verifyTimeout = 2 * time.Hour

// verifiedHistory is one snapshot of the clone whose history the cache checked whole: every object
// its refs reach is in its packs. Digest is the snapshot's workspace.HistoryDigest, which /tar
// sends in workspace.VerifiedHistoryHeader on a stream of exactly that snapshot; HashSize is the
// length of the clone's object names, which the checksums Digest reads have; Packs names its packs
// (objects/pack/pack-<id>.pack) and Tips the object every ref of it names, which the next check
// starts from where the clone still holds every one of those packs (checkHistory).
type verifiedHistory struct {
	Digest   string   `json:"digest"`
	HashSize int      `json:"hashSize"`
	Packs    []string `json:"packs"`
	Tips     []string `json:"tips"`
}

// loadVerified reads verifiedHistoryFile into verified, which Serve does before its listener
// serves. A file it cannot read or parse is logged and ignored, so the next refresh checks the
// clone's whole history again; no file is no record.
func (c *cache) loadVerified() {
	body, err := os.ReadFile(filepath.Join(c.opts.Root, verifiedHistoryFile))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var record verifiedHistory
	if err == nil {
		err = json.Unmarshal(body, &record)
	}
	if err == nil && (record.Digest == "" || record.HashSize <= 0) {
		err = errors.New("it names no digest or no hash size")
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

// verifyHistory checks that every object the clone's refs reach is in its packs, and records the
// snapshot it checked (verifiedHistory), whose streams /tar then vouches for. Its caller holds
// maint; it holds no lock a tar takes while git runs. A snapshot already recorded needs no check.
// One whose packs include every pack of the recorded one is checked from the recorded refs on
// (historyWhole), which reads only what is new: a fetch adds a pack and moves a ref. Any other (a
// fresh fill, a narrowing or a repack, which replace packs, or no record) is checked whole. A check
// that fails drops the record, so /tar vouches for nothing and each issue pod checks the history
// itself, and it is logged; so is a check that succeeds. One the cache's end cut short changes no
// record.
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
	snapshot, err := c.historySnapshot(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.opts.Log("read the history of " + c.dir + " to check it: " + oneLine(err))
			c.dropVerified()
		}
		return
	}
	if recorded := c.verified.Load(); recorded != nil && recorded.Digest == snapshot.Digest {
		return
	}
	started := time.Now()
	how, err := c.historyWhole(ctx, snapshot)
	if err != nil {
		if ctx.Err() == nil {
			c.opts.Log(fmt.Sprintf("the history of %s is not checked whole, so /tar vouches for none: %s", c.dir, oneLine(err)))
			c.dropVerified()
		}
		return
	}
	c.keepVerified(snapshot)
	c.opts.Log(fmt.Sprintf("checked the history of %s whole (%s) in %s: %s", c.dir, how, time.Since(started).Round(time.Millisecond), snapshot.Digest))
}

// historySnapshot reads the clone's history as /tar streams it (workspace.HistoryOf), with its
// packs and the object each ref names.
func (c *cache) historySnapshot(ctx context.Context) (verifiedHistory, error) {
	format, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, "rev-parse", "--show-object-format")
	if err != nil {
		return verifiedHistory{}, err
	}
	snapshot := verifiedHistory{}
	switch name := strings.TrimSpace(format.Stdout); name {
	case "sha1":
		snapshot.HashSize = 20
	case "sha256":
		snapshot.HashSize = 32
	default:
		return verifiedHistory{}, fmt.Errorf("the clone names its objects with %q, which the cache does not know", name)
	}
	files, err := workspace.HistoryOf(c.dir, snapshot.HashSize)
	if err != nil {
		return verifiedHistory{}, err
	}
	snapshot.Digest = workspace.HistoryDigest(files)
	for _, file := range files {
		if workspace.IsPackEntry(file.Name) && strings.HasSuffix(file.Name, ".pack") {
			snapshot.Packs = append(snapshot.Packs, file.Name)
		}
	}
	tips, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, "for-each-ref", "--format=%(objectname)")
	if err != nil {
		return verifiedHistory{}, err
	}
	snapshot.Tips = strings.Fields(tips.Stdout)
	return snapshot, nil
}

// historyWhole checks that every object snapshot's refs reach is in the clone, and answers how.
// Where the clone still holds every pack of the recorded snapshot, whose refs reached only objects
// of those packs, `git rev-list --objects` from snapshot's refs, with the recorded refs' history
// taken as present, reads every object the new refs reach and the recorded ones do not, and fails
// on the first that is missing, as git's own check of a fetch does: "since <digest>". Otherwise, or
// where that check fails, `git fsck --connectivity-only` checks the whole history, as an issue pod
// does: "the whole history".
func (c *cache) historyWhole(ctx context.Context, snapshot verifiedHistory) (string, error) {
	if recorded := c.verified.Load(); recorded != nil && recorded.HashSize == snapshot.HashSize && len(recorded.Tips) > 0 && len(snapshot.Tips) > 0 &&
		!slices.ContainsFunc(recorded.Packs, func(pack string) bool { return !slices.Contains(snapshot.Packs, pack) }) {
		args := slices.Concat([]string{"rev-list", "--objects", "--quiet"}, snapshot.Tips, []string{"--not"}, recorded.Tips)
		_, err := workspace.CacheGitWithin(ctx, c.opts.Run, c.dir, verifyTimeout, args...)
		if err == nil {
			return "since " + recorded.Digest, nil
		}
		if ctx.Err() != nil {
			return "", err
		}
		c.opts.Log("the check of the history of " + c.dir + " since the one checked before failed, so it is checked whole: " + oneLine(err))
	}
	_, err := workspace.CacheGitWithin(ctx, c.opts.Run, c.dir, verifyTimeout, "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
	return "the whole history", err
}

// keepVerified records snapshot as the clone's checked history, in memory and in
// verifiedHistoryFile, logging a write that fails: a lost record costs the next pod of the cache
// one whole check.
func (c *cache) keepVerified(snapshot verifiedHistory) {
	c.verified.Store(&snapshot)
	body, err := json.Marshal(snapshot)
	if err == nil {
		path := filepath.Join(c.opts.Root, verifiedHistoryFile)
		if err = os.WriteFile(path+".tmp", body, 0o644); err == nil {
			err = os.Rename(path+".tmp", path)
		}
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
		sum := ""
		switch {
		case entry.file != nil:
			var err error
			if sum, err = workspace.TrailingSum(entry.file, entry.header.Size, recorded.HashSize); err != nil {
				return ""
			}
		default:
			sum = workspace.RefSum(entry.body)
		}
		files = append(files, workspace.HistoryFile{Name: entry.header.Name, Sum: sum})
	}
	if workspace.HistoryDigest(files) != recorded.Digest {
		return ""
	}
	return recorded.Digest
}
