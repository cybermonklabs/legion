package workspace

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

// CacheIndexTimeout is the longest git may take to index a download that a first fill kept when
// its bound cut it. It is a bound of its own, apart from the fill's, because indexing reads only
// the volume: git fetch resolves the deltas of the whole pack after the last byte arrives, and on
// a large repository at a small CPU limit that alone can outlast the fill's bound.
const CacheIndexTimeout = 12 * time.Hour

const (
	keptDownloadSuffix = ".download"
	keptPackFile       = "pack"
	keptTipFile        = "tip"
	downloadTipFile    = "legion-download-tip"
	packHeaderSize     = 12
)

var errCutByBound = errors.New("the command ran past its bound")

type cutByBound struct{ err error }

func (e cutByBound) Error() string   { return e.err.Error() }
func (e cutByBound) Unwrap() []error { return []error{e.err, errCutByBound} }

func keptDownload(cache string) string { return cache + keptDownloadSuffix }

func recordDownloadTip(clone, ref, id string) error {
	if ref == "" || !commitid.Valid(id) {
		return nil
	}
	return os.WriteFile(filepath.Join(clone, downloadTipFile), []byte(ref+" "+id+"\n"), 0o600)
}

func keepDownload(clone, cache string, log func(string)) error {
	tip, err := os.ReadFile(filepath.Join(clone, downloadTipFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pack, err := unindexedPack(clone)
	if err != nil || pack == "" {
		return err
	}
	info, err := os.Stat(pack)
	if err != nil {
		return err
	}
	kept := keptDownload(cache)
	if err := rolefile.RemoveTree(kept); err != nil {
		return err
	}
	if err := os.Mkdir(kept, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(kept, keptTipFile), tip, 0o600); err != nil {
		return err
	}
	if err := os.Rename(pack, filepath.Join(kept, keptPackFile)); err != nil {
		return err
	}
	log(fmt.Sprintf("kept the %d bytes of pack that the fill in %s downloaded, at %s, so the next fill indexes them rather than downloading them again", info.Size(), clone, kept))
	return nil
}

func unindexedPack(clone string) (string, error) {
	dir := filepath.Join(clone, "objects", "pack")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	found := ""
	for _, entry := range entries {
		name := entry.Name()
		unindexed := strings.HasPrefix(name, "tmp_pack_")
		if base, ok := strings.CutSuffix(name, ".pack"); ok && strings.HasPrefix(name, "pack-") {
			indexed, err := pathExists(filepath.Join(dir, base+".idx"))
			if err != nil {
				return "", err
			}
			unindexed = !indexed
		}
		if !unindexed || !entry.Type().IsRegular() {
			continue
		}
		if found != "" {
			return "", nil
		}
		found = filepath.Join(dir, name)
	}
	return found, nil
}

func fillFromKeptDownload(ctx context.Context, run Runner, request FetchRequest, staging, cache string, listing remoteListing) (string, error) {
	kept := keptDownload(cache)
	drop := func(why string) (string, error) {
		request.Log(fmt.Sprintf("dropped the download kept at %s: %s", kept, why))
		return "", rolefile.RemoveTree(kept)
	}
	tip, err := os.ReadFile(filepath.Join(kept, keptTipFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", rolefile.RemoveTree(kept)
	}
	if err != nil {
		return drop("its tip cannot be read: " + flatLine(err))
	}
	ref, id, _ := strings.Cut(strings.TrimSpace(string(tip)), " ")
	if ref != listing.Head {
		return drop(fmt.Sprintf("it is of %s, and GitHub's default branch is %s", ref, listing.Head))
	}
	format := commitid.FormatName(id)
	if format == "" {
		return drop(fmt.Sprintf("its tip %q is no whole commit id", id))
	}
	if listed, known := listing.Format(); known && listed != format {
		return drop(fmt.Sprintf("its objects are named with %s, and GitHub's with %s", format, listed))
	}
	newHash := sha1.New
	if format == "sha256" {
		newHash = sha256.New
	}
	name, size, err := completePack(filepath.Join(kept, keptPackFile), newHash)
	if err != nil {
		return drop(err.Error())
	}
	if err := recordDownloadTip(staging, ref, id); err != nil {
		return "", err
	}
	packDir := filepath.Join(staging, "objects", "pack")
	pack := filepath.Join(packDir, "pack-"+name+".pack")
	if err := os.Rename(filepath.Join(kept, keptPackFile), pack); err != nil {
		return "", err
	}
	if err := rolefile.RemoveTree(kept); err != nil {
		return "", err
	}
	started := request.Clock.Now()
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + staging, "index-pack", pack})
	result, err := runCommandTimeout(ctx, run, argv, isolatedGitConfig, staging, CacheIndexTimeout)
	if _, failed := checkedResult(argv, result, err); failed != nil {
		if err == nil && result.TimedOut {
			return "", cutByBound{fmt.Errorf("index the download kept at %s: %w", kept, failed)}
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("index the download kept at %s: %w", kept, failed)
		}
		request.Log(fmt.Sprintf("dropped the download kept at %s: git could not index it: %s", kept, flatLine(failed)))
		return "", removePackFiles(packDir, name)
	}
	argv = slices.Concat(isolatedGit, []string{"--git-dir=" + staging, "rev-list", "--objects", "--quiet", id})
	result, err = runCommandTimeout(ctx, run, argv, isolatedGitConfig, staging, CacheIndexTimeout)
	if _, failed := checkedResult(argv, result, err); failed != nil {
		cut := err == nil && result.TimedOut
		if cut || ctx.Err() != nil {
			for _, suffix := range []string{".idx", ".rev"} {
				if err := os.Remove(filepath.Join(packDir, "pack-"+name+suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return "", err
				}
			}
			failed = fmt.Errorf("check the history of the download kept at %s: %w", kept, failed)
			if cut {
				return "", cutByBound{failed}
			}
			return "", failed
		}
		if err == nil && result.ExitCode < 0 {
			request.Log(fmt.Sprintf("dropped the download kept at %s: a signal stopped git before it checked the whole history of %s's tip %s, and the fill downloads the branch in place of indexing the pack again: %s", kept, ref, id, flatLine(failed)))
			return "", removePackFiles(packDir, name)
		}
		request.Log(fmt.Sprintf("dropped the download kept at %s: it does not hold the whole history of %s's tip %s: %s", kept, ref, id, flatLine(failed)))
		return "", removePackFiles(packDir, name)
	}
	for _, args := range [][]string{{"update-ref", ref, id}, {"symbolic-ref", "HEAD", ref}} {
		if _, err := CacheGit(ctx, run, staging, args...); err != nil {
			if ctx.Err() != nil {
				return "", err
			}
			request.Log(fmt.Sprintf("dropped the download kept at %s: it does not hold %s's tip %s: %s", kept, ref, id, flatLine(err)))
			return "", removePackFiles(packDir, name)
		}
	}
	request.Log(fmt.Sprintf("indexed the %d bytes of pack kept at %s in %s; the fill fetches only what GitHub added since %s", size, kept, request.Clock.Now().Sub(started).Round(time.Second), id))
	return id, nil
}

func completePack(path string, newHash func() hash.Hash) (string, int64, error) {
	sum, tail, size, err := packChecksum(path, newHash)
	if err != nil {
		return "", size, err
	}
	if bytes.Equal(sum.Sum(nil), tail) {
		return hex.EncodeToString(tail), size, nil
	}
	_, _ = sum.Write(tail)
	whole := sum.Sum(nil)
	if err := appendTo(path, whole); err != nil {
		return "", size, err
	}
	return hex.EncodeToString(whole), size + int64(len(whole)), nil
}

func packChecksum(path string, newHash func() hash.Hash) (hash.Hash, []byte, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, 0, err
	}
	sum := newHash()
	trailer := int64(sum.Size())
	size := info.Size()
	if size < packHeaderSize+trailer {
		return nil, nil, size, fmt.Errorf("it is %d bytes, too short to hold a pack", size)
	}
	if _, err := io.Copy(sum, io.NewSectionReader(file, 0, size-trailer)); err != nil {
		return nil, nil, size, err
	}
	tail := make([]byte, trailer)
	if _, err := file.ReadAt(tail, size-trailer); err != nil {
		return nil, nil, size, err
	}
	return sum, tail, size, nil
}

func appendTo(path string, data []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, info.Mode().Perm()|0o200); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Chmod(path, info.Mode().Perm())
}

func removePackFiles(packDir, name string) error {
	for _, suffix := range []string{".pack", ".idx", ".rev", ".keep"} {
		if err := os.Remove(filepath.Join(packDir, "pack-"+name+suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func landClone(staging, cache string) error {
	if err := os.Remove(filepath.Join(staging, downloadTipFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(staging, cache); err != nil {
		return fmt.Errorf("move the fetched repository into the cache at %s: %w", cache, err)
	}
	return nil
}

func flatLine(err error) string {
	return strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " | ")
}
