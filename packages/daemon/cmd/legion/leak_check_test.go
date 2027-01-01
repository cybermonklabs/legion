package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/fixtureenv"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const noSHA = "0000000000000000000000000000000000000000"

func noSharedCheck(t *testing.T, checker string) {
	t.Helper()
	fixtureenv.Unset(t, "PUBLIC_LEAK_CHECK")
	if checker == "" {
		fixtureenv.Unset(t, leakguard.CheckerVar)
	} else {
		t.Setenv(leakguard.CheckerVar, checker)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

var theChecker = strings.Repeat("5e", 32)

func aPushFixture(t *testing.T, message string) (dir, url, line string) {
	t.Helper()
	dir = t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	fixture.Run(dir, fixturegit.InitWorkTree("", "main")...)
	fixture.Run(dir, "git", "commit", "--allow-empty", "--quiet", "-m", message)
	sha := fixture.Run(dir, "git", "rev-parse", "HEAD")
	url = filepath.Join(t.TempDir(), "remote.git")
	fixture.Run(dir, fixturegit.InitBare(url, "main")...)
	return dir, url, "refs/heads/main " + sha + " refs/heads/main " + noSHA + "\n"
}

const hostURL = "https://example.invalid/o/n.git"

func aGuardedPushFixture(t *testing.T, message string) (dir, url, line string) {
	t.Helper()
	dir, url, line = aPushFixture(t, message)
	fixturegit.Isolated(t, t.TempDir()).Run(dir, "git", "remote", "add", "upstream", hostURL)
	return dir, url, line
}

func leakCheck(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	limit := testwait.Remaining(t)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	previous := leakCheckStdin
	t.Cleanup(func() { leakCheckStdin = previous })
	leakCheckStdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"legion", "leak-check"}, args...), &stdout, &stderr)
	if ctx.Err() != nil {
		t.Fatalf("legion leak-check %q still ran when its limit of %s passed (exit %d): %s", args, limit.Round(time.Millisecond), code, stderr.String())
	}
	if stdout.Len() > 0 {
		t.Errorf("printed %q on standard output, want nothing", stdout.String())
	}
	return code, stderr.String()
}

func says(t *testing.T, printed string, wants []string) {
	t.Helper()
	if len(wants) == 0 {
		if printed != "" {
			t.Errorf("printed %q, want nothing", printed)
		}
		return
	}
	for _, want := range wants {
		if !strings.Contains(printed, want) {
			t.Errorf("printed %q, want it to hold %q", printed, want)
		}
	}
}

func TestLeakCheckPrePushRunsTheGuardOverGitsUpdateLines(t *testing.T) {
	for _, tc := range []struct {
		name             string
		message          string
		standIn, checker string
		code             int
		says             []string
	}{
		{
			name:    "the shared check refuses the push",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.Refuses,
			code:    3,
			says:    []string{"LEAK CHECK: refusing the push to origin: the shared public leak check refused it", "one of ours"},
		},
		{
			name:    "a clean push",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "no shared check resolves under a deployment that names one",
			message: "a commit of nothing in particular",
			checker: theChecker,
			code:    2,
			says:    []string{"LEAK CHECK SETUP ERROR: the push to origin: the shared public leak check could not be found"},
		},
		{
			name:    "no shared check under a deployment that names none",
			message: "a commit of nothing in particular",
			code:    0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, url, line := aGuardedPushFixture(t, tc.message)
			t.Chdir(dir)
			if tc.standIn == "" {
				noSharedCheck(t, tc.checker)
			} else {
				t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), tc.standIn))
			}
			code, printed := leakCheck(t, line, "pre-push", "origin", url)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
		})
	}
}

