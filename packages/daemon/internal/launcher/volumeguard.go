package launcher

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
)

type usedPaths struct {
	paths   []string
	held    []string
	Refused []string
}

func readUsedPaths(procRoot string, under []string, own ...int) usedPaths {
	return readUsedPathsWithClock(procRoot, under, fault.ProcReadClock{}, own...)
}

func readUsedPathsWithClock(procRoot string, under []string, clock fault.ProcReadClock, own ...int) usedPaths {
	used := usedPaths{}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		used.Refused = append(used.Refused, fmt.Sprintf("%s: %v", procRoot, err))
		return used
	}
	lines := bufio.NewReaderSize(nil, procMapsReadBytes)
	for _, entry := range fault.ProcEntries(entries) {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || slices.Contains(own, pid) {
			continue
		}
		process := procProcess{dir: filepath.Join(procRoot, entry.Name()), under: under, lines: lines, clock: clock}
		process.read()
		used.paths = append(used.paths, process.paths...)
		used.held = append(used.held, process.held...)
		if process.refusal != "" {
			used.Refused = append(used.Refused, process.refusal)
		}
	}
	slices.Sort(used.paths)
	used.paths = slices.Compact(used.paths)
	slices.Sort(used.held)
	used.held = slices.Compact(used.held)
	return used
}

const (
	procMapsReadBytes = 4096
	procNamesBatch    = 256
)

func (u usedPaths) Covers(path string) bool {
	path = filepath.Clean(path)
	if _, held := slices.BinarySearch(u.paths, path); held {
		return true
	}
	under := path + string(filepath.Separator)
	at, _ := slices.BinarySearch(u.paths, under)
	return at < len(u.paths) && strings.HasPrefix(u.paths[at], under)
}

func (u usedPaths) Holds(path string) bool {
	_, held := slices.BinarySearch(u.held, filepath.Clean(path))
	return held
}

type procProcess struct {
	dir     string
	clock   fault.ProcReadClock
	under   []string
	lines   *bufio.Reader
	paths   []string
	held    []string
	refusal string
	exited  bool
}

func (p *procProcess) read() {
	for _, name := range []string{"cwd", "exe", "root"} {
		p.link(name, filepath.Join(p.dir, name))
		if p.exited {
			return
		}
	}
	p.descriptors()
	if p.exited {
		return
	}
	p.mapped()
	if p.exited {
		return
	}
	p.threads()
}

func (p *procProcess) link(what, path string) string {
	target, err := os.Readlink(path)
	if err != nil {
		p.recordReadError(what, err)
		return ""
	}
	return p.add(target)
}

func (p *procProcess) descriptors() {
	dir := filepath.Join(p.dir, "fd")
	if err := eachName(dir, func(name string) bool {
		if kept := p.link("fd/"+name, filepath.Join(dir, name)); slices.Contains(p.under, kept) && !slices.Contains(p.held, kept) {
			p.held = append(p.held, kept)
		}
		return !p.exited
	}); err != nil {
		p.recordReadError("fd", err)
	}
}

func (p *procProcess) mapped() {
	file, err := os.Open(filepath.Join(p.dir, "maps"))
	if err != nil {
		p.recordReadError("maps", err)
		return
	}
	defer func() { _ = file.Close() }()
	p.lines.Reset(file)
	defer p.lines.Reset(nil)
	for {
		line, err := p.lines.ReadSlice('\n')
		long := errors.Is(err, bufio.ErrBufferFull)
		p.mappedLine(line, long)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = p.lines.ReadSlice('\n')
		}
		switch {
		case errors.Is(err, io.EOF):
			return
		case err != nil:
			p.recordReadError("maps", err)
			return
		}
	}
}

func (p *procProcess) mappedLine(line []byte, cut bool) {
	if end := len(line) - 1; end >= 0 && line[end] == '\n' {
		line = line[:end]
	}
	for range 5 {
		line = bytes.TrimLeft(line, " \t")
		end := bytes.IndexAny(line, " \t")
		if end < 0 {
			return
		}
		line = line[end:]
	}
	path := bytes.TrimLeft(line, " \t")
	if cut {
		at := bytes.LastIndexByte(path, '/')
		if at <= 0 {
			return
		}
		path = path[:at]
	}
	if p.keepsBytes(path) {
		p.add(string(path))
	}
}

func (p *procProcess) threads() {
	dir := filepath.Join(p.dir, "task")
	if err := eachName(dir, func(name string) bool {
		p.link("task/"+name+"/cwd", filepath.Join(dir, name, "cwd"))
		return !p.exited
	}); err != nil {
		p.recordReadError("task", err)
	}
}

