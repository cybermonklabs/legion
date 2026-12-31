package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func earlierRepackRun(t *testing.T) (dir, suffix string) {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), repackRunPrefix)
	if err != nil {
		t.Fatalf("make an earlier run's directory: %v", err)
	}
	suffix = strings.TrimPrefix(filepath.Base(dir), repackRunPrefix)
	if err := os.Mkdir(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatalf("make an earlier run's directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "PG_VERSION"), []byte("18\n"), 0o600); err != nil {
		t.Fatalf("make an earlier run's cluster: %v", err)
	}
	return dir, suffix
}

func repackRunLeft(dir string) string { return repackRunLine(dir, "") }

func repackRunLeftInDoubt(dir, why string) string {
	return repackRunLine(dir, ", and its server may still run ("+why+")")
}

func repackRunLine(dir, server string) string {
	return "versions-repack-check: an earlier run may have left " + dir + ", which can hold document text" + server + "; inspect it before deleting anything"
}

func repackSaidOf(t *testing.T, what, said string, want ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(said, "\n"), "\n")
	slices.Sort(lines)
	slices.Sort(want)
	if !slices.Equal(lines, want) {
		t.Errorf("the command said %q of %s, want %q", lines, what, want)
	}
}

func TestEachDirectoryAKilledRunLeftIsNamedAndStays(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	kept := map[string]string{}
	write := func(text string, path ...string) {
		t.Helper()
		file := filepath.Join(path...)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		kept[file] = text
	}
	holding, suffix := earlierRepackRun(t)
	kept[filepath.Join(holding, "data", "PG_VERSION")] = "18\n"
	write(strconv.Itoa(exitedPid(t))+"\n", holding, "data", "postmaster.pid")
	write("a document's text\n", holding, "data", "base", "5", "16384")
	write("a person's notes\n", holding, "data", "notes.md")
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	if err := os.Mkdir(socket, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socket) })
	write("", socket, repackSocketName)
	deleting, _ := earlierRepackRun(t)
	write("a document's text\n", deleting, "data", "base", "5", "16384")
	if err := os.Remove(filepath.Join(deleting, "data", "PG_VERSION")); err != nil {
		t.Fatal(err)
	}
	early, err := os.MkdirTemp(os.TempDir(), repackRunPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(early, "socket"), 0o700); err != nil {
		t.Fatal(err)
	}

	var said strings.Builder
	if err := nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid()); err != nil {
		t.Fatal(err)
	}

	repackSaidOf(t, "the directories killed runs left", said.String(),
		repackRunLeft(holding),
		"versions-repack-check: an earlier run may have left its socket's directory "+socket+"; inspect it before deleting anything",
		repackRunLeft(deleting),
		repackRunLeft(early))
	for file, text := range kept {
		if got, err := os.ReadFile(file); err != nil || string(got) != text {
			t.Errorf("%s, which a killed run left, holds %q (%v) after the start, want %q", file, got, err, text)
		}
	}
	if _, err := os.Stat(filepath.Join(early, "socket")); err != nil {
		t.Errorf("the directory of the run killed before it made its cluster is gone after the start: %v", err)
	}
}

func lockRepackRun(t *testing.T, dir string, how int) {
	t.Helper()
	lock, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), how|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock a run's directory: %v", err)
	}
}

func TestADirectoryARunningCommandLocksAndAnEmptyOneAreNotNamed(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	locked, _ := earlierRepackRun(t)
	lockRepackRun(t, locked, syscall.LOCK_EX)
	if _, err := os.MkdirTemp(os.TempDir(), repackRunPrefix); err != nil {
		t.Fatal(err)
	}

	var said strings.Builder
	if err := nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid()); err != nil {
		t.Fatal(err)
	}

	if said.Len() != 0 {
		t.Errorf("the command named a locked directory or an empty one as left over:\n%s", said.String())
	}
}

func TestALeftDirectoryIsNamedWhileAnotherStartLooksAtIt(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, _ := earlierRepackRun(t)
	lockRepackRun(t, dir, syscall.LOCK_SH)

	var said strings.Builder
	if err := nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid()); err != nil {
		t.Fatal(err)
	}

	repackSaidOf(t, "a left directory that another start looks at", said.String(), repackRunLeft(dir))
}

