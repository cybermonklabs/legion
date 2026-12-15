package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The listing opens each directory of the disk's layout below its root without following a
// link: a repos or workspaces directory that is a link to a directory off the disk fails the
// listing, naming the link, and nothing behind it is written.
func TestSavePodListingFollowsNoLinkOnTheWayIn(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"repos", "workspaces"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			p := f.pod("legion-widgets-wid-1", "WID-1")
			f.copyOf(p, "wid-1", "legion/WID-1")
			p.asMounted(t)
			link := filepath.Join(p.root, "legion", name)
			outside := filepath.Join(realDir(t, t.TempDir()), name)
			if err := os.Rename(link, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			before := treeDigest(t, outside)

			disk, err := listPodDisk(context.Background(), f.pods, p.name)
			if err == nil {
				t.Fatalf("the listing went through the link %s: clones %v, working copies %v; want it refused",
					name, slices.Collect(maps.Keys(disk.clones)), slices.Collect(maps.Keys(disk.copies)))
			}
			if !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "symbolic link") {
				t.Fatalf("the listing failed with %q; want the error to name the link %s", err, name)
			}
			if after := treeDigest(t, outside); !maps.Equal(before, after) {
				t.Fatalf("the directory behind the link changed: %s", digestChange(before, after))
			}
		})
	}
}

// The comparison opens the working copy from the disk's root a directory at a time, following no
// link: with workspaces a link to a copy off the disk, it reads nothing there and fails.
func TestSavePodChangesFollowsNoLinkToTheWorkingCopy(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, nil)
	tree := c.tree(c.save.head)
	link := filepath.Join(c.pod.root, "legion", "workspaces")
	outside := filepath.Join(realDir(t, t.TempDir()), "workspaces")
	if err := os.Rename(link, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	c.f.write(filepath.Join(outside, "acme", "widgets", "wid-1"), "README.md", "edited off the disk\n")

	found, gone, err := readPodChanges(context.Background(), c.f.pods, c.pod.name, c.save.dir, c.save.head, [][]byte{tree}, c.save.index)
	if err == nil || gone || len(found) > 0 {
		t.Fatalf("readPodChanges answered %v, gone %v, %v; want an error naming the link workspaces", changeLines(t, found), gone, err)
	}
	if !strings.Contains(err.Error(), "workspaces") || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("readPodChanges failed with %q; want the error to name the link workspaces", err)
	}
}

// followingPods is pods whose python3 runs each pod script after preamble, Python that changes how
// the script's opens behave (followingOpen, swappedOpen, redirectedOpen).
type followingPods struct {
	projectPods
	preamble string
}

func (p followingPods) exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error {
	if len(argv) < 5 || argv[0] != "python3" || argv[3] != podPythonLoader {
		return p.projectPods.exec(ctx, pod, stdin, stdout, argv...)
	}
	size, err := strconv.Atoi(argv[4])
	if err != nil {
		return err
	}
	script := make([]byte, size)
	if _, err := io.ReadFull(stdin, script); err != nil {
		return err
	}
	script = append([]byte(p.preamble), script...)
	argv = slices.Clone(argv)
	argv[4] = strconv.Itoa(len(script))
	return p.projectPods.exec(ctx, pod, io.MultiReader(bytes.NewReader(script), stdin), stdout, argv...)
}

// followingOpen is Python that makes an os.open with O_DIRECTORY drop O_NOFOLLOW, as gVisor's
// does on a link to a directory (rolefile.go, OpenDirectory); an open without O_DIRECTORY refuses
// a link there as under Linux, so this emulation follows only what gVisor follows.
const followingOpen = `import os as _os
_open = _os.open
def _following(path, flags, mode=0o777, *, dir_fd=None):
    if flags & _os.O_DIRECTORY:
        flags &= ~_os.O_NOFOLLOW
    return _open(path, flags, mode, dir_fd=dir_fd)
_os.open = _following
`

// raced is followingOpen where the script's first open of name runs race instead, Python that
// reads the open's arguments and _target, the path target.
func raced(name, target, race string) string {
	return followingOpen + fmt.Sprintf(`_raced, _target = bytes.fromhex(%q), bytes.fromhex(%q)
_follow = _os.open
def _racing(path, flags, mode=0o777, *, dir_fd=None):
    global _raced
    if _os.fsencode(path) != _raced:
        return _follow(path, flags, mode, dir_fd=dir_fd)
    _raced = None
%s
_os.open = _racing
`, hex.EncodeToString([]byte(name)), hex.EncodeToString([]byte(target)), race)
}

