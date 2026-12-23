package workerbin

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// standInImageGit points imageGit at a stand-in for the image's git wrapper, a script in a new
// directory, until the test ends, and answers that directory.
func standInImageGit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\necho image-git\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := imageGit
	imageGit = git
	t.Cleanup(func() { imageGit = previous })
	return dir
}

// otherGitDir is a new directory that holds an executable git that is not the image's.
func otherGitDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\necho another-git\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// standInImageJJ points imageJJ at a stand-in for the image's jj wrapper, a script in a new
// directory, until the test ends, and answers that directory.
func standInImageJJ(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	jj := filepath.Join(dir, "jj")
	if err := os.WriteFile(jj, []byte("#!/bin/sh\necho image-jj\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := imageJJ
	imageJJ = jj
	t.Cleanup(func() { imageJJ = previous })
	return dir
}

// otherJJDir is a new directory that holds an executable jj that is not the image's.
func otherJJDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "jj"), []byte("#!/bin/sh\necho another-jj\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// entryNames is the names of what dir holds, in order.
func entryNames(t *testing.T, dir string) []string {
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

func TestInstallStopsAnOldLauncherFromShadowingStockGh(t *testing.T) {
	root := t.TempDir()
	legacyLegion := filepath.Join(t.TempDir(), "previous release's legion")
	if err := os.WriteFile(legacyLegion, []byte("#!/bin/sh\nprintf 'legacy %s\\n' \"$*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := LauncherDir(root)
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(bin, "gh")
	oldScript := "#!/bin/sh\nexec " + shellprefix.Literal(legacyLegion) + " gh \"$@\"\n"
	if err := os.WriteFile(stale, []byte(oldScript), 0o700); err != nil {
		t.Fatal(err)
	}
	stock := t.TempDir()
	if err := os.WriteFile(filepath.Join(stock, "gh"), []byte("#!/bin/sh\necho stock-gh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runGh := func() string {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", "gh --version")
		cmd.Env = []string{"PATH=" + Path(stock, root)}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("gh --version: %v: %s", err, out)
		}
		return string(out)
	}
	if got := runGh(); got != "legacy gh --version\n" {
		t.Fatalf("before Install, the old script did not shadow stock gh: %q", got)
	}
	if err := Install(root, "/bin/false", stock, paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if got := runGh(); got != "stock-gh\n" {
		t.Fatalf("after Install, gh printed %q; want stock-gh", got)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("old gh script after Install: %v, want it removed", err)
	}
}

func TestInstallLeavesCustomGhEntriesAlone(t *testing.T) {
	const legacy = "#!/bin/sh\nexec '/old/legion' gh \"$@\"\n"
	for _, kind := range []string{"custom script", "near match", "different mode", "symlink", "hard link", "directory"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			bin := LauncherDir(root)
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			path, target := filepath.Join(bin, "gh"), filepath.Join(root, "keep")
			body, mode := legacy, fs.FileMode(0o700)
			var err error
			switch kind {
			case "symlink", "hard link":
				if err := os.WriteFile(target, []byte(legacy), mode); err != nil {
					t.Fatal(err)
				}
				if kind == "symlink" {
					err = os.Symlink(target, path)
				} else {
					err = os.Link(target, path)
				}
			case "directory":
				err = os.Mkdir(path, mode)
			default:
				switch kind {
				case "custom script":
					body = "#!/bin/sh\necho custom-gh\n"
				case "near match":
					body = legacy + "# operator notes\n"
				case "different mode":
					mode = 0o755
				}
				err = os.WriteFile(path, []byte(body), mode)
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "different mode" {
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := Install(root, "/opt/legion", "", paneuser.Modes{}); err != nil {
				t.Fatalf("Install: %v", err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatalf("Install modified the %s at %s: %v", kind, path, err)
			}
			if kind != "directory" {
				if got, err := os.ReadFile(path); err != nil || string(got) != body {
					t.Fatalf("the preserved %s reads %q, %v; want %q", kind, got, err, body)
				}
			}
		})
	}
}

func TestInstallRemovesAnOldGroupExecutableGh(t *testing.T) {
	root := t.TempDir()
	bin := LauncherDir(root)
	if err := os.Mkdir(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(bin, "gh")
	if err := os.WriteFile(old, []byte("#!/bin/sh\nexec '/retired/legion' gh \"$@\"\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(old, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := Install(root, "/opt/legion", "", paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("old group-executable gh script after Install: %v, want it removed", err)
	}
}

func TestInstallDoesNotFollowASymlinkAtTheLauncherDirectory(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	const body = "#!/bin/sh\nexec '/old/legion' gh \"$@\"\n"
	path := filepath.Join(target, "gh")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, LauncherDir(root)); err != nil {
		t.Fatal(err)
	}
	if err := Install(root, "/opt/legion", "", paneuser.Modes{}); err == nil {
		t.Fatal("Install accepted a symlink in place of its launcher directory")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		t.Fatalf("gh through the launcher directory link reads %q, %v; want %q", got, err, body)
	}
}

// The prefix puts Legion's launcher back first even if shell startup prepends
// another directory. It leaves the shell's gh and repeated PATH setup alone.
func TestShellPrefixResolvesLegionsLauncherAheadOfAnRcsDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state dir")
	if err := Install(root, "/opt/legion", "/usr/bin:/bin", paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	rc := t.TempDir()
	for _, name := range []string{"gh", "legion"} {
		if err := os.WriteFile(filepath.Join(rc, name), []byte("#!/bin/sh\nexit 97\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := strings.Join([]string{rc, LauncherDir(root), "/usr/bin", "/bin"}, ":")
	prefix := shellprefix.For(LauncherDir(root))
	script := "PATH=" + shellprefix.Literal(snapshot) + "\n" +
		prefix + " command -v legion\n" +
		prefix + " command -v gh\n" +
		"before=$PATH\n" +
		prefix + ` test "$PATH" = "$before" && echo stable`
	out, err := exec.CommandContext(testwait.Context(t), "bash", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v: %s", err, out)
	}
	want := filepath.Join(LauncherDir(root), "legion") + "\n" + filepath.Join(rc, "gh") + "\nstable\n"
	if string(out) != want {
		t.Fatalf("resolved\n%s\nwant\n%s", out, want)
	}
}

// Where the image's git leads PATH, the daemon writes only its own launcher and the
// jj wrapper, since PATH holds no image jj wrapper.
func TestInstallInstallsThePrivateLauncher(t *testing.T) {
	image := standInImageGit(t)
	root := t.TempDir()
	if err := Install(root, "/opt/legion", image, paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	bin := LauncherDir(root)
	if info, err := os.Stat(bin); err != nil {
		t.Fatalf("bin: %v", err)
	} else if info.Mode().Perm() != 0o700 {
		t.Fatalf("bin mode = %o, want 0700", info.Mode().Perm())
	}
	script := filepath.Join(bin, "legion")
	contents, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("legion: %v", err)
	}
	if info, err := os.Stat(script); err != nil {
		t.Fatalf("legion stat: %v", err)
	} else if info.Mode().Perm() != 0o700 {
		t.Fatalf("legion mode = %o, want 0700", info.Mode().Perm())
	}
	if want := "#!/bin/sh\nexec '/opt/legion' \"$@\"\n"; string(contents) != want {
		t.Fatalf("legion = %q, want %q", contents, want)
	}
	for dir, want := range map[string][]string{root: {"bin"}, bin: {"jj", "legion"}} {
		if names := entryNames(t, dir); !slices.Equal(names, want) {
			t.Fatalf("%s holds %q after Install, want %q", dir, names, want)
		}
	}
	if err := Install(root, "legion", image, paneuser.Modes{}); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("Install with a relative executable = %v, want a refusal", err)
	}
}

func TestInstallControllerStillDispatchesGhToLegion(t *testing.T) {
	root := t.TempDir()
	legion := filepath.Join(t.TempDir(), "controller's legion")
	if err := os.WriteFile(legion, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := InstallController(root, legion, ""); err != nil {
		t.Fatalf("InstallController: %v", err)
	}
	gh := filepath.Join(LauncherDir(root), "gh")
	out, err := exec.CommandContext(testwait.Context(t), gh, "repo", "view", "two words").CombinedOutput()
	if err != nil || string(out) != "gh\nrepo\nview\ntwo words\n" {
		t.Fatalf("controller's gh sent %q to legion (%v); want the gh subcommand and original arguments", out, err)
	}
}

// Where the first git on path is not the image's, the image's git later on path included, and
// where path holds no git at all, Install writes bin's git too: a 0700 script that execs the
// installing legion's `legion git --after` with bin's own absolute path, both single-quoted.
func TestInstallWritesTheGitWrapperWhereTheImagesGitDoesNotLeadPath(t *testing.T) {
	image := standInImageGit(t)
	for name, path := range map[string]string{
		"another git ahead of the image's": otherGitDir(t) + ":" + image,
		"no git on path":                   t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state dir")
			if err := Install(root, "/opt/legion state/legion", path, paneuser.Modes{}); err != nil {
				t.Fatalf("Install: %v", err)
			}
			bin := LauncherDir(root)
			script := filepath.Join(bin, "git")
			contents, err := os.ReadFile(script)
			if err != nil {
				t.Fatalf("git: %v", err)
			}
			if want := "#!/bin/sh\nexec '/opt/legion state/legion' git --after " + shellprefix.Literal(bin) + " -- \"$@\"\n"; string(contents) != want {
				t.Fatalf("git = %q, want %q", contents, want)
			}
			if info, err := os.Stat(script); err != nil {
				t.Fatalf("git stat: %v", err)
			} else if info.Mode().Perm() != 0o700 {
				t.Fatalf("git mode = %o, want 0700", info.Mode().Perm())
			}
			if names := entryNames(t, bin); !slices.Equal(names, []string{"git", "jj", "legion"}) {
				t.Fatalf("bin holds %q after Install, want git, jj and legion", names)
			}
		})
	}
}

// Where the image's git is the first git on path, Install writes no git into bin and removes the
// one an earlier run wrote. So the git an agent's shell finds under Path is the image's, which is
// what the image's jj wrapper reads before a push.
func TestInstallWritesNoGitWrapperWhereTheImagesGitLeadsPath(t *testing.T) {
	image := standInImageGit(t)
	root := t.TempDir()
	stale := filepath.Join(LauncherDir(root), "git")
	if err := Install(root, "/opt/legion", otherGitDir(t)+":"+image, paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("the first Install wrote no git: %v", err)
	}
	path := image + ":" + otherGitDir(t)
	if err := Install(root, "/opt/legion", path, paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("bin/git after an Install whose path the image's git leads: %v, want it removed", err)
	}
	if names := entryNames(t, LauncherDir(root)); !slices.Equal(names, []string{"jj", "legion"}) {
		t.Fatalf("bin holds %q after Install, want jj and legion", names)
	}
	shell := exec.Command("sh", "-c", "command -v git")
	shell.Env = []string{"PATH=" + Path(path, root)}
	out, err := shell.Output()
	if err != nil {
		t.Fatalf("command -v git: %v", err)
	}
	if got, want := strings.TrimSpace(string(out)), filepath.Join(image, "git"); got != want {
		t.Fatalf("command -v git under Path = %q, want the image's git %q", got, want)
	}
}

// Where the first jj on path after bin is not the image's jj wrapper, Install writes bin's jj: a
// 0700 script that execs the installing legion's `legion jj --after` with bin's own absolute path,
// both single-quoted, so a pane's push runs the step and every other command runs the next jj.
// Where it is the image's wrapper, which runs the step itself, Install writes no jj and removes the
// one an earlier run wrote, so a shell under Path finds the image's.
func TestInstallWritesAJJUnlessTheImagesWrapperIsNext(t *testing.T) {
	image := standInImageJJ(t)
	t.Run("another jj next on PATH", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "state dir")
		if err := Install(root, "/opt/legion state/legion", otherJJDir(t)+":"+image, paneuser.Modes{}); err != nil {
			t.Fatalf("Install: %v", err)
		}
		bin := LauncherDir(root)
		script := filepath.Join(bin, "jj")
		contents, err := os.ReadFile(script)
		if err != nil {
			t.Fatalf("jj: %v", err)
		}
		if want := "#!/bin/sh\nexec '/opt/legion state/legion' jj --after " + shellprefix.Literal(bin) + " -- \"$@\"\n"; string(contents) != want {
			t.Fatalf("jj = %q, want %q", contents, want)
		}
		if info, err := os.Stat(script); err != nil {
			t.Fatalf("jj stat: %v", err)
		} else if info.Mode().Perm() != 0o700 {
			t.Fatalf("jj mode = %o, want 0700", info.Mode().Perm())
		}
	})
	t.Run("the image's wrapper next on PATH", func(t *testing.T) {
		root := t.TempDir()
		stale := filepath.Join(LauncherDir(root), "jj")
		if err := Install(root, "/opt/legion", otherJJDir(t)+":"+image, paneuser.Modes{}); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if _, err := os.Stat(stale); err != nil {
			t.Fatalf("the first Install wrote no jj: %v", err)
		}
		path := image + ":" + otherJJDir(t)
		if err := Install(root, "/opt/legion", path, paneuser.Modes{}); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("bin/jj after an Install whose next jj is the image's wrapper: %v, want it removed", err)
		}
		shell := exec.Command("sh", "-c", "command -v jj")
		shell.Env = []string{"PATH=" + Path(path, root)}
		out, err := shell.Output()
		if err != nil {
			t.Fatalf("command -v jj: %v", err)
		}
		if got, want := strings.TrimSpace(string(out)), filepath.Join(image, "jj"); got != want {
			t.Fatalf("command -v jj under Path = %q, want the image's jj %q", got, want)
		}
	})
}

// The git Install reads on path leaves out bin itself, written as it is, with a trailing slash,
// or through a link: a daemon started from an agent's shell inherits a PATH that bin leads, and
// bin's own git there must not decide whether bin holds one.
func TestInstallGitWrapperSkipsItsOwnDirectory(t *testing.T) {
	image := standInImageGit(t)
	root := t.TempDir()
	bin := LauncherDir(root)
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "bin link")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	for _, own := range []string{bin, bin + "/", link} {
		if err := Install(root, "/opt/legion", otherGitDir(t), paneuser.Modes{}); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if _, err := os.Stat(filepath.Join(bin, "git")); err != nil {
			t.Fatalf("the first Install wrote no git: %v", err)
		}
		if err := Install(root, "/opt/legion", own+":"+image, paneuser.Modes{}); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if _, err := os.Stat(filepath.Join(bin, "git")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("with %q first on path, bin/git after Install: %v, want it removed, since the git after bin is the image's", own, err)
		}
	}
}

// installScript replaces a script with a new file renamed over it, never by writing the file in
// place. An agent runs the script by name off its PATH while the daemon may install it again, and
// Linux refuses to run a file some process holds open for writing (ETXTBSY), so the name must never
// stand for a file being written, nor for one half written. The test reads that from the file: a
// descriptor opened on the old script before the install still reads the old script whole, and the
// name stands for another file, which holds the new script, mode 0700, with nothing left beside it.
func TestInstallScriptRenamesANewFileOverTheOldOne(t *testing.T) {
	const before, after = "#!/bin/sh\necho before\n", "#!/bin/sh\necho after\n"
	dir := filepath.Join(t.TempDir(), "bin")
	if err := installScript(dir, "tool", before, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tool")
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	oldInfo, err := old.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := installScript(dir, "tool", after, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(oldInfo, info) {
		t.Errorf("installScript wrote %s in place; it must write a new file and rename it over the old one", path)
	}
	if kept, err := io.ReadAll(old); err != nil || string(kept) != before {
		t.Errorf("the old script, opened before the install, reads %q (%v); want it whole and unchanged, %q", kept, err, before)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("the new script's mode is %#o, want 0700", mode)
	}
	if out, err := exec.Command(path).Output(); err != nil || string(out) != "after\n" {
		t.Errorf("the new script printed %q (%v), want %q", out, err, "after\n")
	}
	if names := entryNames(t, dir); !slices.Equal(names, []string{"tool"}) {
		t.Errorf("%s holds %q after the install, want only the script", dir, names)
	}
}

// Path leads with root's bin exactly once, whatever PATH the daemon inherited: a daemon started
// from an agent's shell carries its predecessor's bin, and every other entry stays verbatim.
func TestPathLeadsWithTheLauncherDirectoryExactlyOnce(t *testing.T) {
	root := "/var/lib/legion"
	bin := LauncherDir(root)
	for path, want := range map[string]string{
		"/usr/local/bin:/usr/bin":                    bin + ":/usr/local/bin:/usr/bin",
		bin + ":/usr/local/bin:" + bin + ":/usr/bin": bin + ":/usr/local/bin:/usr/bin",
		"":               bin,
		"/usr/bin::/bin": bin + ":/usr/bin:/bin",
	} {
		if got := Path(path, root); got != want {
			t.Errorf("Path(%q) = %q, want %q", path, got, want)
		}
	}
}
