package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const stagingInfix = ".spec-check-print-"

func stagingPath(dir string, ino uint64) string {
	return filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+stagingInfix+strconv.FormatUint(ino, 10))
}

const recordSuffix = ".texts"

func recordPath(staging string) string { return staging + recordSuffix }

func textsRead(files map[string][]byte) map[string]string {
	read := make(map[string]string, len(files))
	for name, text := range files {
		sum := sha256.Sum256(text)
		read[name] = hex.EncodeToString(sum[:])
	}
	return read
}

func writeRecord(fsys fileSystem, staging string, files map[string][]byte) error {
	data, err := json.Marshal(textsRead(files))
	if err != nil {
		return err
	}
	return writeSynced(fsys, recordPath(staging), append(data, '\n'), 0o644, nil, "")
}

func readRecord(staging string) map[string]string {
	data, err := os.ReadFile(recordPath(staging))
	if err != nil {
		return nil
	}
	var read map[string]string
	if json.Unmarshal(data, &read) != nil {
		return nil
	}
	return read
}

type fileSystem interface {
	mkdir(path string, perm fs.FileMode) error
	create(path string) (*os.File, error)
	write(f *os.File, content []byte) error
	sync(f *os.File) error
	chmod(path string, mode fs.FileMode) error
	lstat(path string) (fs.FileInfo, error)
	ownerIdentity() processIdentity
	lchown(path string, uid, gid int) error
	link(oldname, newname string) error
	lock(f *os.File) error
	exchange(a, b string) error
	moveNoReplace(from, to string) error
	rename(from, to string) error
	remove(path string) error
}

type osFileSystem struct{}

type processIdentity struct {
	uid, gid int
	groups   func() ([]int, error)
}

func (osFileSystem) lstat(path string) (fs.FileInfo, error) { return os.Lstat(path) }

func (osFileSystem) ownerIdentity() processIdentity {
	return processIdentity{uid: os.Geteuid(), gid: os.Getegid(), groups: os.Getgroups}
}

func (osFileSystem) mkdir(path string, perm fs.FileMode) error { return os.Mkdir(path, perm) }

func (osFileSystem) create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
}

func (osFileSystem) write(f *os.File, content []byte) error {
	_, err := f.Write(content)
	return err
}

func (osFileSystem) sync(f *os.File) error                     { return f.Sync() }
func (osFileSystem) chmod(path string, mode fs.FileMode) error { return os.Chmod(path, mode) }
func (osFileSystem) lchown(path string, uid, gid int) error    { return os.Lchown(path, uid, gid) }
func (osFileSystem) link(oldname, newname string) error        { return os.Link(oldname, newname) }
func (osFileSystem) rename(from, to string) error              { return renameReplacing(from, to) }
func (osFileSystem) lock(f *os.File) error                     { return tryLock(f) }
func (osFileSystem) remove(path string) error                  { return os.Remove(path) }

func writeDir(fsys fileSystem, dir string, lock *specDirLock, files, after map[string][]byte) (warnings []string, kept bool, err error) {
	var changed []string
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if old, held := files[name]; !held || !bytes.Equal(old, after[name]) {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return nil, false, nil
	}
	if err := writable(dir); err != nil {
		return nil, false, err
	}
	old, err := fsys.lstat(dir)
	if err != nil {
		return nil, false, err
	}
	staging := stagingPath(dir, inode(old))
	if err := fsys.mkdir(staging, 0o700); err != nil {
		return nil, false, err
	}
	exchanged := false
	defer func() {
		if !exchanged {
			removeNew(fsys, staging)
		}
	}()
	for _, name := range slices.Sorted(maps.Keys(after)) {
		to, from := filepath.Join(staging, name), filepath.Join(dir, name)
		switch _, held := files[name]; {
		case !slices.Contains(changed, name):
			err = linkOrCopy(fsys, from, to, after[name])
		case !held:
			err = writeSynced(fsys, to, after[name], 0o644, old, dir)
		default:
			err = copyFile(fsys, from, to, after[name])
		}
		if err != nil {
			return nil, false, err
		}
	}
	if err := probeMove(fsys, staging); err != nil {
		return nil, false, err
	}
	if err := fsys.chmod(staging, old.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSticky)); err != nil {
		return nil, false, err
	}
	if err := sameOwner(fsys, staging, "the new directory", dir, old); err != nil {
		return nil, false, err
	}
	built, err := os.Open(staging)
	if err != nil {
		return nil, false, err
	}
	lock.hold(built)
	if err := fsys.lock(built); err != nil {
		return nil, false, err
	}
	if err := fsys.sync(built); err != nil {
		return nil, false, err
	}
	if err := writeRecord(fsys, staging, files); err != nil {
		return nil, false, err
	}
	if err := fsys.exchange(staging, dir); err != nil {
		return nil, false, exchangeRefusal(err)
	}
	exchanged = true
	if err := syncDir(fsys, filepath.Dir(dir)); err != nil {
		warnings = append(warnings, fmt.Sprintf("%s: the system did not sync the directory that holds it, so a power loss can undo the run: %s", dir, err))
	}
	lines, kept := finishOld(fsys, staging, dir, textsRead(files))
	return append(warnings, lines...), kept, nil
}

