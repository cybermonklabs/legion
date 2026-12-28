package eventstoretest

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/infra/eventstore"
)

// StoreDirs are the directories under the stores' root of each server Build starts.
func StoreDirs() []string {
	dirs := []string{SourceDir}
	for id := 1; id <= eventstore.KeeperReplicas; id++ {
		dirs = append(dirs, KeeperDir(id))
	}
	return append(dirs, ReplicaDir(1))
}

// Archive writes AppliedFile and each server's data directory under root to w as a tar archive,
// without the configuration a server writes from its files at each start.
func Archive(root string, w io.Writer) error {
	archive := tar.NewWriter(w)
	if err := archiveFile(archive, root, AppliedFile); err != nil {
		return err
	}
	for _, dir := range StoreDirs() {
		err := filepath.WalkDir(filepath.Join(root, dir, "data"), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "preprocessed_configs" {
				return filepath.SkipDir
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			return archiveFile(archive, root, name)
		})
		if err != nil {
			return err
		}
	}
	return archive.Close()
}

func archiveFile(archive *tar.Writer, root, name string) error {
	path := filepath.Join(root, name)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	link := ""
	if info.Mode()&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(path); err != nil {
			return err
		}
	}
	header, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	header.Name = filepath.ToSlash(name)
	header.Uname, header.Gname = "", ""
	if err := archive.WriteHeader(header); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(archive, file)
	return err
}

// Extract writes the archive Archive wrote under root, keeping each file's mode and modification
// time.
func Extract(r io.Reader, root string) error {
	archive := tar.NewReader(r)
	var dirs []*tar.Header
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := filepath.FromSlash(header.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the stores' archive holds %q, which is not under its root", header.Name)
		}
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, header)
			continue
		case tar.TypeSymlink:
			if err := os.Symlink(header.Linkname, path); err != nil {
				return err
			}
			continue
		case tar.TypeReg:
			file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(header.Mode).Perm())
			if err != nil {
				return err
			}
			_, err = io.Copy(file, archive)
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("the stores' archive holds %q of type %c, which Archive writes no file of", header.Name, header.Typeflag)
		}
		if err := os.Chtimes(path, header.ModTime, header.ModTime); err != nil {
			return err
		}
	}
	slices.Reverse(dirs)
	for _, header := range dirs {
		path := filepath.Join(root, filepath.FromSlash(header.Name))
		if err := os.Chmod(path, fs.FileMode(header.Mode).Perm()); err != nil {
			return err
		}
		if err := os.Chtimes(path, header.ModTime, header.ModTime); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(root, AppliedFile)); err != nil {
		return fmt.Errorf("the stores' archive holds no %s: %w", AppliedFile, err)
	}
	return nil
}
