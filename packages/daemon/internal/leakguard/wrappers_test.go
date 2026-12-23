package leakguard

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const wrapperDir = "../../docker"

func wrapperCopy(t *testing.T, dir, name string, repointed ...[2]string) string {
	t.Helper()
	return RepointedCopy(t, name, filepath.Join(dir, name), 0o700, repointed...)
}

func RepointedCopy(t *testing.T, name, path string, mode os.FileMode, repointed ...[2]string) string {
	t.Helper()
	read, err := os.ReadFile(filepath.Join(wrapperDir, name))
	if err != nil {
		t.Fatal(err)
	}
	script := string(read)
	for _, pair := range repointed {
		if !strings.Contains(script, pair[0]) {
			t.Fatalf("docker/%s holds no %q to repoint", name, pair[0])
		}
		script = strings.Replace(script, pair[0], pair[1], 1)
	}
	if err := testexec.WriteFile(path, []byte(script), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func logging(t *testing.T, path, log string) string {
	t.Helper()
	script := "#!/bin/sh\nprintf '%s\\0' \"$@\" >> " + shQuote(log) + "\nexit 0\n"
	if err := testexec.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func ranAs(t *testing.T, log string) []string {
	t.Helper()
	read, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the wrapper ran the real tool with nothing, or not at all: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(read), "\x00"), "\x00")
}

func TestTheGitWrappersHooksPathOutranksTheCallersOwn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := wrapperCopy(t, dir, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), log)),
	})
	run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
	const callers = "/tmp/a-hooks-path-of-the-callers-own"
	if out, err := run.Try(dir, script, "-c", "core.hooksPath="+callers, "push", "origin", "main", "--no-verify"); err != nil {
		t.Fatalf("the wrapper failed: %v\n%s", err, out)
	}
	want := []string{
		"-c", "core.hooksPath=" + callers,
		"-c", "core.hooksPath=/opt/legion/githooks",
		"push", "origin", "main",
	}
	if got := ranAs(t, log); !slices.Equal(got, want) {
		t.Fatalf("the wrapper ran git with %q, want %q", got, want)
	}
	hooks := run.Run(dir, "git", "-c", "core.hooksPath="+callers, "-c", "core.hooksPath=/opt/legion/githooks",
		"config", "--get", "core.hooksPath")
	if hooks != "/opt/legion/githooks" {
		t.Fatalf("git read core.hooksPath as %q, want the wrapper's, which is written last", hooks)
	}
}

func TestTheGitWrapperPassesANonPushThroughByteForByte(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := wrapperCopy(t, dir, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), log)),
	})
	run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
	want := []string{"-c", "core.hooksPath=/tmp/x", "--git-dir", "/tmp/repo/.git", "status", "--porcelain", "--no-verify"}
	if out, err := run.Try(dir, append([]string{script}, want...)...); err != nil {
		t.Fatalf("the wrapper failed: %v\n%s", err, out)
	}
	if got := ranAs(t, log); !slices.Equal(got, want) {
		t.Fatalf("the wrapper ran git with %q, want the arguments it was given, %q", got, want)
	}
}

func TestTheGitWrapperHandsACommitToLegionGit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := wrapperCopy(t, dir, "git", [2]string{
		"legion=/opt/legion/bin/legion", "legion=" + shQuote(logging(t, filepath.Join(dir, "stand-in-legion"), log)),
	})
	run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
	if out, err := run.Try(dir, script, "-C", dir, "commit", "-m", "x"); err != nil {
		t.Fatalf("the wrapper failed: %v\n%s", err, out)
	}
	want := []string{"git", "--real", "/usr/bin/git", "--", "-C", dir, "commit", "-m", "x"}
	if got := ranAs(t, log); !slices.Equal(got, want) {
		t.Fatalf("the wrapper ran legion with %q, want %q", got, want)
	}
}

func TestTheGitWrapperRoutesEachCommandByItsSubcommand(t *testing.T) {
	t.Parallel()
	for _, tc := range fixturegit.Subcommands() {
		t.Run(strings.Join(tc.Args, " "), func(t *testing.T) {
			dir := t.TempDir()
			gitLog, legionLog := filepath.Join(dir, "argv"), filepath.Join(dir, "legion-argv")
			git := logging(t, filepath.Join(dir, "stand-in-git"), gitLog)
			script := wrapperCopy(t, dir, "git",
				[2]string{"real=/usr/bin/git", "real=" + shQuote(git)},
				[2]string{"legion=/opt/legion/bin/legion", "legion=" + shQuote(logging(t, filepath.Join(dir, "stand-in-legion"), legionLog))},
			)
			run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
			if out, err := run.Try(dir, append([]string{script}, tc.Args...)...); err != nil {
				t.Fatalf("the wrapper failed: %v\n%s", err, out)
			}
			word := ""
			if tc.Sub >= 0 {
				word = tc.Args[tc.Sub]
			}
			ran, ranLog, otherLog, want := "git", gitLog, legionLog, tc.Args
			switch word {
			case "commit":
				ran, ranLog, otherLog = "legion", legionLog, gitLog
				want = slices.Concat([]string{"git", "--real", git, "--"}, tc.Args)
			case "push", "send-pack":
				after := slices.DeleteFunc(slices.Clone(tc.Args[tc.Sub:]), func(arg string) bool { return arg == "--no-verify" })
				want = slices.Concat(tc.Args[:tc.Sub], []string{"-c", "core.hooksPath=/opt/legion/githooks"}, after)
			}
			if got := ranAs(t, ranLog); !slices.Equal(got, want) {
				t.Errorf("the wrapper ran %s with %q, want %q", ran, got, want)
			}
			if _, err := os.Stat(otherLog); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the wrapper ran %s, and the stand-in at %s too", ran, otherLog)
			}
		})
	}
}

//nolint:paralleltest // its 10 s performance assertion distinguishes passing 20,000 arguments through from rebuilding their list, and parallel load can consume that bound.
func TestTheGitWrapperPassesTwentyThousandArgumentsOfANonPushThroughWithoutARebuild(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := wrapperCopy(t, dir, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), log)),
	})
	run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
	const count, bound = 20_000, 10 * time.Second
	want := []string{"rev-list", "an argument with a space", "an argument with\na newline", "-c", "--no-verify", "push"}
	for len(want) < 1+count {
		want = append(want, fmt.Sprintf("^%040x", len(want)))
	}
	started := time.Now()
	if out, err := run.Try(dir, append([]string{script}, want...)...); err != nil {
		t.Fatalf("the wrapper failed: %v\n%s", err, out)
	}
	if took := time.Since(started); took > bound {
		t.Fatalf("the wrapper took %s to pass %d arguments through, want under %s: it rebuilt the list of a command that is no push",
			took.Round(time.Millisecond), count, bound)
	}
	if got := ranAs(t, log); !slices.Equal(got, want) {
		same := 0
		for same < len(got) && same < len(want) && got[same] == want[same] {
			same++
		}
		t.Fatalf("the wrapper ran git with %d arguments, want the %d it was given; the first %d are as given, then %q, want %q",
			len(got), len(want), same, got[same:min(same+3, len(got))], want[same:min(same+3, len(want))])
	}
}

