package leakguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheVisibilityReadUsesItsDedicatedMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	gh := "#!/bin/sh\n{\n  echo \"argv=$*\"\n  echo \"read=${LEGION_GH_VISIBILITY_READ}\"\n  echo \"host=${GH_HOST}\"\n} > \"" + record + "\"\necho public\n"
	if err := testexec.WriteFile(filepath.Join(dir, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), "PATH="+dir)})
	visibility, err := guard.Visibility(bound(t), "invented-org/invented-repo")
	if err != nil {
		t.Fatalf("read the visibility: %v", err)
	}
	if visibility != Public {
		t.Errorf("read %q, want public", visibility)
	}
	read, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	want := "argv=api --hostname github.com repos/invented-org/invented-repo --include --jq .visibility\n" +
		"read=invented-org/invented-repo\nhost=github.com\n"
	if string(read) != want {
		t.Errorf("gh was called as\n%s\nwant\n%s", read, want)
	}
}

func TestADestinationTheParserRefusesReadsNoVisibility(t *testing.T) {
	t.Parallel()
	var asked []string
	guard := New(Options{
		Visibility: answers(Public, &asked),
		Env:        withRules(t, fixtureenv.Isolated(t.TempDir())),
	})
	err := guard.Text(bound(t), TextRequest{Repo: "-invented-org/invented-repo", Text: "a clean title\n"})
	failed := setupFailure(t, err)
	if !strings.Contains(failed.Why, "no repository GitHub serves") {
		t.Errorf("the setup failure is %q, want it to say the destination is no repository", failed.Error())
	}
	if len(asked) != 0 {
		t.Errorf("the visibility of %q was read, want no read at all", asked)
	}
}

func TestAChildCannotBeAskedForACredential(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "record")
	reports := `{
  echo "prompt=${GIT_TERMINAL_PROMPT}"
  echo "askpass=${GIT_ASKPASS}"
  echo "ssh=${SSH_ASKPASS}"
  echo "require=${SSH_ASKPASS_REQUIRE}"
} > "${STANDIN_RECORD}"
exit 0
`
	guard := guardWith(t, Public, "STANDIN_RECORD="+record)
	if _, _, err := guard.run(bound(t), child{argv: []string{"sh", "-c", reports}}); err != nil {
		t.Fatalf("run the child: %v", err)
	}
	read, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(read)), "\n")
	if len(lines) != 4 || lines[0] != "prompt=0" || lines[3] != "require=force" {
		t.Fatalf("the child's environment is %q", read)
	}
	for _, line := range lines[1:3] {
		program := strings.SplitN(line, "=", 2)[1]
		if program == "" {
			t.Fatalf("the child's environment names no askpass program: %q", read)
		}
		status, _, err := guard.run(bound(t), child{argv: []string{program}})
		if err != nil {
			t.Fatalf("run %s: %v", program, err)
		}
		if status == 0 {
			t.Errorf("%s answered a credential (exit 0), want a program that cannot", program)
		}
	}
}

func answered(t *testing.T, what string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	testwait.Receive(t, what, done)
}

