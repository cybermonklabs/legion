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

const VerifiedHistoryHeader = "Legion-Verified-History"

type HistoryFile struct {
	Name string
	Sum  string
}

func HistoryDigest(files []HistoryFile) string {
	sorted := slices.SortedFunc(slices.Values(files), func(a, b HistoryFile) int { return strings.Compare(a.Name, b.Name) })
	sum := sha256.New()
	for _, file := range sorted {
		_, _ = fmt.Fprintf(sum, "%s %s\n", file.Name, file.Sum)
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil))
}

func RefSum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func IsPackEntry(name string) bool {
	return path.Dir(name) == "objects/pack"
}

func TrailingSum(file io.ReaderAt, size int64, hashSize int) (string, error) {
	if hashSize <= 0 || size < int64(hashSize) {
		return "", fmt.Errorf("%d bytes, too short to hold a checksum of %d bytes", size, hashSize)
	}
	sum := make([]byte, hashSize)
	if n, err := file.ReadAt(sum, size-int64(hashSize)); n < hashSize {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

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