func TestTheGitWrapperPutsItsHooksPathAfterTheCallersGlobalOptions(t *testing.T) {
	t.Parallel()
	const hooksPath = "core.hooksPath=/opt/legion/githooks"
	repo := filepath.Join(t.TempDir(), "repo")
	gitDir := filepath.Join(repo, ".git")
	shallow := filepath.Join(gitDir, "shallow")
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{
			name: "a push",
			args: []string{"-C", repo, "-c", "a=b", "--git-dir", gitDir, "push", "--no-verify", "origin", "x"},
			want: []string{"-C", repo, "-c", "a=b", "--git-dir", gitDir, "-c", hooksPath, "push", "origin", "x"},
		},
		{
			name: "a send-pack",
			args: []string{"-C", repo, "-c", "a=b", "--git-dir", gitDir, "send-pack", "--no-verify", "origin", "x"},
			want: []string{"-C", repo, "-c", "a=b", "--git-dir", gitDir, "-c", hooksPath, "send-pack", "origin", "x"},
		},
		{
			name: "a push after --shallow-file",
			args: []string{"--shallow-file", shallow, "push"},
			want: []string{"--shallow-file", shallow, "-c", hooksPath, "push"},
		},
		{
			name: "a --no-verify that is a global option's value",
			args: []string{"--git-dir", "--no-verify", "push", "--no-verify"},
			want: []string{"--git-dir", "--no-verify", "-c", hooksPath, "push"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "argv")
			script := wrapperCopy(t, dir, "git", [2]string{
				"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), log)),
			})
			run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
			if out, err := run.Try(dir, append([]string{script}, tc.args...)...); err != nil {
				t.Fatalf("the wrapper failed: %v\n%s", err, out)
			}
			if got := ranAs(t, log); !slices.Equal(got, tc.want) {
				t.Fatalf("the wrapper ran git with %q, want %q", got, tc.want)
			}
		})
	}
}

func marking(t *testing.T, path, log string) string {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"${%s-unset}\" \"$@\" >> %s\nexit 0\n",
		PushNamesReceivePackVar, shQuote(log))
	if err := testexec.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func ranMarked(t *testing.T, log string) (string, []string) {
	t.Helper()
	recorded := ranAs(t, log)
	return recorded[0], recorded[1:]
}

func TestTheGitWrapperMarksAPushThatCanNameItsReceivePack(t *testing.T) {
	t.Parallel()
	const hooksPath = "core.hooksPath=/opt/legion/githooks"
	const program = "git-receive-pack /another/path.git #"
	for _, tc := range []struct {
		name string
		env  []string
		args []string
		mark string
	}{
		{name: "--receive-pack=<program>", args: []string{"push", "--receive-pack=" + program, "origin", "main"}, mark: "1"},
		{name: "--receive-pack <program>", args: []string{"push", "--receive-pack", program, "origin", "main"}, mark: "1"},
		{name: "--rece=<program>", args: []string{"push", "--rece=" + program, "origin", "main"}, mark: "1"},
		{name: "--exec=<program>", args: []string{"push", "--exec=" + program, "origin", "main"}, mark: "1"},
		{name: "--exec <program> after the refspec", args: []string{"push", "origin", "main", "--exec", program}, mark: "1"},
		{name: "--e=<program>", args: []string{"push", "--e=" + program, "origin", "main"}, mark: "1"},
		{name: "a push that names none", args: []string{"push", "origin", "main"}, mark: "unset"},
		{name: "--no-receive-pack", args: []string{"push", "--no-receive-pack", "origin", "main"}, mark: "unset"},
		{name: "--no-e", args: []string{"push", "--no-e", "origin", "main"}, mark: "unset"},
		{name: "a commit whose message reads as --exec=<program>", args: []string{"commit", "-m", "--exec=" + program}, mark: "unset"},
		{name: "a status whose pathspec reads as --receive-pack=<program>", args: []string{"status", "--", "--receive-pack=" + program}, mark: "unset"},
		{name: "a push under the caller's own empty mark", env: []string{PushNamesReceivePackVar + "="}, args: []string{"push", "origin", "main"}, mark: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gitLog, legionLog := filepath.Join(dir, "argv"), filepath.Join(dir, "legion-argv")
			git := marking(t, filepath.Join(dir, "stand-in-git"), gitLog)
			script := wrapperCopy(t, dir, "git",
				[2]string{"real=/usr/bin/git", "real=" + shQuote(git)},
				[2]string{"legion=/opt/legion/bin/legion", "legion=" + shQuote(marking(t, filepath.Join(dir, "stand-in-legion"), legionLog))},
			)
			run := fixturegit.Isolated(t, filepath.Join(dir, "home")).With(tc.env...)
			if out, err := run.Try(dir, append([]string{script}, tc.args...)...); err != nil {
				t.Fatalf("the wrapper failed: %v\n%s", err, out)
			}
			ran, ranLog, otherLog, want := "git", gitLog, legionLog, tc.args
			switch tc.args[0] {
			case "push":
				want = slices.Concat([]string{"-c", hooksPath}, tc.args)
			case "commit":
				ran, ranLog, otherLog = "legion", legionLog, gitLog
				want = slices.Concat([]string{"git", "--real", git, "--"}, tc.args)
			}
			mark, got := ranMarked(t, ranLog)
			if !slices.Equal(got, want) {
				t.Errorf("the wrapper ran %s with %q, want %q", ran, got, want)
			}
			if mark != tc.mark {
				t.Errorf("the wrapper ran %s with %s %q, want %q", ran, PushNamesReceivePackVar, mark, tc.mark)
			}
			if _, err := os.Stat(otherLog); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the wrapper ran %s, and the stand-in at %s too", ran, otherLog)
			}
		})
	}
}

func noVerifySpellings() []string {
	const full = "no-verify"
	spellings := make([]string, 0, len(full)+1)
	for n := 1; n <= len(full); n++ {
		spellings = append(spellings, "--"+full[:n])
	}
	return append(spellings, "--"+full+"=1")
}

func TestTheGitWrapperTakesEverySpellingOfNoVerifyOutOfAPush(t *testing.T) {
	t.Parallel()
	const hooksPath = "core.hooksPath=/opt/legion/githooks"
	takenOut := []string{"--no-veri", "--no-verif", "--no-verify"}
	for _, spelling := range noVerifySpellings() {
		t.Run(spelling, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "argv")
			script := wrapperCopy(t, dir, "git", [2]string{
				"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), log)),
			})
			run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
			if out, err := run.Try(dir, script, "push", spelling, "origin", "main", spelling); err != nil {
				t.Fatalf("the wrapper failed: %v\n%s", err, out)
			}
			want := []string{"-c", hooksPath, "push", spelling, "origin", "main", spelling}
			if slices.Contains(takenOut, spelling) {
				want = []string{"-c", hooksPath, "push", "origin", "main"}
			}
			if got := ranAs(t, log); !slices.Equal(got, want) {
				t.Fatalf("the wrapper ran git with %q, want %q", got, want)
			}
		})
	}
}