func sleepEnded(t *testing.T, pids string) {
	t.Helper()
	text, err := os.ReadFile(pids)
	if err != nil {
		t.Fatalf("read the stand-in's pid of its sleep: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil {
		t.Fatalf("the stand-in wrote %q as its sleep's pid: %v", text, err)
	}
	t.Cleanup(func() {
		if sleepRunning(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	testwait.Eventually(t, fmt.Sprintf("the stand-in's sleep (pid %d) to end with the process group the guard stopped", pid), func() bool { return !sleepRunning(pid) })
}

func sleepRunning(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	name, rest, ok := strings.Cut(string(stat), ") ")
	return ok && strings.HasSuffix(name, "(sleep") && !strings.HasPrefix(rest, "Z")
}

func says(t *testing.T, failed *SetupFailure, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(failed.Error(), want) {
			t.Errorf("the setup failure says %q, want it to hold %q", failed.Error(), want)
		}
	}
}

func TestAStopSaysASecondOrMoreInSecondsAndLessInMilliseconds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stop stoppedError
		want string
	}{
		{stoppedError{program: "gh", ran: 363910 * time.Microsecond, bound: 363910 * time.Microsecond}, "gh ran 364 ms and was stopped by its bound of 364 ms"},
		{stoppedError{program: "git", ran: 1200 * time.Millisecond, bound: 999600 * time.Microsecond}, "git ran 1 s and was stopped by its bound of 1 s"},
		{stoppedError{program: "gh", ran: 2400 * time.Millisecond, bound: 1600 * time.Millisecond}, "gh ran 2 s and was stopped by its bound of 2 s"},
		{stoppedError{program: "gh", ran: 999400 * time.Microsecond, bound: 2 * time.Millisecond}, "gh ran 999 ms and was stopped by its bound of 2 ms"},
		{stoppedError{program: "bash", ran: 40 * time.Millisecond, cancelled: true}, "bash ran 40 ms and was stopped by a cancel"},
		{stoppedError{program: "bash", ran: 3 * time.Second}, "bash ran 3 s and was stopped by a cancel"},
	} {
		if got := tc.stop.Error(); got != tc.want {
			t.Errorf("%+v says %q, want %q", tc.stop, got, tc.want)
		}
	}
}

func TestAReadASignalEndedKeepsWhatItPrinted(t *testing.T) {
	t.Parallel()
	const slug = "invented-org/invented-repo"
	killsItself := func(t *testing.T, name, script string, env ...string) *Guard {
		t.Helper()
		dir := t.TempDir()
		if err := testexec.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\nkill -KILL $$\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		guard := New(Options{Env: append(append(fixtureenv.Isolated(t.TempDir()), env...), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))})
		guard.curl = filepath.Join(dir, "curl")
		return guard
	}
	said := "error connecting to api.github.com for " + slug
	toStderr := "echo '" + said + "' >&2"
	for _, row := range []struct {
		name, program, script string
		env                   []string
		read                  func(g *Guard) error
	}{
		{"the gh visibility read", "gh", toStderr, nil, func(g *Guard) error { _, err := g.ghVisibility(bound(t), slug); return err }},
		{"the GraphQL read", "gh", toStderr, nil, func(g *Guard) error { _, err := g.graphQLVisibility(bound(t), slug); return err }},
		{"the curl read", "curl", toStderr, []string{"GH_TOKEN=" + theToken}, func(g *Guard) error { _, err := g.curlVisibility(bound(t), slug); return err }},
		{"the read with no credential", "git", toStderr, nil, func(g *Guard) error { _, err := g.lsRemote(bound(t), githubOrigin, slug); return err }},
		{"a git read of a push's records", "git", "echo '+the pushed line'\n" + toStderr, nil, func(g *Guard) error { _, err := g.git(bound(t), t.TempDir(), "rev-list", "HEAD"); return err }},
		{"the token read", "gh", "echo 'password=" + theToken + "'\n" + toStderr, nil, func(g *Guard) error { _, err := g.ghToken(bound(t), slug, TokenOf(g.base())); return err }},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := row.read(killsItself(t, row.program, row.script, row.env...))
			if want := "signal: killed\n" + said; err == nil || err.Error() != want {
				t.Errorf("read = %v, want %q", err, want)
			}
		})
	}
}

