package rolefile

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestReadRefusesAnythingButARegularFileWithinItsBound(t *testing.T) {
	const limit = 16
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("leak-check-v15\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		path    func(t *testing.T) string
		want    string
		refusal string
	}{
		{"a regular file", func(*testing.T) string { return regular }, "leak-check-v15\n", ""},
		{"an empty file", func(t *testing.T) string { return write(t, filepath.Join(dir, "empty"), nil) }, "", ""},
		{"a file at the bound", func(t *testing.T) string {
			return write(t, filepath.Join(dir, "at"), bytes.Repeat([]byte("x"), limit))
		}, string(bytes.Repeat([]byte("x"), limit)), ""},
		{"a file past the bound", func(t *testing.T) string {
			return write(t, filepath.Join(dir, "past"), bytes.Repeat([]byte("x"), limit+1))
		}, "", "is larger than 16 bytes"},
		{"a symlink to /dev/zero", func(t *testing.T) string { return link(t, "/dev/zero", filepath.Join(dir, "zero")) }, "", "is a symlink"},
		{"a symlink to a regular file", func(t *testing.T) string { return link(t, regular, filepath.Join(dir, "to-regular")) }, "", "is a symlink"},
		{"a dangling symlink", func(t *testing.T) string {
			return link(t, filepath.Join(dir, "nothing"), filepath.Join(dir, "dangling"))
		}, "", "is a symlink"},
		{"a fifo", func(t *testing.T) string {
			path := filepath.Join(dir, "fifo")
			if err := syscall.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		}, "", "is a fifo"},
		{"a socket", func(t *testing.T) string {
			if runtime.GOOS != "linux" {
				t.Skip("open(2) answers a socket with ENXIO on Linux alone")
			}
			path := filepath.Join(testtmp.Dir(t, "socket"), "socket")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			return path
		}, "", "is a socket"},
		{"a directory", func(*testing.T) string { return dir }, "", "is a directory"},
		{"a device", func(*testing.T) string { return "/dev/null" }, "", "is a device"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path(t)
			type answer struct {
				body []byte
				err  error
			}
			done := make(chan answer, 1)
			go func() {
				body, err := Read(path, limit)
				done <- answer{body, err}
			}()
			got := testwait.Receive(t, "Read("+path+")", done)
			switch {
			case tc.refusal == "" && got.err != nil:
				t.Fatalf("Read(%s) = %v, want %q", path, got.err, tc.want)
			case tc.refusal == "" && string(got.body) != tc.want:
				t.Fatalf("Read(%s) = %q, want %q", path, got.body, tc.want)
			case tc.refusal != "" && (got.err == nil || got.err.Error() != path+" "+tc.refusal):
				t.Fatalf("Read(%s) = %q, %v; want the refusal %q", path, got.body, got.err, path+" "+tc.refusal)
			}
		})
	}
	t.Run("a missing file", func(t *testing.T) {
		if _, err := Read(filepath.Join(dir, "missing"), limit); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Read of a missing file = %v, want an error fs.ErrNotExist matches", err)
		}
	})
}

func TestOpenRegularRefusesAFifoItWouldWriteAsAFifo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		flag int
	}{
		{"write-only", unix.O_WRONLY},
		{"write-only, creating what is missing", unix.O_WRONLY | unix.O_CREAT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				file, err := OpenRegular(unix.AT_FDCWD, path, path, tc.flag, 0o600)
				if err == nil {
					_ = file.Close()
				}
				done <- err
			}()
			if err := testwait.Receive(t, "OpenRegular("+path+")", done); err == nil || err.Error() != path+" is a fifo" {
				t.Fatalf("OpenRegular(%s) = %v, want the refusal %q", path, err, path+" is a fifo")
			}
			if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
				t.Fatalf("the fifo %s is no longer there as it was (%v, %v)", path, info, err)
			}
		})
	}
}

