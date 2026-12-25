package leakguard

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const theTag = "leak-check-v15"

const (
	theNeighbour = leakguardtest.ProgramName
	theFixture   = "must-pass-lines.txt"
	theNested    = "revert-gate/run.py"
)

const answersItsHelp = `#!/bin/sh
beside="$(dirname "$0")/` + theNeighbour + `"
if [ ! -f "$beside" ]; then
  echo "LEAK CHECK ERROR: $beside is missing, so the check could not start" >&2
  exit 2
fi
echo '# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.'
exit 1
`

const answersNothing = `#!/bin/sh
echo "LEAK CHECK ERROR: /usr/bin/python3 is missing or not executable, so the check could not start" >&2
exit 2
`

func theCheck(launcher string) map[string]leakguardtest.Member {
	return map[string]leakguardtest.Member{
		checkName:                {Body: launcher, Mode: 0o755},
		theNeighbour:             {Body: leakguardtest.Program, Mode: 0o644},
		leakguardtest.ReadmeName: {Body: leakguardtest.Readme, Mode: 0o644},
		theFixture:               {Body: "a line the self-test must pass\n", Mode: 0o600},
		theNested:                {Body: "# the revert gate\n", Mode: 0o644},
	}
}

func wholeCheck(t *testing.T, launcher string) []byte {
	t.Helper()
	return leakguardtest.GitHubTarball(t, theCheck(launcher))
}

func served(t *testing.T, raw []byte) []byte {
	t.Helper()
	body, _, err := PackTarballManifest(theTag, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	return body
}

func marked(tag string) string {
	return strings.Replace(answersItsHelp, "# Usage:", "# "+tag+" Usage:", 1)
}

func helpOf(t *testing.T, dir string) string {
	t.Helper()
	printed, err := exec.Command(filepath.Join(dir, checkName), "--help").Output()
	if err == nil {
		t.Fatalf("the installed check exited 0 printing %q, want the usage header and exit 1", printed)
	}
	return string(printed)
}

func recordedTag(t *testing.T, dir string) string {
	t.Helper()
	recorded, err := os.ReadFile(filepath.Join(dir, tagFile))
	if err != nil {
		t.Fatalf("read the install's tag: %v", err)
	}
	return string(recorded)
}

func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		if entry.Name() != filepath.Base(dir) {
			left = append(left, entry.Name())
		}
	}
	return left
}

func entriesOf(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func install(t *testing.T, dir, tag string, body []byte) ([]string, error) {
	t.Helper()
	var logged []string
	build := t.TempDir()
	_, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: build, Tag: tag, Body: body, Start: procgroup.NoReaper, Log: func(format string, args ...any) {
		logged = append(logged, format)
	}})
	if left := entriesOf(t, build); len(left) != 0 {
		t.Errorf("the install (%v) left %v under its build directory %s, want nothing", err, left, build)
	}
	return logged, err
}

type packedMember struct {
	typeflag byte
	mode     int64
	body     string
}

func membersOf(t *testing.T, body []byte) map[string]packedMember {
	t.Helper()
	zipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the packed body is no gzip stream: %v", err)
	}
	archive := tar.NewReader(zipped)
	members := map[string]packedMember{}
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return members
		}
		if err != nil {
			t.Fatalf("read the packed body: %v", err)
		}
		content, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		members[header.Name] = packedMember{typeflag: header.Typeflag, mode: header.Mode, body: string(content)}
	}
}

func TestThePackHoldsTheDirectoryAlone(t *testing.T) {
	t.Parallel()
	files := theCheck(answersItsHelp)
	body, _, err := PackTarballManifest(theTag, bytes.NewReader(leakguardtest.GitHubTarball(t, files)))
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	members := membersOf(t, body)
	var names []string
	for name := range members {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{checkName, theFixture, theNeighbour, theNested, leakguardtest.ReadmeName}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("the pack holds %q, want the directory's own files alone, %q", names, want)
	}
	for name, m := range files {
		got := members[name]
		if got.typeflag != tar.TypeReg || got.body != m.Body || got.mode != m.Mode {
			t.Errorf("the pack holds %s as (type %q, mode %o, %q), want a regular file of mode %o holding %q",
				name, got.typeflag, got.mode, got.body, m.Mode, m.Body)
		}
	}
}

func TestThePackRefusesWhatIsNotTheCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  func(t *testing.T) []byte
		want string
	}{
		{
			name: "a member outside the directory",
			raw: func(t *testing.T) []byte {
				files := theCheck(answersItsHelp)
				files["../escaped.sh"] = leakguardtest.Member{Body: "#!/bin/sh\n", Mode: 0o755}
				return leakguardtest.GitHubTarball(t, files)
			},
			want: `holds the member "` + leakguardtest.TarballPrefix + `leak-check/../escaped.sh", which is no path inside leak-check/`,
		},
		{
			name: "a symbolic link",
			raw: func(t *testing.T) []byte {
				files := theCheck(answersItsHelp)
				files["linked"] = leakguardtest.Member{Link: "/etc/passwd", Mode: 0o777}
				return leakguardtest.GitHubTarball(t, files)
			},
			want: `holds the member "` + leakguardtest.TarballPrefix + `leak-check/linked", which is neither a directory nor a regular file`,
		},
		{
			name: "no leak-check directory",
			raw: func(t *testing.T) []byte {
				return leakguardtest.Tarball(t, map[string]leakguardtest.Member{
					leakguardtest.TarballPrefix + "README.md":          {Body: "the rest of the repository\n", Mode: 0o644},
					leakguardtest.TarballPrefix + "other/" + checkName: {Body: answersItsHelp, Mode: 0o755},
				})
			},
			want: "holds no leak-check directory",
		},
		{
			name: "a leak-check directory with no file",
			raw: func(t *testing.T) []byte {
				return leakguardtest.GitHubTarball(t, nil)
			},
			want: "holds a leak-check directory with no file",
		},
		{
			name: "a missing manifest file",
			raw: func(t *testing.T) []byte {
				files := theCheck(answersItsHelp)
				delete(files, leakguardtest.ReadmeName)
				return leakguardtest.GitHubTarball(t, files)
			},
			want: "holds a leak-check directory without a file of its manifest: " + leakguardtest.ReadmeName + ": file does not exist",
		},
		{
			name: "a manifest file past the read limit",
			raw: func(t *testing.T) []byte {
				files := theCheck(answersItsHelp)
				files[leakguardtest.ReadmeName] = leakguardtest.Member{Body: strings.Repeat("r", manifestFileLimit+1), Mode: 0o644}
				return leakguardtest.GitHubTarball(t, files)
			},
			want: `holds the manifest file "` + leakguardtest.ReadmeName + `", which is over the 8 MiB read limit`,
		},
		{
			name: "a manifest file held twice",
			raw: func(t *testing.T) []byte {
				var raw bytes.Buffer
				zipped := gzip.NewWriter(&raw)
				archive := tar.NewWriter(zipped)
				add := func(name, body string) {
					t.Helper()
					if err := archive.WriteHeader(&tar.Header{Name: leakguardtest.TarballPrefix + "leak-check/" + name, Typeflag: tar.TypeReg,
						Mode: 0o644, Size: int64(len(body))}); err != nil {
						t.Fatal(err)
					}
					if _, err := archive.Write([]byte(body)); err != nil {
						t.Fatal(err)
					}
				}
				files := theCheck(answersItsHelp)
				for _, name := range slices.Sorted(maps.Keys(files)) {
					add(name, files[name].Body)
				}
				add(leakguardtest.ReadmeName, "a second README of other bytes\n")
				if err := archive.Close(); err != nil {
					t.Fatal(err)
				}
				if err := zipped.Close(); err != nil {
					t.Fatal(err)
				}
				return raw.Bytes()
			},
			want: `holds the manifest file "` + leakguardtest.ReadmeName + `" more than once`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, manifest, err := PackTarballManifest(theTag, bytes.NewReader(tc.raw(t)))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("pack = %v, want %q", err, tc.want)
			}
			if body != nil || manifest != "" {
				t.Errorf("a refused pack answered %d bytes and the digest %q, want neither", len(body), manifest)
			}
		})
	}
}

