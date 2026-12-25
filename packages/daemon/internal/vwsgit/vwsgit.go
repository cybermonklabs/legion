// Package vwsgit keeps Git's index caches consistent with a mounted base tree and its overlay record.
package vwsgit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Run gives Git stdin and returns its standard output unmodified.
type Run func(ctx context.Context, stdin string, args ...string) ([]byte, error)

// Changes reads the overlay's current record.
type Changes func(context.Context) ([]Change, error)

// Change is one lattice.vws.v1 ChangeEntry, with its byte paths kept as Go strings.
type Change struct {
	Path     string
	Kind     int32
	Redirect string
}

// UntrackedMode selects how Git reports untracked files. The zero value uses Git's configuration.
type UntrackedMode string

const (
	UntrackedNormal UntrackedMode = "normal"
	UntrackedAll    UntrackedMode = "all"
	UntrackedNone   UntrackedMode = "no"
)

// Workspace identifies a linked worktree, its mounted base commit and the current guest.
type Workspace struct {
	Dir, GitDir, Base, BootID string
	Git                       Run
	Record                    Changes
	Untracked                 UntrackedMode
}

const (
	baseMarker = "legion-vws-base"
	stateFile  = "legion-vws-git"
	stateLock  = "legion-vws-git.lock"
)

const (
	kindFile int32 = iota + 1
	kindExec
	kindSymlink
	kindDir
	kindWhiteout
	kindOpaque
	kindRedirect
)

type paths map[string]struct{}

func (p paths) add(path string) { p[path] = struct{}{} }

func (p paths) has(path string) bool {
	_, ok := p[path]
	return ok
}

