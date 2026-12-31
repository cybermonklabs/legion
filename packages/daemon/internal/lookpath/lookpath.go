package lookpath

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// On is the path of the executable regular file name in the first absolute directory of
// searchPath that holds one.
func On(searchPath, name string) (string, bool) {
	dir, ok := Dir(searchPath, name)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, name), true
}

// Dir is the directory where On finds name. A check that only reports whether a name is on a PATH
// takes Dir, not On, so that a name it only checks, such as psql in the image's toolchain check,
// never becomes a path that code could run.
func Dir(searchPath, name string) (string, bool) {
	for _, dir := range filepath.SplitList(searchPath) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return dir, true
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

// ResolveSessionAgent returns the program that runs for the Oh My Pi entry at path.
// Behind a marked wrapper it is a compiled omp.real: the one beside the wrapper, or, where an
// image wraps Oh My Pi twice and that one is a script, the one beside path.
func ResolveSessionAgent(path string) (string, error) {
	agent, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Base(agent) != "omp" {
		return agent, err
	}
	wrapper, err := os.Stat(agent)
	if err != nil {
		return "", err
	}
	if !wrapper.Mode().IsRegular() {
		return "", fmt.Errorf("OMP entry %s is not a regular file", agent)
	}
	entry, err := os.Open(agent)
	if err != nil {
		return "", err
	}
	defer entry.Close()
	const marker = "#!/bin/sh\n# agent-session omp wrapper:"
	var header [len(marker)]byte
	if _, err := io.ReadFull(entry, header[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return agent, nil
		}
		return "", err
	}
	if string(header[:]) != marker {
		return agent, nil
	}

	wrapperStat, wrapperOK := wrapper.Sys().(*syscall.Stat_t)
	compiledAt := func(backing string) (bool, error) {
		binary, err := os.Lstat(backing)
		if err != nil {
			return false, err
		}
		binaryStat, binaryOK := binary.Sys().(*syscall.Stat_t)
		if !wrapperOK || !binaryOK || wrapperStat.Uid != binaryStat.Uid ||
			wrapper.Mode().Perm()&0o022 != 0 || binary.Mode().Perm()&0o022 != 0 ||
			!binary.Mode().IsRegular() || binary.Mode().Perm()&0o111 == 0 {
			return false, fmt.Errorf("installed OMP wrapper %s must name a regular executable of the same owner at %s; neither file may be group- or world-writable", agent, backing)
		}
		_, compiled, err := Kind(backing)
		return compiled, err
	}
	runs := agent + ".real"
	switch compiled, err := compiledAt(runs); {
	case err != nil:
		return "", err
	case compiled:
		return runs, nil
	}
	parent, _ := filepath.Split(path)
	dir, err := filepath.EvalSymlinks(cmp.Or(parent, "."))
	if err != nil {
		return "", err
	}
	if beside := filepath.Join(dir, "omp.real"); beside != runs {
		switch compiled, err := compiledAt(beside); {
		case compiled:
			return beside, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
	}
	return "", fmt.Errorf("installed OMP wrapper %s runs %s, which is not a compiled executable, and the entry %s has no compiled omp.real beside it", agent, runs, path)
}
