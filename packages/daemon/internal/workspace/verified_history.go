package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// VerifiedHistoryHeader names, on the repository cache's /tar answer, the digest of the history the
// answer streams (HistoryDigest). The cache sends it only for a history it has itself checked whole:
// every object its refs reach is in its packs. A fill whose clone then holds exactly that history
// takes the cache's check as its own and runs no `git fsck` (verifyCache). A cache of an earlier
// release sends none, and a fill of an earlier release ignores it.
const VerifiedHistoryHeader = "Legion-Verified-History"

// HistoryFile is one file of the history a repository cache streams (CacheEntry), as HistoryDigest
// reads it: its slash-separated path in the git directory, and its sum. A pack's or an index's sum
// is the checksum git wrote at its end (TrailingSum), which names its bytes; a ref's, HEAD's or
// packed-refs' is the SHA-256 of its bytes (RefSum).
type HistoryFile struct {
	Name string
	Sum  string
}

// HistoryDigest is "sha256:" and the hex SHA-256 of one line "<name> <sum>\n" for each of files, in
// name order: the identity of a history, the same for two git directories that hold the same refs
// and the same packs with the same indexes, and for the snapshot the cache streams of one of them.
func HistoryDigest(files []HistoryFile) string {
	sorted := slices.SortedFunc(slices.Values(files), func(a, b HistoryFile) int { return strings.Compare(a.Name, b.Name) })
	sum := sha256.New()
	for _, file := range sorted {
		_, _ = fmt.Fprintf(sum, "%s %s\n", file.Name, file.Sum)
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil))
}

// RefSum is the sum HistoryDigest takes of a ref, HEAD or packed-refs: the hex SHA-256 of body.
func RefSum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// IsPackEntry is whether name, a file CacheEntry takes, is a pack or a pack index, whose sum is its
// trailing checksum (TrailingSum) rather than the hash of its bytes.
func IsPackEntry(name string) bool {
	return path.Dir(name) == "objects/pack"
}

// TrailingSum is the checksum git wrote into the last hashSize bytes of the pack or pack index file
// of size bytes, in hex. It reads those bytes and computes nothing: a fill's pack-check computes
// the checksum over the file's bytes and holds it to them (packChecksums), so in a clone that
// passed that check this sum names the bytes.
func TrailingSum(file io.ReaderAt, size int64, hashSize int) (string, error) {
	if hashSize <= 0 || size < int64(hashSize) {
		return "", fmt.Errorf("%d bytes, too short to hold a checksum of %d bytes", size, hashSize)
	}
	sum := make([]byte, hashSize)
	// io.ReaderAt may answer io.EOF beside a whole read that ends at the end of the file.
	if n, err := file.ReadAt(sum, size-int64(hashSize)); n < hashSize {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

// WalkCacheEntries calls visit, in lexical order, for every directory and regular file of the git
// directory gitDir that CacheEntry takes, with its slash-separated path relative to gitDir: what
// the repository cache's /tar streams of its clone, and what HistoryOf reads of a clone. A
// directory CacheEntry does not take is passed over whole.
func WalkCacheEntries(gitDir string, visit func(name string, entry fs.DirEntry) error) error {
	return filepath.WalkDir(gitDir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || file == gitDir {
			return err
		}
		relative, err := filepath.Rel(gitDir, file)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if entry.IsDir() {
			if !CacheEntry(name, true) {
				return fs.SkipDir
			}
			return visit(name, entry)
		}
		if !entry.Type().IsRegular() || !CacheEntry(name, false) {
			return nil
		}
		return visit(name, entry)
	})
}

// HistoryOf is the history the git directory gitDir holds, as HistoryDigest reads it: every regular
// file of it that CacheEntry takes (WalkCacheEntries), so the refs, HEAD and packed-refs, and each
// pack and index of objects/pack, whose checksums are hashSize bytes long.
func HistoryOf(gitDir string, hashSize int) ([]HistoryFile, error) {
	var files []HistoryFile
	err := WalkCacheEntries(gitDir, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return nil
		}
		sum, err := historySum(filepath.Join(gitDir, filepath.FromSlash(name)), name, hashSize)
		if err != nil {
			return fmt.Errorf("read %s of %s: %w", name, gitDir, err)
		}
		files = append(files, HistoryFile{Name: name, Sum: sum})
		return nil
	})
	return files, err
}

// UnlistedRefs is each ref of the git directory gitDir that HistoryOf leaves out, by its
// slash-separated path: every file under refs that WalkCacheEntries does not visit (one whose own
// name or whose directory's name CacheEntry refuses, such as tmp_<name>, or one that is no regular
// file), and HEAD or packed-refs where either is there and no regular file. git reads such a ref
// all the same, so a git directory that holds one does not hold the history a digest names.
func UnlistedRefs(gitDir string) ([]string, error) {
	var unlisted []string
	for _, name := range []string{"HEAD", "packed-refs"} {
		info, err := os.Lstat(filepath.Join(gitDir, name))
		if err == nil && !info.Mode().IsRegular() {
			unlisted = append(unlisted, name)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	listed := map[string]bool{}
	if err := WalkCacheEntries(gitDir, func(name string, entry fs.DirEntry) error {
		if !entry.IsDir() {
			listed[name] = true
		}
		return nil
	}); err != nil {
		return nil, err
	}
	err := filepath.WalkDir(filepath.Join(gitDir, "refs"), func(file string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(gitDir, file)
		if err != nil {
			return err
		}
		if name := filepath.ToSlash(relative); !listed[name] {
			unlisted = append(unlisted, name)
		}
		return nil
	})
	return unlisted, err
}

// historySum is the sum HistoryDigest takes of the file at path, whose name in its git directory is
// name.
func historySum(file, name string, hashSize int) (string, error) {
	if !IsPackEntry(name) {
		body, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return RefSum(body), nil
	}
	opened, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = opened.Close()
	}()
	info, err := opened.Stat()
	if err != nil {
		return "", err
	}
	return TrailingSum(opened, info.Size(), hashSize)
}
