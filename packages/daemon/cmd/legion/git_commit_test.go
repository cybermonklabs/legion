package main

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// trailerCommit runs `git <args…>` in dir with env and stdin through `legion git --real <git>`,
// the pod's form, and answers its exit status and stderr.
func trailerCommit(t *testing.T, legion, git, dir string, env []string, stdin string, args ...string) (int, string) {
	t.Helper()
	code, _, stderr := trailerRun(t, dir, env, stdin, legion, append([]string{"git", "--real", git, "--"}, args...)...)
	return code, stderr
}

// assertTrailersAdded fails unless wrapped is alone with each of lines added once: each line is in
// wrapped once more than in alone, and wrapped without the last copy of each, and both without the
// blank lines at their ends, is alone. With no lines, wrapped must be alone.
func assertTrailersAdded(t *testing.T, alone, wrapped string, lines []string) {
	t.Helper()
	if len(lines) == 0 {
		if wrapped != alone {
			t.Fatalf("through the wrapper the message is %q, want git alone's %q", wrapped, alone)
		}
		return
	}
	got := strings.Split(wrapped, "\n")
	aloneLines := strings.Split(alone, "\n")
	for _, line := range lines {
		count := func(of []string) int {
			n := 0
			for _, l := range of {
				if l == line {
					n++
				}
			}
			return n
		}
		if count(got) != count(aloneLines)+1 {
			t.Fatalf("through the wrapper the message %q holds %q %d times, git alone's %q %d times", wrapped, line, count(got), alone, count(aloneLines))
		}
		last := 0
		for i, l := range got {
			if l == line {
				last = i
			}
		}
		got = slices.Delete(got, last, last+1)
	}
	if rest, want := strings.TrimRight(strings.Join(got, "\n"), "\n"), strings.TrimRight(alone, "\n"); rest != want {
		t.Fatalf("through the wrapper the message is %q, which without %q is %q, not git alone's %q", wrapped, lines, rest, want)
	}
}