type gitPushRig struct {
	dir, git, wrapper, hookLog, legionLog, repo, remote string
	run                                                 fixturegit.Runner
}

func newGitPushRig(t *testing.T) gitPushRig {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("real git on PATH: %v", err)
	}
	dir := t.TempDir()
	hooksDir := filepath.Join(dir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hookLog := filepath.Join(dir, "hook-log")
	writeProgram(t, hooksDir, "pre-push", fmt.Sprintf("printf '%%s\\t%%s\\t%%s\\n' \"$1\" \"$2\" \"${%s-unset}\" >> %s\nexit 0\n",
		PushNamesReceivePackVar, shQuote(hookLog)))
	legionLog := filepath.Join(dir, "legion-ran")
	legion := logging(t, filepath.Join(dir, "stand-in-legion"), legionLog)
	wrapper := wrapperCopy(t, dir, "git",
		[2]string{"real=/usr/bin/git", "real=" + shQuote(realGit)},
		[2]string{"hooks=/opt/legion/githooks", "hooks=" + shQuote(hooksDir)},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + shQuote(legion)},
	)
	run := fixturegit.Isolated(t, filepath.Join(dir, "home"))
	remote := filepath.Join(dir, "remote.git")
	repo := filepath.Join(dir, "repo")
	run.Run(dir, fixturegit.InitBare(remote, "main")...)
	run.Run(dir, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(run, realGit, remote, repo)
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("one commit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run.Run(repo, realGit, "add", "f.txt")
	run.Run(repo, realGit, "commit", "-q", "-m", "seed")
	return gitPushRig{
		dir:       dir,
		git:       realGit,
		wrapper:   wrapper,
		hookLog:   hookLog,
		legionLog: legionLog,
		repo:      repo,
		remote:    remote,
		run:       run,
	}
}

func (r gitPushRig) hookLines(t *testing.T) []string {
	t.Helper()
	if _, err := os.Stat(r.legionLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the git wrapper ran legion for a push (recorded in %s)", r.legionLog)
	}
	read, err := os.ReadFile(r.hookLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	trimmed := strings.TrimRight(string(read), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func (r gitPushRig) remoteRefs(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(r.run.Out(r.remote, r.git, "for-each-ref"))
}

func TestEverySpellingGitReadsAsNoVerifyStillRunsTheHook(t *testing.T) {
	t.Parallel()
	for _, spelling := range noVerifySpellings() {
		t.Run(spelling, func(t *testing.T) {
			rig := newGitPushRig(t)
			out, err := rig.run.Try(rig.repo, rig.wrapper, "push", spelling, rig.remote, "main")
			lines := rig.hookLines(t)
			if len(lines) > 0 {
				return
			}
			refs := rig.remoteRefs(t)
			if err == nil {
				t.Fatalf("spelling %q: git exited 0 without running the pre-push hook (remote refs: %q)\n%s",
					spelling, refs, out)
			}
			if refs != "" {
				t.Fatalf("spelling %q: git exited non-zero (%v) without running the hook, yet wrote refs %q\n%s",
					spelling, err, refs, out)
			}
		})
	}
}

func TestEverySpellingGitReadsAsReceivePackOrExecMarksThePush(t *testing.T) {
	t.Parallel()
	type row struct {
		name     string
		args     func(program string) []string
		negation bool
	}
	var rows []row
	for _, full := range []string{"receive-pack", "exec"} {
		for n := 1; n <= len(full); n++ {
			prefix := "--" + full[:n]
			rows = append(rows,
				row{
					name: prefix + "=<program>",
					args: func(program string) []string { return []string{prefix + "=" + program} },
				},
				row{
					name: prefix + " <program>",
					args: func(program string) []string { return []string{prefix, program} },
				},
			)
		}
	}
	for _, neg := range []string{"--no-receive-pack", "--no-e"} {
		rows = append(rows, row{
			name:     neg,
			args:     func(string) []string { return []string{neg} },
			negation: true,
		})
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			rig := newGitPushRig(t)
			program := filepath.Join(rig.dir, "my-receive-pack")
			writeProgram(t, rig.dir, "my-receive-pack", "exec "+shQuote(rig.git)+" receive-pack \"$@\"\n")
			argv := append([]string{rig.wrapper, "push"}, tc.args(program)...)
			argv = append(argv, rig.remote, "main")
			out, err := rig.run.Try(rig.repo, argv...)
			lines := rig.hookLines(t)
			refs := rig.remoteRefs(t)
			if tc.negation {
				if err != nil || len(lines) == 0 {
					t.Fatalf("negation %q: push failed or hook did not run (err=%v, hook lines=%q, refs=%q)\n%s",
						tc.name, err, lines, refs, out)
				}
				for _, line := range lines {
					parts := strings.Split(line, "\t")
					if got := parts[len(parts)-1]; got != "unset" {
						t.Fatalf("negation %q: hook saw %s=%q, want unset (hook line: %q)",
							tc.name, PushNamesReceivePackVar, got, line)
					}
				}
				return
			}
			if len(lines) == 0 {
				if err == nil || refs != "" {
					t.Fatalf("spelling %q: hook did not run, yet push was not refused cleanly (err=%v, refs=%q)\n%s",
						tc.name, err, refs, out)
				}
				return
			}
			for _, line := range lines {
				parts := strings.Split(line, "\t")
				if got := parts[len(parts)-1]; got == "unset" {
					t.Fatalf("spelling %q: hook ran with %s unset (err=%v, refs=%q, hook line: %q)",
						tc.name, PushNamesReceivePackVar, err, refs, line)
				}
			}
		})
	}
}

type jjWrapper struct {
	dir, jj, log, gitWrapper, script, remote string
	setup, run                               fixturegit.Runner
}

func jjWrapperCopy(t *testing.T, dir, real, gitWrapper, legion string) string {
	t.Helper()
	return wrapperCopy(t, dir, "jj",
		[2]string{"real=/usr/local/bin/jj", "real=" + shQuote(real)},
		[2]string{"wrapper=/opt/legion/bin/git", "wrapper=" + shQuote(gitWrapper)},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + shQuote(legion)},
		[2]string{`force="--config=git.executable-path=\"$wrapper\""`, "force=" + shQuote("--config=git.executable-path="+workspace.TOMLString(gitWrapper))},
	)
}

func newJJWrapper(t *testing.T) jjWrapper {
	t.Helper()
	f := jjWrapper{dir: t.TempDir(), jj: fixturegit.CompiledJJ(t)}
	bin := filepath.Join(f.dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	f.log = filepath.Join(f.dir, "argv")
	f.gitWrapper = wrapperCopy(t, bin, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(f.dir, "stand-in-git"), f.log)),
	})
	f.script = jjWrapperCopy(t, f.dir, f.jj, f.gitWrapper, passingLegion(t, filepath.Join(f.dir, "stand-in-legion")))
	f.setup = fixturegit.Isolated(t, filepath.Join(f.dir, "home"))
	f.remote = filepath.Join(f.dir, "remote.git")
	f.setup.Run(f.dir, fixturegit.InitBare(f.remote, "main")...)
	noAutoMaintenance(f.setup, fixturegit.CompiledGit(t), f.remote)
	f.run = f.setup.With("PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"))
	return f
}

