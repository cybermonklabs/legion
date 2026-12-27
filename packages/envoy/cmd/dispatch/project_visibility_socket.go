package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
)

func projectVisibilityTransport(ordinary, visibility http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if address, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && address.Network() == "unix" {
			visibility.ServeHTTP(w, r)
			return
		}
		ordinary.ServeHTTP(w, r)
	})
}

func protectedVisibilityParent(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%s must be a clean absolute path", projectVisibilitySocketSetting)
	}
	root, err := os.Lstat(string(filepath.Separator))
	if err != nil {
		return fmt.Errorf("read %s filesystem root: %w", projectVisibilitySocketSetting, err)
	}
	rootOwner, known := root.Sys().(*syscall.Stat_t)
	if !root.IsDir() || !known {
		return fmt.Errorf("%s filesystem root ownership is unknown", projectVisibilitySocketSetting)
	}
	parent := filepath.Dir(path)
	for directory := parent; ; directory = filepath.Dir(directory) {
		info, err := os.Lstat(directory)
		if err != nil {
			return fmt.Errorf("read %s parent: %w", projectVisibilitySocketSetting, err)
		}
		owner, known := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || !known {
			return fmt.Errorf("%s requires real parent directories of known ownership", projectVisibilitySocketSetting)
		}
		if directory == parent {
			if owner.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
				return fmt.Errorf("%s immediate parent must be owned by the Dispatch user and writable by no other user", projectVisibilitySocketSetting)
			}
		} else if (owner.Uid != 0 && owner.Uid != rootOwner.Uid && owner.Uid != uint32(os.Geteuid())) ||
			(info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("%s parent permits another user to replace its entries", projectVisibilitySocketSetting)
		}
		if directory == filepath.Dir(directory) {
			return nil
		}
	}
}

func listenProjectVisibility(path string) (net.Listener, error) {
	if err := protectedVisibilityParent(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		owner, known := info.Sys().(*syscall.Stat_t)
		if info.Mode()&os.ModeSocket == 0 || !known || owner.Uid != uint32(os.Geteuid()) {
			return nil, fmt.Errorf("%s replaces only a socket owned by the Dispatch user", projectVisibilitySocketSetting)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("replace %s socket: %w", projectVisibilitySocketSetting, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("read %s socket: %w", projectVisibilitySocketSetting, err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	owner, known := parent.Sys().(*syscall.Stat_t)
	if !known {
		_ = listener.Close()
		return nil, fmt.Errorf("%s parent ownership is unknown", projectVisibilitySocketSetting)
	}
	if err := os.Chown(path, -1, int(owner.Gid)); err != nil {
		_ = listener.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		_ = listener.Close()
		return nil, err
	}
	listener.SetUnlinkOnClose(false)
	info, err = os.Lstat(path)
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	return &visibilityListener{UnixListener: listener, path: path, info: info}, nil
}

type visibilityListener struct {
	*net.UnixListener
	path string
	info os.FileInfo
}

func (listener *visibilityListener) Close() error {
	closed := listener.UnixListener.Close()
	info, err := os.Lstat(listener.path)
	if errors.Is(err, fs.ErrNotExist) {
		return closed
	}
	if err != nil {
		return errors.Join(closed, err)
	}
	if os.SameFile(listener.info, info) {
		return errors.Join(closed, os.Remove(listener.path))
	}
	return closed
}
