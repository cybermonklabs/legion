// Package volumetar unpacks a tar stream of a Legion volume into a directory, safely: no entry
// writes outside the directory, by its name, a link or a link in its path, and no entry makes a
// device. The move of a project off the Agent Sandbox runtime unpacks an old disk's copy with it in
// the daemon, and the controller actor's launcher unpacks the controller's copy into its volume.
package volumetar

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
)

// Summary is what one stream held.
type Summary struct {
	// SHA256 is the digest of every byte of the stream, the tar's end blocks too.
	SHA256 string
	// Bytes is the length of the stream.
	Bytes int64
	// Files is the number of regular files the stream held.
	Files int
	// Newest is the newest modification time of any entry, and NewestPath its name.
	Newest     time.Time
	NewestPath string
	// Skipped names the entries that it did not make: devices, FIFOs and other special files.
	Skipped []string
}

// Name answers the clean relative name of a tar entry, or an error for a name that leaves the
// directory: an absolute name, or one with a ".." element. "." is the directory itself.
func Name(name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("the tar entry %q has no relative name", name)
	}
	for element := range strings.SplitSeq(name, "/") {
		if element == ".." {
			return "", fmt.Errorf("the tar entry %q leaves its directory", name)
		}
	}
	return path.Clean(name), nil
}

type counting struct {
	r io.Reader
	n int64
}

func (c *counting) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// Extract unpacks the tar stream r into dir, which must exist. An entry replaces a file or a link
// that dir holds at its name, not a directory. Regular files keep their permission bits and
// modification times, and are synced to the disk before Extract answers. Hard links are made only
// to an entry inside dir; symbolic links are made as they are, and no later entry is written
// through one that leads outside dir. It reads r to its end, so Summary.SHA256 digests the whole
// stream.
func Extract(r io.Reader, dir string) (Summary, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Summary{}, err
	}
	defer root.Close()
	digest := sha256.New()
	counted := &counting{r: io.TeeReader(r, digest)}
	reader := tar.NewReader(counted)
	var summary Summary
	var written []string
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return summary, fmt.Errorf("read the tar stream: %w", err)
		}
		name, err := Name(header.Name)
		if err != nil {
			return summary, err
		}
		if header.ModTime.After(summary.Newest) {
			summary.Newest, summary.NewestPath = header.ModTime, name
		}
		if name == "." {
			continue
		}
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return summary, fmt.Errorf("make the directory of %s: %w", name, err)
			}
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o700); err != nil {
				return summary, fmt.Errorf("make %s: %w", name, err)
			}
			if err := root.Chmod(name, fs.FileMode(header.Mode)&fs.ModePerm|0o700); err != nil {
				return summary, err
			}
		case tar.TypeReg:
			if err := writeFile(root, name, fs.FileMode(header.Mode)&fs.ModePerm, header.ModTime, reader); err != nil {
				return summary, err
			}
			summary.Files++
			written = append(written, name)
		case tar.TypeSymlink:
			if err := clear(root, name); err != nil {
				return summary, err
			}
			if err := root.Symlink(header.Linkname, name); err != nil {
				return summary, fmt.Errorf("make the link %s: %w", name, err)
			}
		case tar.TypeLink:
			target, err := Name(header.Linkname)
			if err != nil || target == "." {
				return summary, fmt.Errorf("the hard link %s leads to %q, outside its directory", name, header.Linkname)
			}
			if err := clear(root, name); err != nil {
				return summary, err
			}
			if err := root.Link(target, name); err != nil {
				return summary, fmt.Errorf("make the hard link %s: %w", name, err)
			}
		default:
			summary.Skipped = append(summary.Skipped, name)
		}
	}
	if _, err := io.Copy(io.Discard, counted); err != nil {
		return summary, fmt.Errorf("read the tar stream's end: %w", err)
	}
	summary.SHA256, summary.Bytes = hex.EncodeToString(digest.Sum(nil)), counted.n
	return summary, syncDirs(root, written)
}

// clear removes a file or link at name, and refuses a directory.
func clear(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.IsDir():
		return fmt.Errorf("the tar entry %s would replace a directory", name)
	}
	return root.Remove(name)
}

func writeFile(root *os.Root, name string, mode fs.FileMode, modified time.Time, body io.Reader) error {
	temporary := path.Join(path.Dir(name), ".volumetar-"+path.Base(name))
	_ = root.Remove(temporary)
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	_, err = io.Copy(file, body)
	err = errors.Join(err, file.Chmod(mode), file.Sync(), file.Close())
	if err == nil {
		err = root.Chtimes(temporary, modified, modified)
	}
	if err == nil {
		if err = clear(root, name); err == nil {
			err = root.Rename(temporary, name)
		}
	}
	if err != nil {
		_ = root.Remove(temporary)
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

// syncDirs syncs each directory that holds a written file, so the renames are on the disk too.
func syncDirs(root *os.Root, written []string) error {
	seen := map[string]bool{".": true}
	dirs := []string{"."}
	for _, name := range written {
		if dir := path.Dir(name); !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		handle, err := root.Open(dir)
		if err != nil {
			return err
		}
		err = errors.Join(handle.Sync(), handle.Close())
		if err != nil {
			return fmt.Errorf("sync %s: %w", dir, err)
		}
	}
	return nil
}
