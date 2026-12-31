package lookpath

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

func On(searchPath, name string) (string, bool) {
	for _, dir := range filepath.SplitList(searchPath) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, true
		}
	}
	return "", false
}

func CompiledOn(searchPath, name string) string {
	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		if _, compiled, err := Kind(path); err == nil && compiled {
			return path
		}
	}
	return ""
}

type Found struct {
	Index int
	Path  string
	Info  os.FileInfo
}

func Others(searchPath, name, own string) (found []Found, ownAt int) {
	ownInfo, ownErr := os.Stat(own)
	ownAt = -1
	for i, entry := range filepath.SplitList(searchPath) {
		if entry == "" {
			continue
		}
		if ownErr == nil {
			if info, err := os.Stat(entry); err == nil && os.SameFile(info, ownInfo) {
				if ownAt < 0 {
					ownAt = i
				}
				continue
			}
		}
		candidate := entry + string(filepath.Separator) + name
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			found = append(found, Found{Index: i, Path: candidate, Info: info})
		}
	}
	return found, ownAt
}

func Kind(path string) (script, compiled bool, err error) {
	file, err := os.Open(path)
	if err != nil {
		return false, false, err
	}
	defer file.Close()
	return kindOf(file)
}

func kindOf(file io.Reader) (script, compiled bool, err error) {
	head := make([]byte, 4)
	n, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, false, err
	}
	head = head[:n]
	switch string(head) {
	case "\x7fELF", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe":
		compiled = true
	}
	return len(head) >= 2 && string(head[:2]) == "#!", compiled, nil
}

// ErrReplaced marks an installed backing file that changed identity during inspection.
var ErrReplaced = errors.New("changed while it was checked")
var observeBacking func(stage, backing string)
var openHeldData = readHeld

func backingStage(stage, backing string) {
	if observeBacking != nil {
		observeBacking(stage, backing)
	}
}

// resolveAttempts bounds the checks of one entry: an upgrade that renames a new omp.real over the
// old one while it is checked makes the check start again.
const resolveAttempts = 3

// ResolveSessionAgent returns the program that runs for the Oh My Pi entry at path.
// Behind a marked wrapper it is a compiled omp.real: the one beside the wrapper, or, where an
// image wraps Oh My Pi twice and that one is a script, the one beside path.
// A file replaced while it is checked is checked again; when it is replaced during each of
// resolveAttempts checks, the error wraps ErrReplaced.
func ResolveSessionAgent(path string) (string, error) {
	resolved, _, err := ResolveSessionAgentLaunch(path)
	return resolved, err
}

// ResolveSessionAgentLaunch is ResolveSessionAgent that also says when the program is the omp.real
// beside path, which is the double-wrapper layout.
func ResolveSessionAgentLaunch(path string) (agent string, launched bool, err error) {
	return resolveSessionAgent(path, false)
}

// ResolveLegacySessionAgent returns the launcher's identity input for an installation without launch reporting.
func ResolveLegacySessionAgent(path string) (string, error) {
	resolved, _, err := resolveSessionAgent(path, true)
	return resolved, err
}

// resolveSessionAgent checks path again after a replacement, up to resolveAttempts checks in all.
func resolveSessionAgent(path string, keepAdjacent bool) (agent string, launched bool, err error) {
	for range resolveAttempts {
		if agent, launched, err = resolveSessionAgentOnce(path, keepAdjacent); !errors.Is(err, ErrReplaced) {
			return agent, launched, err
		}
	}
	return "", false, err
}

func resolveSessionAgentOnce(path string, keepAdjacent bool) (agent string, launched bool, err error) {
	if _, err := os.Stat(path); err != nil {
		return "", false, err
	}
	agent, err = filepath.EvalSymlinks(path)
	if err != nil || filepath.Base(agent) != "omp" {
		return agent, false, err
	}
	entry, err := os.OpenFile(agent, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, err
	}
	defer entry.Close()
	wrapper, err := entry.Stat()
	if err != nil {
		return "", false, err
	}
	if !wrapper.Mode().IsRegular() {
		return "", false, fmt.Errorf("OMP entry %s is not a regular file", agent)
	}
	const marker = "#!/bin/sh\n# agent-session omp wrapper:"
	var header [len(marker)]byte
	if _, err := io.ReadFull(entry, header[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return agent, false, nil
		}
		return "", false, err
	}
	if string(header[:]) != marker {
		return agent, false, nil
	}
	runs := agent + ".real"
	mode := firstCompiledBacking
	if keepAdjacent {
		mode = adjacentBacking
	}
	switch selected, err := inspectBacking(agent, wrapper, runs, mode); {
	case err != nil:
		return "", false, err
	case selected:
		return runs, false, nil
	}
	parent, _ := filepath.Split(path)
	dir, err := filepath.EvalSymlinks(cmp.Or(parent, "."))
	if err != nil {
		return "", false, err
	}
	if beside := filepath.Join(dir, "omp.real"); beside != runs {
		switch selected, err := inspectBacking(agent, wrapper, beside, compiledBacking); {
		case selected:
			return beside, true, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", false, err
		}
	}
	return "", false, fmt.Errorf("installed OMP wrapper %s runs %s, which is not a compiled executable, and the entry %s has no compiled omp.real beside it", agent, runs, path)
}

