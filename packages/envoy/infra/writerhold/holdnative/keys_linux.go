package holdnative

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/infra/writerhold"
)

// Keys opens the run's file-backed signing-key store, directly usable by NewDeps.
// keygen still chooses and encodes the Ed25519 seed; this store preserves its bytes.
// There is one immutable version, "1", per name, including across repeated opens.
func (r *Run) Keys(ctx context.Context) (writerhold.KeyStore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return fileKeys{dir: filepath.Join(r.dir, "keys")}, nil
}

type fileKeys struct{ dir string }

var _ writerhold.KeyStore = fileKeys{}

func (s fileKeys) path(name string) (string, error) {
	if name == "" {
		return "", errors.New("a signing key needs a nonempty name")
	}
	// Cloud-style names contain slashes. Hash the name, not the key; no part of
	// an arbitrary name can address a file outside this private directory.
	return filepath.Join(s.dir, fmt.Sprintf("%x", sha256.Sum256([]byte(name)))), nil
}

func (s fileKeys) Put(ctx context.Context, name string, value []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := s.path(name)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(s.dir, ".key-")
	if err != nil {
		return "", err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if _, err := file.Write(value); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Link publishes a complete file and refuses an existing first version
	// atomically, including when another keygen races this one.
	if err := os.Link(temporary, path); errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("the signing key already has its first version; nothing was written: %w", seed.ErrRefused)
	} else if err != nil {
		return "", err
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return "1", fmt.Errorf("version 1 was written but its directory could not be opened for sync: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return "1", fmt.Errorf("version 1 was written but its directory sync failed: %w", err)
	}
	return "1", nil
}

func (s fileKeys) Current(ctx context.Context, name string) (string, []byte, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	path, err := s.path(name)
	if err != nil {
		return "", nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, fmt.Errorf("the signing key has no first version: %w", seed.ErrNotServed)
	}
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", nil, errors.New("the signing key is not a private regular file")
	}
	value, err := io.ReadAll(contextReader{ctx: ctx, r: file})
	if err != nil {
		clear(value)
		return "", nil, err
	}
	return "1", value, nil
}