// Commit messages, once with git alone and once through `legion git --real <git>`, each in a new
// repository with GIT_EDITOR=true: both refuse or both commit, and a commit through the wrapper
// holds git alone's message with the expected lines added, none where the wrapper adds none. The
// cases include git's empty-message refusals, sources of a message, option spellings, trailer
// configuration, and cases where the wrapper adds nothing although git commits.
func TestGitWrapperTrailerAgreesWithGitOnEveryMessageForm(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	session := []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=form-session", "LEGION_ROLE=implementer"}
	pair := []string{"Omp-Session: form-session", "Legion-Role: implementer"}
	base := [][]string{{"commit", "--allow-empty", "-m", "base"}}
	files := func(name, text string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// noWriter is a FIFO that nothing writes: a read of it waits for ever.
	noWriter := func(name string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			if err := syscall.Mkfifo(filepath.Join(dir, name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name string
		// setup runs in the repository with git alone before the commit. {files} in a word is a
		// directory of the case's own, outside the repository, and files writes into it.
		setup [][]string
		files func(t *testing.T, dir string)
		// args is the command after the setup, `git` left out. stdin is its standard input: a
		// pipe, or a regular file that holds it when stdinFile is true.
		args      []string
		stdin     string
		stdinFile bool
		// fifo, when it is not empty, runs the command under bash with ` <(printf %s <fifo>)`
		// after args.
		fifo string
		// commits is whether git alone commits, and lines what the wrapper adds then.
		commits bool
		lines   []string
	}{
		{name: "step 2: --amend", setup: base, args: []string{"commit", "--amend", "--allow-empty"}, commits: true, lines: pair},
		{name: "step 4: a new file and -m base", setup: [][]string{{"sh", "-c", "echo one > f"}, {"add", "f"}},
			args: []string{"commit", "-m", "base"}, commits: true, lines: pair},
		{name: "step 4: -am two", setup: [][]string{{"sh", "-c", "echo one > f"}, {"add", "f"}, {"commit", "-m", "base"}, {"sh", "-c", "echo two > f"}},
			args: []string{"commit", "-am", "two"}, commits: true, lines: pair},
		{name: "step 4: -mthree", args: []string{"commit", "--allow-empty", "-mthree"}, commits: true, lines: pair},
		{name: "step 4: --message=four", args: []string{"commit", "--allow-empty", "--message=four"}, commits: true, lines: pair},
		{name: "step 4: --file=<five>", files: files("five", "five\n"), args: []string{"commit", "--allow-empty", "--file={files}/five"}, commits: true, lines: pair},
		{name: "step 4: -F - with six", stdin: "six", args: []string{"commit", "--allow-empty", "-F", "-"}, commits: true, lines: pair},
		{name: "step 5: no message", args: []string{"commit", "--allow-empty"}},
		{name: "step 5: -m ''", args: []string{"commit", "--allow-empty", "-m", ""}},
		{name: "step 5: -m '   '", args: []string{"commit", "--allow-empty", "-m", "   "}},
		{name: "step 5: -F <an empty file>", files: files("empty", ""), args: []string{"commit", "--allow-empty", "-F", "{files}/empty"}},
		{name: "step 5: -F - with empty input", args: []string{"commit", "--allow-empty", "-F", "-"}},
		{name: "step 5: -e -m '#x'", args: []string{"commit", "--allow-empty", "-e", "-m", "#x"}},
		{name: "step 5: --cleanup=strip -m '#x'", args: []string{"commit", "--allow-empty", "--cleanup=strip", "-m", "#x"}},
		{name: "a Signed-off-by line alone", args: []string{"commit", "--allow-empty", "-m", "Signed-off-by: x <x@x.invalid>"}},
		{name: "-s -m ''", args: []string{"commit", "--allow-empty", "-s", "-m", ""}},
		{name: "-s --cleanup=verbatim -m ''", args: []string{"commit", "--allow-empty", "-s", "--cleanup=verbatim", "-m", ""}, commits: true, lines: pair},
		{name: "-s -m subject", args: []string{"commit", "--allow-empty", "-s", "-m", "subject"}, commits: true, lines: pair},
		{name: "-s and a message with a trailer block", args: []string{"commit", "--allow-empty", "-s", "-m", "subject\n\nFoo: a"}, commits: true, lines: pair},
		{name: "-s and a message whose last trailer is the -s line", commits: true, lines: pair,
			args: []string{"commit", "--allow-empty", "-s", "-m", "subject\n\nFoo: a\nSigned-off-by: Legion test <legion-test@example.invalid>"}},
		{name: "-s and a message that is the -s line", commits: true,
			args: []string{"commit", "--allow-empty", "-s", "--allow-empty-message", "-m", "Signed-off-by: Legion test <legion-test@example.invalid>"}, lines: pair},
		{name: "-s and a message that ends with a comment line under strip", args: []string{"commit", "--allow-empty", "-s", "--cleanup=strip", "-m", "subject\n#x"}, commits: true, lines: pair},
		{name: "a comment line at the end under the whitespace cleanup adds nothing", args: []string{"commit", "--allow-empty", "-m", "subject\n#x"}, commits: true},
		{name: "--cleanup=verbatim -m ' '", args: []string{"commit", "--allow-empty", "--cleanup=verbatim", "-m", " "}, commits: true, lines: pair},
		{name: "-c commit.cleanup=verbatim -m ' '", args: []string{"-c", "commit.cleanup=verbatim", "commit", "--allow-empty", "-m", " "}, commits: true, lines: pair},
		{name: "-t <file> and no message", files: files("template", "A template subject\n\n# A comment\n"), args: []string{"commit", "--allow-empty", "-t", "{files}/template"}},
		{name: "-c commit.template=<file> and no message", files: files("template", "A template subject\n\n# A comment\n"),
			args: []string{"-c", "commit.template={files}/template", "commit", "--allow-empty"}},
		{name: "-c commit.template=<file> and -m", files: files("template", "A template subject\n"),
			args: []string{"-c", "commit.template={files}/template", "commit", "--allow-empty", "-m", "A template subject"}, commits: true, lines: pair},
		{name: "--allow-empty-message -m ''", args: []string{"commit", "--allow-empty", "--allow-empty-message", "-m", ""}, commits: true, lines: pair},
		{name: "-C HEAD", setup: base, args: []string{"commit", "--allow-empty", "-C", "HEAD"}, commits: true, lines: pair},
		{name: "-c HEAD", setup: base, args: []string{"commit", "--allow-empty", "-c", "HEAD"}, commits: true, lines: pair},
		{name: "--fixup=HEAD", setup: base, args: []string{"commit", "--allow-empty", "--fixup=HEAD"}, commits: true, lines: pair},
		{name: "--fixup=amend: of a commit with an empty body", setup: base, args: []string{"commit", "--allow-empty", "--fixup=amend:HEAD"}, commits: true, lines: pair},
		{name: "--fixup=amend: of an amend! commit with an empty body", setup: [][]string{{"commit", "--allow-empty", "-m", "amend! base"}},
			args: []string{"commit", "--allow-empty", "--fixup=amend:HEAD"}},
		{name: "--squash=HEAD", setup: base, args: []string{"commit", "--allow-empty", "--squash=HEAD"}, commits: true, lines: pair},
		{name: "-F <(printf x), a FIFO", fifo: "x", args: []string{"commit", "--allow-empty", "-F"}, commits: true, lines: pair},
		{name: "-t <(printf 'msg\\n'), a FIFO that is the message", fifo: "msg\n", args: []string{"commit", "--allow-empty", "-t"}, commits: true},
		{name: "-t /dev/stdin from a pipe, the message", stdin: "msg", args: []string{"commit", "--allow-empty", "-t", "/dev/stdin"}, commits: true},
		{name: "-F /dev/stdin from a pipe", stdin: "x\n", args: []string{"commit", "--allow-empty", "-F", "/dev/stdin"}, commits: true, lines: pair},
		{name: "-F /dev/stdin from a regular file", stdin: "msg", stdinFile: true, args: []string{"commit", "--allow-empty", "-F", "/dev/stdin"}, commits: true, lines: pair},
		{name: "a relative -F under git -C <dir>", setup: [][]string{{"sh", "-c", "mkdir sub && echo relative > sub/message"}},
			args: []string{"-C", "sub", "commit", "--allow-empty", "-F", "message"}, commits: true, lines: pair},
		{name: "a global option that takes a value", args: []string{"--shallow-file", "{files}/shallow", "-c", "x.y=z", "commit", "--allow-empty", "-m", "x"}, commits: true, lines: pair},
		{name: "MERGE_MSG after git merge --no-commit", setup: [][]string{
			{"commit", "--allow-empty", "-m", "base"}, {"checkout", "-q", "-b", "side"}, {"commit", "--allow-empty", "-m", "side"},
			{"checkout", "-q", "main"}, {"commit", "--allow-empty", "-m", "main"}, {"merge", "-q", "--no-commit", "--no-ff", "side"},
		}, args: []string{"commit"}, commits: true, lines: pair},
		{name: "--mess=x, an abbreviation", args: []string{"commit", "--allow-empty", "--mess=x"}, commits: true, lines: pair},
		{name: "--amen, an abbreviation", setup: base, args: []string{"commit", "--amen", "--allow-empty"}, commits: true, lines: pair},
		{name: "-h", args: []string{"commit", "-h"}},
		{name: "an option of no git commit", args: []string{"commit", "--allow-empty", "--bogus", "-m", "x"}},
		{name: "--cleanup=scissors -e keeps a comment line", args: []string{"commit", "--allow-empty", "--cleanup=scissors", "-e", "-m", "#x"}, commits: true, lines: pair},
		{name: "a cut line under -v adds nothing", args: []string{"commit", "--allow-empty", "-v", "-m", "a\n# ------------------------ >8 ------------------------\nb"}, commits: true},
		{name: "an amend under verbatim beside a -t FIFO with no writer reads no template", setup: base, files: noWriter("template"),
			args: []string{"commit", "--amend", "--cleanup=verbatim", "--no-edit", "--allow-empty", "-t", "{files}/template"}, commits: true, lines: pair},
		{name: "--cleanup=verbatim and a message that ends inside a line adds nothing", files: files("unended", "x"),
			args: []string{"commit", "--allow-empty", "--cleanup=verbatim", "-F", "{files}/unended"}, commits: true},
		{name: "a configured trailer command adds nothing", setup: [][]string{
			{"config", "trailer.sign.key", "Signed-off-by: "}, {"config", "trailer.sign.ifexists", "doNothing"},
			{"config", "trailer.sign.command", `echo "A <a@x.invalid>"`},
		}, args: []string{"commit", "--allow-empty", "-m", "x"}, commits: true},
		{name: "an amend of trailers git would write again adds nothing", setup: [][]string{{"commit", "--allow-empty", "-m", "subject\n\nReviewed-by:Alice\nAcked-by :  Bob"}},
			args: []string{"commit", "--amend", "--no-edit", "--allow-empty"}, commits: true},
		{name: "the same amend under --cleanup=verbatim adds nothing", setup: [][]string{{"commit", "--allow-empty", "-m", "subject\n\nReviewed-by:Alice\nAcked-by :  Bob"}},
			args: []string{"commit", "--amend", "--no-edit", "--allow-empty", "--cleanup=verbatim"}, commits: true},
		{name: "a repeated trailer of the caller's with a key of the wrapper's", commits: true, lines: pair,
			args: []string{"commit", "--allow-empty", "-m", "x", "--trailer", "Legion-Role: a", "--trailer", "Legion-Role: b", "--trailer", "Legion-Role: a"}},
		{name: "an amend whose caller's trailer git keeps beside another of its key", setup: [][]string{{"commit", "--allow-empty", "-m", "subject\n\nLegion-Role: a\nFoo: b"}},
			args: []string{"commit", "--amend", "--no-edit", "--allow-empty", "--trailer", "Legion-Role: a"}, commits: true, lines: pair},
		{name: "a caller's trailer that is the wrapper's own line", commits: true, lines: []string{"Legion-Role: implementer"},
			args: []string{"commit", "--allow-empty", "-m", "x", "--trailer", "Omp-Session: form-session"}},
		{name: "a caller's trailer after a path", setup: [][]string{{"sh", "-c", "echo one > f"}, {"add", "f"}},
			args: []string{"commit", "-m", "x", "f", "--trailer", "K: v"}, commits: true, lines: pair},
		{name: "a caller's trailer before --", setup: [][]string{{"sh", "-c", "echo one > f"}, {"add", "f"}},
			args: []string{"commit", "-m", "x", "--trailer", "K: v", "--", "f"}, commits: true, lines: pair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.files != nil {
				tc.files(t, dir)
			}
			env := trailerEnv(t, trailerPath(git), session...)
			args := make([]string, len(tc.args))
			for i, arg := range tc.args {
				args[i] = strings.ReplaceAll(arg, "{files}", dir)
			}
			// outcome runs the case once and says whether it made a commit. Exit status 0 alone does
			// not say so: `git commit -h` exits 129 on git 2.47.3 and 0 on git 2.56.1 (this file's
			// `-h` case, on CI's runner), and makes no commit on either. A case made a commit when it
			// exited 0 and the repository has a HEAD.
			outcome := func(wrapper bool) (code int, committed bool, text string) {
				repo := trailerRepo(t, git)
				for _, step := range tc.setup {
					name, stepArgs := git, step
					if step[0] == "sh" {
						name, stepArgs = "/bin/sh", step[1:]
					}
					if code, _, stderr := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", name, stepArgs...); code != 0 {
						t.Fatalf("setup %q: %s", step, stderr)
					}
				}
				command := append([]string{git}, args...)
				if wrapper {
					command = append([]string{legion, "git", "--real", git, "--"}, args...)
				}
				var stdin io.Reader = strings.NewReader(tc.stdin)
				if tc.stdinFile {
					path := filepath.Join(t.TempDir(), "stdin")
					if err := os.WriteFile(path, []byte(tc.stdin), 0o600); err != nil {
						t.Fatal(err)
					}
					file, err := os.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					defer file.Close()
					stdin = file
				}
				var stderr string
				if tc.fifo != "" {
					code, _, stderr = trailerRunInput(t, repo, env, stdin, bash, append([]string{"-c", `f=$1; shift; "$@" <(printf %s "$f")`, "bash", tc.fifo}, command...)...)
				} else {
					code, _, stderr = trailerRunInput(t, repo, env, stdin, command[0], command[1:]...)
				}
				if code != 0 {
					return code, false, stderr
				}
				if head, _, _ := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", git, "rev-parse", "-q", "--verify", "HEAD"); head != 0 {
					return code, false, stderr
				}
				return 0, true, trailerMessage(t, git, repo)
			}
			aloneCode, aloneCommitted, alone := outcome(false)
			wrappedCode, wrappedCommitted, wrapped := outcome(true)
			if aloneCommitted != tc.commits {
				t.Fatalf("git alone exited %d (%s); want a commit: %v", aloneCode, alone, tc.commits)
			}
			if wrappedCode != aloneCode || wrappedCommitted != aloneCommitted {
				t.Fatalf("git alone exited %d and through the wrapper %d: %s", aloneCode, wrappedCode, wrapped)
			}
			if aloneCommitted {
				assertTrailersAdded(t, alone, wrapped, tc.lines)
			}
		})
	}
}