//nolint:paralleltest // t.Setenv changes the process temporary directory.
func TestALeftDirectoryWhoseServerMayStillRunIsNamedWithTheReason(t *testing.T) {
	inUse := strconv.Itoa(os.Getpid())
	for _, row := range []struct {
		name, pidFile string
		dataMode      os.FileMode
		why           func(pidPath string) string
	}{
		{"its process number is in use", inUse + "\n", 0o700, func(string) string { return "process " + inUse + " exists" }},
		{"its process may be another user's", "1\n", 0o700, func(string) string { return "process 1 exists" }},
		{"its pid file names no process", "", 0o700, func(pidPath string) string { return pidPath + " names no process" }},
		{"its pid file holds a number that no process can have", "4294967296\n", 0o700, func(pidPath string) string { return pidPath + " names no process" }},
		{"its data directory cannot be searched", inUse + "\n", 0, func(pidPath string) string { return "open " + pidPath + ": permission denied" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.dataMode == 0 && os.Geteuid() == 0 {
				testdb.SkipOutsideCI(t, "root can search a directory of mode 000")
			}
			t.Setenv("TMPDIR", t.TempDir())
			dir, _ := earlierRepackRun(t)
			data := filepath.Join(dir, "data")
			pidPath := filepath.Join(data, "postmaster.pid")
			if err := os.WriteFile(pidPath, []byte(row.pidFile), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(data, row.dataMode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(data, 0o700) })

			var said strings.Builder
			if err := nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid()); err != nil {
				t.Fatal(err)
			}

			if want := repackRunLeftInDoubt(dir, row.why(pidPath)) + "\n"; said.String() != want {
				t.Errorf("the command said %q of a left directory whose lock is free, want %q", said.String(), want)
			}
			if err := os.Chmod(data, 0o700); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(pidPath); err != nil || string(got) != row.pidFile {
				t.Errorf("the left directory's pid file holds %q (%v) after the start, want %q", got, err, row.pidFile)
			}
		})
	}
}

// TestTheSocketDirectoryIsOneThatPostgresReadsAsOne: PostgreSQL splits unix_socket_directories at
// commas, reads a double quote at a path's start as a quoting mark and an @ there as the abstract
// namespace, which has no file permissions. Long paths cannot hold a Unix socket. A path with a
// comma or a double quote, or too long for a socket, uses the short socket base. The temporary
// directory is absolute, so no path starts with an @, and one further in changes nothing.
func TestTheSocketDirectoryIsOneThatPostgresReadsAsOne(t *testing.T) {
	t.Parallel()
	short := filepath.Join(repackSocketBase, repackSocketPrefix+"0123")
	for temporary, want := range map[string]string{
		"/scratch":                               "/scratch/" + repackRunPrefix + "0123/socket",
		"/scratch/@scratch":                      "/scratch/@scratch/" + repackRunPrefix + "0123/socket",
		"/scratch/a,b":                           short,
		`/scratch/a"b`:                           short,
		"/scratch/" + strings.Repeat("long", 30): short,
	} {
		if got := repackSocketDirectory(filepath.Join(temporary, repackRunPrefix+"0123")); got != want {
			t.Errorf("under %s the socket's directory is %s, want %s", temporary, got, want)
		}
	}
}

func TestAnEarlierRunWhosePidFileIsNoRegularFileIsNamedWithoutReadingIt(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, _ := earlierRepackRun(t)
	fifo := filepath.Join(dir, "data", "postmaster.pid")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("make a FIFO: %v", err)
	}
	t.Cleanup(func() {
		if writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
	})
	written, _ := earlierRepackRun(t)
	writtenFifo := filepath.Join(written, "data", "postmaster.pid")
	if err := syscall.Mkfifo(writtenFifo, 0o600); err != nil {
		t.Fatalf("make a FIFO: %v", err)
	}
	holder, err := os.OpenFile(writtenFifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the FIFO to write it: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	if _, err := holder.WriteString(strconv.Itoa(exitedPid(t)) + "\n" + strings.Repeat("x", 4096)); err != nil {
		t.Fatalf("write a gone process's pid into the FIFO: %v", err)
	}

	var said strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid())
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the start did not get past a run whose pid file is a FIFO within 10s")
	}
	repackSaidOf(t, "runs whose pid file is a FIFO", said.String(),
		repackRunLeftInDoubt(dir, fifo+" is no regular file"),
		repackRunLeftInDoubt(written, writtenFifo+" is no regular file"))
}

