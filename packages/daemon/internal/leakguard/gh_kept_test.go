package leakguard

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
)

func keptGuard(t *testing.T, script string) (*Guard, string) {
	t.Helper()
	base := t.TempDir()
	return New(Options{
		Check:           leakguardtest.Write(t, t.TempDir(), script),
		Visibility:      answers(Public, nil),
		Env:             fixtureenv.Isolated(t.TempDir()),
		PrivateCopyBase: base,
	}), base
}

func keptDirs(t *testing.T, base string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(base, "gh-files-*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func TestAGhCallRefusesAFileNoRegularFileWithoutWaitingOnIt(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "body.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	guard, base := keptGuard(t, passes)
	args := []string{"pr", "comment", "1", "--body-file", fifo}
	ctx := bound(t)
	done := make(chan error, 1)
	go func() {
		_, err := guard.GhCall(ctx, GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: fifo, Option: "--body-file"}}})
		done <- err
	}()
	select {
	case err := <-done:
		failed := setupFailure(t, err)
		if said := failed.Error(); !strings.Contains(said, fifo) || !strings.Contains(said, "no regular file") {
			t.Errorf("the refusal reads %q, want it to name %s as no regular file", said, fifo)
		}
	case <-time.After(20 * time.Second):
		if writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			writer.Close()
		}
		t.Fatalf("GhCall(%q) did not return in 20 s: it waited for a writer to the FIFO, which no guard deadline bounds", args)
	}
	if dirs := keptDirs(t, base); len(dirs) != 0 {
		t.Errorf("the refused call left %q", dirs)
	}
}

func TestASharedRefusalOfAKeptFileNamesTheCallersFile(t *testing.T) {
	t.Parallel()
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("a body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard, base := keptGuard(t, "for a; do\n  case $a in */gh-files-*) echo \"refusing argument 5 file $a\" ;; esac\ndone\nexit 3\n")
	args := []string{"pr", "comment", "1", "--body-file", body}
	_, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: body, Option: "--body-file"}}})
	refused := refusal(t, err)
	if len(refused.Lines) != 1 || refused.Lines[0] != "refusing argument 5 file "+body {
		t.Errorf("the refusal reads %q, want the check's one line with the caller's path %s in place of the kept copy's", refused.Lines, body)
	}
	if dirs := keptDirs(t, base); len(dirs) != 0 {
		t.Errorf("the refused call left %q", dirs)
	}
}

func TestTheKeptFilesOfAGhCallAreBoundTogetherAsTheSharedCheckBoundsThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	half := filepath.Join(dir, "half.md")
	other := filepath.Join(dir, "other.md")
	for _, path := range []string{half, other} {
		file, err := os.Create(path)
		if err == nil {
			err = file.Truncate(maxGhKept/2 + 1)
		}
		if closed := file.Close(); err == nil {
			err = closed
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	call := func(paths ...string) error {
		base := t.TempDir()
		guard := New(Options{
			Check: leakguardtest.Write(t, t.TempDir(), passes), Visibility: answers(Public, nil),
			Env: fixtureenv.Isolated(t.TempDir()), PrivateCopyBase: base,
		})
		args := []string{"api", "repos/invented-org/invented-repo/dispatches"}
		var files []GhFileArgument
		for _, path := range paths {
			args = append(args, "-F", "field=@"+path)
			files = append(files, GhFileArgument{Index: len(args) - 1, Path: path, Option: "--field"})
		}
		answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: files})
		answer.Close()
		if dirs := keptDirs(t, base); len(dirs) != 0 {
			t.Errorf("the call left %q", dirs)
		}
		return err
	}
	if err := call(half); err != nil {
		t.Fatalf("one file of %d bytes = %v, want it kept and sent: each file is under the bound", maxGhKept/2+1, err)
	}
	failed := setupFailure(t, call(half, other))
	if said := failed.Error(); !strings.Contains(said, other) || !strings.Contains(said, "takes the files the call sends past 67108864 bytes") {
		t.Fatalf("two files of %d bytes = %q, want the second refused for taking the call past the shared check's 64 MiB", maxGhKept/2+1, said)
	}
}

func sizedFile(t *testing.T, path string, size int64) {
	t.Helper()
	file, err := os.Create(path)
	if err == nil {
		err = file.Truncate(size)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnAssetPastTheKeptBoundIsRefusedNamingItsSizeAndTheBound(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	for _, tc := range []struct {
		name string
		size int64
		kept bool
	}{
		{"an asset within the bound", 64 << 10, true},
		{"an asset past the bound", maxGhKept + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asset := filepath.Join(t.TempDir(), "build.tgz")
			sizedFile(t, asset, tc.size)
			record := filepath.Join(t.TempDir(), "checked")
			guard, base := keptGuard(t, "for a; do\n  p=${a%%#*}\n  if [ -f \"$p\" ]; then printf '%s\\n' \"$p\" >>"+shQuote(record)+"; fi\ndone\nexit 0\n")
			word := asset + "#Linux build"
			args := []string{"release", "create", "v1", word, "-R", repo}
			answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: asset, Asset: true}}})
			sent := ""
			if answer.Args != nil {
				sent = answer.Args[3]
			}
			answer.Close()
			if dirs := keptDirs(t, base); len(dirs) != 0 {
				t.Errorf("the call left %q", dirs)
			}
			checked, readErr := os.ReadFile(record)
			read := strings.TrimSuffix(string(checked), "\n")
			if !tc.kept {
				said := setupFailure(t, err).Error()
				for _, want := range []string{asset, "67108865 bytes", "67108864 bytes", "gh release upload", "release workflow"} {
					if !strings.Contains(said, want) {
						t.Errorf("an asset of %d bytes was refused with %q, want the refusal to name %q: the asset, its size, the bound, and what to do instead", tc.size, said, want)
					}
				}
				if !os.IsNotExist(readErr) {
					t.Errorf("the check read %q (%v), want it never run: the call is refused before the check", read, readErr)
				}
				return
			}
			if err != nil || readErr != nil {
				t.Fatalf("GhCall(%q) with an asset of %d bytes = %v, and the check's record %v; want it passed", args, tc.size, err, readErr)
			}
			if read == asset || !strings.HasPrefix(read, base+string(filepath.Separator)) || sent != read+"#Linux build" {
				t.Errorf("the check read %q and gh was handed %q, want both at one kept copy under %s", read, sent, base)
			}
		})
	}
}
