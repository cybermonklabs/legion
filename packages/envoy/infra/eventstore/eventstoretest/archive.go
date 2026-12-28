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
// time. Every file it writes, and every symbolic link's target, stays under root.
func Extract(r io.Reader, root string) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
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
		if err := dir.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := dir.MkdirAll(name, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, header)
			continue
		case tar.TypeSymlink:
			target := filepath.FromSlash(header.Linkname)
			if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) {
				return fmt.Errorf("the stores' archive holds a link %q to %q, which is not under its root", header.Name, header.Linkname)
			}
			if err := dir.Symlink(header.Linkname, name); err != nil {
				return err
			}
			continue
		case tar.TypeReg:
			file, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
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
			if err := dir.Chmod(name, fs.FileMode(header.Mode).Perm()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the stores' archive holds %q of type %c, which Archive writes no file of", header.Name, header.Typeflag)
		}
		if err := dir.Chtimes(name, header.ModTime, header.ModTime); err != nil {
			return err
		}
	}
	slices.Reverse(dirs)
	for _, header := range dirs {
		name := filepath.FromSlash(header.Name)
		if err := dir.Chmod(name, fs.FileMode(header.Mode).Perm()); err != nil {
			return err
		}
		if err := dir.Chtimes(name, header.ModTime, header.ModTime); err != nil {
			return err
		}
	}
	// Each link's target passed alone, but a link may lead through another (a -> ., b -> a/..), and
	// a member's name may reach the place os.Root wrote it through a link (a/../b with a -> .), so
	// the check follows every link the written tree holds, found by walking it rather than by the
	// archive's names, by the path a server's files take.
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Type()&fs.ModeSymlink == 0 {
			return err
		}
		name, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("the stores' archive holds a link %q that leads to no file it holds: %w", filepath.ToSlash(name), err)
		}
		if rel, err := filepath.Rel(base, target); err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("the stores' archive holds a link %q to %s, which is not under its root", filepath.ToSlash(name), target)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := dir.Stat(AppliedFile); err != nil {
		return fmt.Errorf("the stores' archive holds no %s: %w", AppliedFile, err)
	}
	return nil
}