// On macOS, git's open of /dev/fd/<n> or /dev/stdin is fcntl(n, F_DUPFD, 0), which shares the
// descriptor's offset (fd(4)), where Linux opens the file again at offset 0. So on macOS git reads
// a message or template the wrapper hands it through a descriptor from wherever that descriptor's
// offset is. A stand-in for the real git that reads the descriptor it is given from its current
// offset, as macOS does (descriptorGitSource), gets the caller's whole text through
// `legion git --real`, with both lines added: a -F process substitution and a -t one beside
// --amend, each of which the wrapper keeps in a file of its own, and -F /dev/stdin from a regular
// file. On macOS the wrapper's own read of /dev/stdin moves standard input to its end, and a Linux
// run cannot show that, since Linux opens the file again for that read. So for -F /dev/stdin the
// stand-in must read the file the wrapper kept, not the caller's: git gets /dev/stdin as written,
// and descriptor 0 holds the kept file at offset 0, which is another file than the caller's.
func TestGitWrapperTrailerHandsGitTheMessageFromItsStart(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	standIn := goGitProgram(t, descriptorGitSource)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	const message = "the caller message\n"
	type report struct {
		Args          []string
		File          string
		Descriptor    int
		Device, Inode uint64
		Read          string
	}
	// commit runs `legion git --real <stand-in> -- commit <args…> <file>` under bash, with stdin
	// and the session's variables, in a new repository whose HEAD is a commit `base`, and answers
	// what the stand-in printed. The wrapper adds the lines only after it read the text, so a run
	// with no line added fails.
	commit := func(t *testing.T, stdin io.Reader, file string, args ...string) report {
		t.Helper()
		repo := trailerRepo(t, git)
		if code, _, stderr := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", git, "commit", "--allow-empty", "-m", "base"); code != 0 {
			t.Fatalf("git commit: %s", stderr)
		}
		env := trailerEnv(t, trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=descriptor-session", "LEGION_ROLE=implementer", "STAND_IN_REAL_GIT="+git)
		command := append([]string{"-c", `"$@" ` + file, "bash", legion, "git", "--real", standIn, "--", "commit"}, args...)
		code, stdout, stderr := trailerRunInput(t, repo, env, stdin, bash, command...)
		if code != 0 {
			t.Fatalf("legion git = %d: %s", code, stderr)
		}
		var got report
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("the stand-in printed %q: %v", stdout, err)
		}
		for _, line := range []string{"Omp-Session: descriptor-session", "Legion-Role: implementer"} {
			if !slices.Contains(got.Args, line) {
				t.Fatalf("the stand-in received %q, without %q", got.Args, line)
			}
		}
		return got
	}
	t.Run("-F <(printf …), a process substitution", func(t *testing.T) {
		if got := commit(t, strings.NewReader(""), `<(printf 'the caller message\n')`, "--allow-empty", "-F"); got.Read != message {
			t.Fatalf("the stand-in read %q from %s, want %q", got.Read, got.File, message)
		}
	})
	t.Run("-t <(printf …) beside --amend, which template_untouched alone reads", func(t *testing.T) {
		const template = "A template\n"
		if got := commit(t, strings.NewReader(""), `<(printf 'A template\n')`, "--amend", "--allow-empty", "-t"); got.Read != template {
			t.Fatalf("the stand-in read %q from %s, want %q", got.Read, got.File, template)
		}
	})
	t.Run("-F /dev/stdin from a regular file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "message")
		if err := os.WriteFile(path, []byte(message), 0o600); err != nil {
			t.Fatal(err)
		}
		stdin, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer stdin.Close()
		info, err := stdin.Stat()
		if err != nil {
			t.Fatal(err)
		}
		caller := info.Sys().(*syscall.Stat_t)
		got := commit(t, stdin, "/dev/stdin", "--allow-empty", "-F")
		if got.Read != message || got.File != "/dev/stdin" || got.Descriptor != 0 || got.Device == uint64(caller.Dev) && got.Inode == uint64(caller.Ino) {
			t.Fatalf("the stand-in read %q from %s, descriptor %d, file %d:%d (the caller's is %d:%d); want %q from /dev/stdin, descriptor 0, the file the wrapper kept",
				got.Read, got.File, got.Descriptor, got.Device, got.Inode, caller.Dev, caller.Ino, message)
		}
	})
}

