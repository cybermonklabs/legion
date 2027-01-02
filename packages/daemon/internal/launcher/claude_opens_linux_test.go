//go:build linux

package launcher

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"golang.org/x/sys/unix"
)

const (
	restoreUnderSlashEnv      = "LEGION_LAUNCHER_TEST_RESTORE_UNDER_SLASH"
	restoreMakesUnderSlashEnv = "LEGION_LAUNCHER_TEST_RESTORE_MAKES_UNDER_SLASH"
)

func init() {
	helperChildVariables = append(helperChildVariables, restoreUnderSlashEnv, restoreMakesUnderSlashEnv)
}

func TestClaudeKeeperOpensTheTranscriptAsOftenForManyRowsAsForOne(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_opens")
	c := newKeeperRig(t, dsnFile)
	request := c.savedRows(t, 128)
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(watch) })
	if _, err := unix.InotifyAddWatch(watch, c.transcript, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	for _, rows := range []int{1, 32, 128} {
		asked := request
		asked.Rows = request.Rows[:rows]
		if reply := c.k.answer(context.Background(), asked); reply.Kind != keeperCommitted || len(reply.Receipts) != rows {
			t.Fatalf("%d saved rows = %+v, want a receipt for each", rows, reply)
		}
		events := make([]byte, 64<<10)
		n, err := unix.Read(watch, events)
		if err != nil {
			t.Fatal(err)
		}
		opens := 0
		for at := 0; at < n; at += unix.SizeofInotifyEvent {
			if binary.NativeEndian.Uint32(events[at+4:])&unix.IN_OPEN != 0 {
				opens++
			}
		}
		if opens != 2 {
			t.Errorf("the check of %d rows opened the transcript %d times, want 2: before the table's bytes are read and after", rows, opens)
		}
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreBelowASearchOnlyDirectorySyncsNothingAboveItsRoot(t *testing.T) {
	above := realTempDir(t)
	root := filepath.Join(above, "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(above, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(above, 0o700) })
	config := filepath.Join(root, agentConfigDir)
	path := filepath.Join(config, "envoy-host-records-"+claudeSession+".ndjson")
	synced := directorySyncs(t, path)
	err := writeRestored(path, []byte("{\"row\":1}\n"), nil, root)
	want := []string{syncOf(root, "no file"), syncOf(config, "{\"row\":1}\n")}
	if err != nil || !slices.Equal(*synced, want) {
		t.Errorf("a restore below a root in a directory it may only search answered %v and synced %q, want no error and %q", err, *synced, want)
	}
}

func TestARestoreWhereEveryDirectoryIsOnTheDeviceOfSlashSyncsUpToItsRootAndNoFurther(t *testing.T) {
	t.Parallel()
	said, err := restoreUnderSlash(t)
	want := fmt.Sprintf("helper one device=true restore=<nil> synced=%q\n",
		[]string{"/state/claude/projects", "/state/claude", "/state", "/state/claude/projects/-legion-workspaces-legion-220"})
	if err != nil || !strings.Contains(said, want) {
		t.Errorf("the restore below / of its own answered %v:\n%s\nwant the line\n%s", err, said, want)
	}
}

func TestARestoreThatMakesItsRootInSlashSyncsSlash(t *testing.T) {
	t.Parallel()
	said, err := restoreUnderSlash(t, restoreMakesUnderSlashEnv+"=1")
	want := fmt.Sprintf("helper one device=true restore=<nil> synced=%q\n",
		[]string{"/", "/state/claude/projects", "/state/claude", "/state", "/state/claude/projects/-legion-workspaces-legion-220"})
	if err != nil || !strings.Contains(said, want) {
		t.Errorf("the restore that makes /state in the / of its own answered %v:\n%s\nwant the line\n%s", err, said, want)
	}
}

func restoreUnderSlash(t *testing.T, env ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, reentry(t, "TestRestoreUnderSlashHelper")...)
	helper.Env = append(append(os.Environ(), restoreUnderSlashEnv+"="+realTempDir(t)), env...)
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	said, err := helper.CombinedOutput()
	return string(said), err
}

func TestRestoreUnderSlashHelper(t *testing.T) {
	t.Parallel()
	top := os.Getenv(restoreUnderSlashEnv)
	if top == "" {
		return
	}
	fail := func(err error) {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	if err := syscall.Chroot(top); err != nil {
		fail(err)
	}
	if err := os.Chdir("/"); err != nil {
		fail(err)
	}
	if os.Getenv(restoreMakesUnderSlashEnv) == "" {
		if err := os.Mkdir("/state", 0o700); err != nil {
			fail(err)
		}
	}
	path := filepath.Join("/state", agentConfigDir, "projects", "-legion-workspaces-legion-220", claudeSession+".jsonl")
	var synced []string
	syncDirectory = func(directory *os.File) error {
		got, err := directory.Stat()
		if err != nil {
			return err
		}
		named, err := os.Stat(directory.Name())
		if err != nil {
			return err
		}
		if !os.SameFile(got, named) {
			return fmt.Errorf("the descriptor synced as %s holds another directory", directory.Name())
		}
		synced = append(synced, directory.Name()+pathMark(directory.Name(), path))
		return directory.Sync()
	}
	restored := writeRestored(path, []byte("{\"n\":1}\n"), nil, "/state")
	var slash, state syscall.Stat_t
	if err := syscall.Lstat("/", &slash); err != nil {
		fail(err)
	}
	if err := syscall.Lstat("/state", &state); err != nil {
		fail(err)
	}
	fmt.Printf("helper one device=%t restore=%v synced=%q\n", slash.Dev == state.Dev, restored, synced)
	os.Exit(0)
}