func TestLatticePublishChecksBeforeWriting(t *testing.T) {
	t.Parallel()
	const privateName = "lattice-fixture-private.example"
	root, defaultDir := gitCredentialBundle(t)
	for _, tc := range []struct {
		name, message, added, lease, visibility string
		want                                    int
	}{
		{name: "a clean publish", message: "document the build", added: "simple example", want: 0},
		{name: "a private name in a commit message", message: "use " + privateName, added: "simple example", want: 3},
		{name: "a private name in added content", message: "document the build", added: "use " + privateName, want: 3},
		{name: "a private destination is not checked", message: "use " + privateName, added: "use " + privateName, visibility: "private", want: 0},
		{name: "the lease has no native commit", lease: strings.Repeat("d", 40), want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "workspaces/acme/widgets/demo-1")
			store := filepath.Join(dir, ".jj/repo/store")
			if err := os.MkdirAll(store, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(store, "lattice.toml"), []byte("repo = \"acme/widgets\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			jj := filepath.Join(t.TempDir(), "jj")
			const script = `#!/bin/sh
case " $* " in
    *" lattice publish "*)
        echo sent >> "$PUBLISH_CALLS"
        printf '%s\n' "$GIT_HEAD"
        ;;
    *" lattice map-ids "*)
        printf '%s -\n' "$LEASE"
        exit 4
        ;;
    *" workspace root "*) printf '%s\n' "$PWD" ;;
    *" config get lattice.repo "*) printf 'acme/widgets\n' ;;
    *" config get revset-aliases.trunk()"*) printf '%s\n' '"main"@lattice' ;;
    *" metaedit "*)
        [ "$JJ_EMAIL" = "100000001+legion-implementer[bot]@users.noreply.github.com" ] || exit 1
        echo authored >> "$PUBLISH_CALLS"
        ;;
    *" log "*" root() "*" commit_id "*) printf '%064d' 0 ;;
    *" log "*" trunk()"*) printf '%s\n' "$BASE" ;;
    *" log "*" change_id "*|*" log "*" -T change_id"*)
        printf 'testchange\000%s\000false\000false\000%s\000implementer\000' "$NATIVE_HEAD" 'old@example.test'
        ;;
    *" log "*"json(description)"*)
        printf '"%s"\t"%s"\t"%s"\t"%s"\n' "$NATIVE_HEAD" 'Test <old@example.test>' 'Test <old@example.test>' "$MESSAGE"
        ;;
    *" log "*) printf '%s\n' "$NATIVE_HEAD" ;;
    *" diff "*"json(status)"*)
        printf '"added"\t"README"\t"file"\n'
        ;;
    *" diff "*)
        printf 'diff --git a/README b/README\n--- a/README\n+++ b/README\n@@ -0,0 +1 @@\n+%s\n' "$ADDED"
        ;;
    *) printf 'unexpected jj arguments: %s\n' "$*" >&2; exit 1 ;;
esac
`
			if err := execfile.Write(jj, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			checker := leakguardtest.Write(t, t.TempDir(), "if grep -Fq '"+privateName+"' \"${PUBLIC_LEAK_CHECK_STDIN:-/dev/stdin}\"; then\n"+
				"echo 'LEAK CHECK: refusing: fixture private name'; exit 3\nfi\n")
			calls := filepath.Join(dir, ".jj/publish-calls")
			lease := tc.lease
			if lease == "" {
				lease = "absent"
			}
			head := strings.Repeat("a", 40)
			visibility := tc.visibility
			if visibility == "" {
				visibility = "public"
			}
			stub, _ := loggingGh(t)
			cmd := legionCommand(t, dir, map[string]string{
				rolePushVariable: rolePushTable, "PUBLIC_LEAK_CHECK": checker,
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root, "GH_STANDIN_VISIBILITY": visibility,
				"BASE": strings.Repeat("b", 64), "NATIVE_HEAD": strings.Repeat("c", 64),
				"GIT_HEAD": head, "MESSAGE": tc.message, "ADDED": tc.added, "LEASE": lease,
				"PUBLISH_CALLS": calls, "XDG_STATE_HOME": t.TempDir(),
			}, "jj", "--real", jj, "--", "lattice", "publish", "--branch", "topic", "--expect-git-head", lease, "-r", "@")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			got := 0
			if err := cmd.Run(); err != nil {
				exit, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				got = exit.ExitCode()
			}
			writes, err := os.ReadFile(calls)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if stdout.String() != head+"\n" || string(writes) != "authored\nsent\n" {
					t.Errorf("clean publish got stdout %q and commands %q", &stdout, writes)
				}
			} else if strings.Contains(string(writes), "sent") || stdout.Len() != 0 {
				t.Errorf("refused publish reached the server: stdout %q, commands %q", &stdout, writes)
			}
			if got != tc.want {
				t.Errorf("exited %d, want %d: %s", got, tc.want, &stderr)
			}
		})
	}
}

