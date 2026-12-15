package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// podTestRepo is the repository of the clone on every fake pod's disk (newSaveFixture).
var podTestRepo = ghrepo.MustParse("acme/widgets")

// podCopyDir is WID-1's own working copy as the pod sees it.
const podCopyDir = "/legion/workspaces/acme/widgets/wid-1"

// podCopy is WID-1's own working copy on a fake issue pod's disk: the fixture, the pod, the
// copy's directory on this machine, and the copy as the listing of the pod's disk reads it.
type podCopy struct {
	f    *saveFixture
	pod  *fakePod
	dir  string
	save copySave
}

// newPodCopy is WID-1's own working copy, a git worktree of the pod's clone at origin's
// legion/WID-1, after change edits it with git in the copy, read from the listing of the disk as
// the pod sees it.
func newPodCopy(t *testing.T, change func(f *saveFixture, dir string)) podCopy {
	t.Helper()
	f := newSaveFixture(t)
	p := f.pod("legion-widgets-wid-1", "WID-1")
	dir := f.copyOf(p, "wid-1", "legion/WID-1")
	if change != nil {
		change(f, dir)
	}
	p.asMounted(t)
	disk, err := listPodDisk(context.Background(), f.pods, p.name)
	if err != nil {
		t.Fatalf("list the pod's disk: %v", err)
	}
	clone := disk.clones[podTestRepo]
	if clone == nil {
		t.Fatalf("the listing holds no clone of %s: %v", podTestRepo, slices.Collect(maps.Keys(disk.clones)))
	}
	copies, refused := clone.workingCopies(disk, "WID-1")
	if len(copies) != 1 || len(refused) != 0 || copies[0].err != nil || copies[0].dir != podCopyDir {
		t.Fatalf("the listing reads the copies %+v and refuses %+v; want the one copy at %s", copies, refused, podCopyDir)
	}
	return podCopy{f: f, pod: p, dir: dir, save: copies[0]}
}

// tree is commit's tree as the run's clone of origin writes it, read in the pod's clone.
func (c podCopy) tree(commit string) []byte {
	return []byte(c.f.git(c.pod.clone(), "ls-tree", "-r", "-z", "--full-tree", commit))
}

// changes is what readPodChanges answers of the copy against trees, a line for each file.
func (c podCopy) changes(t *testing.T, trees ...[]byte) []string {
	t.Helper()
	found, gone, err := readPodChanges(context.Background(), c.f.pods, c.pod.name, c.save.dir, c.save.head, trees, c.save.index)
	if err != nil || gone {
		t.Fatalf("readPodChanges answered gone %v, %v; want the copy's changes", gone, err)
	}
	return changeLines(t, found)
}

// changeLines is each change as its status and path; a change of status ? alone says why.
func changeLines(t *testing.T, found []fileChange) []string {
	t.Helper()
	lines := []string{}
	for _, change := range found {
		if (change.status == '?') != (change.reason != "") {
			t.Fatalf("%c %s has the reason %q: a ? and only a ? says why", change.status, change.path, change.reason)
		}
		lines = append(lines, fmt.Sprintf("%c %s", change.status, change.path))
	}
	return lines
}

// gitWith runs git in dir under the fixture's home with stdin, and answers what it wrote to stdout.
func gitWith(t *testing.T, f *saveFixture, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, f.env, strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// unreadable takes every permission off path until the test ends. Root reads such a file anyway,
// so a test that calls it is skipped under root.
func unreadable(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	})
}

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
// name as it was, as an open does whose name a role swapped for a link to target and back again
// before the script's next look at name.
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
// which asks no O_DIRECTORY and so answers ELOOP under gVisor as under Linux; main's listing
// refused it the same way. With no link the listing reads the disk as under any open.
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
// which answers ELOOP under gVisor as under Linux, as main's comparison did too. With no link it
// compares the copy as under any open.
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