const (
	noExchange       = "print changes its directory in one step with renameat2 (Linux) or renamex_np (macOS), which this system does not give; run print on Linux or macOS"
	noFlock          = "print locks its directory with flock, which this system does not give; run print on Linux or macOS"
	noExchangeWayOut = ". This file system does not exchange two directories, as some network and FUSE file systems do not: run print on a checkout on a local file system of Linux or macOS"
	noCallWayOut     = ". This system gives no call that exchanges two directories, as an old kernel or a sandbox that blocks the call does not: run print where renameat2 (Linux) or renamex_np (macOS) runs"
	mountPointWayOut = "mount a directory above it instead, such as the checkout (docker run -v <checkout>:/work, not -v <checkout>/.dispatch/spec:/work/spec), then run print again"
)

func exchangeRefusal(err error) error {
	var wayOut string
	switch {
	case errors.Is(err, syscall.EXDEV):
		wayOut = ". The file system refuses so to move a directory that comes from the layers of a container image (overlayfs): put a copy of the directory in its place in the container (cp -a <dir> <dir>.copy && rm -rf <dir> && mv <dir>.copy <dir>), or mount the checkout into the container, then run print again"
	case errors.Is(err, syscall.EBUSY):
		wayOut = ". The system refuses so to move a directory that is a mount point: " + mountPointWayOut
	case errors.Is(err, syscall.ENOSYS):
		wayOut = noCallWayOut
	case errors.Is(err, syscall.EINVAL), errors.Is(err, errors.ErrUnsupported):
		wayOut = noExchangeWayOut
	}
	return fmt.Errorf("print changes its files in one step, by an exchange of the directory with a new directory that it builds beside it, and the system refused the exchange: %w%s", err, wayOut)
}

func removeNew(fsys fileSystem, staging string) {
	list, _ := os.ReadDir(staging)
	for _, entry := range list {
		_ = fsys.remove(filepath.Join(staging, entry.Name()))
	}
	_ = fsys.remove(staging)
	removeRecord(fsys, staging)
}

func removeRecord(fsys fileSystem, staging string) {
	if _, err := os.Lstat(recordPath(staging)); err == nil {
		_ = fsys.remove(recordPath(staging))
	}
}

func linkOrCopy(fsys fileSystem, from, to string, content []byte) error {
	refused := fsys.link(from, to)
	if refused == nil {
		return nil
	}
	if err := copyFile(fsys, from, to, content); err != nil {
		return fmt.Errorf("%w, and print could not copy the file either: %w", refused, err)
	}
	return nil
}

func copyFile(fsys fileSystem, from, to string, content []byte) error {
	info, err := fsys.lstat(from)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is no regular file now, though the run read it as one, so print does not take its mode: another program changed it; run print again", from)
	}
	return writeSynced(fsys, to, content, specMode(info), info, from)
}

func specMode(info fs.FileInfo) fs.FileMode {
	return info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}