func TestRemoveTreeAnswersAParentThatIsAFifo(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "worktrees")
	if err := syscall.Mkfifo(parent, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- RemoveTree(filepath.Join(parent, "infra-1")) }()
	if err := testwait.Receive(t, "RemoveTree under the fifo "+parent, done); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("RemoveTree under a fifo answered %v, want ENOTDIR", err)
	}
	if info, err := os.Lstat(parent); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the fifo %s is no longer there as it was (%v, %v)", parent, info, err)
	}
}

func TestRemoveTreeFollowsNoLink(t *testing.T) {
	victim := func(t *testing.T) (dir, file string) {
		t.Helper()
		dir = filepath.Join(t.TempDir(), "victim")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir, write(t, filepath.Join(dir, "precious"), []byte("kept\n"))
	}
	survives := func(t *testing.T, file string) {
		t.Helper()
		if body, err := os.ReadFile(file); err != nil || string(body) != "kept\n" {
			t.Fatalf("%s was touched by the removal: %q, %v", file, body, err)
		}
	}
	t.Run("a link to a directory under a directory it cannot be unlinked from", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("as root a 0555 directory does not stop the unlink, so the walk never opens the link")
		}
		target, file := victim(t)
		tree := filepath.Join(t.TempDir(), "tree")
		locked := filepath.Join(tree, "locked")
		if err := os.MkdirAll(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		link(t, target, filepath.Join(locked, "link"))
		if err := os.Chmod(locked, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		err := RemoveTree(tree)
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("RemoveTree(%s) = %v, want the link's unlink refused (permission denied)", tree, err)
		}
		survives(t, file)
	})
	t.Run("the path itself a link to a directory", func(t *testing.T) {
		target, file := victim(t)
		path := link(t, target, filepath.Join(t.TempDir(), "link"))
		if err := RemoveTree(path); err != nil {
			t.Fatalf("RemoveTree(%s) = %v, want the link removed", path, err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the link %s is still there (%v)", path, err)
		}
		survives(t, file)
	})
	t.Run("a parent that is a link, however the path spells it", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "target")
		if err := os.MkdirAll(filepath.Join(target, "x", "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		file := write(t, filepath.Join(target, "x", "deep", "f"), []byte("kept\n"))
		lnk := link(t, target, filepath.Join(base, "lnk"))
		sep := string(filepath.Separator)
		for _, path := range []string{lnk + sep + "x", lnk + sep + "x" + sep, lnk + sep + sep + "x", lnk + sep + "." + sep + "x"} {
			if err := RemoveTree(path); err == nil || !strings.Contains(err.Error(), lnk+" is a symlink") {
				t.Errorf("RemoveTree(%q) = %v, want the parent refused as %q", path, err, lnk+" is a symlink")
			}
			survives(t, file)
		}
	})
	t.Run("a tree with a link in it", func(t *testing.T) {
		target, file := victim(t)
		tree := filepath.Join(t.TempDir(), "tree")
		if err := os.MkdirAll(filepath.Join(tree, "a", "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(tree, "a", "b", "file"), []byte("x"))
		link(t, target, filepath.Join(tree, "a", "link"))
		if err := RemoveTree(tree); err != nil {
			t.Fatalf("RemoveTree(%s) = %v, want the whole tree removed", tree, err)
		}
		if _, err := os.Lstat(tree); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there (%v)", tree, err)
		}
		survives(t, file)
	})
	t.Run("a tree and a link under a descriptor", func(t *testing.T) {
		target, file := victim(t)
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "tree", "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "tree", "a", "file"), []byte("x"))
		link(t, target, filepath.Join(dir, "tree", "a", "link"))
		link(t, target, filepath.Join(dir, "link"))
		dirfd, err := OpenDirectory(unix.AT_FDCWD, dir, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(dirfd)
		for _, name := range []string{"tree", "link"} {
			if err := RemoveTreeAt(dirfd, dir, name); err != nil {
				t.Fatalf("RemoveTreeAt(%s, %q) = %v, want it removed", dir, name, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s is still there (%v)", filepath.Join(dir, name), err)
			}
		}
		survives(t, file)
	})
	t.Run("what is not there", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		for _, path := range []string{missing, filepath.Join(missing, "under")} {
			if err := RemoveTree(path); err != nil {
				t.Errorf("RemoveTree(%s) = %v, want nil, as os.RemoveAll answers", path, err)
			}
		}
	})
}

func TestRemoveTreeFollowsNoLinkOnAKernelThatWould(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root a 0555 directory does not stop the unlink, so the walk never opens the link")
	}
	var opened []string
	directoryOpen = func(dirfd int, name string, flag int, perm uint32) (int, error) {
		opened = append(opened, name)
		if flag&unix.O_DIRECTORY != 0 && flag&unix.O_NOFOLLOW != 0 {
			flag &^= unix.O_NOFOLLOW
		}
		return Openat(dirfd, name, flag, perm)
	}
	t.Cleanup(func() { directoryOpen = Openat })

	target := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	precious := write(t, filepath.Join(target, "precious"), []byte("kept\n"))
	tree := filepath.Join(t.TempDir(), "tree")
	locked := filepath.Join(tree, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	link(t, target, filepath.Join(locked, "link"))
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	err := RemoveTree(tree)
	if body, readErr := os.ReadFile(precious); readErr != nil || string(body) != "kept\n" {
		t.Fatalf("%s was touched by the removal on a kernel that follows the link (%q, %v); RemoveTree answered %v", precious, body, readErr, err)
	}
	if !slices.Contains(opened, "locked") {
		t.Fatalf("the walk opened %v through the kernel, not the directory holding the link: RemoveTree is not the walk this test measures", opened)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("RemoveTree(%s) = %v, want the link's unlink refused (permission denied)", tree, err)
	}
}

func TestRemoveTreeRemovesAnEmptyDirectoryItCannotOpen(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root every directory opens, so the walk never meets one it cannot")
	}
	for _, tc := range []struct {
		name  string
		paths func(t *testing.T, root string) (stripped, path string)
		mode  os.FileMode
	}{
		{"an empty directory at 0000 inside the tree", func(t *testing.T, root string) (string, string) {
			return filepath.Join(root, "tree", "a"), filepath.Join(root, "tree")
		}, 0o000},
		{"an empty directory at 0300 inside the tree", func(t *testing.T, root string) (string, string) {
			return filepath.Join(root, "tree", "a"), filepath.Join(root, "tree")
		}, 0o300},
		{"the tree itself an empty directory at 0000", func(t *testing.T, root string) (string, string) {
			return filepath.Join(root, "tree"), filepath.Join(root, "tree")
		}, 0o000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stripped, path := tc.paths(t, root)
			if err := os.MkdirAll(stripped, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(stripped, tc.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(stripped, 0o755) })
			if err := RemoveTree(path); err != nil {
				t.Fatalf("RemoveTree(%s) = %v, want nil, as os.RemoveAll answers", path, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s is still there (%v)", path, err)
			}
		})
	}
}

func TestRemoveTreeAnswersTheUnlinkForAFileItCanNeitherUnlinkNorRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root a 0555 directory does not stop the unlink, so the walk never opens the file")
	}
	tree := filepath.Join(t.TempDir(), "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	file := write(t, filepath.Join(tree, "file"), []byte("kept\n"))
	if err := os.Chmod(file, 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tree, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tree, 0o755) })
	err := RemoveTree(tree)
	var refused *fs.PathError
	if !errors.As(err, &refused) || refused.Op != "unlinkat" || refused.Path != file || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("RemoveTree(%s) = %v, want the unlink of %s refused for permission", tree, err, file)
	}
	if _, err := os.Lstat(file); err != nil {
		t.Errorf("%s is gone (%v), want it left as it was", file, err)
	}
}

