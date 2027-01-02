//go:build linux

package launcher

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	launchEntry         = "/opt/omp/bin/omp"
	launchSessionHelper = "/usr/local/bin/theorem-session"
)

// launchLayout names the files of an installation that reports its launches. The entry links to
// the installation's outer wrapper, <home>/omp/omp: dir, its directory, holds the wrapper's own
// programs and the manifest, and home holds the helpers the wrapper shares with the rest of the image.
type launchLayout struct{ outer, dir, home string }

// launchLayoutOf is the layout whose outer wrapper is outer, or false when outer is not a clean
// absolute <home>/omp/omp with a home below the root.
func launchLayoutOf(outer string) (launchLayout, bool) {
	dir := path.Dir(outer)
	home := path.Dir(dir)
	if !path.IsAbs(outer) || path.Clean(outer) != outer || path.Base(outer) != "omp" || path.Base(dir) != "omp" || home == "/" {
		return launchLayout{}, false
	}
	return launchLayout{outer: outer, dir: dir, home: home}, true
}

// launchDigestFields are the manifest's digest fields, in the order digestFiles names their files.
var launchDigestFields = [...]string{"outer_sha256", "wrapper_sha256", "reaper_sha256", "session_helper_sha256"}

func (l launchLayout) digestFiles() [len(launchDigestFields)]string {
	return [...]string{l.outer, l.outer + ".real", l.dir + "/omp-reaper", launchSessionHelper}
}

func detectLaunchReporter(outer string) (bool, error) {
	if _, ok := launchLayoutOf(outer); !ok {
		return false, nil
	}
	root, err := os.Open("/")
	if err != nil {
		return false, err
	}
	defer root.Close()
	return verifyLaunchReporter(root, 0, outer)
}

func verifyLaunchReporter(root *os.File, owner uint32, outer string) (bool, error) {
	layout, ok := launchLayoutOf(outer)
	if !ok {
		return false, fmt.Errorf("unexpected launch reporter entry %q", outer)
	}
	info, err := root.Stat()
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, errors.New("launch reporter anchor is not a directory")
	}
	stat := info.Sys().(*syscall.Stat_t)
	if err := checkLaunchOwner(stat.Uid, stat.Mode, owner, root.Name()); err != nil {
		return false, err
	}
	manifest, err := openLaunchFile(root, owner, layout.dir+"/launch-report-v1.json", false, false)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer manifest.Close()
	var raw bytes.Buffer
	if err := readLaunchBytes(manifest, 1024, &raw); err != nil {
		return false, err
	}
	digests, err := decodeLaunchManifest(raw.Bytes())
	if err != nil {
		return false, err
	}
	for at, name := range layout.digestFiles() {
		if err := checkLaunchDigest(root, owner, name, digests[launchDigestFields[at]]); err != nil {
			return false, err
		}
	}
	entry, err := openLaunchFile(root, owner, launchEntry, true, true)
	if err != nil {
		return false, err
	}
	defer entry.Close()
	if entry.Name() != outer {
		return false, fmt.Errorf("launch reporter entry %s points to %s instead of %s", launchEntry, entry.Name(), outer)
	}
	for _, executable := range []struct {
		name                string
		allowLink, compiled bool
	}{
		{launchEntry + ".real", false, true},
		{"/bin/sh", true, true},
		{"/usr/bin/python3", true, true},
		{"/usr/bin/readlink", false, true},
		{"/usr/bin/dirname", false, true},
		{"/usr/bin/timeout", false, true},
		{layout.home + "/session-home", false, false},
		{layout.dir + "/omp-settings-files", false, false},
		{layout.home + "/farm-kubeconfig", false, false},
		{layout.dir + "/route-drift", false, false},
	} {
		if err := checkLaunchExecutable(root, owner, executable.name, executable.allowLink, executable.compiled); err != nil {
			return false, err
		}
	}
	return true, nil
}

func decodeLaunchManifest(raw []byte) (map[string]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil, errors.New("launch reporter manifest must be a JSON object")
	}
	values := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil, errors.New("invalid launch reporter manifest field")
		}
		if _, duplicate := values[name]; duplicate {
			return nil, fmt.Errorf("duplicate launch reporter manifest field %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode launch reporter manifest field %q: %w", name, err)
		}
		values[name] = value
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') {
		return nil, errors.New("invalid launch reporter manifest closing delimiter")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after launch reporter manifest")
	}
	if string(values["version"]) != "1" {
		return nil, errors.New("unexpected launch reporter manifest version")
	}
	if len(values) != len(launchDigestFields)+1 {
		return nil, errors.New("unexpected launch reporter manifest fields")
	}
	digests := make(map[string]string, len(launchDigestFields))
	for _, field := range launchDigestFields {
		var digest string
		if err := json.Unmarshal(values[field], &digest); err != nil || !validLaunchDigest(digest) {
			return nil, fmt.Errorf("invalid launch reporter digest field %q", field)
		}
		digests[field] = digest
	}
	return digests, nil
}

func validLaunchDigest(text string) bool {
	if len(text) != sha256.Size*2 || strings.ToLower(text) != text {
		return false
	}
	_, err := hex.DecodeString(text)
	return err == nil
}

func checkLaunchDigest(root *os.File, owner uint32, name, expected string) error {
	file, err := openLaunchFile(root, owner, name, false, true)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	if err := readLaunchBytes(file, 128<<20, digest); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != expected {
		return fmt.Errorf("launch reporter digest differs for %s", name)
	}
	return nil
}