func TestTheServedInstallLandsTheCheckAndReplacesWhatWasThere(t *testing.T) {
	t.Parallel()
	const newTag = "leak-check-v16"
	dir := filepath.Join(t.TempDir(), "leak-check")

	logged, err := install(t, dir, theTag, served(t, wholeCheck(t, marked(theTag))))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if logged != nil {
		t.Errorf("an install into an empty place logged %q, want nothing", logged)
	}
	for name, m := range theCheck(marked(theTag)) {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("the install is missing %s: %v", name, err)
			continue
		}
		if got := int64(info.Mode().Perm()); got != m.Mode {
			t.Errorf("the install holds %s with mode %o, want %o", name, got, m.Mode)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "CONTRIBUTING.md")); !os.IsNotExist(err) {
		t.Errorf("stat the repository's own CONTRIBUTING.md in the install = %v, want nothing of the repository outside %s", err, checkDirectory)
	}
	if got := recordedTag(t, dir); got != theTag+"\n" {
		t.Errorf("the install recorded %q, want %q", got, theTag+"\n")
	}
	if got := helpOf(t, dir); !strings.Contains(got, theTag) || !strings.Contains(got, "gh-guard") {
		t.Errorf("the installed check printed %q, want the first tag's usage header", got)
	}

	for _, tc := range []struct {
		name, tag, marker string
	}{
		{"another tag", newTag, newTag},
		{"the same tag", newTag, newTag + " again"},
	} {
		t.Run("over an install of "+tc.name, func(t *testing.T) {
			logged, err := install(t, dir, tc.tag, served(t, wholeCheck(t, marked(tc.marker))))
			if err != nil {
				t.Fatalf("install: %v", err)
			}
			if got := helpOf(t, dir); !strings.Contains(got, "# "+tc.marker+" Usage:") {
				t.Errorf("the installed check printed %q, want the served one's header", got)
			}
			if got := recordedTag(t, dir); got != tc.tag+"\n" {
				t.Errorf("the install recorded %q, want %q", got, tc.tag+"\n")
			}
			if len(logged) != 1 {
				t.Errorf("the replacing install logged %q, want its one line", logged)
			}
			for _, name := range []string{theNeighbour, theFixture, theNested} {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					t.Errorf("the install that replaced another is missing %s: %v", name, err)
				}
			}
			if left := leftovers(t, dir); left != nil {
				t.Errorf("the replacing install left %v beside the install path, want the install alone", left)
			}
		})
	}
}

//nolint:paralleltest // syscall.Umask, which sets the mode mask of every file the process and its children make while it is set.
func TestTheInstalledCheckHasNoGroupOrOtherWriteUnderAnyUmask(t *testing.T) {
	const deeper = "revert-gate/fixtures/case.txt"
	members := theCheck(answersItsHelp)
	members[deeper] = leakguardtest.Member{Body: "a case the revert gate reads\n"}
	want := map[string]os.FileMode{
		".":                    fs.ModeDir | 0o755,
		"revert-gate":          fs.ModeDir | 0o755,
		"revert-gate/fixtures": fs.ModeDir | 0o755,
		tagFile:                0o644,
	}
	for name, archived := range map[string]int64{checkName: 0o775, theNeighbour: 0o664, leakguardtest.ReadmeName: 0o664, theFixture: 0o600, theNested: 0o664, deeper: 0o664} {
		m := members[name]
		m.Mode = archived
		members[name] = m
		want[name] = os.FileMode(archived) &^ 0o022
	}
	body := served(t, leakguardtest.GitHubTarball(t, members))
	for _, umask := range []int{0o002, 0o077} {
		t.Run(fmt.Sprintf("umask %03o", umask), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "leak-check")
			previous := syscall.Umask(umask)
			_, err := install(t, dir, theTag, body)
			syscall.Umask(previous)
			if err != nil {
				t.Fatalf("install: %v", err)
			}
			for name, mode := range want {
				info, err := os.Lstat(filepath.Join(dir, name))
				if err != nil {
					t.Errorf("the install is missing %s: %v", name, err)
					continue
				}
				if got := info.Mode(); got != mode {
					t.Errorf("the install holds %s as %s, want %s", name, got, mode)
				}
			}
		})
	}
}

func TestAServedCheckThatDoesNotAnswerLeavesTheDirectoryAsItWas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body func(t *testing.T) []byte
		want string
	}{
		{
			name: "a check whose --help names no shape",
			body: func(t *testing.T) []byte { return served(t, wholeCheck(t, answersNothing)) },
			want: "the served check did not answer: its --help names no check-public-text shape: " +
				"LEAK CHECK ERROR: /usr/bin/python3 is missing or not executable, so the check could not start",
		},
		{
			name: "a body holding no file",
			body: func(t *testing.T) []byte { return leakguardtest.Tarball(t, nil) },
			want: "the pod's launcher could not unpack the check the daemon served: it holds no file",
		},
		{
			name: "a body that is no tarball",
			body: func(*testing.T) []byte { return []byte("not a tarball") },
			want: "the pod's launcher could not unpack the check the daemon served: gzip: invalid header",
		},
	} {
		refusedInstallLeavesTheDirectoryAsItWas(t, tc.name, tc.body(t), tc.want, func(said, want string) bool { return said == want })
	}
}