// swappedOpen is followingOpen where a link to target takes name's place just before the script's
// first open of name, as a role's swap between the script's lstat of name and its open would.
func swappedOpen(name, target string) string {
	return raced(name, target, `    _os.unlink(path, dir_fd=dir_fd)
    _os.symlink(_target, path, dir_fd=dir_fd)
    return _follow(path, flags, mode, dir_fd=dir_fd)`)
}

// redirectedOpen is followingOpen where the script's first open of name opens target and leaves
// name as it was.
func redirectedOpen(name, target string) string {
	return raced(name, target, `    return _follow(_target, flags, mode)`)
}

// linkedDir moves the directory name of the disk at legion into outside and leaves a link to it
// in its place, and answers followingOpen.
func linkedDir(name string) func(t *testing.T, legion, outside string) string {
	return func(t *testing.T, legion, outside string) string {
		link := filepath.Join(legion, name)
		if err := os.Rename(link, filepath.Join(outside, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, name), link); err != nil {
			t.Fatal(err)
		}
		return followingOpen
	}
}

// The listing refuses a link where the layout has a directory, under an open that follows a link
// as gVisor's does with O_DIRECTORY (followingOpen): a repos or workspaces directory that is a link
// fails the listing, naming the path, and nothing off the disk changes. A link a role swaps in for
// a clone's HEAD between the listing's lstat of it and its open is refused by the file's own open,
// which asks no O_DIRECTORY and so answers ELOOP under gVisor as under Linux. With no link the
// listing reads the disk as under any open.
func TestSavePodListingRefusesALinkItsOpenFollowed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// plant changes the pod's disk at legion, with outside a directory off the disk, and
		// answers the Python the listing runs after.
		plant func(t *testing.T, legion, outside string) string
		// want is what the listing's error holds, or "" where the listing reads the disk.
		want string
	}{
		{"no link", func(*testing.T, string, string) string { return followingOpen }, ""},
		{"repos a link", linkedDir("repos"), "repos is a symbolic link, which this run does not follow"},
		{"workspaces a link", linkedDir("workspaces"), "workspaces is a symbolic link, which this run does not follow"},
		{"a link swapped in for a clone's HEAD", func(t *testing.T, legion, outside string) string {
			head, err := os.ReadFile(filepath.Join(legion, "repos", "github.com", "acme", "widgets", ".git", "HEAD"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(outside, "HEAD"), head, 0o644); err != nil {
				t.Fatal(err)
			}
			return swappedOpen("HEAD", filepath.Join(outside, "HEAD"))
		}, "repos/github.com/acme/widgets/.git/HEAD: Too many levels of symbolic links"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			p := f.pod("legion-widgets-wid-1", "WID-1")
			f.copyOf(p, "wid-1", "legion/WID-1")
			p.asMounted(t)
			outside := realDir(t, t.TempDir())
			preamble := tc.plant(t, filepath.Join(p.root, "legion"), outside)
			before := treeDigest(t, outside)

			disk, err := listPodDisk(context.Background(), followingPods{f.pods, preamble}, p.name)
			if after := treeDigest(t, outside); !maps.Equal(before, after) {
				t.Fatalf("the listing changed the directory off the disk: %s", digestChange(before, after))
			}
			if tc.want == "" {
				if err != nil {
					t.Fatalf("the listing of a disk with no link failed: %v", err)
				}
				clone := disk.clones[podTestRepo]
				if clone == nil {
					t.Fatalf("the listing holds no clone of %s", podTestRepo)
				}
				if copies, refused := clone.workingCopies(disk, "WID-1"); len(copies) != 1 || len(refused) != 0 || copies[0].dir != podCopyDir {
					t.Fatalf("the listing reads the copies %+v and refuses %+v; want the one copy at %s", copies, refused, podCopyDir)
				}
				return
			}
			if err == nil {
				t.Fatalf("the listing read clones %v and working copies %v; want it refused with %q",
					slices.Collect(maps.Keys(disk.clones)), slices.Collect(maps.Keys(disk.copies)), tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the listing failed with %q; want %q", err, tc.want)
			}
		})
	}
}