func TestRemoveTreeOfADeepTreeHoldsItsMemoryBound(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and removes 3,000 directories")
	}
	const depth = 3000
	const bound = 4 << 20
	root := t.TempDir()
	chain := filepath.Join(root, "a")
	dir, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for level := range depth {
		if err := unix.Mkdirat(dir, "a", 0o755); err != nil {
			_ = unix.Close(dir)
			t.Fatalf("level %d: %v", level, err)
		}
		next, err := unix.Openat(dir, "a", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		_ = unix.Close(dir)
		if err != nil {
			t.Fatalf("level %d: %v", level, err)
		}
		dir = next
	}
	_ = unix.Close(dir)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	err = RemoveTree(chain)
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("RemoveTree of a chain %d deep: %v", depth, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("%s holds %v (%v) after the removal, want nothing", root, entries, err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	grown := int64(after.StackInuse) - int64(before.StackInuse)
	t.Logf("removing a chain %d deep took %s, allocated %d heap bytes and grew the stack %d bytes",
		depth, took, allocated, grown)
	if int64(allocated)+grown > bound {
		t.Fatalf("removing a chain %d deep allocated %d heap bytes and grew the stack %d bytes, want at most %d together",
			depth, allocated, grown, bound)
	}
}

func TestRemoveTreeReadsAWideDirectoryInBatches(t *testing.T) {
	const wide = 3000
	prefix := strings.Repeat("n", 111)
	child := strings.Repeat("c", 111)
	tree := func(t *testing.T) (dir string, names, subdirectories []string, opened map[string]int) {
		t.Helper()
		dir = filepath.Join(t.TempDir(), "tree")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range wide {
			name := prefix + strconv.Itoa(10000+i)
			names = append(names, name)
			path := filepath.Join(dir, name)
			if i%10 != 0 {
				write(t, path, nil)
				continue
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
			files := 1
			if i%100 == 0 {
				files = 60
			}
			for j := range files {
				write(t, filepath.Join(path, child+strconv.Itoa(10000+j)), nil)
			}
			subdirectories = append(subdirectories, path)
		}
		opened = map[string]int{}
		directoryOpen = func(dirfd int, name string, flag int, perm uint32) (int, error) {
			opened[name]++
			return Openat(dirfd, name, flag, perm)
		}
		t.Cleanup(func() { directoryOpen = Openat })
		return dir, names, subdirectories, opened
	}
	t.Run("every entry can go", func(t *testing.T) {
		dir, _, _, opened := tree(t)
		if err := RemoveTree(dir); err != nil {
			t.Fatalf("RemoveTree(%s) = %v", dir, err)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s is still there (%v)", dir, err)
		}
		if opened["tree"] < 2 {
			t.Errorf("the walk opened %s %d times, want once for each batch of its %d entries, more than once", dir, opened["tree"], wide)
		}
	})
	t.Run("no entry can go", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("as root a 0555 directory does not stop the unlinks")
		}
		dir, names, subdirectories, opened := tree(t)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		err := RemoveTree(dir)
		var refused *fs.PathError
		if !errors.As(err, &refused) || refused.Op != "unlinkat" || filepath.Dir(refused.Path) != dir || !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("RemoveTree(%s) = %v, want the unlink of an entry of it refused for permission", dir, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != wide {
			t.Errorf("%s holds %d entries (%v), want all %d left", dir, len(entries), err, wide)
		}
		if opened["tree"] != 1 {
			t.Errorf("the walk opened %s %d times, want once, read on past each batch none of which went", dir, opened["tree"])
		}
		var unvisited, again []string
		for _, name := range names {
			switch opened[name] {
			case 1:
			case 0:
				unvisited = append(unvisited, name)
			default:
				again = append(again, name)
			}
		}
		if len(unvisited) != 0 || len(again) != 0 {
			t.Errorf("the walk passed over %d of the %d entries and opened %d more than once, want each opened once; passed over %v, opened again %v",
				len(unvisited), wide, len(again), firstOf(unvisited), firstOf(again))
		}
		for _, path := range subdirectories {
			if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
				t.Errorf("%s holds %d entries (%v), want the walk below to have emptied it", path, len(entries), err)
				break
			}
		}
	})
}

func firstOf(names []string) []string {
	return names[:min(len(names), 3)]
}

func TestRemoveTreeRemovesNothingAbovePath(t *testing.T) {
	var opened []string
	directoryOpen = func(dirfd int, name string, flag int, perm uint32) (int, error) {
		opened = append(opened, name)
		return -1, unix.EACCES
	}
	t.Cleanup(func() { directoryOpen = Openat })
	root := t.TempDir()
	kept := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(root, "a") + string(filepath.Separator) + ".",
		kept + string(filepath.Separator) + "..",
		kept + string(filepath.Separator) + ".." + string(filepath.Separator),
		string(filepath.Separator),
	} {
		if err := RemoveTree(path); !errors.Is(err, unix.EINVAL) {
			t.Errorf("RemoveTree(%q) = %v, want EINVAL", path, err)
		}
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("RemoveTree(%q) removed %s (%v)", path, kept, err)
		}
	}
	for _, row := range []struct{ dir, name string }{
		{filepath.Join(root, "a"), ""},
		{filepath.Join(root, "a"), "."},
		{filepath.Join(root, "a"), ".."},
		{root, filepath.Join("a", "b")},
	} {
		dirfd, err := unix.Open(row.dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(dirfd) })
		if err := RemoveTreeAt(dirfd, row.dir, row.name); !errors.Is(err, unix.EINVAL) {
			t.Errorf("RemoveTreeAt(%s, %q) = %v, want EINVAL", row.dir, row.name, err)
		}
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("RemoveTreeAt(%s, %q) removed %s (%v)", row.dir, row.name, kept, err)
		}
	}
	if err := RemoveTree(""); err != nil {
		t.Errorf(`RemoveTree("") = %v, want nil`, err)
	}
	if len(opened) != 0 {
		t.Fatalf("RemoveTree or RemoveTreeAt opened %q for a path it refuses, want no open", opened)
	}
	directoryOpen = Openat
	if err := RemoveTree(kept + string(filepath.Separator)); err != nil {
		t.Fatalf("RemoveTree(%q) = %v, want nil", kept+string(filepath.Separator), err)
	}
	if _, err := os.Lstat(kept); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("RemoveTree of %s with a trailing separator left it (%v)", kept, err)
	}
}