// descriptorGitSource is a stand-in for the real git. For a `commit` whose last -F or -t value is
// /dev/stdin or /dev/fd/<n>, it reads descriptor 0 or n itself, from its current offset to its
// end, as macOS's open of that path does, and prints one JSON object: its arguments, that value,
// the descriptor, the device and inode of the descriptor's file, and what it read. It runs every
// other command, the wrapper's reads among them, with the real git that STAND_IN_REAL_GIT names.
const descriptorGitSource = `package main

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] != "commit" {
		git := os.Getenv("STAND_IN_REAL_GIT")
		syscall.Exec(git, append([]string{git}, args...), os.Environ())
		os.Exit(126)
	}
	file := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-F" || args[i] == "-t" {
			file = args[i+1]
		}
	}
	descriptor := -1
	if file == "/dev/stdin" {
		descriptor = 0
	} else if n, err := strconv.Atoi(strings.TrimPrefix(file, "/dev/fd/")); err == nil && strings.HasPrefix(file, "/dev/fd/") {
		descriptor = n
	}
	read := []byte{}
	var device, inode uint64
	if descriptor >= 0 {
		var stat syscall.Stat_t
		if err := syscall.Fstat(descriptor, &stat); err != nil {
			os.Exit(1)
		}
		device, inode = uint64(stat.Dev), uint64(stat.Ino)
		var err error
		if read, err = io.ReadAll(os.NewFile(uintptr(descriptor), file)); err != nil {
			os.Exit(1)
		}
	}
	json.NewEncoder(os.Stdout).Encode(struct {
		Args          []string
		File          string
		Descriptor    int
		Device, Inode uint64
		Read          string
	}{args, file, descriptor, device, inode, string(read)})
}
`