type backingMode uint8

const (
	compiledBacking backingMode = iota
	firstCompiledBacking
	adjacentBacking
)

func inspectBacking(agent string, wrapper os.FileInfo, backing string, mode backingMode) (bool, error) {
	snap, err := os.Lstat(backing)
	if err != nil {
		return false, err
	}
	backingStage("lstat", backing)
	if err := checkBacking(agent, wrapper, backing, snap); err != nil {
		return false, err
	}
	descriptor, err := holdNoFollow(backing)
	if errors.Is(err, syscall.ELOOP) {
		current, _ := os.Lstat(backing)
		return false, replacedBacking(agent, backing, snap, current)
	}
	if err != nil {
		return false, err
	}
	defer descriptor.Close()
	held, err := descriptor.Stat()
	if err != nil {
		return false, err
	}
	if !held.Mode().IsRegular() || !os.SameFile(snap, held) {
		return false, replacedBacking(agent, backing, snap, held)
	}
	if err := checkBacking(agent, wrapper, backing, held); err != nil {
		return false, err
	}
	selected := true
	if mode != adjacentBacking {
		backingStage("held", backing)
		data, err := openHeldData(descriptor)
		switch {
		case err == nil:
			if data != descriptor {
				defer data.Close()
			}
			backingStage("read", backing)
			if _, selected, err = kindOf(data); err != nil {
				return false, err
			}
		case mode == firstCompiledBacking && (errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)) && executeOnly(held):
		default:
			return false, err
		}
	}
	backingStage("final", backing)
	current, err := os.Lstat(backing)
	if err != nil || !os.SameFile(snap, current) {
		return false, replacedBacking(agent, backing, snap, current)
	}
	return selected, nil
}

func checkBacking(agent string, wrapper os.FileInfo, backing string, info os.FileInfo) error {
	wrapperID, wrapperOK := wrapper.Sys().(*syscall.Stat_t)
	backingID, backingOK := info.Sys().(*syscall.Stat_t)
	if wrapperOK && backingOK && wrapperID.Uid == backingID.Uid &&
		wrapper.Mode().Perm()&0o022 == 0 && info.Mode().Perm()&0o022 == 0 &&
		info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		return nil
	}
	return fmt.Errorf("installed OMP wrapper %s must name a regular executable of the same owner at %s; neither file may be group- or world-writable", agent, backing)
}

func replacedBacking(agent, backing string, original, current os.FileInfo) error {
	before := original.Sys().(*syscall.Stat_t)
	if current == nil {
		return fmt.Errorf("installed OMP wrapper %s names %s, which %w: it was device %d inode %d and could not be read again",
			agent, backing, ErrReplaced, before.Dev, before.Ino)
	}
	after := current.Sys().(*syscall.Stat_t)
	return fmt.Errorf("installed OMP wrapper %s names %s, which %w: it was device %d inode %d and is now %s device %d inode %d",
		agent, backing, ErrReplaced, before.Dev, before.Ino, current.Mode().Type(), after.Dev, after.Ino)
}

func executeOnly(info os.FileInfo) bool {
	id := info.Sys().(*syscall.Stat_t)
	mode := info.Mode().Perm()
	switch os.Geteuid() {
	case 0:
		return false
	case int(id.Uid):
		mode >>= 6
	default:
		if os.Getegid() == int(id.Gid) {
			mode >>= 3
		} else {
			groups, err := os.Getgroups()
			if err != nil {
				return false
			}
			if slices.Contains(groups, int(id.Gid)) {
				mode >>= 3
			}
		}
	}
	return mode&0o5 == 0o1
}