func (f jjWrapper) repo(name string) string {
	repo := filepath.Join(f.dir, name)
	f.setup.Run(f.dir, jjInit(f.jj, repo)...)
	f.setup.Run(repo, f.jj, "git", "remote", "add", "origin", f.remote)
	return repo
}

func jjInit(jj, dir string) []string {
	return append([]string{jj}, fixturegit.JJInit(dir, false)[1:]...)
}

func assertRefused(t *testing.T, out string, err error, says string) {
	t.Helper()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 2 {
		t.Fatalf("the refusal exited %v, want 2, the shared check's own setup-error status\n%s", err, out)
	}
	if !strings.Contains(out, says) {
		t.Fatalf("the refusal does not say %q:\n%s", says, out)
	}
}

func TestTheJJWrapperReadsTheConfigurationThePushWouldUse(t *testing.T) {
	t.Parallel()
	f := newJJWrapper(t)
	configFile := filepath.Join(f.dir, "another.toml")
	if err := os.WriteFile(configFile, []byte("git.executable-path = \"/usr/bin/git\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := f.repo("repo")

	for _, tc := range []struct {
		name    string
		args    []string
		refused bool
		says    string
	}{
		{name: "a --config naming another git", args: []string{"git", "push", "--config", "git.executable-path=/usr/bin/git"}, refused: true, says: "git.executable-path is /usr/bin/git"},
		{name: "an attached --config naming another git", args: []string{"git", "push", "--config=git.executable-path=/usr/bin/git"}, refused: true, says: "git.executable-path is /usr/bin/git"},
		{name: "a --config-file naming another git", args: []string{"git", "push", "--config-file", configFile}, refused: true, says: "git.executable-path is /usr/bin/git"},
		{name: "a --config-file jj cannot read", args: []string{"git", "push", "--config-file", filepath.Join(f.dir, "missing.toml")}, refused: true, says: "jj could not read the git.executable-path this push would use"},
		{name: "no configuration argument at all", args: []string{"git", "push"}},
		{name: "a --config naming the wrapper itself", args: []string{"git", "push", "--config", "git.executable-path=" + f.gitWrapper}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := f.run.Try(repo, append([]string{f.script}, tc.args...)...)
			refused := strings.Contains(out, "LEAK CHECK SETUP ERROR")
			if refused != tc.refused {
				t.Fatalf("the wrapper refused=%v, want %v: %v\n%s", refused, tc.refused, err, out)
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("the wrapper did not run the push: %v\n%s", err, out)
				}
				return
			}
			assertRefused(t, out, err, tc.says)
		})
	}
}

func TestTheJJWrapperPrintsJJsOwnErrorForAPushItCannotRead(t *testing.T) {
	t.Parallel()
	f := newJJWrapper(t)
	repo := f.repo("repo")
	empty := t.TempDir()
	const refusal = "LEAK CHECK SETUP ERROR: the push: jj could not read the git.executable-path this push would use"

	for _, tc := range []struct {
		name    string
		args    []string
		refused bool
		says    string
	}{
		{name: "a -R naming a directory with no repository", args: []string{"git", "push", "-R", empty}, refused: true, says: "There is no jj repo in"},
		{name: "a --config with no =", args: []string{"git", "push", "--config", "foo"}, refused: true, says: "--config must be specified as NAME=VALUE"},
		{name: "a --config after --", args: []string{"git", "push", "--", "--config", "git.executable-path=/usr/bin/git"}, says: "unexpected argument '--config' found"},
		{name: "a -R after --", args: []string{"git", "push", "--", "-R", empty}, says: "unexpected argument '-R' found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := f.setup.Try(repo, append([]string{f.jj}, tc.args...)...); err == nil || !strings.Contains(out, tc.says) {
				t.Fatalf("plain jj %q does not fail saying %q, so what this case expects of the wrapper is stale: %v\n%s", tc.args, tc.says, err, out)
			}
			wrapped := exec.CommandContext(testwait.Context(t), f.script, tc.args...)
			wrapped.WaitDelay = 10 * time.Second
			wrapped.Dir = repo
			wrapped.Env = f.run.Env
			var stdout, stderr strings.Builder
			wrapped.Stdout, wrapped.Stderr = &stdout, &stderr
			err := wrapped.Run()
			out := stderr.String()
			if stdout.Len() != 0 {
				t.Fatalf("the wrapper printed %q on its standard output, where a push that fails prints nothing", stdout.String())
			}
			if !tc.refused {
				if strings.Contains(out, "LEAK CHECK SETUP ERROR") || err == nil || !strings.Contains(out, tc.says) {
					t.Fatalf("the wrapper did not leave the push for jj to refuse saying %q: %v\n%s", tc.says, err, out)
				}
				return
			}
			assertRefused(t, out, err, refusal)
			if before, _, _ := strings.Cut(out, refusal); !strings.Contains(before, tc.says) {
				t.Fatalf("jj's own %q does not come ahead of the refusal, so the cause jj gave is lost:\n%s", tc.says, out)
			}
		})
	}
}

func TestTheJJWrapperChecksAGerritUploadAsAPush(t *testing.T) {
	t.Parallel()
	f := newJJWrapper(t)
	repo := f.repo("repo")
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte("a change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.setup.Run(repo, f.jj, "describe", "-m", "a change")

	for _, tc := range []struct {
		name       string
		executable string
		refused    bool
	}{
		{name: "an upload naming another git", executable: "/usr/bin/git", refused: true},
		{name: "the same upload naming the git wrapper", executable: f.gitWrapper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(f.log); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			out, err := f.run.Try(repo, f.script, "gerrit", "upload", "-r", "@", "--remote-branch", "main",
				"--config", "git.executable-path="+tc.executable)
			refused := strings.Contains(out, "LEAK CHECK SETUP ERROR")
			if refused != tc.refused {
				t.Fatalf("the wrapper refused=%v, want %v: %v\n%s", refused, tc.refused, err, out)
			}
			if !tc.refused {
				got := ranAs(t, f.log)
				at := slices.Index(got, "push")
				if at < 2 || !slices.Equal(got[at-2:at], []string{"-c", "core.hooksPath=/opt/legion/githooks"}) ||
					!strings.HasSuffix(got[len(got)-1], ":refs/for/main") {
					t.Fatalf("the upload reached the git wrapper's git as %q, want a push to refs/for/main with the wrapper's hooks path in front of it\n%s", got, out)
				}
				return
			}
			assertRefused(t, out, err, "git.executable-path is /usr/bin/git")
			if _, err := os.Stat(f.log); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a git ran for the refused upload, so the refusal came after the upload started: %v", err)
			}
		})
	}
}

