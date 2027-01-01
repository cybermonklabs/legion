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

const verifiedHistoryFile = ".legion-verified-history"

const historyCheckPrefix = ".legion-history-check-"

const verifiedSnapshotPrefix = ".legion-verified-snapshot-"

var verifyTimeout = 2 * time.Hour

type verifiedHistory struct {
	Digest   string   `json:"digest"`
	HashSize int      `json:"hashSize"`
	Packs    []string `json:"packs"`
	Tips     []string `json:"tips"`
	dir      string
}

func (v verifiedHistory) check() error {
	hexOf := func(text string, size int) bool {
		return len(text) == 2*size && strings.Trim(text, "0123456789abcdef") == ""
	}
	if _, ok := verifiedObjectFormat(v.HashSize); !ok {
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

func verifiedObjectFormat(hashSize int) (string, bool) {
	for _, format := range []string{commitid.SHA1, commitid.SHA256} {
		if width, ok := commitid.HexLength(format); ok && hashSize == width/2 {
			return format, true
		}
	}
	return "", false
}

func (c *cache) loadVerified(ctx context.Context) {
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
	if present, err := pathExists(c.dir); err != nil || present {
		c.removeKept(c.dropUnreachedLocked(ctx))
	}
}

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

func (c *cache) checkHistory(ctx context.Context) {
	c.maint.Lock()
	defer c.maint.Unlock()
	defer reapOrphans(c.opts.Log)
	c.verifyHistory(ctx)
}

var forcedCheckDelay = func(bool) time.Duration { return 0 }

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
	time.Sleep(forcedCheckDelay(recorded == nil))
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

func (c *cache) historyChecked(ctx context.Context, recorded *verifiedHistory) (verifiedHistory, string, string, error) {
	hash, err := workspace.ObjectHash(ctx, c.opts.Run, c.dir)
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	snapshot := verifiedHistory{HashSize: hash().Size()}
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
	names, err := refNames(gitDir)
	if err != nil {
		return verifiedHistory{}, "", "", err
	}
	unresolved := slices.ContainsFunc(names, func(name string) bool { return !resolved[name] })
	if recorded != nil && !unresolved && containsAll(snapshot.Packs, recorded.Packs) {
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

func (c *cache) streamedRepository(ctx context.Context, hashSize int) (string, string, error) {
	format, ok := verifiedObjectFormat(hashSize)
	if !ok {
		return "", "", fmt.Errorf("unsupported object hash size %d", hashSize)
	}
	dir, err := os.MkdirTemp(c.opts.Root, historyCheckPrefix)
	if err != nil {
		return "", "", err
	}
	gitDir := filepath.Join(dir, "repo.git")
	err = os.Mkdir(gitDir, 0o755)
	if err == nil {
		_, err = workspace.CacheGit(ctx, c.opts.Run, gitDir, "init", "--bare", "--quiet", "--object-format="+format)
	}
	if err == nil {
		err = c.walk(func(name string, entry fs.DirEntry, _ fs.FileInfo) error {
			source, target := filepath.Join(c.dir, filepath.FromSlash(name)), filepath.Join(gitDir, filepath.FromSlash(name))
			switch {
			case entry.IsDir():
				return os.MkdirAll(target, 0o755)
			case workspace.IsPackEntry(name):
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

func (c *cache) keptDir(digest string) string {
	return filepath.Join(c.opts.Root, verifiedSnapshotPrefix+strings.TrimPrefix(digest, "sha256:"))
}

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

func (c *cache) removeKept(gitDir string) {
	if gitDir == "" {
		return
	}
	if err := os.RemoveAll(filepath.Dir(gitDir)); err != nil {
		c.opts.Log("remove the snapshot kept at " + filepath.Dir(gitDir) + ": " + oneLine(err))
	}
}

const (
	dropRewritten  = "rewritten"
	dropUnreadable = "unreadable"
	dropOutOfSpace = "out-of-space"
	dropUnheld     = "unheld"
)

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

func (c *cache) dropUnreachedLocked(ctx context.Context) string {
	recorded := c.verified.Load()
	if recorded == nil {
		return ""
	}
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
