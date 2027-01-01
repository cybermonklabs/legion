package holdnative

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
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
	path, err := s.path(name)
	if err != nil {
		return "", err
	}
	written, err := s.publish(ctx, path, value)
	switch {
	case errors.Is(err, os.ErrExist):
		return "", fmt.Errorf("the signing key already has its first version; nothing was written: %w", seed.ErrRefused)
	case written && err != nil:
		return "1", fmt.Errorf("version 1 was written but %w", err)
	case err != nil:
		return "", err
	}
	return "1", nil
}

// publish writes value to path, a new file of the private directory, and says whether it did. It
// refuses a path that exists with os.ErrExist.
func (s fileKeys) publish(ctx context.Context, path string, value []byte) (written bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	file, err := os.CreateTemp(s.dir, ".key-")
	if err != nil {
		return false, err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if _, err := file.Write(value); err != nil {
		_ = file.Close()
		return false, err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return false, err
	}
	if err := file.Close(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Link publishes a complete file and refuses an existing one atomically, including when another
	// keygen races this one.
	if err := os.Link(temporary, path); err != nil {
		return false, err
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return true, fmt.Errorf("its directory could not be opened for sync: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return true, fmt.Errorf("its directory sync failed: %w", err)
	}
	return true, nil
}

// annotationsFile holds the nth write of the annotations of the key at path. The number is the
// write's etag, so publish refuses a write whose etag another write already followed.
func annotationsFile(path string, n int) string { return fmt.Sprintf("%s.annotations.%d", path, n) }

func (s fileKeys) Annotations(ctx context.Context, name string) (seed.Annotations, error) {
	path, err := s.path(name)
	if err != nil {
		return seed.Annotations{}, err
	}
	held := seed.Annotations{ETag: "0"}
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return seed.Annotations{}, err
		}
		data, err := os.ReadFile(annotationsFile(path, n))
		if errors.Is(err, os.ErrNotExist) {
			return held, nil
		}
		if err != nil {
			return seed.Annotations{}, err
		}
		held = seed.Annotations{ETag: strconv.Itoa(n)}
		if err := json.Unmarshal(data, &held.Values); err != nil {
			return seed.Annotations{}, fmt.Errorf("the signing key's annotations: %w", err)
		}
	}
}

func (s fileKeys) SetAnnotations(ctx context.Context, name string, a seed.Annotations) error {
	path, err := s.path(name)
	if err != nil {
		return err
	}
	last, err := strconv.Atoi(a.ETag)
	if err != nil {
		return fmt.Errorf("the etag is no read's: %w", err)
	}
	data, err := json.Marshal(a.Values)
	if err != nil {
		return err
	}
	_, err = s.publish(ctx, annotationsFile(path, last+1), data)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("the signing key's annotations changed since etag %s: %w", a.ETag, seed.ErrRefused)
	}
	return err
}

func (s fileKeys) HoldsFirst(ctx context.Context, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path, err := s.path(name)
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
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