func TestLatticePublishReadsTheRealJujutsuDiff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	jj := fixturegit.CompiledJJ(t)
	git := fixturegit.CompiledGit(t)
	fixture.Run(dir, append([]string{git}, fixturegit.InitWorkTree("", "main")[1:]...)...)
	path := filepath.Join(dir, "doc with spaces")
	if err := os.WriteFile(path, []byte("held line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(dir, git, "add", ".")
	fixture.Run(dir, git, "commit", "-qm", "the base")
	if err := os.WriteFile(path, []byte("held line\n++ b/doc with spaces\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(dir, git, "commit", "-qam", "add a header-like line")
	head := fixture.Run(dir, git, "rev-parse", "HEAD")
	fixture.Run(dir, jj, "git", "init", "--colocate")
	step := &jjStep{next: jj, env: fixture.Env, push: jjPush{options: []string{"-R", dir}}}
	var texts []string
	if err := step.nativePublishDiff(head, func(text string) { texts = append(texts, text) }); err != nil {
		t.Fatal(err)
	}
	if want := []string{"++ b/doc with spaces"}; !slices.Equal(texts, want) {
		t.Fatalf("Jujutsu diff texts = %q, want only %q", texts, want)
	}
}

func legionLeakCheckPrePush(t *testing.T, dir string, env map[string]string, line, url string) (int, string) {
	t.Helper()
	cmd := legionCommand(t, dir, env, "leak-check", "pre-push", "origin", url)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(line), &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("legion leak-check pre-push origin %s: %v", url, err)
		}
		code = exit.ExitCode()
	}
	if stdout.Len() > 0 {
		t.Errorf("printed %q on standard output, want nothing", stdout.String())
	}
	return code, stderr.String()
}

func gitWithNoAdvertisedTips(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(`#!/bin/sh
case " $* " in
*" ls-remote "*) exit 0 ;;
esac
exec `+shellprefix.Literal(fixturegit.CompiledGit(t))+` "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestASignalToLeakChecksGroupStopsTheSharedCheck(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads from it whether the stand-in is still running", err)
	}
	dir, url, line := aGuardedPushFixture(t, "a commit of nothing in particular")
	for _, shape := range []struct {
		name    string
		stdin   string
		args    []string
		seconds map[syscall.Signal]string
	}{
		{
			name: "leak-check pre-push", stdin: line, args: []string{"leak-check", "pre-push", "origin", url},
			seconds: map[syscall.Signal]string{syscall.SIGINT: "86393", syscall.SIGHUP: "86394"},
		},
		{
			name: "leak-check text", stdin: "a title\na body of nothing in particular\n", args: []string{"leak-check", "text", "the pull request body"},
			seconds: map[syscall.Signal]string{syscall.SIGINT: "86391", syscall.SIGHUP: "86392"},
		},
	} {
		for _, tc := range []struct {
			name   string
			signal syscall.Signal
		}{
			{"SIGINT", syscall.SIGINT},
			{"SIGHUP", syscall.SIGHUP},
		} {
			t.Run(shape.name+" "+tc.name, func(t *testing.T) {
				seconds := shape.seconds[tc.signal]
				pidFile := filepath.Join(t.TempDir(), "stand-in")
				command := legionCommand(t, dir, map[string]string{
					"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghroutetest.HoldsStandIn(pidFile, seconds)),
				}, shape.args...)
				command.Stdin = strings.NewReader(shape.stdin)
				signalWhileHeld(t, command, "legion "+shape.name, pidFile, seconds, "the shared check", tc.signal)
			})
		}
	}
}

func TestLeakCheckTextRunsTheGuardOverWhatItIsPiped(t *testing.T) {
	const kind = "the pull request body"
	for _, tc := range []struct {
		name, text       string
		standIn, checker string
		code             int
		says             []string
	}{
		{
			name:    "the shared check refuses the text",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.Refuses,
			code:    3,
			says:    []string{"LEAK CHECK: refusing " + kind + ": the shared public leak check refused it", "one of ours"},
		},
		{
			name:    "a clean text",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "no shared check resolves under a deployment that names one",
			text:    "a title\na body of nothing in particular\n",
			checker: theChecker,
			code:    2,
			says:    []string{"LEAK CHECK SETUP ERROR: " + kind + ": the shared public leak check could not be found"},
		},
		{
			name: "no shared check under a deployment that names none",
			text: "a title\na body of nothing in particular\n",
			code: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.standIn == "" {
				noSharedCheck(t, tc.checker)
			} else {
				t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), tc.standIn))
			}
			code, printed := leakCheck(t, tc.text, "text", kind)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
		})
	}
}

func TestLeakCheckCredentialsRunsGitleaksDefaultRulesAlone(t *testing.T) {
	sum := sha256.Sum256([]byte("a token the credentials form's test plants"))
	token := "ghp_" + hex.EncodeToString(sum[:18])
	const kind = "rebuilt case"
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses))
	code, printed := leakCheck(t, "a first line of no interest\nthe token is "+token+" for now\n", "credentials", kind)
	if want := "LEAK CHECK: refusing " + kind + ": the credential rules match it\n  line 2: github-pat\n  rules: github-pat\n"; code != 3 || printed != want {
		t.Errorf("legion leak-check credentials over a token = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
	password := "True" + base64.RawURLEncoding.EncodeToString(sum[18:30])
	code, printed = leakCheck(t, "PGPASS"+"WORD="+password+" psql -h db.example\n", "credentials", kind)
	if want := "LEAK CHECK: refusing " + kind + ": the credential rules match it\n  line 1: generic-api-key\n  rules: generic-api-key\n"; code != 3 || printed != want {
		t.Errorf("legion leak-check credentials over a password that starts with true = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
	for _, text := range []string{
		"a reader could make Anthropic refuse every INFRA session\n",
		"the runner answers at " + leakguardtest.InventedHost + " today\n",
		"enabled=true\n",
	} {
		if code, printed := leakCheck(t, text, "credentials", kind); code != 0 || printed != "" {
			t.Errorf("legion leak-check credentials over %q = exit %d, stderr %q; want exit 0 and nothing printed", text, code, printed)
		}
	}
}

//nolint:paralleltest // it sets the package variable leakCheckStdin (leakCheck).
func TestLeakCheckRefusesACallItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{name: "no shape at all", code: 2, says: "Usage:\n  legion leak-check [flags]\n"},
		{name: "a shape it does not know", args: []string{"pre-receive"}, code: 2, says: `legion leak-check: unknown command "pre-receive" for "legion leak-check"`},
		{name: "a pre-push with no url", args: []string{"pre-push", "origin"}, code: 2, says: leakCheckPrePushUsage},
		{name: "a pre-push with a third argument", args: []string{"pre-push", "origin", "url", "extra"}, code: 2, says: leakCheckPrePushUsage},
		{name: "a text with no kind", args: []string{"text"}, code: 2, says: leakCheckTextUsage},
		{name: "a credentials scan with no kind", args: []string{"credentials"}, code: 2, says: leakCheckCredentialsUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, printed := leakCheck(t, "", tc.args...)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, []string{tc.says})
		})
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "leak-check", "--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Usage:\n  legion leak-check [flags]\n") {
		t.Errorf("legion leak-check --help = %d, stdout %q, stderr %q; want exit 0 and its usage", code, out.String(), errb.String())
	}
}

//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory; it sets the package variable leakCheckStdin (leakCheck).
func TestLeakCheckPrePushPrintsNoCredentialItsRemoteCarries(t *testing.T) {
	const token = "FAKEtok3nZQ9x"
	remote := "https://" + token + "@github.com/" + noSuchRepo + ".git"
	shown := redact.URLCredentials(leakguard.PushName(remote))
	refusedPush := func(t *testing.T, check, message string) (int, string) {
		dir, url, line := aGuardedPushFixture(t, message)
		t.Chdir(dir)
		t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), check))
		return leakCheck(t, line, "pre-push", remote, url)
	}
	for _, tc := range []struct {
		name string
		code int
		says string
		run  func(t *testing.T) (int, string)
	}{
		{
			name: "a call it cannot read", code: leakguard.StatusSetupFailure, says: leakCheckPrePushUsage,
			run: func(t *testing.T) (int, string) { return leakCheck(t, "", "pre-push", remote) },
		},
		{
			name: "update lines it cannot read", code: leakguard.StatusSetupFailure,
			says: "LEAK CHECK SETUP ERROR: " + shown + ": git's update lines could not be read",
			run:  func(t *testing.T) (int, string) { return leakCheck(t, "a b c\n", "pre-push", remote, remote) },
		},
		{
			name: "the shared check refuses", code: leakguard.StatusRefused,
			says: "LEAK CHECK: refusing " + shown + ": the shared public leak check refused it",
			run: func(t *testing.T) (int, string) {
				return refusedPush(t, leakguardtest.Refuses, "a commit of nothing in particular")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, printed := tc.run(t)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, strings.ReplaceAll(printed, token, "<the token>"))
			}
			if strings.Contains(printed, token) {
				t.Errorf("printed the token the remote carries: %s", strings.ReplaceAll(printed, token, "<the token>"))
			}
			if !strings.Contains(printed, tc.says) {
				t.Errorf("printed %q, want it to hold %q", strings.ReplaceAll(printed, token, "<the token>"), tc.says)
			}
		})
	}
}

const (
	refusedFile = "notes.txt"
	refusedLine = "the runner answers at " + leakguardtest.InventedHost
)

func aPushOfARefusedLine(t *testing.T, root string) (fixture fixturegit.Runner, dir, line string) {
	t.Helper()
	dir = filepath.Join(root, "repo")
	fixture = fixturegit.Isolated(t, t.TempDir())
	fixture.Run(root, fixturegit.InitWorkTree(dir, "main")...)
	if err := os.WriteFile(filepath.Join(dir, refusedFile), []byte(refusedLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(dir, "git", "add", "--", refusedFile)
	fixture.Run(dir, "git", "commit", "--quiet", "-m", "a commit of nothing in particular")
	sha := fixture.Run(dir, "git", "rev-parse", "HEAD")
	return fixture, dir, "refs/heads/main " + sha + " refs/heads/main " + noSHA + "\n"
}

func writeLegacyRemote(t *testing.T, dir, kind, name, content string) {
	t.Helper()
	legacy := filepath.Join(dir, ".git", kind)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLeakCheckPrePushClearsAPushThatCanOnlyWriteToALocalPath(t *testing.T) {
	type row struct {
		name string
		push func(t *testing.T, root string) (line, url string)
	}
	var rows []row
	for _, local := range []struct {
		name string
		url  func(root string) string
	}{
		{"an absolute path", func(root string) string { return filepath.Join(root, "remote.git") }},
		{"a path from ./", func(string) string { return "./remote.git" }},
		{"a path from ../", func(string) string { return "../remote.git" }},
		{"a file URL with no host", func(root string) string { return "file://" + filepath.Join(root, "remote.git") }},
	} {
		rows = append(rows,
			row{local.name + " from a repository with no remote", func(t *testing.T, root string) (string, string) {
				_, dir, line := aPushOfARefusedLine(t, root)
				t.Chdir(dir)
				return line, local.url(root)
			}},
			row{local.name + " from a repository whose remotes origin and upstream are local paths", func(t *testing.T, root string) (string, string) {
				fixture, dir, line := aPushOfARefusedLine(t, root)
				fixture.Run(dir, "git", "remote", "add", "origin", filepath.Join(root, "origin.git"))
				fixture.Run(dir, "git", "remote", "add", "upstream", "../upstream.git")
				t.Chdir(dir)
				return line, local.url(root)
			}},
		)
	}
	rows = append(rows,
		row{"an absolute path from a bare repository, where the hook runs in the git directory", func(t *testing.T, root string) (string, string) {
			fixture, dir, line := aPushOfARefusedLine(t, root)
			bare := filepath.Join(root, "bare.git")
			fixture.Run(root, fixturegit.InitBare(bare, "main")...)
			fixture.Run(dir, "git", "push", "--quiet", bare, "main")
			t.Chdir(bare)
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path with GIT_DIR naming the repository from another directory", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfARefusedLine(t, root)
			t.Setenv("GIT_DIR", filepath.Join(dir, ".git"))
			t.Chdir(t.TempDir())
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path under GIT_SSH_COMMAND, as .github/scripts/release-push.sh exports it", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfARefusedLine(t, root)
			t.Setenv("GIT_SSH_COMMAND", "ssh -F /dev/null -o BatchMode=yes")
			t.Chdir(dir)
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path from a repository whose .git/remotes and .git/branches files name local paths", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfARefusedLine(t, root)
			writeLegacyRemote(t, dir, "remotes", "legacy", "URL: "+filepath.Join(root, "legacy-remote.git")+"\n")
			writeLegacyRemote(t, dir, "branches", "old", filepath.Join(root, "legacy-branch.git")+"#main\n")
			t.Chdir(dir)
			return line, filepath.Join(root, "remote.git")
		}},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			for _, check := range []struct {
				name string
				set  func(t *testing.T) string
			}{
				{"with no shared check under a deployment that names one", func(t *testing.T) string {
					noSharedCheck(t, theChecker)
					return ""
				}},
				{"with a stand-in check that records each run", func(t *testing.T) string {
					record := filepath.Join(t.TempDir(), "runs")
					t.Setenv("LEAK_CHECK_RECORD", record)
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(leakguardtest.Passes)))
					return record
				}},
			} {
				t.Run(check.name, func(t *testing.T) {
					line, url := tc.push(t, t.TempDir())
					record := check.set(t)
					if code, printed := leakCheck(t, line, "pre-push", "origin", url); code != 0 || printed != "" {
						t.Errorf("legion leak-check pre-push origin %s = exit %d, stderr %q; want exit 0 and nothing printed", url, code, printed)
					}
					if record == "" {
						return
					}
					if ran := readRecord(t, record); ran != "" {
						t.Errorf("the stand-in check ran: %q", ran)
					}
				})
			}
		})
	}
}

type localPush struct {
	root, dir, local string
	fixture          fixturegit.Runner
}

func TestLeakCheckPrePushGuardsEveryOtherPushAsItsBaseDid(t *testing.T) {
	for _, tc := range []struct {
		name   string
		push   func(t *testing.T, r localPush) string
		remote string
		github bool
	}{
		{name: "a local URL in a repository that also has a remote at the host URL", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "add", "upstream", hostURL)
			return r.local
		}},
		{name: "origin's url local and its pushurl the host URL", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "set-url", "--push", "origin", hostURL)
			return r.local
		}},
		{name: "origin local, rewritten to the host URL by url.<host>.insteadOf", push: func(t *testing.T, r localPush) string {
			origin := filepath.Join(r.root, "origin.git")
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", origin)
			r.fixture.Run(r.dir, "git", "config", "url."+hostURL+".insteadOf", origin)
			return r.local
		}},
		{name: "another remote's url local, rewritten for its push to the host URL by url.<host>.pushInsteadOf", push: func(t *testing.T, r localPush) string {
			upstream := filepath.Join(r.root, "upstream.git")
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "add", "upstream", upstream)
			r.fixture.Run(r.dir, "git", "config", "url."+hostURL+".pushInsteadOf", upstream)
			return r.local
		}},
		{name: "origin sets remote.origin.vcs", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.vcs", "invented")
			return r.local
		}},
		{name: "origin sets remote.origin.receivepack", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.receivepack", "git-receive-pack")
			return r.local
		}},
		{name: "remote.origin.receivepack set through GIT_CONFIG_PARAMETERS", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			url := r.local
			t.Setenv("GIT_CONFIG_PARAMETERS", "'remote.origin.receivepack'='git-receive-pack'")
			return url
		}},
		{name: "remote.origin.vcs set through a GIT_CONFIG_COUNT block", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			url := r.local
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "remote.origin.vcs")
			t.Setenv("GIT_CONFIG_VALUE_0", "invented")
			return url
		}},
		{name: "GIT_CONFIG=/dev/null over a remote.origin.receivepack that writes to another bare repository", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.root, fixturegit.InitBare(filepath.Join(r.root, "other.git"), "main")...)
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.receivepack", "git-receive-pack '"+filepath.Join(r.root, "other.git")+"' #")
			url := r.local
			t.Setenv("GIT_CONFIG", os.DevNull)
			return url
		}},
		{name: "GIT_INVENTED_NAME, a GIT_ name the guard does not know", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv("GIT_INVENTED_NAME", "1")
			return url
		}},
		{name: "origin sets remote.origin.inventedkey, a key the guard does not know", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.inventedkey", "invented")
			return r.local
		}},
		{name: "remote..receivepack, which git applies to the remote named .receivepack, writes to another bare repository", remote: ".receivepack", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.root, fixturegit.InitBare(filepath.Join(r.root, "other.git"), "main")...)
			url := r.local
			r.fixture.Run(r.dir, "git", "config", "remote..receivepack.url", url)
			r.fixture.Run(r.dir, "git", "config", "remote..receivepack", "git-receive-pack '"+filepath.Join(r.root, "other.git")+"' #")
			return url
		}},
		{name: "remote.inventedtop, a key of the section remote with no remote's name", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.inventedtop", "invented")
			return r.local
		}},
		{name: "the mark is set", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv(leakguard.PushNamesReceivePackVar, "1")
			return url
		}},
		{name: "GIT_EXEC_PATH names another directory", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv("GIT_EXEC_PATH", t.TempDir())
			return url
		}},
		{name: "that directory also holds a git, which logs each run and whose log must stay empty", push: func(t *testing.T, r localPush) string {
			url := r.local
			execPath, log := t.TempDir(), filepath.Join(t.TempDir(), "runs")
			if err := execfile.Write(filepath.Join(execPath, "git"), []byte("#!/bin/sh\necho ran >> '"+log+"'\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_EXEC_PATH", execPath)
			t.Cleanup(func() {
				if ran := readRecord(t, log); ran != "" {
					t.Errorf("the git in GIT_EXEC_PATH ran: %q", ran)
				}
			})
			return url
		}},
		{name: "a .git/remotes file whose URL is the host URL", push: func(t *testing.T, r localPush) string {
			writeLegacyRemote(t, r.dir, "remotes", "legacy", "URL: "+hostURL+"\n")
			return r.local
		}},
		{name: "a .git/branches file whose URL is the host URL", push: func(t *testing.T, r localPush) string {
			writeLegacyRemote(t, r.dir, "branches", "old", hostURL+"#main\n")
			return r.local
		}},
		{name: "remote.git", push: func(_ *testing.T, r localPush) string {
			r.fixture.Run(r.dir, fixturegit.InitBare(filepath.Join(r.dir, "remote.git"), "main")...)
			return "remote.git"
		}},
		{name: "file://localhost/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "file://localhost" + r.local }},
		{name: "file://otherhost/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "file://otherhost" + r.local }},
		{name: "host:remote.git", push: func(*testing.T, localPush) string { return "host:remote.git" }},
		{name: "git@github.com:invented-org/invented-repo.git", github: true, push: func(*testing.T, localPush) string {
			return "git@github.com:invented-org/invented-repo.git"
		}},
		{name: "ext::sh", push: func(*testing.T, localPush) string { return "ext::sh" }},
		{name: "foo::/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "foo::" + r.local }},
		{name: hostURL, push: func(*testing.T, localPush) string { return hostURL }},
		{name: "git://127.0.0.1:9418/remote.git", push: func(*testing.T, localPush) string {
			return "git://127.0.0.1:9418/remote.git"
		}},
		{name: "https://github.com/invented-org/invented-repo.git", github: true, push: func(*testing.T, localPush) string {
			return "https://github.com/invented-org/invented-repo.git"
		}},
		{name: ".", push: func(*testing.T, localPush) string { return "." }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := cmp.Or(tc.remote, "origin")
			for _, check := range []struct {
				name string
				set  func(t *testing.T, url string) (int, string)
				skip bool
			}{
				{name: "with no shared check under a deployment that names one", set: func(t *testing.T, _ string) (int, string) {
					noSharedCheck(t, theChecker)
					pointer := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "public-leak-check", "path")
					return 2, "LEAK CHECK SETUP ERROR: the push to " + remote + ": the shared public leak check could not be found: " +
						"PUBLIC_LEAK_CHECK names none, public-leak-check.sh is on no PATH entry, and the pointer file " + pointer +
						" could not be read: no such file or directory\n"
				}},
				{name: "with a stand-in check that refuses", set: func(t *testing.T, _ string) (int, string) {
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses))
					return 3, "LEAK CHECK: refusing the push to " + remote + ": the shared public leak check refused it\n  LEAK CHECK: refusing: one of ours\n"
				}},
				{name: "with a stand-in check that passes", skip: tc.github, set: func(t *testing.T, url string) (int, string) {
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
					return 0, ""
				}},
			} {
				if check.skip {
					continue
				}
				t.Run(check.name, func(t *testing.T) {
					root := t.TempDir()
					fixture, dir, line := aPushOfARefusedLine(t, root)
					r := localPush{root: root, dir: dir, local: filepath.Join(root, "remote.git"), fixture: fixture}
					fixture.Run(root, fixturegit.InitBare(r.local, "main")...)
					url := tc.push(t, r)
					t.Chdir(dir)
					code, want := check.set(t, url)
					gotCode, printed := leakCheck(t, line, "pre-push", remote, url)
					if gotCode != code || printed != want {
						t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr\n%s\nwant exit %d and\n%s", remote, url, gotCode, printed, code, want)
					}
				})
			}
		})
	}
}