func writeSynced(fsys fileSystem, path string, content []byte, mode fs.FileMode, owner fs.FileInfo, of string) error {
	f, err := fsys.create(path)
	if err != nil {
		return err
	}
	err = fsys.write(f, content)
	if err == nil {
		err = fsys.sync(f)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && owner != nil {
		err = sameOwner(fsys, path, "the new file "+filepath.Base(path), of, owner)
	}
	if err == nil {
		err = fsys.chmod(path, mode)
	}
	return err
}

func syncDir(fsys fileSystem, dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = fsys.sync(f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func finishOld(fsys fileSystem, old, dir string, read map[string]string) (lines []string, kept bool) {
	list, err := os.ReadDir(old)
	if err != nil {
		return []string{fmt.Sprintf("print could not read %s, which held %s before the run, so it leaves it: %s", old, dir, err)}, false
	}
	var changed, refused []string
	var refusal error
	refuse := func(name string, err error) {
		refused = append(refused, name)
		if refusal == nil {
			refusal = err
		}
	}
	for _, entry := range list {
		name := entry.Name()
		path, now := filepath.Join(old, name), filepath.Join(dir, name)
		current, err := os.Lstat(now)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			switch err := move(fsys, path, now); {
			case errors.Is(err, fs.ErrExist):
				changed = append(changed, name)
			case err != nil:
				refuse(name, err)
			}
			continue
		case err != nil:
			refuse(name, err)
			continue
		}
		info, err := os.Lstat(path)
		switch {
		case err == nil && !info.IsDir() && os.SameFile(info, current):
		case err == nil && holdsNothing(now, current):
			if err := fsys.remove(now); err != nil {
				refuse(name, err)
				continue
			}
			if err := move(fsys, path, now); err != nil {
				refuse(name, err)
			}
			continue
		case err != nil || !info.Mode().IsRegular() || !current.Mode().IsRegular() || !removable(path, read, name):
			changed = append(changed, name)
			continue
		}
		if err := fsys.remove(path); err != nil {
			refuse(name, err)
		}
	}
	_, path, removed, err := leave(fsys, old, slices.Concat(changed, refused))
	if removed {
		return nil, false
	}
	cause := keptCause(changed, refused, refusal, read == nil)
	if err != nil {
		return []string{fmt.Sprintf("print could not remove %s, which held %s before the run: %s: %s", old, dir, cause, err)}, true
	}
	return []string{fmt.Sprintf("print kept %s, which held %s before the run: %s, so compare each with the entry of that name in %s",
		path, dir, cause, dir)}, true
}

func holdsNothing(path string, info fs.FileInfo) bool {
	switch {
	case info.Mode().IsRegular():
		return info.Size() == 0
	case info.IsDir():
		list, err := os.ReadDir(path)
		return err == nil && len(list) == 0
	}
	return false
}

func keptCause(changed, refused []string, refusal error, unread bool) string {
	var causes []string
	switch {
	case len(changed) > 0 && unread:
		causes = append(causes, "it holds "+strings.Join(changed, ", ")+", and print has no record of the texts that the run that left it read")
	case len(changed) > 0:
		causes = append(causes, "another program made or changed "+strings.Join(changed, ", ")+" there while print ran")
	}
	if len(refused) > 0 {
		causes = append(causes, fmt.Sprintf("the system refused print's move or removal of %s (%s)", strings.Join(refused, ", "), refusal))
	}
	if len(causes) == 0 {
		causes = append(causes, "it holds "+noEntryNamed+", which another program made there after print read it")
	}
	return strings.Join(causes, "; ")
}

func removable(path string, read map[string]string, name string) bool {
	sum, held := read[name]
	if !held {
		return false
	}
	content, err := os.ReadFile(path)
	return err == nil && textsRead(map[string][]byte{name: content})[name] == sum
}

func undoNew(fsys fileSystem, staging, dir string) (lines []string, kept bool) {
	list, err := os.ReadDir(staging)
	if err != nil {
		return []string{fmt.Sprintf("print could not read %s, so it leaves it: %s", staging, err)}, false
	}
	var names []string
	for _, entry := range list {
		name := entry.Name()
		if !entry.Type().IsRegular() && name != probeName && name != probeMoved || fsys.remove(filepath.Join(staging, name)) != nil {
			names = append(names, name)
		}
	}
	what, path, removed, err := leave(fsys, staging, names)
	switch {
	case removed:
		return nil, false
	case err != nil:
		return []string{fmt.Sprintf("print could not remove %s, which a killed run of print left beside %s, and holds %s, which print did not make: %s", staging, dir, what, err)}, true
	}
	return []string{fmt.Sprintf("print kept %s, which a killed run of print left beside %s: it holds %s, which print did not make", path, dir, what)}, true
}

func leave(fsys fileSystem, left string, names []string) (what, kept string, removed bool, err error) {
	if len(names) == 0 && fsys.remove(left) == nil {
		removeRecord(fsys, left)
		return "", "", true, nil
	}
	what = strings.Join(names, ", ")
	if what == "" {
		what = noEntryNamed
	}
	if kept, err = keep(fsys, left); err == nil {
		removeRecord(fsys, left)
	}
	return what, kept, false, err
}

const noEntryNamed = "an entry"

func keep(fsys fileSystem, path string) (string, error) {
	kept := path + "-kept-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	return kept, move(fsys, path, kept)
}

func move(fsys fileSystem, from, to string) error {
	err := fsys.moveNoReplace(from, to)
	if !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	if byHand := moveByHand(fsys, from, to); byHand != nil {
		return fmt.Errorf("%w, and a move that refuses the name another way failed too: %w", err, byHand)
	}
	return nil
}

func moveByHand(fsys fileSystem, from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		switch err := fsys.link(from, to); {
		case err == nil:
			return fsys.remove(from)
		case errors.Is(err, fs.ErrExist):
			return err
		}
	}
	if err := makeEmpty(fsys, to, info.IsDir()); err != nil {
		return err
	}
	if err := fsys.rename(from, to); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			_ = fsys.remove(to)
		}
		return err
	}
	return nil
}

