package issuer

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

func discoverySocketDirectory(path string) (os.FileInfo, error) {
	root, err := os.Lstat(string(filepath.Separator))
	if err != nil {
		return nil, fmt.Errorf("read the filesystem root: %w", err)
	}
	rootOwner, ok := root.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("the filesystem root has unknown ownership")
	}
	var parent os.FileInfo
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, fmt.Errorf("read the discovery socket directory %s: %w", dir, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("the discovery socket directory %s must be a directory, not a symlink or another file", dir)
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil, fmt.Errorf("the discovery socket directory %s has unknown ownership", dir)
		}
		if parent == nil {
			if int(owner.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
				return nil, fmt.Errorf("the discovery socket parent %s must be owned by issuer uid %d and writable by no group or other user", dir, os.Geteuid())
			}
			parent = info
		} else if (owner.Uid != 0 && owner.Uid != rootOwner.Uid && int(owner.Uid) != os.Geteuid()) ||
			(info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return nil, fmt.Errorf("the discovery socket ancestor %s can be replaced by another user", dir)
		}
		if dir == filepath.Dir(dir) {
			return parent, nil
		}
	}
}

func listenDiscoverySocket(path string, privatePaths []string) (net.Listener, error) {
	parent, err := discoverySocketDirectory(path)
	if err != nil {
		return nil, err
	}
	for _, private := range privatePaths {
		info, err := os.Stat(filepath.Dir(private))
		if err != nil {
			return nil, fmt.Errorf("read the private issuer directory of %s: %w", private, err)
		}
		if os.SameFile(parent, info) {
			return nil, fmt.Errorf("the discovery socket directory %s must be separate from the session socket and token directories", filepath.Dir(path))
		}
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(owner.Uid) != os.Geteuid() {
			return nil, fmt.Errorf("the discovery socket %s must be owned by issuer uid %d before replacement", path, os.Geteuid())
		}
	}
	return listenSocket(path)
}