func TestEveryReadOfTheGuardAnswersFromItsStandardOutputAlone(t *testing.T) {
	t.Parallel()
	const slug = "invented-org/invented-repo"
	standIn := func(t *testing.T, name, script string, env ...string) *Guard {
		t.Helper()
		dir := t.TempDir()
		writeProgram(t, dir, name, script)
		guard := New(Options{Env: append(append(fixtureenv.Isolated(t.TempDir()), env...), pathWith(dir))})
		guard.curl = filepath.Join(dir, "curl")
		return guard
	}
	diagnostics := printsToStderr(
		"* Request at 2026-11-27 19:18:13.000000000 +0000 UTC",
		"* Request to https://api.github.com/graphql",
		"> POST /graphql HTTP/1.1",
		"> Host: api.github.com",
		"> Accept: */*",
		"* trace: built-in: git rev-parse HEAD",
		"* trace: run_command: git-credential-helper",
		"> Content-Type: application/json; charset=utf-8",
		"> User-Agent: GitHub CLI 2.98.0",
		"* Request took 12.3ms",
	)
	commit := strings.Repeat("a", 40)
	for _, row := range []struct {
		name, program, stdout, stderr string
		env                           []string
		read                          func(g *Guard) (string, error)
	}{
		{
			name:    "the gh REST read",
			program: "gh",
			stdout:  "cat " + shQuote(capturedRead(t, "debug", "stdout")) + "\n",
			stderr:  "cat " + shQuote(capturedRead(t, "debug", "stderr")) + " >&2\n",
			read: func(g *Guard) (string, error) {
				v, err := g.ghVisibility(bound(t), slug)
				return string(v), err
			},
		},
		{
			name:    "the GraphQL read",
			program: "gh",
			stdout:  printsResponse("HTTP/2.0 200 OK", []string{"content-type: application/json; charset=utf-8"}, answerBody(slug, "PUBLIC")),
			stderr:  diagnostics,
			read: func(g *Guard) (string, error) {
				v, err := g.graphQLVisibility(bound(t), slug)
				return string(v), err
			},
		},
		{
			name:    "the curl read",
			program: "curl",
			stdout:  printsResponse("HTTP/2 200", []string{"content-type: application/json; charset=utf-8", "x-ratelimit-remaining: 4999"}, `{"full_name":"`+slug+`","visibility":"public"}`),
			stderr:  diagnostics,
			env:     []string{"GH_TOKEN=" + theToken},
			read: func(g *Guard) (string, error) {
				v, err := g.curlVisibility(bound(t), slug)
				return string(v), err
			},
		},
		{
			name:    "the token read",
			program: "gh",
			stdout:  "printf 'protocol=https\\nhost=github.com\\nusername=x-access-token\\npassword=%s\\n' " + shQuote(theToken) + "\n",
			stderr:  diagnostics,
			read: func(g *Guard) (string, error) {
				return g.ghToken(bound(t), slug, TokenOf(g.base()))
			},
		},
		{
			name:    "a git read of a push's records",
			program: "git",
			stdout:  "printf '%s\\n' " + shQuote(commit) + "\n",
			stderr:  diagnostics,
			read: func(g *Guard) (string, error) {
				return g.git(bound(t), t.TempDir(), "rev-parse", "HEAD")
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := row.read(standIn(t, row.program, row.stdout, row.env...))
			if err != nil {
				t.Fatalf("without stderr: %v", err)
			}
			got, err := row.read(standIn(t, row.program, row.stdout+row.stderr, row.env...))
			if err != nil {
				t.Fatalf("with stderr: %v", err)
			}
			if got != want {
				t.Fatalf("with stderr answered %q, want %q (same as without stderr)", got, want)
			}
		})
	}
}

func TestAReadStoppedByItsBoundNamesItsProgramItsTimeAndItsBound(t *testing.T) {
	t.Parallel()
	neverAnswers := func(t *testing.T, name string) string {
		dir := t.TempDir()
		if err := testexec.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexec sleep 86400\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	t.Run("the gh visibility read", func(t *testing.T) {
		guard := New(Options{Env: withRules(t, append(fixtureenv.Isolated(t.TempDir()), neverAnswers(t, "gh")))})
		ctx, cancel := context.WithTimeout(bound(t), 2*time.Second)
		defer cancel()
		err := guard.Text(ctx, TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"})
		assertReadStopped(t, ctx, err, "gh")
	})
	t.Run("a git read of the push's records", func(t *testing.T) {
		guard := gitFirst(t, `case " $* " in
*" ls-remote "*) exit 0 ;;
*" config "*) exit 1 ;;
esac
exec sleep 86400
`)
		req := aPushOf(t, map[string]string{"README.md": "one\n"}).req
		ctx, cancel := context.WithTimeout(bound(t), 2*time.Second)
		defer cancel()
		assertReadStopped(t, ctx, guard.Push(ctx, req), "git")
	})
}

func assertReadStopped(t *testing.T, ctx context.Context, err error, program string) {
	t.Helper()
	var stopped *stoppedError
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.As(err, &stopped) {
		t.Fatalf("read = %v, context = %v; want the caller's deadline to stop %s", err, ctx.Err(), program)
	}
	if stopped.program != program || stopped.cancelled || stopped.bound > 2*time.Second || stopped.ran < stopped.bound {
		t.Errorf("read stopped as %+v, want %s stopped at a bound no longer than two seconds", stopped, program)
	}
}