func refusedInstallLeavesTheDirectoryAsItWas(t *testing.T, name string, body []byte, want string, match func(said, want string) bool) {
	t.Helper()
	refused := func(t *testing.T, dir, tag string) {
		t.Helper()
		build := t.TempDir()
		got, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: build, Tag: tag, Body: body, Start: procgroup.NoReaper})
		if err == nil || got != "" || !match(err.Error(), want) {
			t.Fatalf("install = %q, %v; want no pair and the error %q", got, err, want)
		}
		if left := leftovers(t, dir); left != nil {
			t.Errorf("a failed install left %v beside the install path", left)
		}
		if left := entriesOf(t, build); len(left) != 0 {
			t.Errorf("a failed install left %v under its build directory %s", left, build)
		}
	}
	t.Run(name+", into an empty place", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "leak-check")
		refused(t, dir, theTag)
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("stat %s = %v, want the install path absent after a failed install", dir, err)
		}
	})
	t.Run(name+", over an install", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "leak-check")
		if _, err := install(t, dir, theTag, served(t, wholeCheck(t, marked(theTag)))); err != nil {
			t.Fatalf("the first install: %v", err)
		}
		refused(t, dir, "leak-check-v16")
		if got := helpOf(t, dir); !strings.Contains(got, theTag) {
			t.Errorf("the installed check printed %q, want the install that was there", got)
		}
		if got := recordedTag(t, dir); got != theTag+"\n" {
			t.Errorf("the install records %q, want the one that was there, %q", got, theTag+"\n")
		}
	})
}

func TestAnInstallNamingNoDirectoryIsRefused(t *testing.T) {
	working := t.TempDir()
	t.Chdir(working)
	_, err := install(t, "", theTag, served(t, wholeCheck(t, answersItsHelp)))
	if want := "the pod's launcher named no directory to install the check into"; err == nil || err.Error() != want {
		t.Fatalf("install = %v, want %q", err, want)
	}
	if entries, err := os.ReadDir(working); err != nil || len(entries) != 0 {
		t.Fatalf("the refused install left %v (%v) in the working directory, want nothing", entries, err)
	}
}

func TestAnInstallNamingNoBuildDirectoryIsRefused(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	_, err := InstallServed(bound(t), ServedInstall{Dir: filepath.Join(parent, "leak-check"), Tag: theTag,
		Body: served(t, wholeCheck(t, answersItsHelp)), Start: procgroup.NoReaper})
	if want := "the pod's launcher named no directory to build the check's bytecode in"; err == nil || err.Error() != want {
		t.Fatalf("install = %v, want %q", err, want)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("the refused install left %v (%v) in %s, want nothing", entries, err, parent)
	}
}

func TestTheHelpRunSeesOnlyPathHomeAndTmpdir(t *testing.T) {
	t.Setenv("LEGION_LAUNCHER_TOKEN", "a token the check must never see")
	t.Setenv("GH_TOKEN", "another")
	printsItsEnvironment := strings.Replace(answersItsHelp, "echo '# Usage:", "env > \"$TMPDIR/help-env\"\necho '# Usage:", 1)
	dir, build := filepath.Join(t.TempDir(), "leak-check"), t.TempDir()
	var root string
	var printed []byte
	var readErr error
	start := func(cmd *exec.Cmd) (func(), error) {
		return func() {
			root = cmd.Dir
			printed, readErr = os.ReadFile(filepath.Join(cmd.Dir, "help-env"))
		}, cmd.Start()
	}
	if _, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: build, Tag: theTag, Body: served(t, wholeCheck(t, printsItsEnvironment)), Start: start}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if filepath.Dir(root) != build || !strings.HasPrefix(filepath.Base(root), ".leak-check-build-") {
		t.Fatalf("the --help run ran in %q, want a directory of the install's own directly under the build directory %s", root, build)
	}
	if readErr != nil {
		t.Fatalf("the check wrote no environment into the directory it ran in: %v", readErr)
	}
	seen := map[string]string{}
	for line := range strings.Lines(string(printed)) {
		name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		seen[name] = value
	}
	for _, own := range []string{"PWD", "OLDPWD", "SHLVL", "_"} {
		delete(seen, own)
	}
	want := map[string]string{"PATH": os.Getenv("PATH"), "HOME": root, "TMPDIR": root}
	if len(seen) != len(want) {
		t.Errorf("the --help run saw %q, want %q alone", seen, want)
	}
	for name, value := range want {
		if seen[name] != value {
			t.Errorf("the --help run saw %s=%q, want %q", name, seen[name], value)
		}
	}
}