func write(t *testing.T, path string, body []byte) string {
	t.Helper()
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func link(t *testing.T, target, path string) string {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestARenameTakesOnlyAFreeName(t *testing.T) {
	for _, c := range []struct {
		name   string
		rename func(dirfd int, from, to string) error
	}{
		{"RenameNoReplace", RenameNoReplace},
		{"RenameUnlessThere", RenameUnlessThere},
	} {
		t.Run(c.name, func(t *testing.T) { requireTakesOnlyAFreeName(t, c.rename) })
	}
}

func requireTakesOnlyAFreeName(t *testing.T, rename func(dirfd int, from, to string) error) {
	t.Helper()
	t.Run("by path", func(t *testing.T) {
		dir := t.TempDir()
		takesOnlyAFreeName(t, dir, unix.AT_FDCWD, func(name string) string { return filepath.Join(dir, name) }, rename)
	})
	t.Run("under a directory descriptor", func(t *testing.T) {
		dir := t.TempDir()
		dirfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatalf("open %s: %v", dir, err)
		}
		t.Cleanup(func() { _ = unix.Close(dirfd) })
		takesOnlyAFreeName(t, dir, dirfd, func(name string) string { return name }, rename)
	})
}

func takesOnlyAFreeName(t *testing.T, dir string, dirfd int, named func(string) string, rename func(dirfd int, from, to string) error) {
	t.Helper()
	write(t, filepath.Join(dir, "from"), []byte("moved\n"))
	taken := write(t, filepath.Join(dir, "taken"), []byte("kept\n"))
	link(t, filepath.Join(dir, "elsewhere"), filepath.Join(dir, "linked"))
	for _, to := range []string{"taken", "linked"} {
		if err := rename(dirfd, named("from"), named(to)); !errors.Is(err, unix.EEXIST) {
			t.Errorf("rename onto %s = %v, want EEXIST", to, err)
		}
	}
	if body, err := os.ReadFile(taken); err != nil || string(body) != "kept\n" {
		t.Errorf("the taken name holds %q, %v; want it kept", body, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "elsewhere")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the link's target was made: %v", err)
	}
	if err := rename(dirfd, named("from"), named("free")); err != nil {
		t.Fatalf("rename onto a free name = %v, want it taken", err)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "free")); err != nil || string(body) != "moved\n" {
		t.Errorf("the free name holds %q, %v; want the moved file", body, err)
	}
}

