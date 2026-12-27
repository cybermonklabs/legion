package shellprefix

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestForResetsTheShellThenPutsTheDirectoriesFirst(t *testing.T) {
	got := For("/legion/worker-bin", "/opt/legion/bin")
	want := `set +e +u +o pipefail; __legion_path=:${PATH//:/::}: && ` +
		`__legion_path=${__legion_path//:'/legion/worker-bin':/} && ` +
		`__legion_path=${__legion_path//:'/opt/legion/bin':/} && ` +
		`__legion_path=${__legion_path//::/:} && __legion_path=${__legion_path#:} && ` +
		`PATH='/legion/worker-bin:/opt/legion/bin'${__legion_path:+:${__legion_path%:}} && unset __legion_path && hash -r &&`
	if got != want {
		t.Fatalf("For = %q\nwant  %q", got, want)
	}
}

func runPrefix(t *testing.T, prefix string, paths ...string) []string {
	t.Helper()
	var script strings.Builder
	for _, path := range paths {
		script.WriteString("PATH=" + Literal(path) + "\n" + prefix + ` printf '%s\n' "$PATH" "${__legion_path-unset}"` + "\n")
	}
	out, err := exec.CommandContext(testwait.Context(t), "bash", "-c", script.String()).CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v: %s", err, out)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
}

func TestForPutsEachDirectoryFirstAndOnceWhereverTheRcLeftIt(t *testing.T) {
	const workerBin, bin = "/state/worker bin", "/state/it's bin"
	prefix := For(workerBin, bin)
	head := workerBin + ":" + bin
	for _, tc := range []struct{ name, path, want string }{
		{"already in front", head + ":/usr/bin:/bin", head + ":/usr/bin:/bin"},
		{"shims first, worker-bin in the middle", "/home/u/.dotfiles/shims:" + workerBin + ":/usr/bin:/bin", head + ":/home/u/.dotfiles/shims:/usr/bin:/bin"},
		{"shims first, both in front of the rest and again at the end", "/home/u/.dotfiles/shims:" + head + ":/usr/bin:" + workerBin + ":" + workerBin, head + ":/home/u/.dotfiles/shims:/usr/bin"},
		{"reversed and repeated", bin + ":" + bin + ":/usr/bin:" + workerBin, head + ":/usr/bin"},
		{"a prefix of a directory is another directory", workerBin + "s:/usr/bin:" + workerBin + "/sub", head + ":" + workerBin + "s:/usr/bin:" + workerBin + "/sub"},
		{"empty entries keep their places", ":/usr/bin::" + workerBin + ":", head + "::/usr/bin::"},
		{"nothing but the directories", workerBin + ":" + bin + ":" + workerBin, head},
		{"empty", "", head},
	} {
		got := runPrefix(t, prefix, tc.path)
		if got[0] != tc.want || got[1] != "unset" {
			t.Errorf("%s: PATH %q became %q (helper %q), want %q with the helper unset", tc.name, tc.path, got[0], got[1], tc.want)
		}
	}
}

func TestThePrefixResolvesItsDirectoriesAheadOfAnRcsAndIsStable(t *testing.T) {
	first, second, rc := filepath.Join(t.TempDir(), "worker bin"), filepath.Join(t.TempDir(), "it's bin"), t.TempDir()
	for dir, name := range map[string]string{first: "gh", second: "legion"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rc, name), []byte("#!/bin/sh\nexit 97\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prefix := For(first, second)
	script := "PATH=" + Literal(strings.Join([]string{rc, first, second, "/usr/bin", "/bin"}, ":")) + "\n" +
		prefix + " command -v gh\n" +
		prefix + " command -v legion\n" +
		"before=$PATH\n" +
		prefix + ` test "$PATH" = "$before" && echo stable`
	out, err := exec.CommandContext(testwait.Context(t), "bash", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v: %s", err, out)
	}
	want := filepath.Join(first, "gh") + "\n" + filepath.Join(second, "legion") + "\nstable\n"
	if string(out) != want {
		t.Fatalf("resolved\n%s\nwant\n%s", out, want)
	}
}

func runCalls(t *testing.T, prefix string, calls ...string) (stdout, stderr string) {
	t.Helper()
	var script strings.Builder
	for _, call := range calls {
		script.WriteString(prefix + " " + call + "\n")
	}
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(testwait.Context(t), "bash", "--noprofile", "--norc")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(script.String()), &out, &errOut
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatalf("bash: %v", err)
	}
	return out.String(), errOut.String()
}

func TestThePrefixTurnsOffWhatAnEarlierCallSet(t *testing.T) {
	prefix := For("/opt/legion/bin")
	pathSteps, reset := strings.CutPrefix(prefix, "set +e +u +o pipefail; ")
	if !reset {
		t.Fatalf("For = %q, want it to start with the reset", prefix)
	}
	for _, tc := range []struct{ set, call, want, cut string }{
		{"set -e", "false; echo ok", "ok\n", ""},
		{"set -u", `echo "${__legion_unset_variable}x"; echo ok`, "x\nok\n", ""},
		{"set -o pipefail", "false | true; echo $?", "0\n", "1\n"},
	} {
		if got, stderr := runCalls(t, prefix, tc.set, tc.call); got != tc.want {
			t.Errorf("after `%s`, `%s` printed %q (stderr %q), want %q", tc.set, tc.call, got, stderr, tc.want)
		}
		if got, stderr := runCalls(t, pathSteps, tc.set, tc.call); got != tc.cut {
			t.Errorf("without the reset, after `%s`, `%s` printed %q (stderr %q), want %q", tc.set, tc.call, got, stderr, tc.cut)
		}
	}
}

func TestWord(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"/usr/local/bin/omp", "/usr/local/bin/omp"},
		{"github:sjawhar/oh-my-pi@18", "'github:sjawhar/oh-my-pi@18'"},
		{"/state dir/worker-bin:/usr/bin", "'/state dir/worker-bin:/usr/bin'"},
		{"it's", `'it'\''s'`},
		{"$HOME", "'$HOME'"},
	} {
		if got := Word(tc.in); got != tc.want {
			t.Errorf("Word(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCommandKeepsAnEmptyArgument(t *testing.T) {
	argv := []string{"printf", "[%s]", "first", "", "last"}
	out, err := exec.CommandContext(testwait.Context(t), "sh", "-c", Command(argv)).CombinedOutput()
	if err != nil || string(out) != "[first][][last]" {
		t.Fatalf("sh ran %q as %q, %v, want its three arguments, the empty one among them", Command(argv), out, err)
	}
}