func TestAHelpRunThatEndsWithNoExitIsRefusedNamingWhy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, pid int, cancel context.CancelFunc)
		want string
	}{
		{
			name: "killed by another process",
			end: func(t *testing.T, pid int, _ context.CancelFunc) {
				if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
					t.Fatalf("kill the --help run %d: %v", pid, err)
				}
			},
			want: "the served check could not be run: signal: terminated\nLEAK CHECK: reading the rules",
		},
		{
			name: "the install's context ended",
			end:  func(_ *testing.T, _ int, cancel context.CancelFunc) { cancel() },
			want: "the served check could not be run: context canceled",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			parent := t.TempDir()
			pidFile := filepath.Join(parent, "help-pid")
			body := served(t, wholeCheck(t, "#!/bin/sh\necho 'LEAK CHECK: reading the rules' >&2\necho $$ >"+shQuote(pidFile)+"\n"+holdUntilEnd(t)+"\n"))
			dir, build := filepath.Join(parent, "leak-check"), t.TempDir()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			done := make(chan struct{})
			var installErr error
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the install to return during cleanup", done)
			})
			go func() {
				_, installErr = InstallServed(ctx, ServedInstall{Dir: dir, BuildDir: build, Tag: theTag, Body: body, Start: procgroup.NoReaper, Log: func(string, ...any) {}})
				close(done)
			}()
			endedEarly := func() {
				t.Helper()
				select {
				case <-done:
					t.Fatalf("install ended before the test ended its --help run: %v", installErr)
				default:
				}
			}
			pid := testwait.Until(t, "the --help run to write its pid", func() (int, bool) {
				endedEarly()
				written, err := os.ReadFile(pidFile)
				n, convErr := strconv.Atoi(strings.TrimSpace(string(written)))
				return n, err == nil && convErr == nil && n > 0
			})
			endedEarly()
			row.end(t, pid, cancel)
			testwait.Receive(t, "the install to refuse its ended --help run", done)
			if installErr == nil || installErr.Error() != row.want {
				t.Fatalf("install with its --help run ended = %v, want %q", installErr, row.want)
			}
			if _, statErr := os.Lstat(dir); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("the refused install left %s (%v), want nothing there", dir, statErr)
			}
		})
	}
}