// A -F or -t path names a descriptor when it is /dev/stdin, /dev/stdout, /dev/stderr, or a path
// under /dev/fd/ or /proc/self/fd/: as written, once cleaned, or through symbolic links, of the
// path itself or of a directory on it. It names descriptor 0 when that path is /dev/stdin,
// /dev/fd/0 or /proc/self/fd/0. No other path names one, a link loop and a path that is not there
// included.
func TestGitWrapperTrailerKnowsAPathThatNamesADescriptor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("msg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"to-stdin":   "/dev/stdin",
		"to-link":    filepath.Join(dir, "to-stdin"),
		"relative":   "to-stdin",
		"to-fd":      "/dev/fd/0",
		"to-stdout":  "/dev/stdout",
		"dev":        "/dev",
		"to-regular": regular,
		"loop-a":     filepath.Join(dir, "loop-b"),
		"loop-b":     filepath.Join(dir, "loop-a"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		path                 string
		names, standardInput bool
	}{
		{"/dev/stdin", true, true},
		{"/dev/stdout", true, false},
		{"/dev/stderr", true, false},
		{"/dev/fd/0", true, true},
		{"/dev/fd/12", true, false},
		{"/proc/self/fd/0", true, true},
		{"/proc/self/fd/3", true, false},
		{"//dev/./stdin", true, true},
		{"/dev/../dev/fd/3", true, false},
		{filepath.Join(dir, "to-stdin"), true, true},
		{filepath.Join(dir, "to-link"), true, true},
		{filepath.Join(dir, "relative"), true, true},
		{filepath.Join(dir, "to-fd"), true, true},
		{filepath.Join(dir, "to-stdout"), true, false},
		{filepath.Join(dir, "dev", "stdin"), true, true},
		{regular, false, false},
		{filepath.Join(dir, "to-regular"), false, false},
		{filepath.Join(dir, "loop-a"), false, false},
		{filepath.Join(dir, "missing"), false, false},
		{"/dev/null", false, false},
		{"/dev/fd", false, false},
		{"/dev/stdinx", false, false},
		{"/dev/fdx/0", false, false},
	} {
		if names, standardInput := namesADescriptor(tc.path); names != tc.names || standardInput != tc.standardInput {
			t.Errorf("namesADescriptor(%q) = %v, %v; want %v, %v", tc.path, names, standardInput, tc.names, tc.standardInput)
		}
	}
}

