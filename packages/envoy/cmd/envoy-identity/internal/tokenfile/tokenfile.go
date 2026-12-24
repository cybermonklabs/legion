// Package tokenfile writes the token files of envoy-identity and keeps them current. A token file
// is read by a service of its own (natscred.ServiceFile) or by a session's client, each of which
// reads it again before each use, so a writer replaces the whole file by a rename in its own
// directory: a reader sees the old token or the new one, never a write half done, and a directory
// that another container binds keeps its inode. A writer never makes, removes or replaces a
// directory, and a failed write leaves the old token in place.
package tokenfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	temporaryPrefix = ".tokenfile-"
	retryAfter      = 30 * time.Second
	shortestLife    = 6 * time.Second
)

// Write puts data in path: it makes a temporary file in path's own directory with exclusive
// create, sets mode, writes data, syncs the file, renames it over path and syncs the directory.
// Where any step fails it removes the temporary file and path keeps the token it held.
func Write(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	temporary, err := os.CreateTemp(dir, temporaryPrefix+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	err = temporary.Chmod(mode)
	if err == nil {
		_, err = temporary.Write(data)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temporary.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temporary.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// RemoveStale removes from path's directory each temporary file that a Write of path left there,
// as a writer stopped in the middle of one does, and nothing else: a directory can hold the tokens
// of several writers, and another writer's temporary file may be one it is writing now.
func RemoveStale(path string) error {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	prefix := temporaryPrefix + filepath.Base(path) + "-"
	var errs []error
	for _, entry := range entries {
		if random, ok := strings.CutPrefix(entry.Name(), prefix); ok && random != "" && strings.Trim(random, "0123456789") == "" {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Keep removes the stale temporary files of path, then writes the token mint gives
// into path at once, and again each time a sixth of the lifetime mint gave with the last token
// has passed, until ctx ends. A failed mint or write is tried again 30 seconds later and leaves
// the old token in place. Each write logs one line holding "token written", and each failure one
// holding "token not written". It answers nil once ctx ends, and an error only where it cannot
// read path's directory at its start.
func Keep(ctx context.Context, path string, mode os.FileMode, mint func(context.Context) ([]byte, time.Duration, error), logf func(format string, args ...any)) error {
	return KeepOn(ctx, clock.Real(), path, mode, mint, logf)
}

// KeepOn is Keep with its waits on c.
func KeepOn(ctx context.Context, c clock.Clock, path string, mode os.FileMode, mint func(context.Context) ([]byte, time.Duration, error), logf func(format string, args ...any)) error {
	return keep(ctx, c, path, mode, mint, logf)
}

func keep(ctx context.Context, c clock.Clock, path string, mode os.FileMode, mint func(context.Context) ([]byte, time.Duration, error), logf func(format string, args ...any)) error {
	if err := RemoveStale(path); err != nil {
		return err
	}
	for {
		wait := retryAfter
		data, lifetime, err := mint(ctx)
		if err == nil && lifetime < shortestLife {
			err = fmt.Errorf("the token lives %v, shorter than the %v a renewal at a sixth of its life needs", lifetime, shortestLife)
		}
		if err == nil {
			err = Write(path, data, mode)
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			wait = lifetime / 6
			logf("token written to %s, valid until %s; the next in %v", path, c.Now().Add(lifetime).UTC().Format(time.RFC3339), wait)
		default:
			logf("token not written to %s: %v; trying again in %v", path, err, retryAfter)
		}
		if c.Sleep(ctx, wait) != nil {
			return nil
		}
	}
}
