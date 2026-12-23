//go:build unix

package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Each file that print writes keeps the mode, the owner and the group of the file of that name
// that it replaces, and a new file gets the owner and the group of the spec directory, where the
// process may give them (TestSameOwnerAsksForWhatTheProcessMayGive): a run as root in a
// container over a bind-mounted checkout leaves the host user's files as they were. A file that
// the run does not change, which print links or, where the system refuses the link, copies, keeps
// them too. Alternate group IDs are supplied by the fixture, not by the process's groups.
// The control uses the real file system and the directory's original group.
func TestPrintKeepsTheModeAndTheOwnerOfEachFile(t *testing.T) {
	t.Parallel()
	const changed = "---\ntype: term\nid: first-term\nname: first term\ndefinition:\n  - A term is a unit of meaning.\n"
	const kept = "---\ntype: term\nid: kept-term\nname: kept term\ndefinition:\n  - A term stays as it is.\n"
	approvedChanged := strings.Replace(changed, "unit", "part", 1)
	const added = "---\ntype: component\nid: a-part\nname: a part\nkind: component\npurpose:\n  - It holds a part.\n"
	approved := writeApproved(t, map[string]string{"first-term": approvedChanged, "kept-term": kept, "a-part": added})
	a := readApprovedFile(t, approved)
	for _, row := range []struct {
		name       string
		mode       fs.FileMode
		group      int
		refuseLink bool
	}{
		{"the control: mode 0644 and the group of the process", 0o644, -1, false},
		{"mode 0600 and another group", 0o600, fixtureOtherGroup, false},
		{"mode 0640 and another group, where the system refuses a hard link", 0o640, fixtureOtherGroup, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(specTestScratch(t), "spec")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "terms.yaml"), []byte(changed))
			writeFile(t, filepath.Join(dir, "kept.yaml"), []byte(kept))
			var fsys fileSystem = osFileSystem{}
			group := row.group
			if group == -1 {
				info, err := os.Lstat(dir)
				if err != nil {
					t.Fatal(err)
				}
				group = int(info.Sys().(*syscall.Stat_t).Gid)
			} else {
				fixture := newOwnerFixture(fixtureIdentity)
				if row.refuseLink {
					fixture.fileSystem = callFS{func(op, path string, do func() error) error {
						if op == "link" && strings.HasSuffix(path, "kept.yaml") {
							return &os.LinkError{Op: "link", Old: path, New: path, Err: syscall.EXDEV}
						}
						return do()
					}}
				}
				for _, path := range []string{dir, filepath.Join(dir, "terms.yaml"), filepath.Join(dir, "kept.yaml")} {
					fixture.giveGroup(t, path, group)
				}
				fsys = fixture
			}
			for _, name := range []string{"terms.yaml", "kept.yaml"} {
				if err := os.Chmod(filepath.Join(dir, name), row.mode); err != nil {
					t.Fatal(err)
				}
			}
			var stderr strings.Builder
			if code := printApproved(io.Discard, &stderr, fsys, approved, a, []string{"first-term", "a-part"}, dir, printBounds{limit: 1 << 20}); code != 0 {
				t.Fatalf("print: exit %d, stderr %q", code, stderr.String())
			}
			if got := specFiles(t, dir); got["terms.yaml"] != approvedChanged || got["kept.yaml"] != kept || got["components.yaml"] != added {
				t.Fatalf("%s holds %q, want the run's texts", dir, got)
			}
			for name, want := range map[string]fs.FileMode{"terms.yaml": row.mode, "kept.yaml": row.mode, "components.yaml": 0o644} {
				info, err := fsys.lstat(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != want {
					t.Errorf("%s has the mode %v, want %v", name, info.Mode().Perm(), want)
				}
				if gid := int(info.Sys().(*syscall.Stat_t).Gid); gid != group {
					t.Errorf("%s has the group %d, want %d", name, gid, group)
				}
			}
		})
	}
}