// The comparison reads nothing through a link, under an open that follows a link as gVisor's does
// with O_DIRECTORY (followingOpen): with workspaces a link to a copy off the disk it fails, naming
// the link; a tracked file whose directory is a link is deleted, as git reads it; and another file
// renamed over a file's name while it is opened is not read, with why. A link a role swaps in for
// a file between the comparison's lstat of it and its open is refused by the file's own open,
// which answers ELOOP under gVisor as under Linux. With no link it compares the copy as under any
// open.
func TestSavePodChangesRefusesALinkItsOpenFollowed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// plant changes the copy c, with outside a directory off the disk, and answers the Python
		// the comparison runs after.
		plant func(t *testing.T, c podCopy, outside string) string
		// want is each change, a ? with its reason; err is what the comparison's error holds where
		// it fails.
		want []string
		err  string
	}{
		{"no link", func(_ *testing.T, c podCopy, _ string) string {
			c.f.write(c.dir, "README.md", "widgets, edited\n")
			c.f.write(c.dir, "docs/guide.md", "how to use widgets, edited\n")
			return followingOpen
		}, []string{"M README.md", "M docs/guide.md"}, ""},
		{"workspaces a link", func(t *testing.T, c podCopy, outside string) string {
			preamble := linkedDir("workspaces")(t, filepath.Join(c.pod.root, "legion"), outside)
			c.f.write(filepath.Join(outside, "workspaces", "acme", "widgets", "wid-1"), "README.md", "edited off the disk\n")
			return preamble
		}, nil, "workspaces is a symbolic link, which this run does not follow"},
		{"docs a link", func(t *testing.T, c podCopy, _ string) string {
			docs := filepath.Join(c.dir, "docs")
			if err := os.Rename(docs, filepath.Join(c.dir, "elsewhere")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("elsewhere", docs); err != nil {
				t.Fatal(err)
			}
			return followingOpen
		}, []string{"D docs/guide.md"}, ""},
		{"a link swapped in for README.md", func(_ *testing.T, c podCopy, outside string) string {
			c.f.write(c.dir, "README.md", "widgets, edited\n")
			c.f.write(outside, "README.md", "widgets\n")
			return swappedOpen("README.md", filepath.Join(outside, "README.md"))
		}, []string{"? README.md: it could not be read: Too many levels of symbolic links"}, ""},
		{"another file opened for README.md", func(_ *testing.T, c podCopy, outside string) string {
			c.f.write(c.dir, "README.md", "widgets, edited\n")
			c.f.write(outside, "README.md", "widgets\n")
			return redirectedOpen("README.md", filepath.Join(outside, "README.md"))
		}, []string{"? README.md: it changed while this run opened it"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newPodCopy(t, nil)
			tree := c.tree(c.save.head)
			pods := followingPods{c.f.pods, tc.plant(t, c, realDir(t, t.TempDir()))}

			found, gone, err := readPodChanges(context.Background(), pods, c.pod.name, c.save.dir, c.save.head, [][]byte{tree}, c.save.index)
			got := []string{}
			for _, change := range found {
				line := fmt.Sprintf("%c %s", change.status, change.path)
				if change.reason != "" {
					line += ": " + change.reason
				}
				got = append(got, line)
			}
			if tc.err != "" {
				if err == nil || gone || len(found) > 0 || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("readPodChanges answered %q, gone %v, %v; want an error holding %q", got, gone, err, tc.err)
				}
				return
			}
			if err != nil || gone || !slices.Equal(got, tc.want) {
				t.Fatalf("readPodChanges answered %q, gone %v, %v; want %q", got, gone, err, tc.want)
			}
		})
	}
}