// Each environment of c-git-trailers step 6 gives the lines the session that the dispatch command
// acts as and the role decide: the role line only for a claim role (claim.IsRole, which refuses
// sub-owner) or the controller, and the session line only for the id of the host's variable, and
// only where it is a valid id.
func TestGitWrapperTrailerTakesTheSessionDispatchActsAs(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	role := "Legion-Role: implementer"
	for _, tc := range []struct {
		name  string
		env   []string
		lines []string
	}{
		{"LEGION_ROLE unset", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=dispatch-id"}, []string{"Omp-Session: dispatch-id"}},
		{"LEGION_ROLE=Bogus, outside the role grammar", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=dispatch-id", "LEGION_ROLE=Bogus"}, []string{"Omp-Session: dispatch-id"}},
		{"LEGION_ROLE=checker, a role a deployment defines", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=dispatch-id", "LEGION_ROLE=checker"},
			[]string{"Omp-Session: dispatch-id", "Legion-Role: checker"}},
		{"LEGION_ROLE=controller", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=dispatch-id", "LEGION_ROLE=controller"},
			[]string{"Omp-Session: dispatch-id", "Legion-Role: controller"}},
		{"CLAUDE_CODE_SESSION_ID beside DISPATCH_SESSION_ID", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=dispatch-id", "CLAUDE_CODE_SESSION_ID=claude-id", "LEGION_ROLE=implementer"},
			[]string{"Omp-Session: dispatch-id", role}},
		{"DISPATCH_HOST=claude and both session variables", []string{"DISPATCH_HOST=claude", "DISPATCH_SESSION_ID=dispatch-id", "CLAUDE_CODE_SESSION_ID=claude-id", "LEGION_ROLE=implementer"},
			[]string{"Omp-Session: claude-id", role}},
		{"DISPATCH_HOST unset, CLAUDE_CODE_CHILD_SESSION=1 and both session variables", []string{"CLAUDE_CODE_CHILD_SESSION=1", "DISPATCH_SESSION_ID=dispatch-id", "CLAUDE_CODE_SESSION_ID=claude-id", "LEGION_ROLE=implementer"},
			[]string{"Omp-Session: claude-id", role}},
		{"DISPATCH_HOST=claude and ENVOY_SESSION_ID beside CLAUDE_CODE_SESSION_ID", []string{"DISPATCH_HOST=claude", "ENVOY_SESSION_ID=envoy-id", "CLAUDE_CODE_SESSION_ID=claude-id", "LEGION_ROLE=implementer"},
			[]string{"Omp-Session: envoy-id", role}},
		{"both session variables unset", []string{"DISPATCH_HOST=omp", "LEGION_ROLE=implementer"}, []string{role}},
		{"a line break in DISPATCH_SESSION_ID", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=a\nLegion-Role: merger", "LEGION_ROLE=implementer"}, []string{role}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := trailerRepo(t, git)
			if code, stderr := trailerCommit(t, legion, git, repo, trailerEnv(t, trailerPath(git), tc.env...), "", "commit", "--allow-empty", "-m", "seven"); code != 0 {
				t.Fatalf("commit = %d: %s", code, stderr)
			}
			if got, want := trailerMessage(t, git, repo), "seven\n\n"+strings.Join(tc.lines, "\n")+"\n"; got != want {
				t.Fatalf("message = %q, want %q", got, want)
			}
		})
	}
}

// The role line names the role of the bundle the slot holds where the bundle's root names one a
// commit may carry (ghconfig.RoleFile under LEGION_GH_OWNERS_DIR, which the daemon rewrites with
// every write of the slot's bundle), so an issue's owner working an implementer step stamps the
// implementer though its launch's LEGION_ROLE is the architect. A root with no role file (a pod
// launched before it existed), an empty one (a bundle naming no role), one naming no role a
// trailer may carry, and a pane with no LEGION_GH_OWNERS_DIR, whose working directory holds a
// file of that name, each stamp LEGION_ROLE.
func TestGitWrapperTrailerTakesTheRoleOfTheSlotsBundle(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	for _, tc := range []struct {
		name   string
		file   *string
		owners bool
		role   string
	}{
		{"a bundle naming the implementer", new("implementer\n"), true, "implementer"},
		{"a bundle naming a role a deployment defines", new("checker\n"), true, "checker"},
		{"a root with no role file", nil, true, "architect"},
		{"an empty role file", new(""), true, "architect"},
		{"a role file naming no role", new("Bogus\n"), true, "architect"},
		{"a role file of two lines", new("implementer\nmerger\n"), true, "architect"},
		{"no LEGION_GH_OWNERS_DIR", new("implementer\n"), false, "architect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := trailerRepo(t, git)
			root := t.TempDir()
			env := []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=role-session", "LEGION_ROLE=architect"}
			at := repo
			if tc.owners {
				env = append(env, "LEGION_GH_OWNERS_DIR="+root)
				at = root
			}
			if tc.file != nil {
				if err := os.WriteFile(filepath.Join(at, ghconfig.RoleFile), []byte(*tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if code, stderr := trailerCommit(t, legion, git, repo, trailerEnv(t, trailerPath(git), env...), "", "commit", "--allow-empty", "-m", "seven"); code != 0 {
				t.Fatalf("commit = %d: %s", code, stderr)
			}
			if got, want := trailerMessage(t, git, repo), "seven\n\nOmp-Session: role-session\nLegion-Role: "+tc.role+"\n"; got != want {
				t.Fatalf("message = %q, want %q", got, want)
			}
		})
	}
}

// c-git-trailers steps 1, 2, 3 and 7: the caller's trailers stay, and the wrapper's lines go after
// them. An amend adds each of the two lines the message lacks and nothing else. The same session
// and role add nothing, another role's pair goes after every line of the message, and a message
// with other sessions' lines keeps them all.
func TestGitWrapperTrailerAmendAddsOnlyTheLinesTheMessageLacks(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	repo := trailerRepo(t, git)
	implementer := trailerEnv(t, trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=implementer-session", "LEGION_ROLE=implementer")
	commit := func(env []string, args ...string) string {
		t.Helper()
		if code, stderr := trailerCommit(t, legion, git, repo, env, "", args...); code != 0 {
			t.Fatalf("git %q = %d: %s", args, code, stderr)
		}
		return trailerMessage(t, git, repo)
	}

	step1 := commit(implementer, "commit", "--allow-empty", "-m", "one",
		"--trailer", "Co-authored-by: a <a@example.invalid>", "--trailer", "Co-authored-by: b <b@example.invalid>")
	want := "one\n\nCo-authored-by: a <a@example.invalid>\nCo-authored-by: b <b@example.invalid>\nOmp-Session: implementer-session\nLegion-Role: implementer\n"
	if step1 != want {
		t.Fatalf("step 1: message = %q, want %q", step1, want)
	}
	if got := commit(implementer, "commit", "--amend", "--allow-empty"); got != step1 {
		t.Fatalf("step 2: the same session's amend gives %q, want %q", got, step1)
	}
	tester := trailerEnv(t, trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=tester-session", "LEGION_ROLE=tester")
	if got, want := commit(tester, "commit", "--amend", "--allow-empty"), step1+"Omp-Session: tester-session\nLegion-Role: tester\n"; got != want {
		t.Fatalf("step 3: the other role's amend gives %q, want %q", got, want)
	}

	if code, _, stderr := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", git, "commit", "--allow-empty", "-m", "seven\n\nOmp-Session: S1\nLegion-Role: tester\nOmp-Session: S2"); code != 0 {
		t.Fatalf("git alone: %s", stderr)
	}
	s3 := trailerEnv(t, trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=S3", "LEGION_ROLE=implementer")
	if got, want := commit(s3, "commit", "--amend", "--allow-empty"), "seven\n\nOmp-Session: S1\nLegion-Role: tester\nOmp-Session: S2\nOmp-Session: S3\nLegion-Role: implementer\n"; got != want {
		t.Fatalf("step 7: message = %q, want %q", got, want)
	}
}

// A helper git that answers `git version 2.31.0`, below the first git with `commit --trailer`,
// gets no read but its version, and the commit's arguments as they were written.
func TestGitWrapperTrailerNeedsGit232(t *testing.T) {
	t.Parallel()
	legion := trailerLegion(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	helper := filepath.Join(dir, "git")
	writeTrailerScript(t, helper, trailerLogging(log)+"case $1 in version) echo 'git version 2.31.0' ;; esac\n")
	env := trailerEnv(t, "/usr/bin:/bin", "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=old-git-session", "LEGION_ROLE=implementer")
	if code, stderr := trailerCommit(t, legion, helper, dir, env, "", "commit", "--allow-empty", "-m", "x"); code != 0 {
		t.Fatalf("commit = %d: %s", code, stderr)
	}
	calls := trailerCalls(t, log)
	if want := [][]string{{"version"}, {"commit", "--allow-empty", "-m", "x"}}; !slices.EqualFunc(calls, want, slices.Equal) {
		t.Fatalf("the helper git received %q, want %q", calls, want)
	}
}

// The wrapper reads a commit's options as git 2.47.3's parse_options reads them: bundled short
// options, attached values, unique prefixes of long names, --no- forms, paths before options,
// and `--`. It refuses what git refuses: an unknown or ambiguous option, a missing value, a value
// a switch does not take, and a long name written with one dash.
func TestGitWrapperTrailerReadsCommitOptionsAsGitDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args  []string
		ok    bool
		check func(r commitRead) bool
	}{
		{[]string{"-am", "two"}, true, func(r commitRead) bool { return r.haveMessage && r.message == "two\n" }},
		{[]string{"-mthree"}, true, func(r commitRead) bool { return r.message == "three\n" }},
		{[]string{"--message=four"}, true, func(r commitRead) bool { return r.message == "four\n" }},
		{[]string{"--mess=x"}, true, func(r commitRead) bool { return r.message == "x\n" }},
		{[]string{"-m", "a", "-m", "b"}, true, func(r commitRead) bool { return r.message == "a\n\nb\n" }},
		{[]string{"-m", ""}, true, func(r commitRead) bool { return r.haveMessage && r.message == "" }},
		{[]string{"-m", "a", "--no-message"}, true, func(r commitRead) bool { return !r.haveMessage && r.message == "" }},
		{[]string{"-m", "--"}, true, func(r commitRead) bool { return r.message == "--\n" }},
		{[]string{"path", "-m", "after a path"}, true, func(r commitRead) bool { return r.message == "after a path\n" && r.end == 3 }},
		{[]string{"--", "-m", "x"}, true, func(r commitRead) bool { return !r.haveMessage && r.end == 0 }},
		{[]string{"-m", "x", "--end-of-options", "--trailer"}, true, func(r commitRead) bool { return r.end == 2 && len(r.trailers) == 0 }},
		{[]string{"--trailer", "A: b", "--trai=C: d", "--trailer=E"}, true, func(r commitRead) bool {
			return slices.Equal(r.trailers, []string{"A: b", "C: d", "E"}) && r.end == 4
		}},
		{[]string{"--no-status", "--status"}, true, func(r commitRead) bool { return r.statusWritten && r.includeStatus }},
		{[]string{"--no-status"}, true, func(r commitRead) bool { return r.statusWritten && !r.includeStatus }},
		{[]string{"--amen"}, true, func(r commitRead) bool { return r.amend }},
		{[]string{"-F-"}, true, func(r commitRead) bool { return r.file == commitFile{set: true, value: "-", arg: 0, at: 2} }},
		{[]string{"-q", "-F", "-"}, true, func(r commitRead) bool { return r.file == commitFile{set: true, value: "-", arg: 2, at: 0} }},
		{[]string{"--file=five"}, true, func(r commitRead) bool { return r.file == commitFile{set: true, value: "five", arg: 0, at: 7} }},
		{[]string{"-aF", "five"}, true, func(r commitRead) bool { return r.file == commitFile{set: true, value: "five", arg: 1, at: 0} }},
		{[]string{"-F", ""}, true, func(r commitRead) bool { return !r.file.set }},
		{[]string{"-F", "x", "--no-file"}, true, func(r commitRead) bool { return !r.file.set }},
		{[]string{"-e", "--no-edit"}, true, func(r commitRead) bool { return r.edit == 0 }},
		{[]string{"--no-edit", "-e"}, true, func(r commitRead) bool { return r.edit == 1 }},
		{[]string{"-v", "--verbose"}, true, func(r commitRead) bool { return r.verbose == 2 }},
		{[]string{"-v", "--no-verbose"}, true, func(r commitRead) bool { return r.verbose == 0 }},
		{[]string{}, true, func(r commitRead) bool { return r.verbose == -1 && r.edit == -1 }},
		{[]string{"--no-verify", "--verify", "--no-no-verify"}, true, func(r commitRead) bool { return true }},
		{[]string{"-Skey", "-uno", "-S", "--untracked-files"}, true, func(r commitRead) bool { return true }},
		{[]string{"--short", "--no-long"}, true, func(r commitRead) bool { return !r.statusFormat }},
		{[]string{"--cleanup=verbatim", "--no-cleanup"}, true, func(r commitRead) bool { return r.cleanupWritten && !r.cleanup.set }},
		{[]string{"-t", "x", "--no-template"}, true, func(r commitRead) bool { return r.templateWritten && !r.template.set }},
		{[]string{"--fixup=amend:HEAD"}, true, func(r commitRead) bool { return r.fixup == commitString{true, "amend:HEAD"} }},
		{[]string{"-h"}, true, func(r commitRead) bool { return r.help }},
		{[]string{"-ah"}, true, func(r commitRead) bool { return r.help }},
		{[]string{"-m", "x", "--help"}, true, func(r commitRead) bool { return r.help }},
		{[]string{"--fi=x"}, false, nil},
		{[]string{"--a"}, false, nil},
		{[]string{"--no"}, false, nil},
		{[]string{"-amend"}, false, nil},
		{[]string{"--bogus"}, false, nil},
		{[]string{"-x"}, false, nil},
		{[]string{"-m"}, false, nil},
		{[]string{"--no-trailer"}, false, nil},
		{[]string{"--all=x"}, false, nil},
		{[]string{"--no-message=x"}, false, nil},
	} {
		r, ok := readCommitOptions(tc.args)
		if ok != tc.ok || ok && !tc.check(r) {
			t.Errorf("readCommitOptions(%q) = %+v, %v", tc.args, r, ok)
		}
	}
}