// A working copy whose directory is gone, or whose place holds a file, a FIFO or a socket, answers
// gone: nothing of it is left to compare.
func TestSavePodChangesAnswersGoneForAWorkingCopyThatIsNoDirectory(t *testing.T) {
	t.Parallel()
	for name, replace := range map[string]func(t *testing.T, dir string){
		"removed": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		},
		"a file in its place": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("no directory\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a FIFO in its place": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(dir, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a socket in its place": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mknod(dir, syscall.S_IFSOCK|0o600, 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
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
// A FIFO, a socket and a file the run cannot open are each no directory, and an open of one that
// fails is not read as an unreadable directory.
func TestSavePodChangesReadsANonDirectoryAtADirectorysNameAsDeleted(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, docs string){
		"a FIFO": func(t *testing.T, docs string) {
			if err := syscall.Mkfifo(docs, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a socket": func(t *testing.T, docs string) {
			if err := syscall.Mknod(docs, syscall.S_IFSOCK|0o600, 0); err != nil {
				t.Fatal(err)
			}
		},
		"a file the run cannot open": func(t *testing.T, docs string) {
			if os.Geteuid() == 0 {
				t.Skip("root opens a file of mode 000, so under root this row cannot make the open fail")
			}
			if err := os.WriteFile(docs, []byte("no directory\n"), 0o000); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newPodCopy(t, nil)
			tree := c.tree(c.save.head)
			docs := filepath.Join(c.dir, "docs")
			if err := os.RemoveAll(docs); err != nil {
				t.Fatal(err)
			}
			plant(t, docs)
			found, gone, err := readPodChanges(context.Background(), c.f.pods, c.pod.name, c.save.dir, c.save.head, [][]byte{tree}, c.save.index)
			if got, want := changeLines(t, found), []string{"D docs/guide.md"}; err != nil || gone || !slices.Equal(got, want) {
				t.Fatalf("readPodChanges answered %q, gone %v, %v; want %q", got, gone, err, want)
			}
		})
	}
}

// recordedPods is pods that keep the arguments of each command they run.
type recordedPods struct {
	projectPods
	mu   sync.Mutex
	argv [][]string
}

func (r *recordedPods) exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error {
	r.mu.Lock()
	r.argv = append(r.argv, argv)
	r.mu.Unlock()
	return r.projectPods.exec(ctx, pod, stdin, stdout, argv...)
}

// The commands that read a pod carry no script in their arguments, which kubectl exec sends in
// its request's URL: each script reaches the pod on stdin.
func TestSavePodCommandsCarryNoScriptInTheirArguments(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, nil)
	pods := &recordedPods{projectPods: c.f.pods}
	if _, err := listPodDisk(context.Background(), pods, c.pod.name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readPodChanges(context.Background(), pods, c.pod.name, c.save.dir, c.save.head, [][]byte{c.tree(c.save.head)}, c.save.index); err != nil {
		t.Fatal(err)
	}
	if len(pods.argv) != 2 {
		t.Fatalf("the run ran %d commands in the pod, want the listing and the comparison", len(pods.argv))
	}
	for _, argv := range pods.argv {
		if length := len(strings.Join(argv, " ")); length > 512 {
			t.Fatalf("a command of %d bytes ran in the pod, want at most 512: %.120q", length, strings.Join(argv, " "))
		}
	}
}

// A directory of the layout the listing cannot read fails the listing, naming it, rather than
// leaving its refs out of a listing that reads as whole.
func TestSavePodListingFailsOnADirectoryItCannotRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory of mode 000, so under root this test cannot make one the listing fails to read")
	}
	f := newSaveFixture(t)
	p := f.pod("legion-widgets-wid-1", "WID-1")
	f.git(p.clone(), "branch", "sub/side", "origin/main")
	sub := filepath.Join(p.clone(), ".git", "refs", "heads", "sub")
	if _, err := os.Stat(filepath.Join(sub, "side")); err != nil {
		t.Fatalf("the fixture needs a loose ref under refs/heads/sub: %v", err)
	}
	unreadable(t, sub)

	disk, err := listPodDisk(context.Background(), f.pods, p.name)
	if err == nil {
		t.Fatalf("the listing read with refs/heads/sub unreadable, as %d clones; want it failed", len(disk.clones))
	}
	if !strings.Contains(err.Error(), "refs/heads/sub") {
		t.Fatalf("the listing failed with %q; want the error to name refs/heads/sub", err)
	}
}

// countedPods is pods that count the bytes their commands write to stdout.
type countedPods struct {
	projectPods
	written atomic.Int64
}

func (c *countedPods) exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error {
	return c.projectPods.exec(ctx, pod, stdin, countingWriter{stdout, &c.written}, argv...)
}

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// The pod refuses a file of the listing larger than the run reads before it writes the file, so
// the bound holds in the pod and not only once the bytes reached this process.
func TestSavePodListingRefusesAFileOverItsBoundInThePod(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	p := f.pod("legion-widgets-wid-1", "WID-1")
	huge, err := os.Create(filepath.Join(p.clone(), ".git", "refs", "heads", "huge"))
	if err != nil {
		t.Fatal(err)
	}
	if err := huge.Truncate(listingFileLimit + 1); err != nil {
		t.Fatal(err)
	}
	if err := huge.Close(); err != nil {
		t.Fatal(err)
	}

	pods := &countedPods{projectPods: f.pods}
	_, err = listPodDisk(context.Background(), pods, p.name)
	if err == nil || pods.written.Load() >= listingFileLimit {
		t.Fatalf("the listing of a disk with a ref of %d bytes answered %v after the pod wrote %d bytes; want it refused in the pod, before the file",
			listingFileLimit+1, err, pods.written.Load())
	}
	if !strings.Contains(err.Error(), "refs/heads/huge") {
		t.Fatalf("the listing failed with %q; want the error to name refs/heads/huge", err)
	}
}