func TestAnEarlierRunOfAnotherUserIsNotNamed(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	earlierRepackRun(t)

	var said strings.Builder
	if err := nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid()+1); err != nil {
		t.Fatal(err)
	}

	if said.Len() != 0 {
		t.Errorf("the command named another user's run:\n%s", said.String())
	}
}

func TestAnEarlierRunsSocketPathThatIsNoDirectoryOfItsUserIsNotNamed(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, suffix := earlierRepackRun(t)
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	if err := os.Symlink(t.TempDir(), socket); err != nil {
		t.Fatalf("plant a symlink at an earlier run's socket path: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(socket) })

	var said strings.Builder
	if err := nameEarlierRepackRuns(&said, os.TempDir(), os.Getuid()); err != nil {
		t.Fatal(err)
	}

	if want := repackRunLeft(dir) + "\n"; said.String() != want {
		t.Errorf("the command said %q of a dead run with a symlink at its socket path, want %q", said.String(), want)
	}
}

func TestRepackLookalikeDirectoriesAreNotNamedAndKeepTheirFiles(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	socketSuffix := "results-" + rand.Text()
	kept := map[string]string{}
	for _, suffix := range []string{"", "results", "123notes", "+123", "12.3", "１２３", socketSuffix} {
		dir := filepath.Join(base, repackRunPrefix+suffix)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "notes.md")
		kept[file] = "a person's notes in " + suffix + "\n"
		if err := os.WriteFile(file, []byte(kept[file]), 0o600); err != nil {
			t.Fatal(err)
		}
		if suffix == "results" {
			regular := filepath.Join(base, repackRunPrefix+"123")
			if err := os.WriteFile(regular, []byte(kept[file]), 0o600); err != nil {
				t.Fatal(err)
			}
			kept[regular] = kept[file]
			linked := filepath.Join(base, repackRunPrefix+"456")
			if err := os.Symlink(dir, linked); err != nil {
				t.Fatal(err)
			}
			kept[filepath.Join(linked, "notes.md")] = kept[file]
		}
	}
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+socketSuffix)
	if err := os.Mkdir(socket, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socket) })
	file := filepath.Join(socket, "notes.md")
	kept[file] = "a person's socket-directory notes\n"
	if err := os.WriteFile(file, []byte(kept[file]), 0o600); err != nil {
		t.Fatal(err)
	}

	var said strings.Builder
	if err := nameEarlierRepackRuns(&said, base, os.Getuid()); err != nil {
		t.Fatal(err)
	}
	if said.Len() != 0 {
		t.Errorf("the command named directories it could not have generated:\n%s", said.String())
	}
	for file, text := range kept {
		if got, err := os.ReadFile(file); err != nil || string(got) != text {
			t.Errorf("%s holds %q (%v), want its original %q", file, got, err, text)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process temporary directory.
func TestRepackRefusesBeforeCreatingAClusterWhenDiscoveryIsUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		testdb.SkipOutsideCI(t, "root can list and search a directory of any mode")
	}
	for _, row := range []struct {
		name             string
		ofBase, namesRun bool
		mode             os.FileMode
	}{
		{name: "temporary directory", ofBase: true, mode: 0o300},
		{name: "temporary directory that can be listed and not searched", ofBase: true, namesRun: true, mode: 0o600},
		{name: "earlier run", namesRun: true, mode: 0o300},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := t.TempDir()
			t.Setenv("TMPDIR", base)
			earlier, _ := earlierRepackRun(t)
			note := filepath.Join(earlier, "data", "notes.md")
			const text = "a person's preserved document text\n"
			if err := os.WriteFile(note, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			started := filepath.Join(bin, "started")
			if err := testexec.WriteFile(filepath.Join(bin, "initdb"), []byte("#!/bin/sh\n: > \"${0%/*}/started\"\nexit 23\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(bin, "source-url")
			if err := os.WriteFile(source, []byte("postgres://postgres@localhost/repack_source?sslmode=disable\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			unreadable, named := earlier, base
			if row.ofBase {
				unreadable = base
			}
			if row.namesRun {
				named = earlier
			}
			if err := os.Chmod(unreadable, row.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) })
			var out, said strings.Builder
			code := versionsRepackCheck(t.Context(), []string{"--source-url-file", source, "--pg-bin", bin}, nil, &out, &said)
			if code != 1 || !strings.Contains(said.String(), named) || !strings.Contains(said.String(), "permission denied") {
				t.Errorf("unreadable discovery returned %d with %q; want a refusal identifying %s and its permission error", code, said.String(), named)
			}
			if _, err := os.Stat(started); !os.IsNotExist(err) {
				t.Errorf("the cluster initialization ran before discovery succeeded: %v", err)
			}
			if err := os.Chmod(unreadable, 0o700); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(note); err != nil || string(got) != text {
				t.Errorf("the earlier run's text changed: %q, %v", got, err)
			}
			repackDirectoryEntries(t, base, filepath.Base(earlier))
		})
	}
}

//nolint:paralleltest // t.Chdir and t.Setenv change the working directory and environment.
func TestRepackUsesThePhysicalTMPDIRForDiscoveryCreationAndRemoval(t *testing.T) {
	near, far := repackLinkedTemporaryDirectories(t)
	t.Chdir(near)
	t.Setenv("TMPDIR", far)
	earlier, _ := earlierRepackRun(t)
	note := filepath.Join(earlier, "data", "notes.md")
	const text = "a person's notes\n"
	if err := os.WriteFile(note, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	const initdb = `#!/bin/sh
[ "$1" = -D ] || exit 64
printf '%s\n' "$2" > "${0%/*}/data-path" || exit 67
mkdir -p "$2/base" || exit 65
printf '%s\n' 'a copied document' > "$2/base/document" || exit 66
exit 23
`
	if err := testexec.WriteFile(filepath.Join(bin, "initdb"), []byte(initdb), 0o700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(t.TempDir(), "source-url")
	if err := os.WriteFile(urlFile, []byte("postgres://postgres@localhost/repack_source?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, cwd, temporary string
	}{
		{"absolute link then parent", near, near + "/link/.."},
		{"relative link then parent", near, "link/.."},
		{"relative parent from linked cwd", filepath.Join(near, "link"), ".."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Chdir(row.cwd)
			t.Setenv("TMPDIR", row.temporary)
			var out, said strings.Builder
			code := versionsRepackCheck(t.Context(), []string{"--source-url-file", urlFile, "--pg-bin", bin}, nil, &out, &said)
			if code != 1 || !strings.Contains(said.String(), "exit status 23") {
				t.Fatalf("the initdb that writes the supplied data path and exits 23 produced exit %d:\n%s\n%s", code, out.String(), said.String())
			}
			data, err := os.ReadFile(filepath.Join(bin, "data-path"))
			if err != nil {
				t.Fatal(err)
			}
			if got := filepath.Dir(filepath.Dir(strings.TrimSpace(string(data)))); got != far {
				t.Errorf("initdb wrote data under %s, want the physical TMPDIR %s", got, far)
			}
			if !strings.Contains(said.String(), earlier) {
				t.Errorf("the command did not name the earlier run under the physical TMPDIR %s:\n%s", far, said.String())
			}
			if got, err := os.ReadFile(note); err != nil || string(got) != text {
				t.Errorf("the earlier run's notes hold %q (%v), want %q", got, err, text)
			}
			repackDirectoryEntries(t, near, "link")
			repackDirectoryEntries(t, far, filepath.Base(earlier), "target")
			repackProcessUnchanged(t, row.temporary, row.cwd)
		})
	}
}

func repackLinkedTemporaryDirectories(t *testing.T) (near, far string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, strings.Repeat("long", 30))
	near, far = filepath.Join(root, "near"), filepath.Join(root, "far")
	for _, dir := range []string{near, filepath.Join(far, "target")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../far/target", filepath.Join(near, "link")); err != nil {
		t.Fatal(err)
	}
	return near, far
}

func repackDirectoryEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(entries))
	for i, entry := range entries {
		got[i] = entry.Name()
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s holds %q, want %q", dir, got, want)
	}
}

func repackProcessUnchanged(t *testing.T, temporary, cwd string) {
	t.Helper()
	if got := os.Getenv("TMPDIR"); got != temporary {
		t.Errorf("TMPDIR changed to %q, want %q", got, temporary)
	}
	want, err := os.Stat(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Stat("."); err != nil || !os.SameFile(want, got) {
		t.Errorf("the working directory changed from %s (%v)", cwd, err)
	}
}

func exitedPid(t *testing.T) int {
	t.Helper()
	process, err := os.StartProcess("/bin/true", []string{"true"}, &os.ProcAttr{})
	if err != nil {
		t.Fatalf("start /bin/true: %v", err)
	}
	if _, err := process.Wait(); err != nil {
		t.Fatalf("wait for /bin/true: %v", err)
	}
	return process.Pid
}