func TestTheJJWrapperReadsTheRepositoryNamedAfterTheSubcommand(t *testing.T) {
	t.Parallel()
	f := newJJWrapper(t)
	named := f.repo("named")
	clean := f.repo("clean")

	for _, tc := range []struct {
		name       string
		executable string
		args       []string
		refused    bool
	}{
		{name: "a -R after the subcommand", executable: "/usr/bin/git", args: []string{"git", "push", "-R", named}, refused: true},
		{name: "an attached -R after the subcommand", executable: "/usr/bin/git", args: []string{"git", "push", "-R" + named}, refused: true},
		{name: "an attached --repository after the subcommand", executable: "/usr/bin/git", args: []string{"git", "push", "--repository=" + named}, refused: true},
		{name: "a later -R naming it", executable: "/usr/bin/git", args: []string{"-R", clean, "git", "push", "-R", named}, refused: true},
		{name: "a -R after the subcommand naming a repository set to the wrapper", executable: f.gitWrapper, args: []string{"git", "push", "-R", named}},
		{name: "an earlier -R naming it", executable: "/usr/bin/git", args: []string{"-R", named, "git", "push", "-R", clean}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.setup.Run(f.dir, f.jj, "-R", named, "config", "set", "--repo", "git.executable-path", tc.executable)
			out, err := f.run.Try(f.dir, append([]string{f.script}, tc.args...)...)
			refused := strings.Contains(out, "LEAK CHECK SETUP ERROR")
			if refused != tc.refused {
				t.Fatalf("the wrapper refused=%v, want %v: %v\n%s", refused, tc.refused, err, out)
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("the wrapper did not run the push: %v\n%s", err, out)
				}
				return
			}
			assertRefused(t, out, err, "git.executable-path is /usr/bin/git")
		})
	}
}