func readLaunchBytes(file *os.File, limit int64, dest io.Writer) error {
	before, err := file.Stat()
	if err != nil {
		return err
	}
	if before.Size() == 0 || before.Size() > limit {
		return fmt.Errorf("invalid launch reporter file size for %s", file.Name())
	}
	n, err := io.Copy(dest, io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	after, err := file.Stat()
	if err != nil {
		return err
	}
	a, b := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if n != before.Size() || a.Dev != b.Dev || a.Ino != b.Ino || a.Uid != b.Uid || a.Mode != b.Mode || a.Size != b.Size || a.Mtim != b.Mtim || a.Ctim != b.Ctim {
		return fmt.Errorf("launch reporter file %s changed during inspection", file.Name())
	}
	return nil
}

func checkLaunchExecutable(root *os.File, owner uint32, name string, allowLink, compiled bool) error {
	file, err := openLaunchFile(root, owner, name, allowLink, true)
	if err != nil {
		return err
	}
	defer file.Close()
	if compiled {
		var magic [4]byte
		if _, err := io.ReadFull(file, magic[:]); err != nil || string(magic[:]) != "\x7fELF" {
			return fmt.Errorf("launch reporter executable %s needs an ELF header", name)
		}
	}
	return nil
}

func openLaunchFile(root *os.File, owner uint32, absolute string, allowLink, executable bool) (*os.File, error) {
	relative, _ := strings.CutPrefix(absolute, "/")
	for range 40 {
		file, linked, err := walkLaunchPath(root, owner, relative, allowLink, executable)
		if err != nil || linked == "" {
			return file, err
		}
		relative = linked
	}
	return nil, fmt.Errorf("too many symlinks in launch reporter path %s", absolute)
}

func walkLaunchPath(root *os.File, owner uint32, relative string, allowLink, executable bool) (*os.File, string, error) {
	if !fs.ValidPath(relative) || relative == "." {
		return nil, "", fmt.Errorf("invalid launch reporter path %q", relative)
	}
	components := strings.Split(relative, "/")
	var opened *os.File
	defer func() {
		if opened != nil {
			_ = opened.Close()
		}
	}()
	parent := root
	for index, component := range components {
		name := "/" + strings.Join(components[:index+1], "/")
		fd, err := unix.Openat(int(parent.Fd()), component, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, "", fmt.Errorf("open launch reporter path %s: %w", name, err)
		}
		entry := os.NewFile(uintptr(fd), name)
		var metadata unix.Stat_t
		err = unix.Fstat(fd, &metadata)
		kind := metadata.Mode & unix.S_IFMT
		if err == nil {
			mode := metadata.Mode
			if kind == unix.S_IFLNK {
				mode &^= 0o022
			}
			err = checkLaunchOwner(metadata.Uid, mode, owner, name)
		}
		if err != nil {
			_ = entry.Close()
			return nil, "", err
		}
		if kind == unix.S_IFLNK {
			linked, err := checkedLaunchLink(entry, allowLink, components[index+1:])
			_ = entry.Close()
			return nil, linked, err
		}
		if index == len(components)-1 {
			file, err := readLaunchFile(parent, component, entry, metadata, executable)
			_ = entry.Close()
			return file, "", err
		}
		if kind != unix.S_IFDIR {
			_ = entry.Close()
			return nil, "", fmt.Errorf("launch reporter path %s is not a directory", name)
		}
		if opened != nil {
			_ = opened.Close()
		}
		opened, parent = entry, entry
	}
	return nil, "", fmt.Errorf("empty launch reporter path %q", relative)
}

func checkedLaunchLink(entry *os.File, allowLink bool, rest []string) (string, error) {
	if !allowLink {
		return "", fmt.Errorf("launch reporter path %s is a symlink", entry.Name())
	}
	var buffer [4096]byte
	n, err := unix.Readlinkat(int(entry.Fd()), "", buffer[:])
	if err != nil {
		return "", fmt.Errorf("read launch reporter symlink %s: %w", entry.Name(), err)
	}
	if n == len(buffer) {
		return "", fmt.Errorf("launch reporter symlink target is too long at %s", entry.Name())
	}
	target, absolute := strings.CutPrefix(string(buffer[:n]), "/")
	if !fs.ValidPath(target) || target == "." {
		return "", fmt.Errorf("invalid launch reporter symlink target at %s", entry.Name())
	}
	if !absolute {
		target = path.Join(strings.TrimPrefix(path.Dir(entry.Name()), "/"), target)
	}
	return path.Join(append([]string{target}, rest...)...), nil
}

func checkLaunchOwner(uid, mode, expected uint32, name string) error {
	if uid != expected {
		return fmt.Errorf("launch reporter path %s has the wrong owner", name)
	}
	if mode&0o022 != 0 {
		return fmt.Errorf("launch reporter path %s is group- or world-writable", name)
	}
	return nil
}

func readLaunchFile(parent *os.File, component string, entry *os.File, held unix.Stat_t, executable bool) (*os.File, error) {
	if held.Mode&unix.S_IFMT != unix.S_IFREG || executable && held.Mode&0o111 == 0 {
		return nil, fmt.Errorf("launch reporter file %s needs a regular file with the expected executable mode", entry.Name())
	}
	fd, err := unix.Openat(int(parent.Fd()), component, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("read launch reporter path %s: %w", entry.Name(), err)
	}
	var read unix.Stat_t
	if err := unix.Fstat(fd, &read); err != nil || read.Dev != held.Dev || read.Ino != held.Ino || read.Uid != held.Uid || read.Mode != held.Mode || read.Ctim != held.Ctim {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("launch reporter file %s changed before it was opened", entry.Name())
	}
	return os.NewFile(uintptr(fd), entry.Name()), nil
}