// sameOwner asks the system only for what the process may give the entry that print made and that
// entry does not already have: a process as root may give any owner and group; another may give
// its own user, which each entry that it makes already has, and any group that it belongs to, as
// chown(2) lets the owner of an entry give it a group of its own. So a member of the spec
// directory's group who runs print leaves the group its access, and a run over an entry of
// another user writes it as itself, as git does. The rows read what sameOwner asks of the system
// through a stand-in that records each call and answers nothing. The three rows that ask for
// nothing are the controls, and the row of another user with a group of the process is the one
// that asked for nothing before mayGive answered each part.
func TestSameOwnerAsksForWhatTheProcessMayGive(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		identity processIdentity
		uid, gid int
		want     string
	}{
		{"as root: another user and the group the entry already has", rootIdentity, 1, fixtureGroup, "1:-1"},
		{"as root: root and another group", rootIdentity, 0, fixtureOtherGroup, "-1:2002"},
		{"as root: another user and another group", rootIdentity, 1, fixtureOtherGroup, "1:2002"},
		{"the control as root: root and its group, which the entry already has", rootIdentity, 0, fixtureGroup, ""},
		{"another of the process's groups, which the entry does not have", fixtureIdentity, fixtureUser, fixtureOtherGroup, "-1:2002"},
		{"another user and a group of the process", fixtureIdentity, fixtureUser + 1, fixtureOtherGroup, "-1:2002"},
		{"the control: another user and a group that the process is not in", fixtureIdentity, fixtureUser + 1, 2003, ""},
		{"the control: another user and the group that the entry already has", fixtureIdentity, fixtureUser + 1, fixtureGroup, ""},
		{"the control: the process's own user and group, which the entry already has", fixtureIdentity, fixtureUser, fixtureGroup, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			from, to := filepath.Join(dir, "old"), filepath.Join(dir, "new")
			writeFile(t, from, []byte("---\n"))
			writeFile(t, to, []byte("---\n"))
			fixture := newOwnerFixture(row.identity)
			fixture.owners[inodeOf(t, from)] = [2]uint32{uint32(row.uid), uint32(row.gid)}
			old, err := fixture.lstat(from)
			if err != nil {
				t.Fatal(err)
			}
			var asked []string
			fixture.beforeChown = func(path string, uid, gid int) error {
				if path != to {
					t.Fatalf("sameOwner asked for the owner of %s, want %s", path, to)
				}
				asked = append(asked, fmt.Sprintf("%d:%d", uid, gid))
				return nil
			}
			if err := sameOwner(fixture, to, "the new file", from, old); err != nil {
				t.Fatalf("sameOwner: %v", err)
			}
			if got := strings.Join(asked, " "); got != row.want {
				t.Errorf("sameOwner asked the system for %q, want %q", got, row.want)
			}
		})
	}
}

// A refusal names what print asked the system for, the owner alone, the group alone or both, and
// a way out that depends on whether the process is root (refusedOwner). A run as root that asked
// for an owner is told to run as the owner, not as root, which it already is. A run as root that
// asked for the group alone asked it for an entry that root already owns, so it is told to run as
// a user in that group. A run as a user, which asked only for a group that it already belongs to,
// is told to run as root, not as a member of that group.
func TestARefusalOfAnOwnerNamesWhatPrintAskedFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		uid, gid      int
		root          bool
		asked, wayOut string
	}{
		{7, 8, true, "the owner and the group of f, 7:8", "run print as the owner of f"},
		{7, -1, true, "the owner of f, 7", "run print as the owner of f"},
		{-1, 8, true, "the group of f, 8", "run print as a user in that group"},
		{-1, 8, false, "the group of f, 8", "run print as root"},
	} {
		if asked, wayOut := refusedOwner("f", row.uid, row.gid, row.root); asked != row.asked || wayOut != row.wayOut {
			t.Errorf("refusedOwner(%d, %d, root %t) = %q, %q; want %q, %q", row.uid, row.gid, row.root, asked, wayOut, row.asked, row.wayOut)
		}
	}
}