func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	held := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		held[path] = info.Mode().String()
		if entry.Type().IsRegular() {
			body, err := os.ReadFile(path)
			held[path] += " " + string(body)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func TestACallOnAPathFollowsNoSymlinkAnywhereInIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		call func(dir string) error
	}{
		{"OpenFile", func(dir string) error {
			file, err := OpenFile(filepath.Join(dir, "file"), unix.O_RDWR|unix.O_CREAT|unix.O_TRUNC, 0o600)
			if err == nil {
				_ = file.Close()
			}
			return err
		}},
		{"StatFile", func(dir string) error { _, err := StatFile(filepath.Join(dir, "file")); return err }},
		{"Remove", func(dir string) error { return Remove(filepath.Join(dir, "file")) }},
		{"ReadNames", func(dir string) error { _, err := ReadNames(dir); return err }},
		{"OpenDir", func(dir string) error {
			opened, err := OpenDir(dir)
			if err == nil {
				_ = opened.Close()
			}
			return err
		}},
		{"MakeDirectories", func(dir string) error { return MakeDirectories(filepath.Join(dir, "made", "below"), 0o700) }},
	} {
		for _, at := range []string{"the directory", "a directory above it"} {
			t.Run(tc.name+" with a symlink at "+at, func(t *testing.T) {
				t.Parallel()
				root, elsewhere := realTempDir(t), t.TempDir()
				dir := filepath.Join(root, "above", "dir")
				linked, target := dir, elsewhere
				if at != "the directory" {
					linked, target = filepath.Dir(dir), elsewhere
					elsewhere = filepath.Join(elsewhere, "dir")
				}
				if err := os.MkdirAll(elsewhere, 0o700); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(elsewhere, "file"), []byte("kept"))
				if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
					t.Fatal(err)
				}
				link(t, target, linked)
				before := tree(t, target)
				if err := tc.call(dir); err == nil || err.Error() != linked+" is a symlink" {
					t.Errorf("%s through %s = %v, want the refusal %q", tc.name, linked, err, linked+" is a symlink")
				}
				if after := tree(t, target); !maps.Equal(after, before) {
					t.Errorf("%s changed what the symlink points to:\n got %q\nwant %q", tc.name, after, before)
				}
			})
		}
	}
}