// The launcher's git pack-refs, and its removal of a stale lock, can delete or replace a file of
// a clone while the listing has it open, with no pause to stop it. The listing reads the file its
// open found and goes on: a loose ref deleted once opened, and a packed-refs another renamed over
// once opened, still give their refs.
func TestSavePodListingReadsAFileRemovedWhileItIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// plant prepares the clone and answers the Python the listing runs after; ref is a ref
		// the listing must still hold.
		plant func(f *saveFixture, clone string) string
		ref   string
	}{
		{"a loose ref deleted once opened", func(f *saveFixture, clone string) string {
			f.git(clone, "update-ref", "refs/heads/packed-away", "HEAD")
			return raced("packed-away", "", `    fd = _follow(path, flags, mode, dir_fd=dir_fd)
    _os.unlink(path, dir_fd=dir_fd)
    return fd`)
		}, "refs/heads/packed-away"},
		{"packed-refs replaced once opened", func(f *saveFixture, clone string) string {
			f.git(clone, "update-ref", "refs/heads/packed", "HEAD")
			f.git(clone, "pack-refs", "--all")
			return raced("packed-refs", "", `    fd = _follow(path, flags, mode, dir_fd=dir_fd)
    new = _follow("packed-refs.new", _os.O_WRONLY | _os.O_CREAT | _os.O_EXCL, 0o644, dir_fd=dir_fd)
    _os.write(new, _os.pread(fd, 1 << 20, 0))
    _os.close(new)
    _os.rename("packed-refs.new", path, src_dir_fd=dir_fd, dst_dir_fd=dir_fd)
    return fd`)
		}, "refs/heads/packed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			p := f.pod("legion-widgets-wid-1", "WID-1")
			f.copyOf(p, "wid-1", "legion/WID-1")
			preamble := tc.plant(f, p.clone())
			want := f.git(p.clone(), "rev-parse", tc.ref)
			p.asMounted(t)

			disk, err := listPodDisk(context.Background(), followingPods{f.pods, preamble}, p.name)
			if err != nil {
				t.Fatalf("the listing failed: %v", err)
			}
			clone := disk.clones[podTestRepo]
			if clone == nil {
				t.Fatalf("the listing holds no clone of %s", podTestRepo)
			}
			if got := clone.refs[tc.ref]; got != want {
				t.Fatalf("the listing holds %s at %q; want %s", tc.ref, got, want)
			}
		})
	}
}

// inPlaceOf answers what removes path and makes another entry there with plant.
func inPlaceOf(plant func(path string) error) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := plant(path); err != nil {
			t.Fatal(err)
		}
	}
}

// nonDirectories puts something that is no directory at a path, in place of what is there. The
// socket is made with mknod, so no bind meets the length bound of a socket's path.
var nonDirectories = map[string]func(t *testing.T, path string){
	"a file":   inPlaceOf(func(path string) error { return os.WriteFile(path, []byte("no directory\n"), 0o644) }),
	"a FIFO":   inPlaceOf(func(path string) error { return syscall.Mkfifo(path, 0o600) }),
	"a socket": inPlaceOf(func(path string) error { return syscall.Mknod(path, syscall.S_IFSOCK|0o600, 0) }),
}

// A working copy whose directory is gone, or whose place holds a file, a FIFO or a socket, answers
// gone: nothing of it is left to compare.
func TestSavePodChangesAnswersGoneForAWorkingCopyThatIsNoDirectory(t *testing.T) {
	t.Parallel()
	cases := maps.Clone(nonDirectories)
	cases["removed"] = func(t *testing.T, dir string) {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	for name, replace := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newPodCopy(t, nil)
			tree := c.tree(c.save.head)
			replace(t, c.dir)
			found, gone, err := readPodChanges(context.Background(), c.f.pods, c.pod.name, c.save.dir, c.save.head, [][]byte{tree}, c.save.index)
			if err != nil || !gone || len(found) > 0 {
				t.Fatalf("readPodChanges answered %v, gone %v, %v; want gone", changeLines(t, found), gone, err)
			}
		})
	}
}

// A tracked directory whose name holds no directory reads as git reads it: its files are deleted.
// A file, a FIFO, a socket and a file the run cannot open are each no directory, and an open of one
// that fails is not read as an unreadable directory.
func TestSavePodChangesReadsANonDirectoryAtADirectorysNameAsDeleted(t *testing.T) {
	t.Parallel()
	cases := maps.Clone(nonDirectories)
	cases["a file the run cannot open"] = func(t *testing.T, docs string) {
		nonDirectories["a file"](t, docs)
		unreadable(t, docs)
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newPodCopy(t, nil)
			tree := c.tree(c.save.head)
			plant(t, filepath.Join(c.dir, "docs"))
			found, gone, err := readPodChanges(context.Background(), c.f.pods, c.pod.name, c.save.dir, c.save.head, [][]byte{tree}, c.save.index)
			if got, want := changeLines(t, found), []string{"D docs/guide.md"}; err != nil || gone || !slices.Equal(got, want) {
				t.Fatalf("readPodChanges answered %q, gone %v, %v; want %q", got, gone, err, want)
			}
		})
	}
}