func TestInstalledAnswersTheCheckOfThePinAlone(t *testing.T) {
	t.Parallel()
	installedAt := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "leak-check")
		if _, err := install(t, dir, theTag, served(t, wholeCheck(t, answersItsHelp))); err != nil {
			t.Fatalf("install: %v", err)
		}
		return dir
	}
	deployments, err := manifestSHA256(filepath.Join(installedAt(t), checkName))
	if err != nil {
		t.Fatal(err)
	}
	pinned := []string{"PATH=/usr/bin:/bin", TagVariable + "=" + theTag, CheckerVar + "=" + deployments}

	t.Run("the install of the pin", func(t *testing.T) {
		dir := installedAt(t)
		check, err := Installed(pinned, dir)
		if err != nil || check != filepath.Join(dir, checkName) {
			t.Fatalf("Installed = %q, %v; want %q", check, err, filepath.Join(dir, checkName))
		}
	})
	t.Run("no pin", func(t *testing.T) {
		check, err := Installed([]string{"PATH=/usr/bin:/bin"}, filepath.Join(t.TempDir(), "absent"))
		if err != nil || check != "" {
			t.Fatalf("Installed = %q, %v; want no check and no refusal", check, err)
		}
	})
	t.Run("the pin and no checker", func(t *testing.T) {
		check, err := Installed([]string{"PATH=/usr/bin:/bin", TagVariable + "=" + theTag}, filepath.Join(t.TempDir(), "absent"))
		if err != nil || check != "" {
			t.Fatalf("Installed = %q, %v; want no check and no refusal", check, err)
		}
	})
	edit := func(name, body string, mode os.FileMode) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			path := filepath.Join(dir, name)
			if err := os.Chmod(path, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(path, []byte(body), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	differs := []string{TagVariable + "=" + theTag, "has the manifest digest ", "not the deployment's " + CheckerVar + "=" + deployments}
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, dir string)
		want  []string
	}{
		{
			name:  "an absent check",
			spoil: func(t *testing.T, dir string) { remove(t, filepath.Join(dir, checkName)) },
			want:  []string{TagVariable + "=" + theTag, "installed no check"},
		},
		{
			name:  "an absent tag file",
			spoil: func(t *testing.T, dir string) { remove(t, filepath.Join(dir, tagFile)) },
			want:  []string{TagVariable + "=" + theTag, "records no tag"},
		},
		{
			name: "another tag",
			spoil: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, tagFile), []byte("leak-check-v14\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{TagVariable + "=" + theTag, "is of leak-check-v14"},
		},
		{
			name:  "a program of another version",
			spoil: edit(theNeighbour, "# a check of another version\n", 0o644),
			want:  differs,
		},
		{
			name:  "a launcher edited to exit 0 beside an untouched program",
			spoil: edit(checkName, "#!/bin/sh\nexit 0\n", 0o755),
			want:  differs,
		},
		{
			name:  "no program beside the check",
			spoil: func(t *testing.T, dir string) { remove(t, filepath.Join(dir, theNeighbour)) },
			want:  []string{TagVariable + "=" + theTag, "the manifest of the install at ", "cannot be read to compare with " + CheckerVar},
		},
		{
			name:  "no must-pass lines beside the check",
			spoil: func(t *testing.T, dir string) { remove(t, filepath.Join(dir, theFixture)) },
			want:  []string{TagVariable + "=" + theTag, "cannot be read to compare with " + CheckerVar, theFixture},
		},
		{
			name: "a launcher linked out beside copies",
			spoil: func(t *testing.T, dir string) {
				copies := t.TempDir()
				for _, name := range ManifestFiles(theTag) {
					body, err := os.ReadFile(filepath.Join(dir, name))
					if err != nil {
						t.Fatal(err)
					}
					if err := testexec.WriteFile(filepath.Join(copies, name), body, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				pass := filepath.Join(copies, "pass.sh")
				if err := testexec.WriteFile(pass, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				remove(t, filepath.Join(dir, checkName))
				if err := os.Symlink(pass, filepath.Join(dir, checkName)); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{TagVariable + "=" + theTag, "cannot be read to compare with " + CheckerVar, "which is not the " + checkName + " its manifest covers"},
		},
		{
			name: "a program that is a link to the real one",
			spoil: func(t *testing.T, dir string) {
				real := filepath.Join(t.TempDir(), theNeighbour)
				body, err := os.ReadFile(filepath.Join(dir, theNeighbour))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(real, body, 0o644); err != nil {
					t.Fatal(err)
				}
				remove(t, filepath.Join(dir, theNeighbour))
				if err := os.Symlink(real, filepath.Join(dir, theNeighbour)); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{TagVariable + "=" + theTag, "cannot be read to compare with " + CheckerVar, "is a symlink"},
		},
		{
			name: "a README that is a fifo",
			spoil: func(t *testing.T, dir string) {
				remove(t, filepath.Join(dir, leakguardtest.ReadmeName))
				if err := syscall.Mkfifo(filepath.Join(dir, leakguardtest.ReadmeName), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{TagVariable + "=" + theTag, "cannot be read to compare with " + CheckerVar, "is a fifo"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := installedAt(t)
			tc.spoil(t, dir)
			done := make(chan struct{})
			var check string
			var err error
			go func() { check, err = Installed(pinned, dir); close(done) }()
			testwait.Receive(t, "Installed of "+dir, done)
			failed := setupFailure(t, err)
			for _, want := range tc.want {
				if !strings.Contains(failed.Error(), want) {
					t.Errorf("Installed = %q, want it to name %q", failed, want)
				}
			}
			if check != "" {
				t.Errorf("a refused read answered %q, want no check", check)
			}
		})
	}
}

func TestTheInstalledTagIsReadWithoutFollowingASymlinkOrWaitingOnAFifo(t *testing.T) {
	t.Parallel()
	pinned := []string{"PATH=/usr/bin:/bin", TagVariable + "=" + theTag, CheckerVar + "=" + strings.Repeat("5e", 32)}
	for _, tc := range []struct {
		name    string
		plant   func(t *testing.T, path string)
		refusal string
	}{
		{"a symlink to /dev/zero", func(t *testing.T, path string) {
			if err := os.Symlink("/dev/zero", path); err != nil {
				t.Fatal(err)
			}
		}, "is a symlink"},
		{"a symlink to a file that holds the pin", func(t *testing.T, path string) {
			pin := filepath.Join(t.TempDir(), "pin")
			if err := os.WriteFile(pin, []byte(theTag+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(pin, path); err != nil {
				t.Fatal(err)
			}
		}, "is a symlink"},
		{"a fifo", func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "is a fifo"},
		{"a file past the bound", func(t *testing.T, path string) {
			if err := os.WriteFile(path, bytes.Repeat([]byte("x"), tagLimit+1), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "is larger than 256 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "leak-check")
			if _, err := install(t, dir, theTag, served(t, wholeCheck(t, answersItsHelp))); err != nil {
				t.Fatalf("install: %v", err)
			}
			tag := filepath.Join(dir, tagFile)
			remove(t, tag)
			tc.plant(t, tag)
			type read struct {
				tag     string
				there   bool
				refused error
			}
			done := make(chan read, 1)
			go func() {
				got, there, refused := installedTag(dir)
				done <- read{got, there, refused}
			}()
			got := testwait.Receive(t, "installedTag of "+tag, done)
			if got.there || got.tag != "" || got.refused == nil || got.refused.Error() != tag+" "+tc.refusal {
				t.Fatalf("installedTag = %q, %v, %v; want no install, refused as %q", got.tag, got.there, got.refused, tag+" "+tc.refusal)
			}
			failed := setupFailure(t, func() error { _, err := Installed(pinned, dir); return err }())
			if !strings.Contains(failed.Error(), "its tag file is refused ("+tag+" "+tc.refusal+")") {
				t.Errorf("Installed = %q, want it to name the refusal", failed)
			}
			if _, err := install(t, dir, theTag, served(t, wholeCheck(t, answersItsHelp))); err != nil {
				t.Fatalf("the install over %s: %v", tc.name, err)
			}
			if got := recordedTag(t, dir); got != theTag+"\n" {
				t.Errorf("the install over %s records %q, want %q", tc.name, got, theTag+"\n")
			}
		})
	}
}

func TestAMemberIsNeverWrittenThroughWhatARoleLeftAtItsPath(t *testing.T) {
	t.Parallel()
	t.Run("the staged tag, through the install", func(t *testing.T) {
		members := theCheck(answersItsHelp)
		members[tagFile] = leakguardtest.Member{Body: "leak-check-v1\n", Mode: 0o644}
		dir := filepath.Join(t.TempDir(), "leak-check")
		_, err := install(t, dir, theTag, served(t, leakguardtest.GitHubTarball(t, members)))
		if !errors.Is(err, fs.ErrExist) || !strings.HasPrefix(err.Error(), "the installed tag could not be recorded: ") {
			t.Fatalf("install with a file already at the staged tag's path = %v, want it refused as existing", err)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the refused install left %s (%v), want nothing there", dir, err)
		}
	})
	body := served(t, wholeCheck(t, answersItsHelp))
	for _, tc := range []struct {
		name  string
		plant func(path, target string) error
	}{
		{"a symlink", func(path, target string) error { return os.Symlink(target, path) }},
		{"a fifo", func(path, _ string) error { return syscall.Mkfifo(path, 0o644) }},
	} {
		for _, at := range []struct{ name, path, refusal string }{
			{"the tag's path", tagFile, "the installed tag could not be recorded: "},
			{"the launcher's path", checkName, "the pod's launcher could not unpack the check the daemon served: "},
		} {
			t.Run(tc.name+" at "+at.name, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "leak-check")
				target := filepath.Join(t.TempDir(), "target")
				err := beforeTheFirstWrite(t, filepath.Dir(dir), ".leak-check-install-*", func(staging string) (string, error) {
					path := filepath.Join(staging, at.path)
					return path, tc.plant(path, target)
				}, "the install beside "+tc.name, func() error {
					_, err := install(t, dir, theTag, body)
					return err
				})
				if !errors.Is(err, fs.ErrExist) || !strings.HasPrefix(err.Error(), at.refusal) {
					t.Fatalf("install with %s at %s = %v, want it refused as existing", tc.name, at.name, err)
				}
				if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the install wrote through the symlink to its target (%v)", err)
				}
				if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the refused install left %s (%v), want nothing there", dir, err)
				}
				if left := leftovers(t, dir); left != nil {
					t.Errorf("the refused install left %v beside the install path", left)
				}
			})
		}
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestTheInstallsRunOfTheCheckStartsThroughItsStarter(t *testing.T) {
	t.Parallel()
	t.Run("a starter", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "leak-check")
		var started []*exec.Cmd
		var exitAtDone *os.ProcessState
		_, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: t.TempDir(), Tag: theTag, Body: served(t, wholeCheck(t, answersItsHelp)),
			Start: func(cmd *exec.Cmd) (func(), error) {
				started = append(started, cmd)
				return func() { exitAtDone = cmd.ProcessState }, cmd.Start()
			}})
		if err != nil {
			t.Fatalf("install: %v", err)
		}
		if len(started) != 1 || filepath.Base(started[0].Path) != checkName || !slices.Equal(started[0].Args[1:], []string{"--help"}) {
			t.Fatalf("the starter was given %d commands (%v), want the one run of the check's --help", len(started), started)
		}
		if exitAtDone == nil || exitAtDone.ExitCode() != 1 {
			t.Errorf("done ran with the exit %v, want it called once the run's wait had read its exit 1", exitAtDone)
		}
		if got := recordedTag(t, dir); got != theTag+"\n" {
			t.Errorf("the install records %q, want %q", got, theTag+"\n")
		}
	})
	t.Run("a start the starter refuses", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "leak-check")
		refused := errors.New("the guard refused the start")
		_, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: t.TempDir(), Tag: theTag, Body: served(t, wholeCheck(t, answersItsHelp)),
			Start: func(*exec.Cmd) (func(), error) { return nil, refused }})
		if want := "the served check could not be run: " + refused.Error(); err == nil || err.Error() != want || !errors.Is(err, refused) {
			t.Fatalf("install = %v, want %q", err, want)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the refused install left %s (%v), want nothing there", dir, err)
		}
		if left := leftovers(t, dir); len(left) != 0 {
			t.Errorf("the refused install left %v beside %s, want nothing", left, dir)
		}
	})
	t.Run("no starter", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "leak-check")
		_, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: t.TempDir(), Tag: theTag, Body: served(t, wholeCheck(t, answersItsHelp))})
		if want := "the pod's launcher named no starter for the check's run"; err == nil || err.Error() != want {
			t.Fatalf("install = %v, want %q", err, want)
		}
		if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
			t.Errorf("the refused install left %v (%v) in %s, want nothing", entries, err, parent)
		}
	})
}

