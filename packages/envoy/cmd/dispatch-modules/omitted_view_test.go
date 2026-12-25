package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

type omittedEntryFS struct {
	base    fs.FS
	aliases map[string]struct{}
	dirs    map[string]fs.FileInfo
	entries map[string][]fs.DirEntry
	mu      sync.Mutex
	denied  map[string]error
}

func newOmittedEntryFS(base fs.FS, metadata string) (*omittedEntryFS, error) {
	if metadata == "" {
		return nil, errors.New("MODULE_ORDER_SKIPPED_ALIASES is required")
	}
	var aliases []string
	if err := json.Unmarshal([]byte(metadata), &aliases); err != nil {
		return nil, fmt.Errorf("read skipped source aliases: %w", err)
	}
	if aliases == nil {
		return nil, errors.New("skipped source aliases must be a JSON array")
	}
	slices.Sort(aliases)
	for i, alias := range aliases {
		if !fs.ValidPath(alias) || !strings.HasPrefix(alias, tables.EnvoyTree+"/") || strings.ContainsAny(alias, "\\\x00") {
			return nil, fmt.Errorf("invalid skipped source alias %q", alias)
		}
		if i > 0 && alias == aliases[i-1] {
			return nil, fmt.Errorf("duplicate skipped source alias %q", alias)
		}
	}
	view := &omittedEntryFS{
		base: base, aliases: make(map[string]struct{}, len(aliases)),
		dirs: map[string]fs.FileInfo{}, entries: map[string][]fs.DirEntry{}, denied: map[string]error{},
	}
	for _, alias := range aliases {
		for ancestor := path.Dir(alias); ancestor != "."; ancestor = path.Dir(ancestor) {
			if _, exists := view.aliases[ancestor]; exists {
				return nil, fmt.Errorf("skipped source aliases %q and %q overlap", ancestor, alias)
			}
		}
		view.aliases[alias] = struct{}{}
	}
	listings := map[string][]fs.DirEntry{}
	for _, alias := range aliases {
		parent := "."
		for rest := alias; ; {
			element, remaining, more := strings.Cut(rest, "/")
			name := element
			if parent != "." {
				name = parent + "/" + element
			}
			var entry fs.DirEntry
			if _, synthetic := view.dirs[parent]; !synthetic {
				entries, cached := listings[parent]
				if !cached {
					var err error
					entries, err = fs.ReadDir(base, parent)
					if err != nil {
						return nil, fmt.Errorf("inspect parent of omitted directory alias %q: %w", alias, err)
					}
					listings[parent] = entries
				}
				index, found := slices.BinarySearchFunc(entries, element, func(entry fs.DirEntry, name string) int {
					return strings.Compare(entry.Name(), name)
				})
				if found {
					entry = entries[index]
				}
			}
			if !more {
				if entry != nil {
					return nil, fmt.Errorf("omitted directory alias %q collides with materialized entry %q", alias, name)
				}
				view.entries[parent] = append(view.entries[parent], omittedEntryInfo{name: element, mode: fs.ModeSymlink | 0o777})
				break
			}
			if entry != nil {
				if !entry.IsDir() {
					return nil, fmt.Errorf("omitted directory alias %q has a materialized non-directory ancestor %q", alias, name)
				}
			} else if _, exists := view.dirs[name]; !exists {
				info := omittedEntryInfo{name: element, mode: fs.ModeDir | 0o555}
				view.dirs[name] = info
				view.entries[parent] = append(view.entries[parent], info)
			}
			parent, rest = name, remaining
		}
	}
	for _, entries := range view.entries {
		slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	}
	return view, nil
}

func (v *omittedEntryFS) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	names := make([]string, 0, len(v.denied))
	for name := range v.denied {
		names = append(names, name)
	}
	slices.Sort(names)
	problems := make([]error, len(names))
	for i, name := range names {
		problems[i] = v.denied[name]
	}
	return errors.Join(problems...)
}

func (v *omittedEntryFS) incomplete(op, name, alias, reason string) error {
	v.mu.Lock()
	problem := v.denied[name]
	if problem == nil {
		problem = fmt.Errorf("incomplete input: %s %q at %q", reason, alias, name)
		v.denied[name] = problem
	}
	v.mu.Unlock()
	return &fs.PathError{Op: op, Path: name, Err: problem}
}

