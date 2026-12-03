//go:build linux

package leakguard

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// buildBytecodeLauncher is a stand-in launcher whose --help names both shapes and --build-bytecode
// and whose --build-bytecode runs buildBody with $here set to the launcher's own directory.
func buildBytecodeLauncher(buildBody string) string {
	const help = "# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.\n# --build-bytecode builds the bytecode.\n"
	return "#!/bin/sh\n" +
		"here=\"$(dirname \"$0\")\"\n" +
		"if [ \"$1\" = --help ]; then\n" +
		"  printf '%s' " + shQuote(help) + "\n" +
		"  exit 1\n" +
		"fi\n" +
		"if [ \"$1\" = --build-bytecode ]; then\n" +
		buildBody + "\n" +
		"fi\n" +
		"exit 0\n"
}

// TestBytecodePairInstallPaths covers buildServedBytecode's paths: a --build-bytecode run that
// leaves no __pycache__ lands the install without a pair; one that exits non-zero, leaves anything
// but a directory at __pycache__, or leaves one holding anything but one pair of the staged module
// fails the install and leaves the directory as it was, into an empty place and over an install
// (refusedInstallLeavesTheDirectoryAsItWas); and ServedInstall.Start starts both the --help and
// the --build-bytecode run.
func TestBytecodePairInstallPaths(t *testing.T) {
	const cacheTag = "cpython-313"
	pycName, sumsName := bytecodeNames(cacheTag)
	pycBytes := []byte("synthetic checked hash-based bytecode\n")
	program := []byte(leakguardtest.Program)
	sumsBytes := hashFileOf(program, pycBytes, pycName)
	wantDigest, ofProgram := bytecodePair(cacheTag, program, pycBytes, sumsBytes)
	if !ofProgram {
		t.Fatalf("valid test pair failed bytecodePair check")
	}

	fixtures := t.TempDir()
	validDir := filepath.Join(fixtures, "valid-pycache")
	if err := os.Mkdir(validDir, 0o755); err != nil {
		t.Fatal(err)
	}
	validPyc := filepath.Join(validDir, pycName)
	validSums := filepath.Join(validDir, sumsName)
	if err := os.WriteFile(validPyc, pycBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validSums, sumsBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	badSums := filepath.Join(fixtures, "bad.sha256")
	if err := os.WriteFile(badSums, hashFileOf([]byte("another module\n"), pycBytes, pycName), 0o644); err != nil {
		t.Fatal(err)
	}

	// The shell a row's --build-bytecode runs to make __pycache__, and to put into it, as name, a
	// copy of the file at from or a symbolic link to it.
	const mkdir = `mkdir "$here/__pycache__"; `
	copyIn := func(from, name string) string {
		return "cp " + shQuote(from) + ` "$here/__pycache__/` + name + `"; `
	}
	linkIn := func(from, name string) string {
		return "ln -s " + shQuote(from) + ` "$here/__pycache__/` + name + `"; `
	}
	validPair := mkdir + copyIn(validPyc, pycName) + copyIn(validSums, sumsName)

	t.Run("missing __pycache__ after exit 0 lands the install without a pair", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "leak-check")
		body := served(t, wholeCheck(t, buildBytecodeLauncher("exit 0")))
		got, err := InstallServed(bound(t), ServedInstall{Dir: dir, Tag: theTag, Body: body, Start: procgroup.NoReaper})
		if err != nil || got != "" {
			t.Fatalf("InstallServed = %q, %v; want empty pair and nil error", got, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, bytecodeDir)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("installed dir has %s (%v), want none", bytecodeDir, err)
		}
		if gotTag := recordedTag(t, dir); gotTag != theTag+"\n" {
			t.Errorf("recorded tag = %q, want %q", gotTag, theTag+"\n")
		}
	})

	for _, tc := range []struct {
		name, buildBody, want string
	}{
		{
			name:      "non-zero exit from --build-bytecode",
			buildBody: `echo 'bytecode compiler failed' >&2; exit 42`,
			want:      "--build-bytecode exited 42: bytecode compiler failed",
		},
		{
			name:      "regular file at __pycache__",
			buildBody: `printf 'not a dir' > "$here/__pycache__"; exit 0`,
			want:      "is no directory",
		},
		{
			name:      "fifo at __pycache__",
			buildBody: `mkfifo "$here/__pycache__"; exit 0`,
			want:      "is no directory",
		},
		{
			name:      "symlink at __pycache__ pointing at a real directory with a valid pair",
			buildBody: `ln -s ` + shQuote(validDir) + ` "$here/__pycache__"; exit 0`,
			want:      "is a symlink",
		},
		{
			name:      "empty __pycache__",
			buildBody: mkdir + `exit 0`,
			want:      "built no one bytecode pair",
		},
		{
			name:      "only one file in __pycache__",
			buildBody: mkdir + copyIn(validSums, sumsName) + `exit 0`,
			want:      "built no one bytecode pair",
		},
		{
			name:      "three files in __pycache__",
			buildBody: validPair + `touch "$here/__pycache__/extra"; exit 0`,
			want:      "built no one bytecode pair",
		},
		{
			name:      "symlink at bytecode file",
			buildBody: mkdir + linkIn(validPyc, pycName) + copyIn(validSums, sumsName) + `exit 0`,
			want:      pycName + " is a symlink",
		},
		{
			name:      "subdirectory at bytecode file",
			buildBody: `mkdir -p "$here/__pycache__/` + pycName + `"; ` + copyIn(validSums, sumsName) + `exit 0`,
			want:      pycName + " is a directory",
		},
		{
			name:      "symlink at hash file",
			buildBody: mkdir + copyIn(validPyc, pycName) + linkIn(validSums, sumsName) + `exit 0`,
			want:      sumsName + " is a symlink",
		},
		{
			name:      "invalid cache tag with dot-dot",
			buildBody: mkdir + `touch "$here/__pycache__/public_leak_check...bad.pyc" "$here/__pycache__/public_leak_check...bad.sha256"; exit 0`,
			want:      "built no one bytecode pair",
		},
		{
			name:      "invalid cache tag with disallowed character",
			buildBody: mkdir + `touch "$here/__pycache__/public_leak_check.bad@tag.pyc" "$here/__pycache__/public_leak_check.bad@tag.sha256"; exit 0`,
			want:      "built no one bytecode pair",
		},
		{
			name:      "mismatched hash file for staged module",
			buildBody: mkdir + copyIn(validPyc, pycName) + copyIn(badSums, sumsName) + `exit 0`,
			want:      "is not the sha256 of the " + checkProgram + " beside it",
		},
	} {
		refusedInstallLeavesTheDirectoryAsItWas(t, tc.name, served(t, wholeCheck(t, buildBytecodeLauncher(tc.buildBody))), tc.want, strings.Contains)
	}

	t.Run("ServedInstall.Start wraps both --help and --build-bytecode", func(t *testing.T) {
		validBody := served(t, wholeCheck(t, buildBytecodeLauncher(validPair+`exit 0`)))
		t.Run("records both calls in order", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "leak-check")
			var seen []*exec.Cmd
			var doneStates []*os.ProcessState
			start := func(cmd *exec.Cmd) (func(), error) {
				seen = append(seen, cmd)
				return func() { doneStates = append(doneStates, cmd.ProcessState) }, cmd.Start()
			}
			got, err := InstallServed(bound(t), ServedInstall{Dir: dir, Tag: theTag, Body: validBody, Start: start})
			if err != nil {
				t.Fatalf("InstallServed = %v", err)
			}
			if want := cacheTag + ":" + wantDigest; got != want {
				t.Fatalf("InstallServed pair = %q, want %q", got, want)
			}
			if len(seen) != 2 || !slices.Equal(seen[0].Args[1:], []string{"--help"}) || !slices.Equal(seen[1].Args[1:], []string{"--build-bytecode"}) {
				t.Fatalf("starter saw %q, want --help then --build-bytecode", seen)
			}
			if len(doneStates) != 2 || doneStates[0] == nil || doneStates[0].ExitCode() != 1 || doneStates[1] == nil || doneStates[1].ExitCode() != 0 {
				t.Errorf("done callbacks saw %v, want exit 1 for --help and exit 0 for --build-bytecode", doneStates)
			}
		})
		t.Run("a starter refusal on --build-bytecode fails the install", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "leak-check")
			calls := 0
			refused := errors.New("starter refused --build-bytecode")
			start := func(cmd *exec.Cmd) (func(), error) {
				calls++
				if calls == 2 {
					return nil, refused
				}
				return func() {}, cmd.Start()
			}
			got, err := InstallServed(bound(t), ServedInstall{Dir: dir, Tag: theTag, Body: validBody, Start: start})
			if !errors.Is(err, refused) || got != "" {
				t.Fatalf("InstallServed = %q, %v; want error wrapping %v", got, err, refused)
			}
			if calls != 2 {
				t.Errorf("starter called %d times, want 2 (--help then --build-bytecode)", calls)
			}
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("refused install left %s (%v)", dir, err)
			}
			if left := leftovers(t, dir); len(left) != 0 {
				t.Errorf("refused install left %v beside %s", left, dir)
			}
		})
	})
}