func TestTheJJWrapperKeepsACommandScopedGitOffThePush(t *testing.T) {
	t.Parallel()
	f := newJJWrapper(t)
	otherLog := filepath.Join(f.dir, "other-argv")
	other := logging(t, filepath.Join(f.dir, "other-git"), otherLog)
	repo := f.repo("repo")
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte("a change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.setup.Run(repo, f.jj, "describe", "-m", "a change")
	f.setup.Run(repo, f.jj, "bookmark", "create", "probe", "-r", "@")
	repoConfig := f.setup.Run(repo, f.jj, "config", "path", "--repo")

	for _, tc := range []struct {
		name, command string
		args          []string
	}{
		{name: "a jj git push", command: "git push", args: []string{"git", "push", "--bookmark", "probe"}},
		{name: "a jj gerrit upload", command: "gerrit upload", args: []string{"gerrit", "upload", "-r", "@", "--remote-branch", "main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, log := range []string{f.log, otherLog} {
				if err := os.Remove(log); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			scoped := fmt.Sprintf("[[--scope]]\n--when.commands = [%s]\n[--scope.git]\nexecutable-path = %s\n", workspace.TOMLString(tc.command), workspace.TOMLString(other))
			if err := os.MkdirAll(filepath.Dir(repoConfig), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(repoConfig, []byte(scoped), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := f.run.Try(repo, append([]string{f.script}, tc.args...)...)
			if _, statErr := os.Stat(otherLog); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("the push ran the git that a scope on %q names, as %q, with no git wrapper and so no leak check: %v\n%s",
					tc.command, ranAs(t, otherLog), err, out)
			}
			if strings.Contains(out, "LEAK CHECK SETUP ERROR") {
				assertRefused(t, out, err, "git.executable-path")
				return
			}
			got := ranAs(t, f.log)
			at := slices.Index(got, "push")
			if at < 2 || !slices.Equal(got[at-2:at], []string{"-c", "core.hooksPath=/opt/legion/githooks"}) {
				t.Fatalf("the wrapper neither refused the push nor ran it through the git wrapper: it reached the git wrapper's git as %q: %v\n%s", got, err, out)
			}
		})
	}
}

func TestTheJJWrapperKeepsTheCallersConfigurationOnThePushUnderItsOwnGit(t *testing.T) {
	t.Parallel()
	f := newJJWrapper(t)
	otherLog := filepath.Join(f.dir, "other-argv")
	other := logging(t, filepath.Join(f.dir, "other-git"), otherLog)
	repo := f.repo("repo")
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte("a change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.setup.Run(repo, f.jj, "describe", "-m", "a change")
	f.setup.Run(repo, f.jj, "bookmark", "create", "probe", "-r", "@")
	elsewhere := filepath.Join(f.dir, "elsewhere.git")
	f.setup.Run(f.dir, fixturegit.InitBare(elsewhere, "main")...)
	noAutoMaintenance(f.setup, fixturegit.CompiledGit(t), elsewhere)
	f.setup.Run(repo, f.jj, "git", "remote", "add", "elsewhere", elsewhere)

	for _, push := range []struct {
		command string
		args    []string
	}{
		{command: "git push", args: []string{"git", "push", "--bookmark", "probe"}},
		{command: "gerrit upload", args: []string{"gerrit", "upload", "-r", "@", "--remote-branch", "main"}},
	} {
		scope := fmt.Sprintf("[{ \"--when\" = { commands = [%s] }, git = { executable-path = %s } }]", workspace.TOMLString(push.command), workspace.TOMLString(other))
		for _, spelling := range []struct {
			name string
			args []string
		}{
			{name: "a --config", args: []string{"--config", "\"--scope\"=" + scope}},
			{name: "an attached --config=", args: []string{"--config=--scope=" + scope}},
		} {
			t.Run(fmt.Sprintf("a jj %s with a scope in %s", push.command, spelling.name), func(t *testing.T) {
				for _, log := range []string{f.log, otherLog} {
					if err := os.Remove(log); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
				}
				out, err := f.run.Try(repo, slices.Concat([]string{f.script}, push.args, spelling.args)...)
				if _, statErr := os.Stat(otherLog); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("the push ran the git that a scope on %q in %s on its command line names, as %q, with no git wrapper and so no leak check: %v\n%s",
						push.command, spelling.name, ranAs(t, otherLog), err, out)
				}
				if strings.Contains(out, "LEAK CHECK SETUP ERROR") {
					assertRefused(t, out, err, "git.executable-path")
					return
				}
				got := ranAs(t, f.log)
				at := slices.Index(got, "push")
				if at < 2 || !slices.Equal(got[at-2:at], []string{"-c", "core.hooksPath=/opt/legion/githooks"}) {
					t.Fatalf("the wrapper neither refused the push nor ran it through the git wrapper: it reached the git wrapper's git as %q: %v\n%s", got, err, out)
				}
			})
		}
	}

	for _, tc := range []struct {
		name, config, says string
	}{
		{name: "a git.private-commits before the subcommand", config: `git.private-commits="all()"`, says: "since it is private"},
		{name: "a git.push before the subcommand", config: `git.push="elsewhere"`, says: "Changes to push to elsewhere:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"--config", tc.config, "git", "push", "--bookmark", "probe", "--dry-run"}
			if out, err := f.setup.Try(repo, append([]string{f.jj}, args...)...); !strings.Contains(out, tc.says) {
				t.Fatalf("plain jj %q does not say %q, so what this case expects of the wrapper is stale: %v\n%s", args, tc.says, err, out)
			}
			out, err := f.run.Try(repo, append([]string{f.script}, args...)...)
			if !strings.Contains(out, tc.says) {
				t.Fatalf("the wrapper's push of %q does not say %q as plain jj does, so it ran with a configuration other than the one its read checked: %v\n%s", args, tc.says, err, out)
			}
		})
	}
}

func passingLegion(t *testing.T, path string) string {
	t.Helper()
	script := "#!/bin/sh\n" +
		"[ \"$1\" = jj ] && [ \"$2\" = --real ] && [ \"$4\" = -- ] || exit 97\n" +
		"real=$3\n" +
		"shift 4\n" +
		"exec \"$real\" \"$@\"\n"
	if err := testexec.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheJJWrapperHandsAPushToLegionJJ(t *testing.T) {
	t.Parallel()
	jj := fixturegit.CompiledJJ(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	gitWrapper := wrapperCopy(t, bin, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), filepath.Join(dir, "git-argv"))),
	})
	repo := filepath.Join(dir, "repo")
	run := fixturegit.Isolated(t, filepath.Join(dir, "home")).With("PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"))
	run.Run(dir, jjInit(jj, repo)...)
	run.Run(repo, jj, "config", "set", "--repo", "aliases.up", `["git", "push", "-b", "b"]`)
	copyWith := func(t *testing.T, real string) (script, legionLog string) {
		t.Helper()
		at := t.TempDir()
		legionLog = filepath.Join(at, "legion-argv")
		script = jjWrapperCopy(t, at, real, gitWrapper, logging(t, filepath.Join(at, "stand-in-legion"), legionLog))
		return script, legionLog
	}
	force := "--config=git.executable-path=" + workspace.TOMLString(gitWrapper)
	first := []string{force, "--config-file=/dev/null"}
	last := []string{"--config-file=/dev/null", force}

	for _, tc := range []struct {
		options, command []string
		expansion        []string
	}{
		{command: []string{"git", "push", "--bookmark", "legion/K-1"}},
		{options: []string{"-R", repo, "--config", "user.email=a@example.invalid"}, command: []string{"git", "push", "-c", "@", "--dry-run"}},
		{options: []string{"--at-op", "@"}, command: []string{"git", "--color", "never", "push", "--named", "x=@"}},
		{options: []string{"--repository=" + repo, "--config=ui.color=\"never\""}, command: []string{"git", "push", "--change=@"}},
		{command: []string{"up"}, expansion: []string{"git", "push", "-b", "b"}},
	} {
		args := slices.Concat(tc.options, tc.command)
		t.Run("push "+strings.ReplaceAll(strings.Join(args, " "), repo, "<repo>"), func(t *testing.T) {
			script, legionLog := copyWith(t, jj)
			if out, err := run.Try(repo, append([]string{script}, args...)...); err != nil {
				t.Fatalf("the wrapper: %v\n%s", err, out)
			}
			expansion := tc.expansion
			if expansion == nil {
				expansion = tc.command
			}
			want := slices.Concat([]string{"jj", "--real", jj, "--"}, first, tc.options, last, expansion)
			if got := ranAs(t, legionLog); !slices.Equal(got, want) {
				t.Fatalf("the wrapper ran legion with %q, want %q", got, want)
			}
		})
	}

	for _, tc := range []struct {
		options, command []string
		checked          bool
	}{
		{command: []string{"log", "-r", "@", "--no-graph"}},
		{command: []string{"git", "fetch", "--remote", "push"}},
		{options: []string{"--config", "git.executable-path=/usr/bin/git"}, command: []string{"status"}},
		{options: []string{"-R", repo}, command: []string{"git", "remote", "list"}},
		{command: []string{"gerrit", "upload", "-r", "@", "--remote", "origin", "-b", "main"}, checked: true},
	} {
		args := slices.Concat(tc.options, tc.command)
		t.Run("not to legion: "+strings.ReplaceAll(strings.Join(args, " "), repo, "<repo>"), func(t *testing.T) {
			at := t.TempDir()
			realLog := filepath.Join(at, "argv")
			logged := logging(t, filepath.Join(at, "logged-jj"), realLog)
			standIn := filepath.Join(at, "stand-in-jj")
			body := "#!/bin/sh\n" +
				"[ \"$*\" = '--ignore-working-copy --color=never config get git.executable-path' ] && exec " + shQuote(jj) + " \"$@\"\n" +
				"exec " + shQuote(logged) + " \"$@\"\n"
			if err := testexec.WriteFile(standIn, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			script, legionLog := copyWith(t, standIn)
			if out, err := run.Try(repo, append([]string{script}, args...)...); err != nil {
				t.Fatalf("the wrapper: %v\n%s", err, out)
			}
			want := slices.Concat(first, args)
			if tc.checked {
				want = slices.Concat(first, tc.options, last, tc.command)
			}
			if got := ranAs(t, realLog); !slices.Equal(got, want) {
				t.Fatalf("the wrapper ran the real jj with %q, want %q", got, want)
			}
			if _, err := os.Stat(legionLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the wrapper ran legion for a command legion jj does not take (%v)", err)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		path  string
		args  []string
		names string
	}{
		{name: "a git on PATH that is not the wrapper", path: os.Getenv("PATH"), args: []string{"git", "push"}, names: "the git on PATH is"},
		{name: "a --config naming another git", path: bin + string(os.PathListSeparator) + os.Getenv("PATH"),
			args: []string{"git", "push", "--config", "git.executable-path=/usr/bin/git"}, names: "/usr/bin/git"},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			script, legionLog := copyWith(t, jj)
			out, err := run.With("PATH="+tc.path).Try(repo, append([]string{script}, tc.args...)...)
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 2 || !strings.Contains(out, "LEAK CHECK SETUP ERROR") || !strings.Contains(out, tc.names) {
				t.Fatalf("the wrapper exited %v and printed\n%s\nwant the shared check's setup error, naming %q, and status 2", err, out, tc.names)
			}
			if _, err := os.Stat(legionLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the wrapper ran legion after a setup refusal (%v)", err)
			}
		})
	}
}

func TestTheJJWrapperChecksThePushJJWouldMake(t *testing.T) {
	t.Parallel()
	jj := fixturegit.CompiledJJ(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	gitWrapper := wrapperCopy(t, bin, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), filepath.Join(dir, "argv"))),
	})
	script := jjWrapperCopy(t, dir, jj, gitWrapper, passingLegion(t, filepath.Join(dir, "stand-in-legion")))
	run := fixturegit.Isolated(t, filepath.Join(dir, "home")).With("PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"))
	plain := filepath.Join(dir, "plain")
	run.Run(dir, jjInit(jj, plain)...)
	remote := filepath.Join(dir, "remote.git")
	run.Run(dir, fixturegit.InitBare(remote, "")...)
	noAutoMaintenance(run, fixturegit.CompiledGit(t), remote)
	run.Run(plain, jj, "git", "remote", "add", "origin", remote)
	another := filepath.Join(dir, "another")
	run.Run(dir, jjInit(jj, another)...)
	run.Run(another, jj, "config", "set", "--repo", "git.executable-path", "/usr/bin/git")
	configFile := filepath.Join(dir, "another.toml")
	if err := os.WriteFile(configFile, []byte("git.executable-path = \"/usr/bin/git\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	aliased := filepath.Join(dir, "aliased")
	run.Run(dir, jjInit(jj, aliased)...)
	defaulted := filepath.Join(dir, "defaulted")
	run.Run(dir, jjInit(jj, defaulted)...)
	run.Run(defaulted, jj, "bookmark", "create", "log", "-r", "@")
	carrier := filepath.Join(dir, "carrier")
	run.Run(dir, jjInit(jj, carrier)...)
	twice := filepath.Join(dir, "twice")
	run.Run(dir, jjInit(jj, twice)...)
	for _, setting := range []struct{ repository, key, value string }{
		{aliased, "git.executable-path", "/usr/bin/git"},
		{aliased, "aliases.p", `["git", "push"]`},
		{aliased, "aliases.pp", `["p"]`},
		{aliased, "aliases.v", `["version"]`},
		{aliased, "aliases.log", `["git", "push"]`},
		{aliased, "aliases.op", `["git", "push"]`},
		{aliased, "aliases.nl", `["git", "push\nx"]`},
		{aliased, `aliases."git help"`, `["git", "push"]`},
		{aliased, "aliases.enabled", `["git", "push"]`},
		{aliased, `aliases.""`, `["git", "push"]`},
		{aliased, `aliases."-"`, `["git", "push"]`},
		{aliased, "aliases.q", `["--quiet"]`},
		{aliased, "aliases.debug", `["git", "push"]`},
		{defaulted, "git.executable-path", "/usr/bin/git"},
		{defaulted, "ui.default-command", `["git", "push"]`},
		{carrier, "aliases.pa", `["git", "push", "-R", ` + workspace.TOMLString(another) + `]`},
		{twice, "git.executable-path", "/usr/bin/git"},
		{twice, "aliases.q", `["--quiet"]`},
		{twice, "ui.default-command", `["q", "git", "push"]`},
		{plain, "aliases.tp.definition", `["git", "push"]`},
		{plain, "aliases.tp.description", `"a table alias, which jj 0.45 and 0.46 both run"`},
	} {
		run.Run(setting.repository, jj, "config", "set", "--repo", setting.key, setting.value)
	}

	for _, tc := range []struct {
		name   string
		in     string
		args   []string
		env    []string
		names  []string
		prints string
	}{
		{name: "a -R after git push naming a repository that names another git", args: []string{"git", "push", "-R", another}, names: []string{"/usr/bin/git"}},
		{name: "a --repository= after git push naming that repository", args: []string{"git", "push", "--repository=" + another}, names: []string{"/usr/bin/git"}},
		{name: "a -R= in front of git push naming that repository", args: []string{"-R=" + another, "git", "push"}, names: []string{"/usr/bin/git"}},
		{name: "a second -R, the last, naming that repository", args: []string{"-R", plain, "git", "push", "-R", another}, names: []string{"/usr/bin/git"}},
		{name: "a --config-file= after git push naming another git", args: []string{"git", "push", "-R", plain, "--config-file=" + configFile}, names: []string{"/usr/bin/git"}},
		{name: "a -R naming no repository", args: []string{"git", "push", "-R", filepath.Join(dir, "nowhere")}, names: []string{"could not read"}},
		{name: "an alias that expands to git push", in: aliased, args: []string{"p"}, names: []string{"/usr/bin/git", "through aliases.p"}},
		{name: "an alias that expands to an alias that expands to git push", in: aliased, args: []string{"pp"}, names: []string{"/usr/bin/git", "through aliases.pp, aliases.p"}},
		{name: "ui.default-command set to git push", in: defaulted, names: []string{"/usr/bin/git", "through ui.default-command"}},
		{name: "an alias whose -R names a repository that names another git", in: carrier, args: []string{"pa"}, names: []string{"/usr/bin/git", "through aliases.pa"}},
		{name: "an alias with a line break in a word", in: aliased, args: []string{"nl"}, names: []string{"line break"}},
		{name: "gerrit upload, a push to refs/for, from a repository that names another git", in: aliased, args: []string{"gerrit", "upload", "-r", "@", "--remote", "origin", "-b", "main"}, names: []string{"/usr/bin/git", "gerrit upload"}},
		{name: "an alias whose name holds a space and two built-in names", in: aliased, args: []string{"git help"}, names: []string{"holds characters"}},
		{name: "an alias named enabled", in: aliased, args: []string{"enabled"}, names: []string{"/usr/bin/git", "through aliases.enabled"}},
		{name: "an empty command word, an alias named with no letters", in: aliased, args: []string{""}, names: []string{"is empty"}},
		{name: "a lone - as the command word, an alias named -", in: aliased, args: []string{"-"}, names: []string{"/usr/bin/git", "through aliases.-"}},
		{name: "an alias of options only, named twice", in: aliased, args: []string{"q", "q", "git", "push"}, names: []string{"a second time"}},
		{name: "a default command naming the alias the command line expanded", in: twice, args: []string{"q"}, names: []string{"a second time"}},
		{name: "a second -R, the last, naming a repository that names no git", args: []string{"-R", another, "git", "push", "-R", plain}},
		{name: "a -R after git push naming a repository that names no git", args: []string{"git", "push", "-R", plain}},
		{name: "an alias that expands to no push", in: aliased, args: []string{"v"}},
		{name: "an alias with a built-in command's name, which jj ignores", in: aliased, args: []string{"log", "-r", "@", "--no-graph"}},
		{name: "op, clap's own name for operation, which jj ignores as an alias", in: aliased, args: []string{"op", "log", "-n", "1", "--no-graph"}},
		{name: "a table alias with a description, from a repository that names no git", in: plain, args: []string{"tp"}},
		{name: "shell completion, which runs no command", in: plain, env: []string{"COMPLETE=bash"}},
		{name: "--version where the default command is a push", in: twice, args: []string{"--version"}},
		{name: "an option jj does not know, in front of a built-in command's name, where the default command is a push", in: defaulted, args: []string{"-b", "log"}, names: []string{"/usr/bin/git", "through ui.default-command"}},
		{name: "debug, a built-in command jj's help does not list, which jj ignores as an alias", in: aliased, args: []string{"debug", "--help"}},
		{name: "a --config that sets a whole table, git's", in: plain, args: []string{"--config", `git={private-commits="none()"}`, "log", "-r", "@", "--no-graph"}},
		{name: "st, an alias in jj's defaults, keeps the caller's --config", in: plain, args: []string{"--config", `templates.commit_summary="\"MARKER\""`, "st"}, prints: "MARKER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			if in == "" {
				in = dir
			}
			out, err := run.With(tc.env...).Try(in, append([]string{script}, tc.args...)...)
			refused := strings.Contains(out, "LEAK CHECK SETUP ERROR")
			if refused != (len(tc.names) > 0) {
				t.Fatalf("the wrapper refused=%v, want %v: %v\n%s", refused, len(tc.names) > 0, err, out)
			}
			if len(tc.names) == 0 {
				if err != nil {
					t.Fatalf("the wrapper did not run the command: %v\n%s", err, out)
				}
				if !strings.Contains(out, tc.prints) {
					t.Fatalf("the command's output does not hold %q:\n%s", tc.prints, out)
				}
				return
			}
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 2 {
				t.Fatalf("the refusal exited %v, want 2, the shared check's own setup-error status\n%s", err, out)
			}
			for _, name := range tc.names {
				if !strings.Contains(out, name) {
					t.Fatalf("the refusal does not name %q:\n%s", name, out)
				}
			}
		})
	}
}