// What the copy's git index holds and no commit does is listed as git status lists it: a file
// staged or added with intent to add, as jj adds each file its working-copy commit added, is A;
// a staged edit is M though the working file is as committed; an unmerged path is U once; and a
// skip-worktree file missing from the working copy is no deletion.
func TestSavePodChangesReadTheIndex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, f *saveFixture, dir string)
		want   []string
	}{
		{"a staged new file", func(t *testing.T, f *saveFixture, dir string) {
			f.write(dir, "new.txt", "a new file\n")
			f.git(dir, "add", "new.txt")
		}, []string{"A new.txt"}},
		{"an intent-to-add entry", func(t *testing.T, f *saveFixture, dir string) {
			f.write(dir, "later.txt", "a file added with intent to add\n")
			f.git(dir, "add", "-N", "later.txt")
		}, []string{"A later.txt"}},
		{"a staged edit whose working file is as committed", func(t *testing.T, f *saveFixture, dir string) {
			f.write(dir, "README.md", "widgets, staged\n")
			f.git(dir, "add", "README.md")
			f.write(dir, "README.md", "widgets\n")
		}, []string{"M README.md"}},
		{"an unmerged path", func(t *testing.T, f *saveFixture, dir string) {
			base := f.git(dir, "rev-parse", "HEAD:README.md")
			ours := gitWith(t, f, dir, "ours\n", "hash-object", "-w", "--stdin")
			theirs := gitWith(t, f, dir, "theirs\n", "hash-object", "-w", "--stdin")
			gitWith(t, f, dir, fmt.Sprintf("0 %s\tREADME.md\n100644 %s 1\tREADME.md\n100644 %s 2\tREADME.md\n100644 %s 3\tREADME.md\n",
				strings.Repeat("0", 40), base, ours, theirs), "update-index", "--index-info")
		}, []string{"U README.md"}},
		{"a skip-worktree file that is gone", func(t *testing.T, f *saveFixture, dir string) {
			f.git(dir, "update-index", "--skip-worktree", "docs/guide.md")
			for _, name := range []string{"docs/guide.md", "README.md"} {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
		}, []string{"D README.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newPodCopy(t, func(f *saveFixture, dir string) { tc.change(t, f, dir) })
			if got := c.changes(t, c.tree(c.save.head)); !slices.Equal(got, tc.want) {
				t.Fatalf("changes %q, want %q", got, tc.want)
			}
		})
	}
}

// indexLines is each entry of an index as `git ls-files --stage` writes it.
func indexLines(entries []indexEntry) string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, fmt.Sprintf("%o %s %d\t%s", e.mode, e.oid, e.stage, e.path))
	}
	return strings.Join(lines, "\n")
}

// The listing reads the copy's index in each version git writes: 2, 3 with an entry's extended
// flags, and 4, whose paths are written as what they share with the path before; and one written
// under index.skipHash (as feature.manyFiles sets it), whose checksum is zeros.
func TestSavePodListingReadsEachIndexVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		version  int
		skipHash bool
	}{
		{"version 2", 2, false},
		{"version 3", 3, false},
		{"version 4", 4, false},
		{"version 2 with no checksum", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var staged string
			c := newPodCopy(t, func(f *saveFixture, dir string) {
				f.write(dir, "docs/new.md", "new\n")
				f.write(dir, "docs/newer.md", "newer\n")
				add := []string{"add", "docs/new.md", "docs/newer.md"}
				if tc.skipHash {
					add = append([]string{"-c", "index.skipHash=true"}, add...)
				}
				f.git(dir, add...)
				if tc.version > 2 {
					f.write(dir, "docs/later.md", "later\n")
					f.git(dir, "add", "-N", "docs/later.md")
					f.git(dir, "update-index", "--index-version", strconv.Itoa(tc.version))
				}
				staged = f.git(dir, "ls-files", "--stage")
			})
			index, err := os.ReadFile(filepath.Join(c.pod.clone(), ".git", "worktrees", "wid-1", "index"))
			if err != nil || len(index) < 8+sha1.Size || binary.BigEndian.Uint32(index[4:8]) != uint32(tc.version) {
				t.Fatalf("the fixture's index is not of version %d (%v)", tc.version, err)
			}
			if zeros := bytes.Equal(index[len(index)-sha1.Size:], make([]byte, sha1.Size)); zeros != tc.skipHash {
				t.Fatalf("the fixture's index ends in a checksum of zeros: %v, want %v", zeros, tc.skipHash)
			}
			if got := indexLines(c.save.index); got != staged {
				t.Fatalf("the listing read the index as\n%s\nwant git's own reading\n%s", got, staged)
			}
			want := []string{"A docs/new.md", "A docs/newer.md"}
			if tc.version > 2 {
				want = slices.Insert(want, 0, "A docs/later.md")
			}
			if got := c.changes(t, c.tree(c.save.head)); !slices.Equal(got, want) {
				t.Fatalf("changes %q, want %q", got, want)
			}
		})
	}
}

