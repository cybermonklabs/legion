package testbin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

// OMPHome puts in home, a fresh HOME a test runs omp under, the native module omp would otherwise
// write there on its first run: one .node file of about 125 MiB at the pin, the variant the CPU
// runs, which omp extracts from its own binary into .omp/natives/<version>-<digest prefix> (the
// version and the first 12 hexadecimal digits of the embedded addons' digest) under any HOME that
// lacks it. Oh My Pi reads that directory from elsewhere only under a variable a test would have to
// set (getNativesDir, @oh-my-pi/pi-natives native/natives-dir.js, in this order): PI_NATIVES_DIR or
// OMP_DOWNLOAD_ROOT, which no pod or pane sets, then $XDG_CACHE_HOME/omp/natives when
// $XDG_CACHE_HOME/omp exists, then natives under OMP_CONFIG_ROOT, which moves its whole config
// root, else under ~/$PI_CONFIG_DIR, which is .omp unless set. The file is instead a hardlink to one
// copy per omp binary under the user's cache directory, or a symlink to it where home is on another
// filesystem than the cache (linkTree), so a case writes none of them and its HOME holds nothing of
// the operator's own ~/.omp. The copy's files are read-only: every test HOME shares their inodes,
// so a write through one link would reach all.
//
// It assumes the test's environment sets none of those variables: a test that sets one reads
// omp's natives where that variable names, and links them there itself.
//
// The plugins' real-binary tests keep the same copy (packages/pi-shared/test/omp-natives.ts): the
// same directory, name, layout, lock, fill and links, so either language fills it for the other. A
// change to one is a change to both.
func OMPHome(t *testing.T, omp, home string) {
	t.Helper()
	cache, err := nativesCache(omp)
	if err != nil {
		t.Fatalf("the natives cache for %s: %v", omp, err)
	}
	if err := linkTree(cache, filepath.Join(home, ".omp", "natives"), os.Link); err != nil {
		t.Fatalf("link %s's natives into %s: %v", omp, home, err)
	}
}

var nativesCaches sync.Map

func nativesCache(omp string) (string, error) {
	lookup, _ := nativesCaches.LoadOrStore(omp, sync.OnceValues(func() (string, error) {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return fillNativesCache(filepath.Join(cache, "legion", "test-omp-natives"), omp)
	}))
	return lookup.(func() (string, error))()
}

func fillNativesCache(root, omp string) (string, error) {
	digest, embedded, err := readBinary(omp)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	cache := filepath.Join(root, digest)
	lock, err := os.OpenFile(cache+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", fmt.Errorf("lock %s: %w", lock.Name(), err)
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	if _, err := os.Stat(cache); err == nil {
		return cache, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	prefix := digest + ".fill-"
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		dead := filepath.Join(root, name)
		if err := os.RemoveAll(dead); err != nil {
			return "", err
		}
	}
	staging, err := os.MkdirTemp(root, prefix)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	home := filepath.Join(staging, "home")
	extract := exec.Command(omp, "config", "get", "compaction.remoteEndpoint", "--json")
	extract.Dir, extract.Env = staging, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	if out, err := extract.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%s config get under the fresh HOME %s: %w\n%s", omp, home, err, out)
	}
	natives := filepath.Join(home, ".omp", "natives")
	extracted := map[string]int64{}
	if err := filepath.WalkDir(natives, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		extracted[entry.Name()] = info.Size()
		return os.Chmod(path, 0o500)
	}); err != nil {
		return "", fmt.Errorf("the natives %s extracted: %w", omp, err)
	}
	if len(extracted) == 0 {
		return "", fmt.Errorf("%s extracted no native under %s (its write failed), so nothing is cached", omp, natives)
	}
	for _, name := range slices.Sorted(maps.Keys(extracted)) {
		size, ok := embedded[name]
		if !ok {
			return "", fmt.Errorf("%s extracted %s under %s, which it embeds no native of that name for, so nothing is cached", omp, name, natives)
		}
		if size != extracted[name] {
			return "", fmt.Errorf("%s embeds %s at %d bytes, but extracted it at %d under %s, so nothing is cached", omp, name, size, extracted[name], natives)
		}
	}
	if err := os.Rename(natives, cache); err != nil {
		return "", err
	}
	return cache, nil
}

var (
	embeddedMarker = []byte(`filename: "pi_natives.`)
	embeddedNative = regexp.MustCompile(`^filename: "(pi_natives\.[^"/]+)", size: ([0-9]+)`)
)

func readBinary(path string) (string, map[string]int64, error) {
	read, err := lookpath.ResolveSessionAgent(path)
	if err != nil {
		return "", nil, err
	}
	named := path
	if read != path {
		named = path + " (read at " + read + ")"
	}
	file, err := os.Open(read)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", nil, err
	}
	data, err := syscall.Mmap(int(file.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return "", nil, fmt.Errorf("map %s: %w", named, err)
	}
	defer func() { _ = syscall.Munmap(data) }()
	embedded := map[string]int64{}
	for rest := data; ; {
		at := bytes.Index(rest, embeddedMarker)
		if at < 0 {
			break
		}
		match := embeddedNative.FindSubmatch(rest[at:min(len(rest), at+256)])
		rest = rest[at+len(embeddedMarker):]
		if match == nil {
			continue
		}
		name := string(match[1])
		size, err := strconv.ParseInt(string(match[2]), 10, 64)
		if err != nil {
			return "", nil, fmt.Errorf("%s lists %s at size %q: %w", named, name, match[2], err)
		}
		if listed, ok := embedded[name]; ok && listed != size {
			return "", nil, fmt.Errorf("%s lists %s at %d bytes and at %d", named, name, listed, size)
		}
		embedded[name] = size
	}
	if len(embedded) == 0 {
		return "", nil, fmt.Errorf("%s lists no embedded natives (%s), so no file it extracted could be checked", named, embeddedNative)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16]), embedded, nil
}

func linkTree(source, destination string, hardLink func(oldname, newname string) error) error {
	source, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		err = hardLink(path, target)
		if errors.Is(err, syscall.EXDEV) {
			return os.Symlink(path, target)
		}
		return err
	})
}
