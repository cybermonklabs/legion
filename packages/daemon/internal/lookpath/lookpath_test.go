package lookpath

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

func relativeToWorkingDir(t *testing.T, path string) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	wd, err = filepath.EvalSymlinks(wd)
	if err != nil {
		t.Fatal(err)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(wd, path)
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

func TestOnReadsThePATHItIsGiven(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "notes"), []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(bin, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	absBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(absBin, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fifos := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(fifos, "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(fifos, "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	relBin := relativeToWorkingDir(t, absBin)
	searchPath := relBin + ":" + fifos + ":" + bin
	if got, ok := On(searchPath, "tool"); !ok || got != filepath.Join(bin, "tool") {
		t.Errorf("On(tool) = %q, %t, want %s", got, ok, filepath.Join(bin, "tool"))
	}
	for _, name := range []string{"notes", "dir", "sh"} {
		if got, ok := On(searchPath, name); ok {
			t.Errorf("On(%s) = %q, want none: not an executable on the given PATH", name, got)
		}
	}
	if _, ok := On("", "tool"); ok {
		t.Error("On found tool on an empty PATH")
	}
	if got, ok := On(relBin, "tool"); ok {
		t.Errorf("On(%s) = %q, %t, want none: a relative PATH element alone is skipped even though it resolves", relBin, got, ok)
	}
	if got, ok := On(absBin, "tool"); !ok || got != filepath.Join(absBin, "tool") {
		t.Errorf("On(%s) = %q, %t, want %s", absBin, got, ok, filepath.Join(absBin, "tool"))
	}
	for _, given := range []string{searchPath, "", relBin, absBin} {
		for _, name := range []string{"tool", "notes", "dir", "sh"} {
			dir, dirFound := Dir(given, name)
			path, found := On(given, name)
			if dirFound != found || (found && filepath.Join(dir, name) != path) || (!found && dir != "") {
				t.Errorf("Dir(%q, %s) = %q, %t; want the directory of On's %q, %t", given, name, dir, dirFound, path, found)
			}
		}
	}
	if dir, ok := Dir(searchPath, "tool"); !ok || dir != bin {
		t.Errorf("Dir(tool) = %q, %t, want %s", dir, ok, bin)
	}
}

func TestOnPrefersTheFirstMatchingElement(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(first, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	searchPath := first + string(filepath.ListSeparator) + second
	if got, ok := On(searchPath, "tool"); !ok || got != filepath.Join(first, "tool") {
		t.Errorf("On(tool) = %q, %t, want the first element's %s", got, ok, filepath.Join(first, "tool"))
	}
}

func TestOthersListsEveryExecutableOutsideOneDirectory(t *testing.T) {
	t.Parallel()
	own, first, second, plain := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{own, first, second} {
		if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(plain, "tool"), []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "own-link")
	if err := os.Symlink(own, alias); err != nil {
		t.Fatal(err)
	}
	relDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(relDir, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rel := relativeToWorkingDir(t, relDir)
	found, ownAt := Others(first+"::"+alias+":"+plain+":"+own+":"+rel+":"+second, "tool", own)
	var got []string
	for _, f := range found {
		got = append(got, strconv.Itoa(f.Index)+" "+f.Path)
	}
	want := []string{"0 " + first + "/tool", "5 " + filepath.Join(rel, "tool"), "6 " + second + "/tool"}
	if !slices.Equal(got, want) || ownAt != 2 {
		t.Errorf("Others = %q, own at %d; want %q, own at 2", got, ownAt, want)
	}
	if _, ownAt := Others(first, "tool", own); ownAt != -1 {
		t.Errorf("Others of a PATH without own answers own at %d, want -1", ownAt)
	}
}

func TestKindReadsTheFirstBytes(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, head       string
		script, compiled bool
	}{
		{"script", "#!/bin/sh\n", true, false},
		{"elf", "\x7fELF\x02\x01\x01", false, true},
		{"mach-o", "\xcf\xfa\xed\xfe\x07", false, true},
		{"plain", "exec git \"$@\"\n", false, false},
		{"short", "#", false, false},
		{"empty", "", false, false},
	} {
		path := filepath.Join(dir, tc.name)
		if err := os.WriteFile(path, []byte(tc.head), 0o755); err != nil {
			t.Fatal(err)
		}
		script, compiled, err := Kind(path)
		if err != nil || script != tc.script || compiled != tc.compiled {
			t.Errorf("Kind(%s) = %t, %t, %v; want %t, %t", tc.name, script, compiled, err, tc.script, tc.compiled)
		}
	}
	if _, _, err := Kind(filepath.Join(dir, "missing")); err == nil {
		t.Error("Kind of a missing file answered no error")
	}
}

const ompWrapper = `#!/bin/sh
# agent-session omp wrapper: installed entry point
real="$(dirname -- "$(readlink -f -- "$0")")/omp.real"
exec "$real" "$@"
`

const unsafeInstallation, notCompiled = "must name a regular executable of the same owner", "which is not a compiled executable"

var script = []byte("#!/bin/sh\nexec /opt/omp/bin/omp.real \"$@\"\n")

func compiledOMP(t *testing.T) []byte {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, compiled, err := Kind(self); err != nil || !compiled {
		t.Fatalf("Kind(%s) = compiled %t, %v: the test binary cannot stand for Oh My Pi's binary", self, compiled, err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// TestReadHeldNamesTheHeldFile checks that a read error after the held file is opened again names
// the file, not the /proc path of its descriptor.
func TestReadHeldNamesTheHeldFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	held, err := holdNoFollow(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	data, err := readHeld(held)
	if err != nil {
		t.Fatal(err)
	}
	if data != held {
		defer data.Close()
	}
	_, _, err = kindOf(data)
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || pathErr.Path != dir || !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("kindOf of a held directory: %v, want a read error that names %s", err, dir)
	}
}

func TestResolveSessionAgentReportsAnUnreadableOMPEntry(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "omp")
	if err := testexec.WriteFile(entry, []byte(ompWrapper), 0o111); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(entry)
	if err == nil {
		f.Close()
		t.Skip("this process can read files without read permission")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("setting up an unreadable entry: %v", err)
	}
	if path, err := ResolveSessionAgent(entry); path != "" || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("ResolveSessionAgent = (%q, %v); want a permission error and no executable", path, err)
	}
}

func TestResolveSessionAgentRejectsAnUnsafeOMPWrapperInstallation(t *testing.T) {
	binary := compiledOMP(t)
	for _, tc := range []struct {
		name        string
		wrapperMode fs.FileMode
		backing     string
		backingMode fs.FileMode
	}{
		{name: "missing backing file", wrapperMode: 0o755},
		{name: "symlink backing file", wrapperMode: 0o755, backing: "link", backingMode: 0o755},
		{name: "directory backing file", wrapperMode: 0o755, backing: "directory", backingMode: 0o755},
		{name: "group-writable backing file", wrapperMode: 0o755, backing: "file", backingMode: 0o775},
		{name: "nonexecutable backing file", wrapperMode: 0o755, backing: "file", backingMode: 0o644},
		{name: "world-writable wrapper", wrapperMode: 0o757, backing: "file", backingMode: 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapperDir, entryDir := t.TempDir(), t.TempDir()
			wrapper := filepath.Join(wrapperDir, "omp")
			if err := testexec.WriteFile(wrapper, []byte(ompWrapper), tc.wrapperMode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(wrapper, tc.wrapperMode); err != nil {
				t.Fatal(err)
			}
			backing := wrapper + ".real"
			switch tc.backing {
			case "directory":
				if err := os.Mkdir(backing, tc.backingMode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(backing, tc.backingMode); err != nil {
					t.Fatal(err)
				}
			case "file", "link":
				file := backing
				if tc.backing == "link" {
					file += ".target"
				}
				if err := testexec.WriteFile(file, binary, tc.backingMode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(file, tc.backingMode); err != nil {
					t.Fatal(err)
				}
				if tc.backing == "link" {
					if err := os.Symlink(file, backing); err != nil {
						t.Fatal(err)
					}
				}
			}
			entry := filepath.Join(entryDir, "omp")
			if err := os.Symlink(wrapper, entry); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(filepath.Join(entryDir, "omp.real"), binary, 0o755); err != nil {
				t.Fatal(err)
			}
			path, err := ResolveSessionAgent(entry)
			if tc.backing == "" {
				if path != "" || !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("ResolveSessionAgent = (%q, %v); want the missing file's error and no executable", path, err)
				}
				return
			}
			if path != "" || err == nil || !strings.Contains(err.Error(), unsafeInstallation) {
				t.Fatalf("ResolveSessionAgent = (%q, %v); want a refusal that says %q, and no executable", path, err, unsafeInstallation)
			}
		})
	}
}

func TestResolveSessionAgentTakesOnlyACompiledOMPReal(t *testing.T) {
	binary := compiledOMP(t)
	for _, tc := range []struct {
		name                          string
		linked                        bool
		besideWrapper, beside         []byte
		besideWrapperMode, besideMode fs.FileMode
		takes, refused                string
	}{
		{name: "a script beside the wrapper and the binary beside the entry", linked: true,
			besideWrapper: script, besideWrapperMode: 0o755, beside: binary, besideMode: 0o755, takes: "entry"},
		{name: "the binary beside the wrapper and beside the entry", linked: true,
			besideWrapper: binary, besideWrapperMode: 0o755, beside: binary, besideMode: 0o755, takes: "wrapper"},
		{name: "the binary beside an entry that is the wrapper",
			besideWrapper: binary, besideWrapperMode: 0o755, takes: "wrapper"},
		{name: "a nonexecutable binary beside the wrapper and the binary beside the entry", linked: true,
			besideWrapper: binary, besideWrapperMode: 0o644, beside: binary, besideMode: 0o755, refused: unsafeInstallation},
		{name: "a script beside the wrapper and nothing beside the entry", linked: true,
			besideWrapper: script, besideWrapperMode: 0o755, refused: notCompiled},
		{name: "a script beside the wrapper and beside the entry", linked: true,
			besideWrapper: script, besideWrapperMode: 0o755, beside: script, besideMode: 0o755, refused: notCompiled},
		{name: "a script beside the wrapper and a group-writable binary beside the entry", linked: true,
			besideWrapper: script, besideWrapperMode: 0o755, beside: binary, besideMode: 0o775, refused: unsafeInstallation},
		{name: "a script beside an entry that is the wrapper",
			besideWrapper: script, besideWrapperMode: 0o755, refused: notCompiled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapperDir, entryDir := t.TempDir(), t.TempDir()
			wrapper := filepath.Join(wrapperDir, "omp")
			if err := testexec.WriteFile(wrapper, []byte(ompWrapper), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(wrapper+".real", tc.besideWrapper, tc.besideWrapperMode); err != nil {
				t.Fatal(err)
			}
			entry := wrapper
			if tc.linked {
				entry = filepath.Join(entryDir, "omp")
				if err := os.Symlink(wrapper, entry); err != nil {
					t.Fatal(err)
				}
			}
			if tc.beside != nil {
				if err := testexec.WriteFile(filepath.Join(entryDir, "omp.real"), tc.beside, tc.besideMode); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ResolveSessionAgent(entry)
			if tc.refused != "" {
				if got != "" || err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("ResolveSessionAgent = (%q, %v); want a refusal that says %q, and no executable", got, err, tc.refused)
				}
				return
			}
			dir, evalErr := filepath.EvalSymlinks(map[string]string{"wrapper": wrapperDir, "entry": entryDir}[tc.takes])
			if evalErr != nil {
				t.Fatal(evalErr)
			}
			if want := filepath.Join(dir, "omp.real"); got != want || err != nil {
				t.Fatalf("ResolveSessionAgent = (%q, %v); want the compiled %s", got, err, want)
			}
		})
	}
}

func TestResolveSessionAgentResolvesALinkInTheEntryPathBeforeTheDotDotAfterIt(t *testing.T) {
	binary := compiledOMP(t)
	for _, tc := range []struct {
		name          string
		besideWrapper []byte
		takes         string
	}{
		{name: "a script beside the wrapper and a binary in the lexical parent", besideWrapper: script, takes: "entry"},
		{name: "the binary beside the wrapper and no lexical parent", besideWrapper: binary, takes: "wrapper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			wrapperDir, entryDir := filepath.Join(root, "wrapper"), filepath.Join(root, "physical", "bin")
			nested, lexical := filepath.Join(root, "physical", "nested"), filepath.Join(root, "lexical")
			for _, dir := range []string{wrapperDir, entryDir, nested, lexical} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(nested, filepath.Join(lexical, "link")); err != nil {
				t.Fatal(err)
			}
			wrapper := filepath.Join(wrapperDir, "omp")
			if err := testexec.WriteFile(wrapper, []byte(ompWrapper), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(wrapper+".real", tc.besideWrapper, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(wrapper, filepath.Join(entryDir, "omp")); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(filepath.Join(entryDir, "omp.real"), binary, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.takes == "entry" {
				if err := os.Mkdir(filepath.Join(lexical, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := testexec.WriteFile(filepath.Join(lexical, "bin", "omp.real"), binary, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			entry := filepath.Join(lexical, "link") + "/../bin/omp"
			got, err := ResolveSessionAgent(entry)
			dir, evalErr := filepath.EvalSymlinks(map[string]string{"wrapper": wrapperDir, "entry": entryDir}[tc.takes])
			if evalErr != nil {
				t.Fatal(evalErr)
			}
			if want := filepath.Join(dir, "omp.real"); got != want || err != nil {
				t.Fatalf("ResolveSessionAgent(%s) = (%q, %v); want the compiled %s", entry, got, err, want)
			}
		})
	}
}

// Not parallel: the backing hooks are shared by the resolver.
// A mutation runs during the first check only, unless the row sets every: then it runs during each.
func TestResolveSessionAgentRepair(t *testing.T) {
	if resolveAttempts != 3 {
		t.Errorf("resolveAttempts = %d, want the three checks that the docs and the changelog name", resolveAttempts)
	}
	binary := compiledOMP(t)
	fullRead := []string{"lstat", "held", "read", "final"}
	noRead := []string{"lstat", "held", "final"}
	for _, tc := range []struct {
		name         string
		mode         fs.FileMode
		mutation     string
		every        bool
		wantErr      error
		refused      string
		wantStages   []string
		wantFallback []string
	}{
		{name: "execute-only", mode: 0o111, wantStages: noRead},
		{name: "execute-only-swap-after-hold", mode: 0o111, mutation: "held-binary", every: true, wantErr: ErrReplaced,
			wantStages: slices.Repeat(noRead, resolveAttempts)},
		{name: "readable", mode: 0o755, mutation: "chmod", wantStages: fullRead},
		{name: "stable", mode: 0o755, wantStages: fullRead},
		{name: "double-wrapper", mode: 0o755, mutation: "fallback", wantStages: fullRead},
		{name: "replace-fallback", mode: 0o755, mutation: "replace-fallback", wantStages: slices.Concat(fullRead, fullRead),
			wantFallback: append([]string{"lstat"}, fullRead...)},
		{name: "replace-link", mode: 0o755, mutation: "link", refused: unsafeInstallation, wantStages: []string{"lstat", "lstat"}},
		{name: "replace-file", mode: 0o755, mutation: "binary", wantStages: append([]string{"lstat"}, fullRead...)},
		{name: "replace-file-every-attempt", mode: 0o755, mutation: "binary", every: true, wantErr: ErrReplaced,
			wantStages: slices.Repeat([]string{"lstat"}, resolveAttempts)},
		{name: "execute-only-replaced", mode: 0o111, mutation: "binary", wantStages: append([]string{"lstat"}, noRead...)},
		{name: "replace-fifo", mode: 0o755, mutation: "fifo", refused: unsafeInstallation, wantStages: []string{"lstat", "lstat"}},
		{name: "swap-after-hold", mode: 0o755, mutation: "held-script", every: true, wantErr: ErrReplaced,
			wantStages: slices.Repeat(fullRead, resolveAttempts)},
		{name: "swap-back-after-hold", mode: 0o755, mutation: "restore", wantStages: fullRead},
		{name: "denied-readable", mode: 0o755, mutation: "deny", wantErr: syscall.EACCES, wantStages: []string{"lstat", "held"}},
		{name: "unreadable-second", mode: 0o755, mutation: "unreadable-fallback", wantErr: syscall.EACCES},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldObserve, oldOpen := observeBacking, openHeldData
			t.Cleanup(func() { observeBacking, openHeldData = oldObserve, oldOpen })
			wrapper := filepath.Join(t.TempDir(), "omp")
			entry := filepath.Join(t.TempDir(), "omp")
			backing, fallback := wrapper+".real", entry+".real"
			var original string
			replacement := backing + ".replacement"
			write := func(path string, body []byte, mode fs.FileMode) {
				t.Helper()
				if err := testexec.WriteFile(path, body, mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
			}
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			write(wrapper, []byte(ompWrapper), 0o755)
			check(os.Symlink(wrapper, entry))
			if tc.mutation == "fallback" || tc.mutation == "unreadable-fallback" || tc.mutation == "replace-fallback" {
				write(backing, script, tc.mode)
			} else {
				write(backing, binary, tc.mode)
			}
			fallbackMode := fs.FileMode(0o755)
			if tc.mutation == "unreadable-fallback" {
				fallbackMode = 0o111
			}
			write(fallback, binary, fallbackMode)
			if tc.mode == 0o111 || fallbackMode == 0o111 {
				executable := backing
				if fallbackMode == 0o111 {
					executable = fallback
				}
				check(exec.Command(executable, "-test.run=^$").Run())
				opened, err := os.Open(executable)
				if err == nil {
					opened.Close()
					t.Skip("this process can read files without read permission")
				}
				if !errors.Is(err, syscall.EACCES) {
					t.Fatalf("open execute-only path: %v, want EACCES", err)
				}
			}
			if tc.mutation == "chmod" {
				check(os.Chmod(backing, 0o111))
				check(os.Chmod(backing, 0o755))
			}
			snapshot, err := os.Lstat(backing)
			check(err)
			var stages, fallbackStages []string
			var planted []os.FileInfo
			var dataErr error
			attempt := 0
			switch tc.mutation {
			case "deny":
				openHeldData = func(*os.File) (*os.File, error) {
					return nil, &fs.PathError{Op: "open", Path: "held", Err: syscall.EACCES}
				}
			case "held-binary":
				openHeldData = func(held *os.File) (*os.File, error) {
					data, err := readHeld(held)
					dataErr = err
					return data, err
				}
			}
			observeBacking = func(stage, path string) {
				if path == fallback {
					fallbackStages = append(fallbackStages, stage)
					if tc.mutation == "replace-fallback" && stage == "lstat" && len(fallbackStages) == 1 {
						check(os.Rename(fallback, fallback+".original"))
						write(fallback, binary, 0o755)
						replaced, err := os.Lstat(fallback)
						check(err)
						planted = append(planted, replaced)
					}
					return
				}
				if path != backing {
					t.Errorf("checked unexpected backing %s", path)
					return
				}
				stages = append(stages, stage)
				if stage == "lstat" {
					attempt++
					// A new name each check keeps every file it moves aside, so no inode number is reused.
					original = backing + ".original" + strconv.Itoa(attempt)
				}
				if attempt > 1 && !tc.every {
					return
				}
				switch {
				case stage == "lstat" && tc.mutation == "link":
					check(os.Rename(backing, original))
					check(os.Symlink(original, backing))
					followed, err := os.Stat(backing)
					check(err)
					if !os.SameFile(snapshot, followed) {
						t.Error("the planted link did not point to the snapshot inode")
					}
					if _, compiled, err := Kind(backing); err != nil || !compiled {
						t.Errorf("ordinary open through planted link = %t, %v", compiled, err)
					}
					fd, err := syscall.Open(backing, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
					if err == nil {
						syscall.Close(fd)
					}
					if !errors.Is(err, syscall.ELOOP) {
						t.Errorf("no-follow open of planted link = %v, want ELOOP", err)
					}
				case stage == "lstat" && tc.mutation == "binary" || stage == "held" && tc.mutation == "held-binary":
					check(os.Rename(backing, original))
					write(backing, binary, tc.mode)
					replaced, err := os.Lstat(backing)
					check(err)
					if os.SameFile(snapshot, replaced) {
						t.Error("the planted file reused the snapshot inode")
					}
					planted = append(planted, replaced)
				case stage == "lstat" && tc.mutation == "fifo":
					check(os.Rename(backing, original))
					check(syscall.Mkfifo(backing, 0o755))
				case stage == "held" && (tc.mutation == "held-script" || tc.mutation == "restore"):
					check(os.Rename(backing, original))
					write(backing, script, 0o755)
				case stage == "read" && tc.mutation == "restore":
					check(os.Rename(backing, replacement))
					check(os.Rename(original, backing))
				}
			}
			type result struct {
				path string
				err  error
			}
			resolve := func() result {
				path, err := ResolveSessionAgent(entry)
				return result{path, err}
			}
			var got result
			if tc.mutation == "fifo" {
				done := make(chan result, 1)
				go func() { done <- resolve() }()
				select {
				case got = <-done:
				case <-time.After(10 * time.Second):
					t.Error("the resolver blocked opening a replacement FIFO")
					fd, err := syscall.Open(backing, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
					check(err)
					syscall.Close(fd)
					got = <-done
				}
			} else {
				got = resolve()
			}
			wantPath := backing
			if tc.mutation == "fallback" || tc.mutation == "replace-fallback" {
				wantPath = fallback
			}
			switch {
			case tc.refused != "":
				if got.path != "" || got.err == nil || !strings.Contains(got.err.Error(), tc.refused) {
					t.Errorf("resolve = (%q, %v), want a refusal that says %q", got.path, got.err, tc.refused)
				}
			case tc.wantErr != nil:
				if got.path != "" || !errors.Is(got.err, tc.wantErr) {
					t.Errorf("resolve = (%q, %v), want (\"\", %v)", got.path, got.err, tc.wantErr)
				}
			case got.path != wantPath || got.err != nil:
				t.Errorf("resolve = (%q, %v), want (%q, <nil>)", got.path, got.err, wantPath)
			}
			if tc.wantStages != nil && !slices.Equal(stages, tc.wantStages) {
				t.Errorf("backing stages = %v, want %v", stages, tc.wantStages)
			}
			if tc.wantFallback != nil && !slices.Equal(fallbackStages, tc.wantFallback) {
				t.Errorf("fallback stages = %v, want %v", fallbackStages, tc.wantFallback)
			}
			if tc.mutation != "fallback" && tc.mutation != "unreadable-fallback" && tc.mutation != "replace-fallback" && len(fallbackStages) != 0 {
				t.Errorf("resolver visited fallback after its first backing result: %v", fallbackStages)
			}
			if tc.mutation == "held-binary" && !errors.Is(dataErr, syscall.EACCES) {
				t.Errorf("reopening original inode = %v, want EACCES", dataErr)
			}
			if tc.mutation == "binary" || tc.mutation == "held-binary" || tc.mutation == "replace-fallback" {
				want := 1
				if tc.every {
					want = resolveAttempts
				}
				if len(planted) != want {
					t.Fatalf("planted %d replacements, want %d", len(planted), want)
				}
			}
			if tc.name == "replace-file-every-attempt" {
				if len(planted) < 2 {
					t.Fatalf("planted %d replacements, want at least the last two checks' to compare with the refusal", len(planted))
				}
				// The last check saw the file the check before it planted, and held the one it planted itself.
				for _, info := range planted[len(planted)-2:] {
					inode := strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Ino), 10)
					if got.err == nil || !strings.Contains(got.err.Error(), "inode "+inode) {
						t.Errorf("refusal omitted inode %s: %v", inode, got.err)
					}
				}
			}
			if tc.mutation == "unreadable-fallback" {
				if got.err == nil || !strings.Contains(got.err.Error(), fallback) || strings.Contains(got.err.Error(), "/proc/self/fd/") {
					t.Errorf("refusal = %v, want it to name %s and no /proc/self/fd path", got.err, fallback)
				}
			}
		})
	}
	for _, blocked := range []bool{true, false} {
		name := "searchable-dotdot"
		if blocked {
			name = "blocked-dotdot"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			denied, entry := filepath.Join(root, "blocked"), filepath.Join(root, "entry", "omp")
			for _, dir := range []string{denied, filepath.Dir(entry)} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(entry, []byte(ompWrapper), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(entry+".real", binary, 0o755); err != nil {
				t.Fatal(err)
			}
			if blocked {
				if err := os.Chmod(denied, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(denied, 0o700) })
			}
			raw := denied + "/../entry/omp"
			if _, err := os.Stat(filepath.Clean(raw)); err != nil {
				t.Fatal(err)
			}
			_, kernelErr := os.Stat(raw)
			got, err := ResolveSessionAgent(raw)
			if blocked {
				if kernelErr == nil {
					t.Skip("this process searches directories without search permission")
				}
				t.Logf("uid=%d, blocked mode=0600", os.Geteuid())
				if !errors.Is(kernelErr, syscall.EACCES) || got != "" || !errors.Is(err, syscall.EACCES) {
					t.Fatalf("raw traversal: kernel=%v, resolve=(%q, %v), want EACCES", kernelErr, got, err)
				}
			} else if kernelErr != nil || got != entry+".real" || err != nil {
				t.Fatalf("searchable traversal: kernel=%v, resolve=(%q, %v)", kernelErr, got, err)
			}
		})
	}
	t.Run("plain-entry", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "omp")
		if err := os.WriteFile(path, binary, 0o755); err != nil {
			t.Fatal(err)
		}
		if got, err := ResolveSessionAgent(path); got != path || err != nil {
			t.Fatalf("plain entry: resolve=(%q, %v), want %s", got, err, path)
		}
	})
}