const (
	probeName  = ".probe"
	probeMoved = ".probe-moved"
)

func probeMove(fsys fileSystem, staging string) error {
	from, to := filepath.Join(staging, probeName), filepath.Join(staging, probeMoved)
	for _, directory := range []bool{false, true} {
		err := makeEmpty(fsys, from, directory)
		if err == nil {
			err = move(fsys, from, to)
		}
		if err != nil {
			return fmt.Errorf("print moves each entry of the directory that is no spec file back into it after the exchange, and the system refused such a move (%w): run print on a checkout on a local file system of Linux or macOS", err)
		}
		if err := fsys.remove(to); err != nil {
			return err
		}
	}
	return nil
}

func makeEmpty(fsys fileSystem, path string, directory bool) error {
	if directory {
		return fsys.mkdir(path, 0o700)
	}
	f, err := fsys.create(path)
	if err != nil {
		return err
	}
	return f.Close()
}

func cutKept(name string) (string, bool) {
	before, at, found := strings.Cut(name, "-kept-")
	if !found {
		return name, false
	}
	if ns, err := strconv.ParseInt(at, 10, 64); err != nil || strconv.FormatInt(ns, 10) != at {
		return name, false
	}
	return before, true
}

func cleanLeftovers(fsys fileSystem, dir string, ino uint64) (lines []string, kept bool) {
	parent, prefix := filepath.Dir(dir), "."+filepath.Base(dir)+stagingInfix
	list, err := os.ReadDir(parent)
	if err != nil {
		return []string{fmt.Sprintf("print could not read %s, so it cannot finish what a killed run of print left there: %s", parent, err)}, false
	}
	for _, entry := range list {
		rest, ok := strings.CutPrefix(entry.Name(), prefix)
		rest, record := strings.CutSuffix(rest, recordSuffix)
		rest, keptName := cutKept(rest)
		made, err := strconv.ParseUint(rest, 10, 64)
		if !ok || err != nil || strconv.FormatUint(made, 10) != rest {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		if keptName {
			if info, err := entry.Info(); err == nil && entry.IsDir() && !record && holdsNothing(path, info) {
				if err := fsys.remove(path); err != nil {
					lines = append(lines, fmt.Sprintf("print could not remove %s, an empty directory that a killed run of print left beside %s: %s", path, dir, err))
				}
			}
			continue
		}
		if record {
			staging := strings.TrimSuffix(path, recordSuffix)
			if _, err := os.Lstat(staging); errors.Is(err, fs.ErrNotExist) && entry.Type().IsRegular() {
				if _, err := os.Lstat(path); err == nil {
					if err := fsys.remove(path); err != nil {
						lines = append(lines, fmt.Sprintf("print could not remove %s, the record of a killed run of print on %s: %s", path, dir, err))
					}
				}
			}
			continue
		}
		info, err := entry.Info()
		switch {
		case err != nil || !entry.IsDir():
			lines = append(lines, fmt.Sprintf("print passes over %s: it has the name of a directory that print builds beside %s, and it is no directory", path, dir))
		case made == ino:
			left, k := undoNew(fsys, path, dir)
			if len(left) == 0 {
				left = []string{fmt.Sprintf("print removed %s, a new directory that a killed run of print built and did not put in the place of %s", path, dir)}
			}
			lines, kept = append(lines, left...), kept || k
		case made == inode(info):
			left, k := finishOld(fsys, path, dir, readRecord(path))
			if len(left) == 0 {
				left = []string{fmt.Sprintf("print finished %s, the directory that a killed run of print put out of the place of %s: it moved each entry that is no spec file into %s", path, dir, dir)}
			}
			lines, kept = append(lines, left...), kept || k
		default:
			lines = append(lines, fmt.Sprintf("print passes over %s: it has the name of a directory that print builds beside %s, and no run of print on %s made it", path, dir, dir))
		}
	}
	return lines, kept
}