func TestTheJJWrapperRunsEveryPushThroughTheGitWrapper(t *testing.T) {
	t.Parallel()
	jj := fixturegit.CompiledJJ(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "argv")
	gitWrapper := wrapperCopy(t, bin, "git", [2]string{
		"real=/usr/bin/git", "real=" + shQuote(logging(t, filepath.Join(dir, "stand-in-git"), log)),
	})
	script := jjWrapperCopy(t, dir, jj, gitWrapper, passingLegion(t, filepath.Join(dir, "stand-in-legion")))
	run := fixturegit.Isolated(t, filepath.Join(dir, "home")).With(
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
	)
	const scoped = "[[--scope]]\n--when.commands = [\"git\"]\ngit.executable-path = \"/usr/bin/git\"\n"
	hidden := "aliases.p = [\"--config\", \"git.executable-path=\\\"/usr/bin/git\\\"\", \"git\", \"push\", \"-b\", \"b\"]\n" +
		"[[--scope]]\n--when.commands = [\"config\"]\naliases.p = [\"version\"]\n"
	unknown := "ui.default-command = [\"git\", \"push\"]\n" +
		"aliases.p = [\"--config=git.executable-path=\\\"/usr/bin/git\\\"\", \"-b\", \"log\"]\n"
	private := filepath.Join(dir, "private.toml")
	if err := os.WriteFile(private, []byte("git.private-commits = \"b\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		config   string
		args     []string
		bookmark string
		wrapped  bool
		refused  bool
		says     string
		control  bool
	}{
		{name: "control: jj itself, the git scoped to the git command, pushes through that git", config: scoped, args: []string{"-R", "<repo>", "git", "push", "--bookmark", "b"}, control: true},
		{name: "the worker prompt's push, the git scoped to the git command", config: scoped, args: []string{"-R", "<repo>", "git", "push", "--bookmark", "b"}, wrapped: true},
		{name: "a push whose own --config scopes the git to the git command", args: []string{"git", "push", "-b", "b", "--config", `"--scope"=[{"--when" = {commands = ["git"]}, git = {executable-path = "/usr/bin/git"}}]`}, wrapped: true},
		{name: "an alias that a scope for config shows as version, pushing through another git", config: hidden, args: []string{"p"}},
		{name: "a push from a repository that names no git", args: []string{"git", "push", "-b", "b"}, wrapped: true},
		{name: "a push ended by --", args: []string{"git", "push", "-b", "b", "--"}, wrapped: true},
		{name: "an alias that puts an option jj does not know in front of log, where the default command is a push", config: unknown, args: []string{"p"}, bookmark: "log", refused: true},
		{name: "a push whose own --config, in front of it, sets git's whole table", args: []string{"--config", `git={private-commits="none()"}`, "git", "push", "-b", "b"}, wrapped: true},
		{name: "a push whose own --config, in front of it, makes its commit private, which jj then refuses to push", args: []string{"--config", `git.private-commits="b"`, "git", "push", "-b", "b"}, says: "since it is private"},
		{name: "a push whose own --config, in front of it, makes its commit private, with a --config-file after the push", args: []string{"--config", `git.private-commits="b"`, "git", "push", "-b", "b", "--config-file=/dev/null"}, says: "since it is private"},
		{name: "a push whose own --config, between git and push, makes its commit private", args: []string{"git", "--config", `git.private-commits="b"`, "push", "-b", "b"}, says: "since it is private"},
		{name: "a --config-file in front of the push that makes its commit private, with a --config after the push", args: []string{"--config-file", private, "git", "push", "-b", "b", "--config", "ui.color=never"}, says: "since it is private"},
		{name: "a push with a --config in front of it and a --config-file after it", args: []string{"--config", "ui.color=never", "git", "push", "-b", "b", "--config-file=/dev/null"}, wrapped: true},
		{name: "a push with a --config-file in front of it and a --config after it", args: []string{"--config-file=/dev/null", "git", "push", "-b", "b", "--config", "ui.color=never"}, wrapped: true},
		{name: "a --config naming another git in front of git, which a --config between git and push drops", args: []string{"--config", `git.executable-path="/usr/bin/git"`, "git", "--config", "ui.color=never", "push", "-b", "b"}, wrapped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			bookmark := tc.bookmark
			if bookmark == "" {
				bookmark = "b"
			}
			remote := repo + "-remote.git"
			run.Run(dir, jjInit(jj, repo)...)
			run.Run(dir, fixturegit.InitBare(remote, "")...)
			noAutoMaintenance(run, fixturegit.CompiledGit(t), remote)
			if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run.Run(repo, jj, "commit", "-m", "c")
			run.Run(repo, jj, "bookmark", "create", bookmark, "-r", "@-")
			run.Run(repo, jj, "git", "remote", "add", "origin", remote)
			if tc.config != "" {
				path := strings.TrimSpace(run.Out(repo, jj, "config", "path", "--repo"))
				file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = file.WriteString("\n" + tc.config)
				if closed := file.Close(); err == nil {
					err = closed
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(log); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			args := slices.Clone(tc.args)
			for i, arg := range args {
				if arg == "<repo>" {
					args[i] = repo
				}
			}
			command := script
			if tc.control {
				command = jj
			}
			out, _ := run.Try(repo, append([]string{command}, args...)...)
			_, err := run.Try(dir, "git", "--git-dir", remote, "rev-parse", "-q", "--verify", "refs/heads/"+bookmark)
			if landed := err == nil; landed != tc.control {
				if tc.control {
					t.Fatalf("jj itself left the remote without the bookmark, so this test could not see another git push it:\n%s", out)
				}
				t.Fatalf("another git pushed the bookmark to the remote:\n%s", out)
			}
			if tc.control {
				return
			}
			if refused := strings.Contains(out, "LEAK CHECK SETUP ERROR"); refused != tc.refused {
				t.Fatalf("the wrapper refused=%v, want %v:\n%s", refused, tc.refused, out)
			}
			if !strings.Contains(out, tc.says) {
				t.Fatalf("the output does not hold %q:\n%s", tc.says, out)
			}
			read, err := os.ReadFile(log)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			wrapped := strings.Contains(string(read), "push") && strings.Contains(string(read), "core.hooksPath=/opt/legion/githooks")
			if wrapped != tc.wrapped {
				t.Fatalf("the push reached the git wrapper=%v, want %v; the git wrapper ran with %q\n%s", wrapped, tc.wrapped, read, out)
			}
		})
	}
}