// A spec file that another program turns into a symbolic link after the run read it, and before
// print writes the new file in its place, is no file whose mode print may keep: a link's mode is
// 0777. print refuses the run with that line and changes nothing, and the link stays. The stand-in
// makes the link when print makes its new directory, after the read. The control is the same run
// with no link made, which writes the file with its old mode.
func TestPrintRefusesASpecFileThatBecameALinkAfterTheRead(t *testing.T) {
	t.Parallel()
	const term = "---\ntype: term\nid: first-term\nname: first term\ndefinition:\n  - A term is a unit of meaning.\n"
	approvedTerm := strings.Replace(term, "unit", "part", 1)
	approved := writeApproved(t, map[string]string{"first-term": approvedTerm})
	a := readApprovedFile(t, approved)
	for _, swap := range []bool{false, true} {
		t.Run(map[bool]string{false: "the control: no link", true: "a link in the place of the file"}[swap], func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "spec")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "terms.yaml")
			writeFile(t, file, []byte(term))
			if err := os.Chmod(file, 0o600); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "elsewhere.yaml")
			writeFile(t, target, []byte(term))
			made := false
			fsys := callFS{func(op, path string, do func() error) error {
				if op == "mkdir" && swap && !made {
					made = true
					if err := os.Remove(file); err != nil {
						return err
					}
					if err := os.Symlink(target, file); err != nil {
						return err
					}
				}
				return do()
			}}
			var stderr strings.Builder
			code := printApproved(io.Discard, &stderr, fsys, approved, a, []string{"first-term"}, dir, printBounds{limit: 1 << 20})
			info, err := os.Lstat(file)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case !swap && (code != 0 || info.Mode() != 0o600):
				t.Errorf("print: exit %d, stderr %q, the file of mode %v; want exit 0 and mode 0600", code, stderr.String(), info.Mode())
			case swap && (code != 2 || !strings.Contains(stderr.String(), "is no regular file") || info.Mode()&fs.ModeSymlink == 0):
				t.Errorf("print: exit %d, stderr %q, the entry of mode %v; want exit 2, the refusal of the link, and the link as it was", code, stderr.String(), info.Mode())
			}
			if names := dirNames(t, filepath.Dir(dir)); !slices.Equal(names, []string{"spec"}) {
				t.Errorf("beside %s: %q, want nothing", dir, names)
			}
		})
	}
}

const (
	fixtureUser       = 1001
	fixtureGroup      = 2001
	fixtureOtherGroup = 2002
)

var (
	fixtureIdentity = processIdentity{uid: fixtureUser, gid: fixtureGroup, groups: func() ([]int, error) {
		return []int{fixtureOtherGroup}, nil
	}}
	rootIdentity = processIdentity{uid: 0, gid: fixtureGroup}
)

// ownerFixture supplies only UID and GID. All paths, modes, inodes, links and exchanges are
// real. Ownership follows the inode across links and exchange without requiring chown(2).
type ownerFixture struct {
	fileSystem
	identity    processIdentity
	owners      map[uint64][2]uint32
	beforeChown func(path string, uid, gid int) error
}

func newOwnerFixture(identity processIdentity) *ownerFixture {
	return &ownerFixture{fileSystem: osFileSystem{}, identity: identity, owners: make(map[uint64][2]uint32)}
}

func (o *ownerFixture) ownerIdentity() processIdentity { return o.identity }

func (o *ownerFixture) giveGroup(t *testing.T, path string, gid int) {
	t.Helper()
	o.owners[inodeOf(t, path)] = [2]uint32{uint32(o.identity.uid), uint32(gid)}
}

type ownerInfo struct {
	fs.FileInfo
	stat syscall.Stat_t
}

func (o *ownerInfo) Sys() any { return &o.stat }

func (o *ownerFixture) lstat(path string) (fs.FileInfo, error) {
	info, err := o.fileSystem.lstat(path)
	if err != nil {
		return nil, err
	}
	stat := *info.Sys().(*syscall.Stat_t)
	owner, held := o.owners[uint64(stat.Ino)]
	if !held {
		owner = [2]uint32{uint32(o.identity.uid), uint32(o.identity.gid)}
	}
	stat.Uid, stat.Gid = owner[0], owner[1]
	return &ownerInfo{FileInfo: info, stat: stat}, nil
}

func (o *ownerFixture) lchown(path string, uid, gid int) error {
	if o.beforeChown != nil {
		if err := o.beforeChown(path, uid, gid); err != nil {
			return err
		}
	}
	info, err := o.lstat(path)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if uid >= 0 {
		stat.Uid = uint32(uid)
	}
	if gid >= 0 {
		stat.Gid = uint32(gid)
	}
	o.owners[uint64(stat.Ino)] = [2]uint32{stat.Uid, stat.Gid}
	return nil
}