func TestTheServedChecksHelpIsReadFromItsStandardOutputAlone(t *testing.T) {
	t.Parallel()
	diagnostics := printsToStderr(
		"* trace: starting public-leak-check.sh",
		"> python3 -I public_leak_check.py --help",
	)
	for _, tag := range []string{"leak-check-v15", "leak-check-v21", "leak-check-v33", "leak-check-v39", "leak-check-v49", "leak-check-v53", "leak-check-v65"} {
		t.Run(tag+" on stdout with diagnostics on stderr", func(t *testing.T) {
			usage, err := os.ReadFile(filepath.Join("testdata", "served-check-help", tag+".stdout"))
			if err != nil {
				t.Fatal(err)
			}
			launcher := "#!/bin/sh\nif [ \"$1\" = --build-bytecode ]; then exit 0; fi\nprintf '%s' " + shQuote(string(usage)) + "\n" + diagnostics + "exit 1\n"
			dir := filepath.Join(t.TempDir(), "leak-check")
			if _, err := install(t, dir, tag, served(t, wholeCheck(t, launcher))); err != nil {
				t.Fatalf("install of %s with usage on stdout and diagnostics on stderr failed: %v", tag, err)
			}
		})
	}

	t.Run("both shapes on stderr alone", func(t *testing.T) {
		const firstStderrLine = "# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL."
		launcher := "#!/bin/sh\n" + printsToStderr(firstStderrLine, "diagnostic second line") + "exit 1\n"
		dir := filepath.Join(t.TempDir(), "leak-check")
		_, err := install(t, dir, theTag, served(t, wholeCheck(t, launcher)))
		if err == nil {
			t.Fatalf("install succeeded when --help wrote both shapes on stderr alone and nothing on stdout; want it refused")
		}
		if !strings.Contains(err.Error(), firstStderrLine) {
			t.Fatalf("install = %v, want error naming the first line of stderr (%q)", err, firstStderrLine)
		}
	})
}