// A split index, whose entries are partly in a shared file the listing does not hold, refuses its
// copy's comparison rather than read as only the entries it holds.
func TestSavePodListingRefusesASplitIndex(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, func(f *saveFixture, dir string) {
		f.write(dir, "docs/new.md", "new\n")
		f.git(dir, "add", "docs/new.md")
		f.git(dir, "update-index", "--split-index")
		f.write(dir, "later.txt", "later\n")
		f.git(dir, "add", "later.txt")
		if shared, err := filepath.Glob(filepath.Join(f.git(dir, "rev-parse", "--absolute-git-dir"), "sharedindex.*")); err != nil || len(shared) == 0 {
			t.Fatalf("the fixture's index is not split: no shared index beside it (%v)", err)
		}
	})
	found, _, err := readPodChanges(context.Background(), c.f.pods, c.pod.name, c.save.dir, c.save.head, [][]byte{c.tree(c.save.head)}, c.save.index)
	if err == nil {
		t.Fatalf("the copy whose index is split was compared, answering %q; want its comparison refused", changeLines(t, found))
	}
}

// listingTar is a listing as podListingScript writes it, of the files named.
func listingTar(t *testing.T, files [][2]string) []byte {
	t.Helper()
	var listing bytes.Buffer
	archive := tar.NewWriter(&listing)
	for _, file := range files {
		if err := archive.WriteHeader(&tar.Header{Name: file[0], Mode: 0o644, Size: int64(len(file[1])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(archive, file[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return listing.Bytes()
}

// execlessPods is pods whose commands never run, and which say whether one was asked for.
type execlessPods struct {
	ran atomic.Bool
}

func (p *execlessPods) list(context.Context) ([]projectPod, error) { return nil, nil }

func (p *execlessPods) keptVolumes(context.Context) ([]keptVolume, error) { return nil, nil }

func (p *execlessPods) exec(context.Context, string, io.Reader, io.Writer, ...string) error {
	p.ran.Store(true)
	return errors.New("this pod runs no command")
}

// listedIndex reads index as the listing of a clone whose one ref and whose worktree wid-1's HEAD
// are head, and answers its entries, or why the run refused it for that worktree's copy.
func listedIndex(t *testing.T, head string, index []byte) ([]indexEntry, error) {
	t.Helper()
	clone := "repos/github.com/acme/widgets/.git/"
	disk, err := readPodDisk(bytes.NewReader(listingTar(t, [][2]string{
		{clone + "refs/heads/main", head + "\n"},
		{clone + "worktrees/wid-1/HEAD", head + "\n"},
		{clone + "worktrees/wid-1/gitdir", podCopyDir + "/.git\n"},
		{clone + "worktrees/wid-1/index", string(index)},
	})))
	if err != nil {
		t.Fatalf("the listing was refused whole: %v; want an index the run cannot read refused for its copy alone", err)
	}
	entries := disk.clones[podTestRepo].worktrees["wid-1"].index
	pods := &execlessPods{}
	_, _, err = readPodChanges(context.Background(), pods, "legion-widgets-wid-1", podCopyDir, head, [][]byte{{}}, entries)
	if pods.ran.Load() {
		return entries, nil
	}
	if err == nil {
		t.Fatal("readPodChanges answered without comparing the copy's files and without an error")
	}
	return nil, err
}

// An index the run cannot read refuses its copy's comparison in plain words and leaves the rest
// of the listing read: one a role overwrote, every cut of a real one under a checksum that holds,
// and one whose count of entries is far more than its bytes hold. None makes the run panic.
func TestSavePodListingRefusesAMalformedIndexForItsCopyAlone(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	p := f.pod("legion-widgets-wid-1", "WID-1")
	dir := f.copyOf(p, "wid-1", "legion/WID-1")
	f.write(dir, "docs/new.md", "new\n")
	f.git(dir, "add", "docs/new.md")
	f.write(dir, "later.txt", "later\n")
	f.git(dir, "add", "-N", "later.txt")
	head := f.git(dir, "rev-parse", "HEAD")
	p.asMounted(t)
	path := filepath.Join(p.clone(), ".git", "worktrees", "wid-1", "index")
	real, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	whole, err := listedIndex(t, head, real)
	if err != nil || len(whole) != 5 {
		t.Fatalf("the real index read as %d entries (%v), want the 5 of the fixture", len(whole), err)
	}
	body := real[:len(real)-sha1.Size]
	for cut := range len(body) {
		sum := sha1.Sum(body[:cut])
		entries, err := listedIndex(t, head, append(slices.Clip(body[:cut]), sum[:]...))
		if err == nil && indexLines(entries) != indexLines(whole) {
			t.Fatalf("the index cut at byte %d read as\n%s\nwant it refused, or read whole", cut, indexLines(entries))
		}
	}
	header := binary.BigEndian.AppendUint32([]byte("DIRC\x00\x00\x00\x02"), 1<<32-1)
	sum := sha1.Sum(header)
	if entries, err := listedIndex(t, head, append(header, sum[:]...)); err == nil {
		t.Fatalf("an index that counts %d entries in none read as %d; want it refused", 1<<32-1, len(entries))
	}

	if err := os.WriteFile(path, []byte("not an index\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	disk, err := listPodDisk(context.Background(), f.pods, p.name)
	if err != nil {
		t.Fatalf("the listing of a disk whose copy's index is malformed failed whole: %v; want the copy alone refused", err)
	}
	copies, _ := disk.clones[podTestRepo].workingCopies(disk, "WID-1")
	if len(copies) != 1 {
		t.Fatalf("the listing reads the copies %+v, want wid-1", copies)
	}
	found, _, err := readPodChanges(context.Background(), f.pods, p.name, copies[0].dir, copies[0].head, [][]byte{[]byte(f.git(p.clone(), "ls-tree", "-r", "-z", "--full-tree", head))}, copies[0].index)
	if err == nil {
		t.Fatalf("the copy whose index is malformed was compared, answering %q; want its comparison refused", changeLines(t, found))
	}
}

// A clone of SHA-256 objects has an index whose object ids are 32 bytes, which the listing reads
// by the width of the clone's refs.
func TestSavePodListingReadsTheIndexOfASHA256Clone(t *testing.T) {
	t.Parallel()
	f := &saveFixture{t: t, env: fixtureenv.Isolated(t.TempDir())}
	repo := filepath.Join(realDir(t, t.TempDir()), "sha256")
	f.git(filepath.Dir(repo), "init", "-q", "--object-format=sha256", "-b", "main", repo)
	f.write(repo, "README.md", "widgets\n")
	f.write(repo, "docs/guide.md", "how to use widgets\n")
	f.git(repo, "add", "-A")
	f.git(repo, "commit", "-q", "-m", "seed")
	f.write(repo, "later.txt", "later\n")
	f.git(repo, "add", "-N", "later.txt")
	head := f.git(repo, "rev-parse", "HEAD")
	staged := f.git(repo, "ls-files", "--stage")
	index, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if len(head) != 64 {
		t.Fatalf("the fixture's commit %s is no SHA-256 id", head)
	}

	entries, err := listedIndex(t, head, index)
	if err != nil {
		t.Fatalf("the index of a SHA-256 clone was refused: %v", err)
	}
	if got := indexLines(entries); got != staged {
		t.Fatalf("the listing read the index as\n%s\nwant git's own reading\n%s", got, staged)
	}
}

// With the tree of the copy's HEAD and of its own bookmark origin holds as HEAD's child, a file
// is listed only where the working copy matches neither: a copy at HEAD while the bookmark moved
// on is clean, so is a copy equal to the child, and an edit of a file the child deleted is not
// hidden. The letter is the one against HEAD's entry, or the child's where HEAD has none.
func TestSavePodChangesComparesWithEachTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, f *saveFixture, dir string)
		want   []string
	}{
		{"a copy at HEAD while the child moved on", nil, []string{}},
		{"a copy equal to the child", func(t *testing.T, f *saveFixture, dir string) {
			f.write(dir, "README.md", "widgets, as the child has them\n")
			f.write(dir, "four.txt", "four\n")
			if err := os.Remove(filepath.Join(dir, "docs", "guide.md")); err != nil {
				t.Fatal(err)
			}
		}, []string{}},
		{"an edit of a file the child deleted", func(t *testing.T, f *saveFixture, dir string) {
			f.write(dir, "docs/guide.md", "how to use widgets, edited\n")
		}, []string{"M docs/guide.md"}},
		{"a file both trees hold, deleted", func(t *testing.T, f *saveFixture, dir string) {
			if err := os.Remove(filepath.Join(dir, ".github", "workflows", "ci.yaml")); err != nil {
				t.Fatal(err)
			}
		}, []string{"D .github/workflows/ci.yaml"}},
		{"a file both trees hold, edited past both", func(t *testing.T, f *saveFixture, dir string) {
			f.write(dir, "README.md", "widgets, a third way\n")
		}, []string{"M README.md"}},
		{"a file only the child holds, of another kind", func(t *testing.T, f *saveFixture, dir string) {
			if err := os.Symlink("README.md", filepath.Join(dir, "four.txt")); err != nil {
				t.Fatal(err)
			}
		}, []string{"T four.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var child string
			var childTree []byte
			c := newPodCopy(t, func(f *saveFixture, dir string) {
				seed := filepath.Join(realDir(t, t.TempDir()), "child")
				f.git(filepath.Dir(seed), "clone", "-q", f.origin, seed)
				f.git(seed, "checkout", "-q", "--detach", "origin/legion/WID-1")
				f.write(seed, "README.md", "widgets, as the child has them\n")
				f.write(seed, "four.txt", "four\n")
				f.git(seed, "rm", "-q", "docs/guide.md")
				child = f.commit(seed, "four.txt", "four\n")
				childTree = []byte(f.git(seed, "ls-tree", "-r", "-z", "--full-tree", child))
				if parent := f.git(seed, "rev-parse", child+"^"); parent != f.git(dir, "rev-parse", "HEAD") {
					t.Fatalf("the child's parent is %s, want the copy's HEAD", parent)
				}
				if tc.change != nil {
					tc.change(t, f, dir)
				}
			})
			if got := c.changes(t, c.tree(c.save.head), childTree); !slices.Equal(got, tc.want) {
				t.Fatalf("changes %q, want %q", got, tc.want)
			}
		})
	}
}

// A submodule's gitlink is listed as not read, with why, rather than left out.
func TestSavePodChangesSaysItDoesNotReadASubmodule(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, func(f *saveFixture, dir string) {
		f.git(dir, "update-index", "--add", "--cacheinfo", "160000,"+f.git(dir, "rev-parse", "HEAD")+",module")
		f.git(dir, "commit", "-q", "-m", "a submodule")
		if err := os.Mkdir(filepath.Join(dir, "module"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	if got, want := c.changes(t, c.tree(c.save.head)), []string{"? module"}; !slices.Equal(got, want) {
		t.Fatalf("changes %q, want %q", got, want)
	}
}

// A directory where a tracked file was is that file deleted, as git status says, and so is a
// tracked file whose directory became a link: git reads no file beyond a link.
func TestSavePodChangesReadsADirectoryInAFilesPlaceAsGitDoes(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, func(f *saveFixture, dir string) {
		if err := os.Remove(filepath.Join(dir, "README.md")); err != nil {
			t.Fatal(err)
		}
		f.write(dir, "README.md/inside.txt", "a file in a directory where README.md was\n")
		docs := filepath.Join(dir, "docs")
		if err := os.Rename(docs, filepath.Join(dir, "elsewhere")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("elsewhere", docs); err != nil {
			t.Fatal(err)
		}
	})
	if got, want := c.changes(t, c.tree(c.save.head)), []string{"D README.md", "D docs/guide.md"}; !slices.Equal(got, want) {
		t.Fatalf("changes %q, want %q", got, want)
	}
}

// Compare the actual working bytes even when Git normalizes line endings.
func TestSavePodChangesReportsLineEndingOnlyChanges(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, func(f *saveFixture, dir string) {
		f.write(dir, ".gitattributes", "*.txt text eol=crlf\n")
		f.write(dir, "windows.txt", "one\r\ntwo\r\n")
		f.git(dir, "add", ".gitattributes", "windows.txt")
		f.git(dir, "commit", "-q", "-m", "a text file")
		if blob := f.git(dir, "cat-file", "blob", "HEAD:windows.txt"); blob != "one\ntwo" {
			t.Fatalf("git stored windows.txt as %q, want its lines ended by LF", blob)
		}
		f.write(dir, "README.md", "widgets\r\n")
	})
	if content, err := os.ReadFile(filepath.Join(c.dir, "windows.txt")); err != nil || string(content) != "one\r\ntwo\r\n" {
		t.Fatalf("the working windows.txt holds %q (%v), want its lines ended by CRLF", content, err)
	}
	if got, want := c.changes(t, c.tree(c.save.head)), []string{"M README.md", "M windows.txt"}; !slices.Equal(got, want) {
		t.Fatalf("changes %q, want %q", got, want)
	}
}

// lfsPointer is the Git LFS pointer of content.
func lfsPointer(content string) string {
	return fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%x\nsize %d\n", sha256.Sum256([]byte(content)), len(content))
}

// A file whose blob is the Git LFS pointer of its working bytes is clean; one whose working bytes
// are not those the pointer names is M.
func TestSavePodChangesReadsAGitLFSFileAsItsPointer(t *testing.T) {
	t.Parallel()
	c := newPodCopy(t, func(f *saveFixture, dir string) {
		f.write(dir, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
		f.write(dir, "large.bin", lfsPointer("the large file's content\n"))
		f.write(dir, "other.bin", lfsPointer("another large file\n"))
		f.git(dir, "add", ".gitattributes", "large.bin", "other.bin")
		f.git(dir, "commit", "-q", "-m", "two large files")
		f.write(dir, "large.bin", "the large file's content\n")
		f.write(dir, "other.bin", "another large file, edited\n")
	})
	if got, want := c.changes(t, c.tree(c.save.head)), []string{"M other.bin"}; !slices.Equal(got, want) {
		t.Fatalf("changes %q, want %q", got, want)
	}
}

// A file the comparison cannot read, or whose directory it cannot read, is listed as not read,
// with why: it is not a deletion, and it does not stop the comparison of the other files.
func TestSavePodChangesSaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file and a directory of mode 000, so under root this test cannot make one the comparison fails to read")
	}
	c := newPodCopy(t, nil)
	unreadable(t, filepath.Join(c.dir, "README.md"))
	unreadable(t, filepath.Join(c.dir, "docs"))
	if got, want := c.changes(t, c.tree(c.save.head)), []string{"? README.md", "? docs/guide.md"}; !slices.Equal(got, want) {
		t.Fatalf("changes %q, want %q", got, want)
	}
}

// The listing reads a clone's loose refs before its packed-refs, as git does: git pack-refs writes
// packed-refs before it deletes the loose refs it packed, so a ref that moves into packed-refs
// between the two reads is in one or the other, and the listing never reads it as gone.
func TestSavePodListingReadsLooseRefsBeforePackedRefs(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	p := f.pod("legion-widgets-wid-1", "WID-1")
	f.git(p.clone(), "pack-refs", "--all")
	f.git(p.clone(), "update-ref", "refs/heads/loose", f.git(p.clone(), "rev-parse", "HEAD"))

	var listing bytes.Buffer
	if err := podPython(context.Background(), f.pods, p.name, nil, &listing, podListingScript, "/legion", strconv.Itoa(listingFileLimit)); err != nil {
		t.Fatalf("list the pod's disk: %v", err)
	}
	const git = "repos/github.com/acme/widgets/.git/"
	var order []string
	archive := tar.NewReader(&listing)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == git+"packed-refs" || strings.HasPrefix(header.Name, git+"refs/") {
			order = append(order, header.Name)
		}
	}
	if !slices.Contains(order, git+"refs/heads/loose") || slices.Index(order, git+"packed-refs") != len(order)-1 {
		t.Fatalf("the listing holds the clone's refs in the order %q; want each loose ref, refs/heads/loose among them, before packed-refs", order)
	}
}

// podLeakChecker reads a template digest or the Sandbox's record for the current pod's uid.
func TestPodLeakCheckerReadsTheTemplateThenTheSandboxRecord(t *testing.T) {
	t.Parallel()
	const template, served = "aa11", "bb22"
	pushed := func(pod, digest string) map[string]string {
		return map[string]string{podLeakCheckPushedAnnotation: fmt.Sprintf(`{"pod":%q,"manifestSHA256":%q}`, pod, digest)}
	}
	for _, tc := range []struct {
		name        string
		annotations map[string]string
		uid         string
		sandbox     map[string]string
		want        string
	}{
		{name: "the template's own digest", annotations: map[string]string{podLeakCheckerAnnotation: template}, uid: "pod-1", want: template},
		{name: "the template wins over the Sandbox record", annotations: map[string]string{podLeakCheckerAnnotation: template}, uid: "pod-1", sandbox: pushed("pod-1", served), want: template},
		{name: "the Sandbox record of this very pod", uid: "pod-1", sandbox: pushed("pod-1", served), want: served},
		{name: "a Sandbox record of another pod names nothing", uid: "pod-1", sandbox: pushed("pod-2", served), want: ""},
		{name: "a Sandbox record that cannot be read names nothing", uid: "pod-1", sandbox: map[string]string{podLeakCheckPushedAnnotation: "{"}, want: ""},
		{name: "no annotation and no Sandbox record", uid: "pod-1", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := podLeakChecker(tc.annotations, tc.uid, tc.sandbox); got != tc.want {
				t.Fatalf("podLeakChecker = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestKubectlPodsListReadsPushedCheckerFromOwningSandbox(t *testing.T) {
	// Not parallel: it sets PATH and the kubectl fixture paths in the process environment.
	bin := t.TempDir()
	pods := filepath.Join(bin, "pods.json")
	boxes := filepath.Join(bin, "sandboxes.json")
	kubectl := filepath.Join(bin, "kubectl")
	podJSON := `{"items":[{"metadata":{"name":"issue","uid":"pod-uid","labels":{"legion.dev/issue":"WID-1"},"ownerReferences":[{"kind":"Sandbox","name":"box","uid":"box-uid","controller":true}]},"status":{"phase":"Running"}}]}`
	boxJSON := `{"items":[{"metadata":{"name":"box","uid":"box-uid","annotations":{"legion.dev/leak-check-pushed-manifest-sha256":"{\"pod\":\"pod-uid\",\"manifestSHA256\":\"digest\"}"}}}]}`
	for path, body := range map[string]string{pods: podJSON, boxes: boxJSON} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := testexec.WriteFile(kubectl, []byte("#!/bin/sh\nif [ \"$4\" = pods ]; then /bin/cat \"$PODS_JSON\"; else /bin/cat \"$BOXES_JSON\"; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PODS_JSON", pods)
	t.Setenv("BOXES_JSON", boxes)
	k := kubectlPods{namespace: "test", project: "widgets"}
	got, err := k.list(context.Background())
	if err != nil || len(got) != 1 || got[0].checker != "digest" {
		t.Fatalf("list = %+v, %v; want the pushed checker", got, err)
	}
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	one.checker = got[0].checker
	head := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "work.txt", "work\n")
	one.asMounted(t)
	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 || !strings.Contains(stdout, "is not the one the deployment names") || f.originHas(head) {
		t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant refusal under the pushed digest", code, stdout, stderr)
	}
	// A record for the predecessor does not say what the current pod was given.
	stale := `{"items":[{"metadata":{"name":"box","uid":"box-uid","annotations":{"legion.dev/leak-check-pushed-manifest-sha256":"{\"pod\":\"previous-pod\",\"manifestSHA256\":\"digest\"}"}}}]}`
	if err := os.WriteFile(boxes, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	stalePods, err := k.list(context.Background())
	if err != nil || len(stalePods) != 1 {
		t.Fatalf("list stale record = %+v, %v; want one pod", stalePods, err)
	}
	f2 := newSaveFixture(t)
	p2 := f2.pod("legion-widgets-wid-1", "WID-1")
	p2.checker, p2.checkerErr = stalePods[0].checker, stalePods[0].checkerErr
	head2 := f2.commit(f2.copyOf(p2, "wid-1", "legion/WID-1"), "work.txt", "work\n")
	p2.asMounted(t)
	code, stdout, stderr = f2.run(f2.daemon(true))
	if code != 1 || !strings.Contains(stdout, "another pod") || f2.originHas(head2) {
		t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant a stale-record refusal and no push", code, stdout, stderr)
	}
	f3 := newSaveFixture(t)
	annotated := strings.Replace(podJSON, `"labels":`, `"annotations":{"legion.dev/leak-checker-manifest-sha256":"`+f3.checker+`"},"labels":`, 1)
	if err := os.WriteFile(pods, []byte(annotated), 0o600); err != nil {
		t.Fatal(err)
	}
	stalePods, err = k.list(context.Background())
	if err != nil || len(stalePods) != 1 || stalePods[0].checker != f3.checker || stalePods[0].checkerErr != "" {
		t.Fatalf("list annotated pod with stale record = %+v, %v; want the template checker", stalePods, err)
	}
	p3 := f3.pod("legion-widgets-wid-1", "WID-1")
	p3.checker, p3.checkerErr = stalePods[0].checker, stalePods[0].checkerErr
	head3 := f3.commit(f3.copyOf(p3, "wid-1", "legion/WID-1"), "work.txt", "work\n")
	p3.asMounted(t)
	code, stdout, stderr = f3.run(f3.daemon(true))
	if code != 0 || !f3.originHas(head3) {
		t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant the replacement pod's commit saved", code, stdout, stderr)
	}
	if err := os.WriteFile(boxes, []byte(`{"items":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := k.list(context.Background()); err != nil {
		t.Fatalf("list a pod with a template checker and no Sandbox: %v", err)
	}
	if err := os.WriteFile(pods, []byte(podJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(boxes, []byte(`{"items":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := k.list(context.Background()); err == nil {
		t.Fatal("a missing owning Sandbox must not be treated as a pod with no checker")
	}
}
