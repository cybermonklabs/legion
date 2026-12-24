package leakguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func keptGuard(t *testing.T, script string) (*Guard, string) {
	t.Helper()
	base := t.TempDir()
	return New(Options{
		Check:           leakguardtest.Write(t, t.TempDir(), script),
		Visibility:      answers(Public, nil),
		RoleState:       t.TempDir(),
		Env:             withRules(t, fixtureenv.Isolated(t.TempDir())),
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
		_, err := guard.GhCall(ctx, GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: fifo, Option: "--body-file"}}, Repo: "invented-org/invented-repo"})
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
	_, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: body, Option: "--body-file"}}, Repo: "invented-org/invented-repo"})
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
			Check: leakguardtest.Write(t, t.TempDir(), passes), Visibility: answers(Public, nil), RoleState: t.TempDir(),
			Env: fixtureenv.Isolated(t.TempDir()), PrivateCopyBase: base,
		})
		args := []string{"api", "repos/invented-org/invented-repo/dispatches"}
		var files []GhFileArgument
		for _, path := range paths {
			args = append(args, "-F", "field=@"+path)
			files = append(files, GhFileArgument{Index: len(args) - 1, Path: path, Option: "--field"})
		}
		answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: files, Repo: "invented-org/invented-repo"})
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

func TestAnAssetPastTheKeptBoundGoesByItsOwnPathAndIsNotRefused(t *testing.T) {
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
			answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: asset, Asset: true}}, Sent: &GhSent{}, Repo: repo})
			if err != nil {
				answer.Close()
				t.Fatalf("GhCall(%q) with an asset of %d bytes = %v, want it passed: the shared check reads an asset of any size", args, tc.size, err)
			}
			checked, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			read := strings.TrimSuffix(string(checked), "\n")
			sent := word
			if answer.Args != nil {
				sent = answer.Args[3]
			}
			answer.Close()
			if tc.kept {
				if read == asset || !strings.HasPrefix(read, base+string(filepath.Separator)) || sent != read+"#Linux build" {
					t.Errorf("the check read %q and gh was handed %q, want both at one kept copy under %s", read, sent, base)
				}
			} else if read != asset || sent != word {
				t.Errorf("the check read %q and gh was handed %q, want the caller's %s for both: an asset of %d bytes, past the %d bytes a call keeps in the role's memory, is not copied there", read, sent, asset, tc.size, maxGhKept)
			}
			if dirs := keptDirs(t, base); len(dirs) != 0 {
				t.Errorf("the call left %q", dirs)
			}
		})
	}
}

func TestTheDeploymentRulesReadEachFileTheCallKeeps(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	escaped := strings.Replace(leakguardtest.RulesHost, ".", `\u002e`, 1)
	filler := strings.Repeat(strings.Repeat("x", 99)+"\n", maxGhFile/100+1)
	release := func(path string) []string { return []string{"release", "create", "v1", path + "#notes", "-R", repo} }
	for _, tc := range []struct {
		name, base, content string
		args                func(path string) []string
		named               GhFileArgument
		refused             bool
	}{
		{name: "a secret's --env-file", base: "secrets.env", content: "HOST=" + leakguardtest.RulesHost + "\n",
			args:  func(path string) []string { return []string{"secret", "set", "-R", repo, "--env-file", path} },
			named: GhFileArgument{Index: 5, Option: "--env-file"}, refused: true},
		{name: "a pull request's --recover, read as JSON", base: "recover.json",
			content: `{"Title":"a title","Body":"the runner answers at ` + escaped + `"}`,
			args:    func(path string) []string { return []string{"pr", "create", "-R", repo, "--recover", path} },
			named:   GhFileArgument{Index: 5, Option: "--recover"}, refused: true},
		{name: "a release asset longer than the 1 MiB the rules read of a file", base: "notes.txt",
			content: filler + "the runner answers at " + leakguardtest.RulesHost + "\n", args: release,
			named: GhFileArgument{Index: 3, Asset: true}, refused: true},
		{name: "a clean release asset longer than the 1 MiB the rules read of a file", base: "notes.txt",
			content: filler, args: release, named: GhFileArgument{Index: 3, Asset: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), tc.base)
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			base := t.TempDir()
			guard := New(Options{
				Visibility: answers(Public, nil), RoleState: t.TempDir(),
				Env: withRules(t, fixtureenv.Isolated(t.TempDir())), PrivateCopyBase: base,
			})
			named := tc.named
			named.Path = path
			args := tc.args(path)
			answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{named}, Sent: &GhSent{}, Repo: repo})
			answer.Close()
			if dirs := keptDirs(t, base); len(dirs) != 0 {
				t.Errorf("the call left %q", dirs)
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("GhCall(%q) under the deployment rules alone = %v, want it passed: the rules refuse no asset for its size", args, err)
				}
				return
			}
			refused := refusal(t, err)
			if !slices.ContainsFunc(refused.Lines, func(line string) bool {
				return strings.Contains(line, filepath.Base(path)) && strings.Contains(line, leakguardtest.RulesHostClass)
			}) {
				t.Errorf("GhCall(%q) under the deployment rules alone was refused with %q, want a line naming %s and %q", args, refused.Lines, filepath.Base(path), leakguardtest.RulesHostClass)
			}
		})
	}
}