func (p paths) covers(path string) bool {
	if p.has(path) {
		return true
	}
	for i := strings.IndexByte(path, '/'); i >= 0; {
		if p.has(path[:i+1]) {
			return true
		}
		next := strings.IndexByte(path[i+1:], '/')
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return false
}

func (p paths) containsAll(other paths) bool {
	for path := range other {
		if !p.has(path) {
			return false
		}
	}
	return true
}

type monitorState struct {
	Base, BootID, Token string
	LowerDirs           paths
	IndexChanges        paths
	Structure           map[string]Change
	Observed            paths
}

type invalidation struct {
	paths     paths
	structure map[string]Change
}

func (s *monitorState) invalidations(record []Change) invalidation {
	result := invalidation{make(paths, len(record)+len(s.IndexChanges)), make(map[string]Change)}
	maps.Copy(result.paths, s.IndexChanges)
	cone := func(path string) {
		result.paths.add(path)
		result.paths.add(path + "/")
	}
	for _, change := range record {
		path := change.Path
		switch change.Kind {
		case kindDir:
			if !s.LowerDirs.has(path) || s.IndexChanges.has(path) {
				result.paths.add(path)
			}
		case kindWhiteout, kindOpaque, kindRedirect:
			result.structure[path] = change
			cone(path)
			if change.Kind == kindRedirect {
				cone(change.Redirect)
			}
		default:
			if s.LowerDirs.has(path) {
				result.structure[path] = change
				cone(path)
			} else {
				result.paths.add(path)
			}
		}
	}
	return result
}

// Seed seeds an index prepared by Git, records the mounted base and returns the
// unchanged attribute and ignore paths Git can still read on a cache hit.
func Seed(ctx context.Context, w Workspace) ([]string, error) {
	if base, err := LoadBase(w.GitDir); err == nil && base != w.Base {
		return nil, fmt.Errorf("virtual Git base changed from %s to %s", base, w.Base)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var warm []string
	err := update(ctx, w, &warm)
	return warm, err
}

// Prepare repairs stale caches and clears stat data before Git reads the working tree.
// Git then checks contents for paths first reported during its own monitor query,
// including when it falls back after the hook refuses that query.
func Prepare(ctx context.Context, w Workspace) error {
	return update(ctx, w, nil)
}

// Query writes a Git fsmonitor v2 reply containing a token and NUL-terminated paths.
func Query(ctx context.Context, w Workspace, token string, out io.Writer) error {
	if err := validateWorkspace(w); err != nil {
		return err
	}
	lock, err := lockState(w.GitDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := readState(w.GitDir)
	if err != nil {
		return err
	}
	if !state.matches(w, token) {
		return fmt.Errorf("stale virtual Git monitor token")
	}
	record, err := readRecord(ctx, w)
	if err != nil {
		return err
	}
	changes := state.invalidations(record)
	if !maps.Equal(changes.structure, state.Structure) || !changes.paths.containsAll(state.Observed) {
		return fmt.Errorf("virtual Git overlay moved behind its cached record")
	}
	if !maps.Equal(changes.paths, state.Observed) {
		state.Observed = changes.paths
		if err := writeState(w.GitDir, state); err != nil {
			return err
		}
	}
	result := append([]byte(state.Token), 0)
	for _, path := range slices.Sorted(maps.Keys(changes.paths)) {
		result = append(result, path...)
		result = append(result, 0)
	}
	n, err := out.Write(result)
	if err == nil && n != len(result) {
		return io.ErrShortWrite
	}
	return err
}

// LoadBase reads the mounted base saved after seeding, or reports os.ErrNotExist for a missing marker.
func LoadBase(gitDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(gitDir, baseMarker))
	if errors.Is(err, os.ErrNotExist) {
		return "", os.ErrNotExist
	}
	if err != nil {
		return "", err
	}
	base := strings.TrimSuffix(string(data), "\n")
	if !hexString(base, 40) {
		return "", fmt.Errorf("invalid virtual Git base marker")
	}
	return base, nil
}

func validateWorkspace(w Workspace) error {
	if !filepath.IsAbs(w.Dir) || !filepath.IsAbs(w.GitDir) || !hexString(w.Base, 40) || w.BootID == "" || w.Record == nil {
		return fmt.Errorf("incomplete virtual Git workspace")
	}
	return nil
}

func update(ctx context.Context, w Workspace, warm *[]string) error {
	if err := validateWorkspace(w); err != nil {
		return err
	}
	if w.Git == nil {
		return fmt.Errorf("no Git runner to prepare the virtual index")
	}
	indexLock, err := lockIndex(w.GitDir)
	if err != nil {
		return err
	}
	defer indexLock.close()
	lock, err := lockState(w.GitDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	index, err := indexLock.read()
	if err != nil {
		return fmt.Errorf("read virtual Git index: %w", err)
	}
	record, err := readRecord(ctx, w)
	if err != nil {
		return err
	}
	state, err := readState(w.GitDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	mode := w.Untracked
	var config map[string]string
	if mode == "" {
		config, err = readConfig(ctx, w)
		if err != nil {
			return err
		}
		switch configured := UntrackedMode(config["status.showuntrackedfiles"]); configured {
		case UntrackedAll, UntrackedNone:
			mode = configured
		default:
			mode = UntrackedNormal
		}
	}
	stale := warm != nil || !state.matches(w, monitorToken(index.extension("FSMN"), len(index.entries))) ||
		(mode != UntrackedNone && !matchesUntrackedCache(w.Dir, index.extension("UNTR"), mode))
	if !stale {
		changes := state.invalidations(record)
		stale = !maps.Equal(changes.structure, state.Structure) || !changes.paths.containsAll(state.Observed)
	}
	changed := index.clearStat()
	if !stale {
		if changed {
			return indexLock.commit(index.encode(false))
		}
		return nil
	}
	tree, err := readTree(ctx, w)
	if err != nil {
		return err
	}
	state, extensions, err := seedCaches(ctx, w, tree, index, record, config, mode)
	if err != nil {
		return err
	}
	if err := writeState(w.GitDir, state); err != nil {
		return err
	}
	if err := indexLock.commit(index.encode(true, extensions...)); err != nil {
		return err
	}
	if warm != nil {
		if err := replaceFile(w.GitDir, baseMarker, func(f io.Writer) error {
			_, err := io.WriteString(f, w.Base+"\n")
			return err
		}); err != nil {
			return err
		}
		if mode != UntrackedNone {
			*warm = slices.DeleteFunc(tree.metadata, state.Observed.covers)
		}
	}
	return nil
}

func readRecord(ctx context.Context, w Workspace) ([]Change, error) {
	record, err := w.Record(ctx)
	if err != nil {
		return nil, fmt.Errorf("read virtual Git overlay record: %w", err)
	}
	out := make([]Change, 0, len(record))
	seen := make(paths, len(record))
	for _, change := range record {
		path := change.Path
		if !relativePath(path) || change.Kind < kindFile || change.Kind > kindRedirect || seen.has(path) {
			return nil, fmt.Errorf("invalid virtual Git overlay change %q (kind %d)", path, change.Kind)
		}
		seen.add(path)
		if change.Kind == kindRedirect {
			if !relativePath(change.Redirect) || internalPath(change.Redirect) || change.Redirect == path {
				return nil, fmt.Errorf("invalid overlay redirect from %q to %q", path, change.Redirect)
			}
		} else if change.Redirect != "" {
			return nil, fmt.Errorf("unexpected redirect on overlay path %q", path)
		}
		if !internalPath(path) {
			out = append(out, change)
		}
	}
	return out, nil
}

func relativePath(path string) bool {
	if strings.IndexByte(path, 0) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func internalPath(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return first == ".git" || first == ".jj"
}

func hexString(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

func newToken() string {
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	return "vws:" + hex.EncodeToString(nonce[:])
}

func (s *monitorState) matches(w Workspace, token string) bool {
	return s != nil && s.Base == w.Base && s.BootID == w.BootID && s.Token == token
}

func lockState(gitDir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(gitDir, stateLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock virtual Git monitor state: %w", err)
	}
	return f, nil
}

func readState(gitDir string) (*monitorState, error) {
	data, err := os.ReadFile(filepath.Join(gitDir, stateFile))
	if err != nil {
		return nil, err
	}
	var state monitorState
	decoder := gob.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&state); err != nil {
		return nil, fmt.Errorf("read virtual Git monitor state: %w", err)
	}
	nonce, ok := strings.CutPrefix(state.Token, "vws:")
	if !ok || !hexString(nonce, 32) {
		return nil, fmt.Errorf("invalid virtual Git monitor state token")
	}
	for _, set := range []paths{state.LowerDirs, state.IndexChanges, state.Observed} {
		for path := range set {
			if path = strings.TrimSuffix(path, "/"); !relativePath(path) || internalPath(path) {
				return nil, fmt.Errorf("invalid virtual Git monitor state path %q", path)
			}
		}
	}
	return &state, nil
}

func writeState(gitDir string, state *monitorState) error {
	return replaceFile(gitDir, stateFile, func(f io.Writer) error {
		return gob.NewEncoder(f).Encode(state)
	})
}

func replaceFile(dir, name string, write func(io.Writer) error) error {
	f, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := write(f); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}