func TestACallOnAPathWorksOnPlainDirectories(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	dir := filepath.Join(root, "a", "b")
	if err := MakeDirectories(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := MakeDirectories(dir, 0o700); err != nil {
		t.Errorf("MakeDirectories of a directory that is there = %v", err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("MakeDirectories made %v (%v), want a private directory", info, err)
	}
	file := write(t, filepath.Join(dir, "file"), []byte("kept"))
	if err := MakeDirectories(file, 0o700); err == nil || err.Error() != file+" is a file" {
		t.Errorf("MakeDirectories over a file = %v, want the refusal %q", err, file+" is a file")
	}
	opened, err := OpenFile(file, unix.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = opened.Close()
	if info, err := StatFile(file); err != nil || info.Size() != 4 {
		t.Errorf("StatFile = %v, %v, want the 4 bytes of the file", info, err)
	}
	other := link(t, file, filepath.Join(dir, "other"))
	if err := Remove(other); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(file); err != nil {
		t.Errorf("Remove of a symlink removed what it points to: %v", err)
	}
	write(t, filepath.Join(dir, "a-first"), nil)
	if names, err := ReadNames(dir); err != nil || !slices.Equal(names, []string{"a-first", "file"}) {
		t.Errorf("ReadNames = %q, %v, want the names in order", names, err)
	}
	directory, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	if directory.Name() != dir {
		t.Errorf("OpenDir gave the name %s, want %s", directory.Name(), dir)
	}
	if names, err := ReadNamesAt(int(directory.Fd()), ".", dir); err != nil || !slices.Equal(names, []string{"a-first", "file"}) {
		t.Errorf("ReadNamesAt = %q, %v, want the names in order", names, err)
	}
	if err := Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := StatFile(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("StatFile of a removed file = %v, want fs.ErrNotExist", err)
	}
}

func TestATemporaryFileIsNewAndPrivateInTheDirectoryThatIsOpen(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	dir := filepath.Join(root, "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dirfd, name, err := Walk(filepath.Join(dir, "x"))
	if err != nil || name != "x" {
		t.Fatalf("Walk = %q, %v", name, err)
	}
	defer CloseWalked(dirfd)
	moved := filepath.Join(root, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var names []string
	for range 2 {
		file, err := CreateTemp(dirfd, dir, "state.json.new.")
		if err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
		base := filepath.Base(file.Name())
		if !strings.HasPrefix(base, "state.json.new.") || len(base) == len("state.json.new.") || filepath.Dir(file.Name()) != dir {
			t.Errorf("CreateTemp named its file %s", file.Name())
		}
		info, err := os.Lstat(filepath.Join(moved, base))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the file is %v (%v) in the directory that is open, want one that only its owner reads", info, err)
		}
		names = append(names, base)
	}
	if names[0] == names[1] {
		t.Errorf("two files have the name %s", names[0])
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the directory now at the path has %v (%v), want nothing", left, err)
	}
}

func TestFindBelowCountsTheDirectoryThatHoldsTheFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, err string
		build           func(t *testing.T, dir, elsewhere string)
	}{
		{name: "a directory that is not there", build: func(*testing.T, string, string) {}},
		{name: "a symlink before the directory that holds the file", path: "DIR/b/name", build: func(t *testing.T, dir, elsewhere string) {
			if err := os.MkdirAll(filepath.Join(dir, "b"), 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "b", "name"), []byte("kept"))
			link(t, elsewhere, filepath.Join(dir, "a"))
		}},
		{name: "a symlink and a plain file below the directory", err: "DIR/a is a symlink", build: func(t *testing.T, dir, elsewhere string) {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, elsewhere, filepath.Join(dir, "a"))
			write(t, filepath.Join(dir, "b"), []byte("kept"))
		}},
		{name: "a fifo at the name", err: "DIR/a/name is a fifo", build: func(t *testing.T, dir, _ string) {
			if err := os.MkdirAll(filepath.Join(dir, "a"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(dir, "a", "name"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a directory that is a symlink", err: "DIR is a symlink", build: func(t *testing.T, dir, elsewhere string) {
			if err := os.Mkdir(filepath.Join(elsewhere, "a"), 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(elsewhere, "a", "name"), []byte("apart"))
			link(t, elsewhere, dir)
		}},
		{name: "a directory that is a file", err: "DIR is no directory", build: func(t *testing.T, dir, _ string) {
			write(t, dir, []byte("kept"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, elsewhere := filepath.Join(realTempDir(t), "dir"), t.TempDir()
			write(t, filepath.Join(elsewhere, "name"), []byte("apart"))
			tc.build(t, dir, elsewhere)
			path, err := FindBelow(dir, "name")
			text := ""
			if err != nil {
				text = strings.ReplaceAll(err.Error(), dir, "DIR")
			}
			if strings.ReplaceAll(path, dir, "DIR") != tc.path || text != tc.err {
				t.Errorf("FindBelow = %q, %v, want %q, %q", path, err, tc.path, tc.err)
			}
		})
	}
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