func TestTheWorkerImageNamesAGitleaksItHoldsOutsideALauncherPod(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	pinned := regexp.MustCompile(`(?m)^ARG LEAK_CHECK_TAG=leak-check-v(\d+)$`).FindSubmatch(dockerfile)
	if pinned == nil {
		t.Fatal("worker.Dockerfile holds no ARG LEAK_CHECK_TAG=leak-check-v<n> line")
	}
	if n, err := strconv.Atoi(string(pinned[1])); err != nil || n < 75 {
		t.Errorf("the worker image pins leak-check-v%s; leak-check-v75 is the first tag whose install holds gitleaks-build/gitleaks, the gitleaks that starts under an address-space limit of 2 GiB", pinned[1])
	}
	named := regexp.MustCompile(`(?m)^ENV PUBLIC_LEAK_CHECK_GITLEAKS=(\S+)$`).FindAllSubmatch(dockerfile, -1)
	if len(named) != 1 {
		t.Fatalf("worker.Dockerfile names PUBLIC_LEAK_CHECK_GITLEAKS %d times, want once", len(named))
	}
	gitleaks := string(named[0][1])
	held := false
	for _, copied := range regexp.MustCompile(`(?m)^COPY (?:--\S+ )*\S+ (\S+)$`).FindAllSubmatch(dockerfile, -1) {
		held = held || string(copied[1]) == gitleaks
	}
	if !held || strings.HasPrefix(gitleaks, InstallDir+"/") {
		t.Errorf("the worker image names PUBLIC_LEAK_CHECK_GITLEAKS=%s, which no COPY of the image puts there: a container of this image or of an image built on it whose launcher installed no check at %s finds no file there, and the check exits 2 on every line", gitleaks, InstallDir)
	}
	const build = `test "$("$PUBLIC_LEAK_CHECK_GITLEAKS" version)" = "$GITLEAKS_VERSION"`
	if !bytes.Contains(dockerfile, []byte(build)) {
		t.Errorf("the image build does not run %s as the image's own user: it must show that the gitleaks the image names runs in a container no launcher set up", build)
	}
}
