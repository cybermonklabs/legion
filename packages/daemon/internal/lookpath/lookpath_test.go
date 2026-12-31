package lookpath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"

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
	for _, tc := range []struct {
		name        string
		entryMode   fs.FileMode
		backingMode fs.FileMode
		backingLink bool
	}{
		{name: "missing backing file", entryMode: 0o755},
		{name: "symlink backing file", entryMode: 0o755, backingMode: 0o755, backingLink: true},
		{name: "group-writable backing file", entryMode: 0o755, backingMode: 0o775},
		{name: "nonexecutable backing file", entryMode: 0o755, backingMode: 0o644},
		{name: "world-writable entry", entryMode: 0o757, backingMode: 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := filepath.Join(t.TempDir(), "omp")
			if err := testexec.WriteFile(entry, []byte(ompWrapper), tc.entryMode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(entry, tc.entryMode); err != nil {
				t.Fatal(err)
			}
			backing := entry + ".real"
			if tc.backingMode != 0 {
				file := backing
				if tc.backingLink {
					file += ".target"
				}
				if err := testexec.WriteFile(file, nil, tc.backingMode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(file, tc.backingMode); err != nil {
					t.Fatal(err)
				}
				if tc.backingLink {
					if err := os.Symlink(file, backing); err != nil {
						t.Fatal(err)
					}
				}
			}
			if path, err := ResolveSessionAgent(entry); path != "" || err == nil {
				t.Fatalf("ResolveSessionAgent = (%q, %v); want a refusal and no executable", path, err)
			}
		})
	}
}