func (v *omittedEntryFS) access(op, name string, follow bool) error {
	if !fs.ValidPath(name) {
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	for ancestor := name; ancestor != "."; ancestor = path.Dir(ancestor) {
		if _, alias := v.aliases[ancestor]; alias {
			if follow && ancestor == name {
				return nil
			}
			return v.incomplete(op, name, ancestor, "cannot read omitted directory alias")
		}
	}
	return nil
}

func (v *omittedEntryFS) Open(name string) (fs.File, error) {
	if err := v.access("open", name, false); err != nil {
		return nil, err
	}
	if _, merged := v.entries[name]; !merged {
		return v.base.Open(name)
	}
	entries, err := v.ReadDir(name)
	if err != nil {
		return nil, err
	}
	info, err := v.Stat(name)
	if err != nil {
		return nil, err
	}
	return &omittedDirectory{name: name, info: info, entries: entries}, nil
}

func (v *omittedEntryFS) Stat(name string) (fs.FileInfo, error) {
	if err := v.access("stat", name, true); err != nil {
		return nil, err
	}
	if _, alias := v.aliases[name]; alias {
		return omittedEntryInfo{name: path.Base(name), mode: fs.ModeDir | 0o555}, nil
	}
	if info, synthetic := v.dirs[name]; synthetic {
		return info, nil
	}
	return fs.Stat(v.base, name)
}

func (v *omittedEntryFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := v.access("readdir", name, false); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(v.base, name)
	if err != nil {
		if _, synthetic := v.dirs[name]; !synthetic || !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	added := v.entries[name]
	if len(added) == 0 {
		return entries, nil
	}
	merged := make([]fs.DirEntry, 0, len(entries)+len(added))
	for i, j := 0, 0; i < len(entries) || j < len(added); {
		switch {
		case i == len(entries):
			merged = append(merged, added[j:]...)
			return merged, nil
		case j == len(added):
			merged = append(merged, entries[i:]...)
			return merged, nil
		case entries[i].Name() < added[j].Name():
			merged = append(merged, entries[i])
			i++
		case entries[i].Name() > added[j].Name():
			merged = append(merged, added[j])
			j++
		default:
			collision := path.Join(name, added[j].Name())
			return nil, v.incomplete("readdir", collision, collision, "materialized entry collides with omitted entry")
		}
	}
	return merged, nil
}

func (v *omittedEntryFS) ReadFile(name string) ([]byte, error) {
	if err := v.access("read", name, false); err != nil {
		return nil, err
	}
	if _, synthetic := v.dirs[name]; synthetic {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	return fs.ReadFile(v.base, name)
}

type omittedEntryInfo struct {
	name string
	mode fs.FileMode
}

func (i omittedEntryInfo) Name() string               { return i.name }
func (i omittedEntryInfo) Size() int64                { return 0 }
func (i omittedEntryInfo) Mode() fs.FileMode          { return i.mode }
func (i omittedEntryInfo) ModTime() time.Time         { return time.Time{} }
func (i omittedEntryInfo) IsDir() bool                { return i.mode.IsDir() }
func (i omittedEntryInfo) Sys() any                   { return nil }
func (i omittedEntryInfo) Type() fs.FileMode          { return i.mode.Type() }
func (i omittedEntryInfo) Info() (fs.FileInfo, error) { return i, nil }

type omittedDirectory struct {
	name    string
	info    fs.FileInfo
	entries []fs.DirEntry
	offset  int
	closed  bool
}

func (d *omittedDirectory) Stat() (fs.FileInfo, error) {
	if d.closed {
		return nil, &fs.PathError{Op: "stat", Path: d.name, Err: fs.ErrClosed}
	}
	return d.info, nil
}

func (d *omittedDirectory) Read([]byte) (int, error) {
	err := fs.ErrInvalid
	if d.closed {
		err = fs.ErrClosed
	}
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: err}
}

func (d *omittedDirectory) Close() error {
	if d.closed {
		return &fs.PathError{Op: "close", Path: d.name, Err: fs.ErrClosed}
	}
	d.closed = true
	return nil
}

func (d *omittedDirectory) ReadDir(n int) ([]fs.DirEntry, error) {
	if d.closed {
		return nil, &fs.PathError{Op: "readdir", Path: d.name, Err: fs.ErrClosed}
	}
	if n <= 0 {
		entries := d.entries[d.offset:]
		d.offset = len(d.entries)
		return entries, nil
	}
	if d.offset == len(d.entries) {
		return nil, io.EOF
	}
	end := len(d.entries)
	if n < end-d.offset {
		end = d.offset + n
	}
	entries := d.entries[d.offset:end]
	d.offset = end
	return entries, nil
}

func checkWithOmittedEntries(repo repository, metadata string, out io.Writer) error {
	view, err := newOmittedEntryFS(repo.fsys, metadata)
	if err != nil {
		return err
	}
	repo.fsys = view
	_, checkErr := checkRepository(repo, false, out)
	return errors.Join(checkErr, view.Err())
}