func eachName(dir string, each func(name string) bool) error {
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	for {
		names, err := file.Readdirnames(procNamesBatch)
		for _, name := range names {
			if !each(name) {
				return nil
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
	}
}

func (p *procProcess) add(target string) string {
	if !strings.HasPrefix(target, "/") {
		return ""
	}
	target = filepath.Clean(target)
	for _, root := range p.under {
		if strings.HasPrefix(target, root) && (len(target) == len(root) || target[len(root)] == '/') {
			p.paths = append(p.paths, target)
			return target
		}
	}
	return ""
}

func (p *procProcess) keepsBytes(path []byte) bool {
	for _, root := range p.under {
		if len(path) >= len(root) && string(path[:len(root)]) == root && (len(path) == len(root) || path[len(root)] == '/') {
			return true
		}
	}
	return false
}

func (p *procProcess) recordReadError(what string, err error) {
	if p.refusal != "" || p.exited {
		return
	}
	if f := fault.ProcReadError(p.dir, err, p.clock); f.Class == fault.Permanent {
		p.refusal = what + ": " + f.Err.Error()
	} else if f.Class == fault.Gone && f.Code == "exited" {
		p.exited = true
	}
}

func newestModTime(dir *dirHandle, name string, halt func() error) (time.Time, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return time.Time{}, err
	}
	newest := info.ModTime()
	if !info.IsDir() {
		return newest, nil
	}
	err = walkEntries(dir, name, halt, func(info os.FileInfo) error {
		if at := info.ModTime(); at.After(newest) {
			newest = at
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return newest, nil
}

func newerThan(dir *dirHandle, name string, cutoff time.Time, halt func() error) (bool, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return false, err
	}
	if info.ModTime().After(cutoff) {
		return true, nil
	}
	if !info.IsDir() {
		return false, nil
	}
	newer := false
	err = walkEntries(dir, name, halt, func(info os.FileInfo) error {
		if info.ModTime().After(cutoff) {
			newer = true
			return errWalkDone
		}
		return nil
	})
	if err != nil && !errors.Is(err, errWalkDone) {
		return false, err
	}
	return newer, nil
}

func walkEntries(dir *dirHandle, name string, halt func() error, visit func(info os.FileInfo) error) error {
	return walkLevel(dir, name, 0, halt, visit)
}

func walkLevel(dir *dirHandle, name string, depth int, halt func() error, visit func(info os.FileInfo) error) error {
	if halt != nil {
		if err := halt(); err != nil {
			return err
		}
	}
	level, err := dir.open(name)
	if err != nil {
		return err
	}
	defer func() { _ = level.Close() }()
	listing, err := level.root.Open(".")
	if err != nil {
		return under(name, within(err, ""))
	}
	defer func() { _ = listing.Close() }()
	for batch := 0; ; batch++ {
		if batch > 0 && halt != nil {
			if err := halt(); err != nil {
				return err
			}
		}
		entries, read := nextBatch(listing)
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return under(name, within(err, entry.Name()))
			}
			if err := visit(info); err != nil {
				return err
			}
			if !entry.IsDir() {
				continue
			}
			if depth+1 > volumeWalkDepth {
				return under(name, &quotedPathError{op: "walk", path: entry.Name(), err: errWalkTooDeep})
			}
			if err := walkLevel(level, entry.Name(), depth+1, halt, visit); err != nil {
				return under(name, err)
			}
		}
		switch {
		case errors.Is(read, io.EOF):
			return nil
		case read != nil:
			return under(name, within(read, ""))
		}
	}
}

const walkEntriesBatch = procNamesBatch

func nextBatch(listing *os.File) ([]os.DirEntry, error) {
	entries, err := listing.ReadDir(walkEntriesBatch)
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

var errWalkDone = errors.New("the walk has what it was asked for")

func entryKindOK(dir *dirHandle, name string, rule EntryRule) (ok bool, why string, err error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return false, "", err
	}
	mode := info.Mode()
	var wanted string
	switch rule {
	case GoBuildTrees, ImmediateChildren:
		if mode.IsDir() {
			return true, "", nil
		}
		wanted = "a directory"
	case GoCacheEntries:
		if mode.IsRegular() || mode.IsDir() {
			return true, "", nil
		}
		wanted = "a regular file or a directory"
	default:
		return false, fmt.Sprintf("no entry rule named %q", string(rule)), nil
	}
	why = fmt.Sprintf("%s names %s, and this is %s", rule, wanted, kindOf(mode))
	if mode&fs.ModeSymlink != 0 {
		why += ", which the trimmer never follows"
	}
	return false, why, nil
}

func kindOf(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeSymlink != 0:
		return "a symbolic link"
	case mode.IsDir():
		return "a directory"
	case mode.IsRegular():
		return "a regular file"
	case mode&fs.ModeNamedPipe != 0:
		return "a named pipe"
	case mode&fs.ModeSocket != 0:
		return "a socket"
	case mode&fs.ModeDevice != 0:
		return "a device"
	default:
		return "a file of mode " + mode.String()
	}
}
