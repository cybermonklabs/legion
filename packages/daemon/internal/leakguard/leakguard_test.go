package leakguard

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// noSHA is git's "this ref is not there", which a pre-push line carries for a ref the push
// creates and for one it deletes.
const noSHA = "0000000000000000000000000000000000000000"

// The three stand-in shared checks these tests drive the guard against, which are the shared
// ones: each reads its standard input, as the real check does, so that nothing is left in a pipe
// when it exits.
const (
	passes       = leakguardtest.Passes
	refuses      = leakguardtest.Refuses
	cannotFinish = leakguardtest.CannotFinish
)

// answers is a visibility reader that answers visibility for every slug it is asked about, and
// counts what it was asked.
func answers(visibility Visibility, asked *[]string) func(context.Context, string) (Visibility, error) {
	return func(_ context.Context, slug string) (Visibility, error) {
		if asked != nil {
			*asked = append(*asked, slug)
		}
		return visibility, nil
	}
}

// guardWith is a guard whose shared check is check and whose children run under an environment
// of the test's own: no credential, no repository and no workspace but the test's
// (fixtureenv.Isolated), and extra on top.
func guardWith(t *testing.T, check string, extra ...string) *Guard {
	t.Helper()
	return New(Options{
		Check: check,
		Env:   append(fixtureenv.Isolated(t.TempDir()), extra...),
	})
}

// bound is a context every call of these tests runs under, so that a stand-in that hangs fails
// the test rather than the package's ten minutes.
func bound(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// refusal is err as a *Refusal, failing the test where it is anything else.
func refusal(t *testing.T, err error) *Refusal {
	t.Helper()
	var refused *Refusal
	if !errors.As(err, &refused) {
		t.Fatalf("got %v, want a refusal", err)
	}
	return refused
}

// setupFailure is err as a *SetupFailure, failing the test where it is anything else.
func setupFailure(t *testing.T, err error) *SetupFailure {
	t.Helper()
	var failed *SetupFailure
	if !errors.As(err, &failed) {
		t.Fatalf("got %v, want a setup failure", err)
	}
	return failed
}

// Every entry point runs its own shape of the shared check, clears what that check clears, and
// refuses what it refuses.
func TestEachEntryPointRefusesWhatTheCheckRefuses(t *testing.T) {
	for _, entry := range []struct {
		name  string
		write func(ctx context.Context, guard *Guard) error
	}{
		{
			name: "Push",
			write: func(ctx context.Context, guard *Guard) error {
				return guard.Push(ctx, PushRequest{
					Dir:     t.TempDir(),
					Remote:  "origin",
					URL:     "https://github.com/invented-org/invented-repo.git",
					Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: noSHA, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
				})
			},
		},
		{
			name: "GhCall",
			write: func(ctx context.Context, guard *Guard) error {
				_, err := guard.GhCall(ctx, GhRequest{Args: []string{"pr", "create", "--title", "a clean title"}})
				return err
			},
		},
		{
			name: "Text",
			write: func(ctx context.Context, guard *Guard) error {
				return guard.Text(ctx, "a clean title\n\na clean body\n")
			},
		},
	} {
		t.Run(entry.name, func(t *testing.T) {
			ctx := bound(t)
			if err := entry.write(ctx, guardWith(t, leakguardtest.Write(t, t.TempDir(), passes))); err != nil {
				t.Fatalf("a write the check clears: %v", err)
			}
			err := entry.write(ctx, guardWith(t, leakguardtest.Write(t, t.TempDir(), refuses)))
			if refused := refusal(t, err); refused.By != bySharedCheck {
				t.Errorf("a write the check refused was refused by %q, want the shared check", refused.By)
			}
		})
	}
}

// takesV33CallForms is a stand-in shared check that takes a call as leak-check-v33's main() does
// (its README.md, "Modes"): a call of exactly two arguments whose first is a mode word is refused
// with exit 2, since that is how a pre-push hook calls the check, with a remote's name and its URL.
// Every other call it clears. Under Recording it records each call first.
const takesV33CallForms = `case "$1" in
check-public-text | --commits | --tree | gh-guard | --help | -h)
	if [ "$#" -eq 2 ]; then
		echo 'LEAK CHECK ERROR: a call of two arguments is how a pre-push hook calls this check'
		exit 2
	fi
	;;
esac
` + passes

// Each entry point calls the shared check in a form leak-check-v33 takes, and no other: a gh call
// runs `gh-guard -- <its words>`, one of a single word and one whose own first word is `--` among
// them, a gh call of no words runs `gh-guard` alone, the text runs `check-public-text -- -`, and a
// push runs the hook's two arguments, the remote and its URL, as git hands them. The stand-in
// refuses a call of two arguments whose first is a mode word, as that check does, so a form it
// would refuse fails here as a setup failure, and each call it records is the whole of what the
// guard handed it.
func TestEachEntryPointCallsTheSharedCheckInAFormItTakes(t *testing.T) {
	const url = "https://github.com/invented-org/invented-repo.git"
	gh := func(args ...string) func(context.Context, *Guard) error {
		return func(ctx context.Context, guard *Guard) error {
			_, err := guard.GhCall(ctx, GhRequest{Args: args})
			return err
		}
	}
	for _, tc := range []struct {
		name string
		call func(context.Context, *Guard) error
		want string
	}{
		{name: "a gh call", call: gh("pr", "view", "1"), want: "checked gh-guard -- pr view 1\n"},
		{name: "a gh call of one word", call: gh("status"), want: "checked gh-guard -- status\n"},
		{name: "a gh call whose first word is --", call: gh("--", "pr"), want: "checked gh-guard -- -- pr\n"},
		{name: "a gh call of no words", call: gh(), want: "checked gh-guard\n"},
		{
			name: "the text",
			call: func(ctx context.Context, guard *Guard) error {
				return guard.Text(ctx, "a clean title\n\na clean body\n")
			},
			want: "checked check-public-text -- -\n",
		},
		{
			name: "a push",
			call: func(ctx context.Context, guard *Guard) error {
				return guard.Push(ctx, PushRequest{
					Dir:     t.TempDir(),
					Remote:  "origin",
					URL:     url,
					Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: noSHA, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
				})
			},
			want: "checked origin " + url + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "record")
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(takesV33CallForms)),
				"LEAK_CHECK_RECORD="+record)
			if err := tc.call(bound(t), guard); err != nil {
				t.Fatalf("a clean write under a check that takes leak-check-v33's call forms: %v", err)
			}
			got, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("the shared check did not run: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("the shared check recorded %q, want %q", got, tc.want)
			}
		})
	}
}

// The gh shape's second ask: the stand-in exits 4 to say the call reads standard input, the guard
// buffers that input to a regular file it hands over as a descriptor, the stand-in reads the file
// twice over, and the caller gets the bytes back to hand gh in its place.
func TestTheGhShapeBuffersStandardInputWhenTheCheckAsksForIt(t *testing.T) {
	record := filepath.Join(t.TempDir(), "record")
	asksForStdin := `if [ -z "${PUBLIC_LEAK_CHECK_STDIN}" ]; then
  echo 'this call reads standard input'
  exit 4
fi
{
  echo "buffers=${PUBLIC_LEAK_CHECK_STDIN_BUFFERS}"
  if [ -f "${PUBLIC_LEAK_CHECK_STDIN}" ]; then echo "regular=yes"; else echo "regular=no"; fi
  echo "first=$(cat "${PUBLIC_LEAK_CHECK_STDIN}")"
  echo "again=$(cat "${PUBLIC_LEAK_CHECK_STDIN}")"
} > "${STANDIN_RECORD}"
exit 0
`
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), asksForStdin), "STANDIN_RECORD="+record)
	body := "a body gh reads on its standard input"
	stdin, err := guard.GhCall(bound(t), GhRequest{
		Args:  []string{"pr", "create", "--body-file", "-"},
		Stdin: strings.NewReader(body),
	})
	if err != nil {
		t.Fatalf("a clean call: %v", err)
	}
	if string(stdin) != body {
		t.Errorf("the caller got %q back, want the bytes it gave", stdin)
	}
	read, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"buffers=1", "regular=yes", "first=" + body, "again=" + body} {
		if !strings.Contains(string(read), want) {
			t.Errorf("the check read %q, want it to hold %q", read, want)
		}
	}
}

// A check that clears a call without asking for its standard input leaves that input unread, so
// the caller still holds it whole for gh.
func TestTheGhShapeReadsNoStandardInputTheCheckDidNotAskFor(t *testing.T) {
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes))
	stdin, err := guard.GhCall(bound(t), GhRequest{
		Args:  []string{"pr", "create", "--body-file", "-"},
		Stdin: strings.NewReader("a body gh reads on its standard input"),
	})
	if err != nil || stdin != nil {
		t.Fatalf("a call the check cleared = %q, %v; want it cleared with its standard input never read", stdin, err)
	}
}

// Guard.Visibility keeps no answer: each call reads GitHub afresh, since a kept public would
// answer the shared check's read for a repository made private since.
func TestVisibilityKeepsNoAnswer(t *testing.T) {
	var asked []string
	guard := New(Options{
		Visibility: answers(Public, &asked),
		Env:        append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+t.TempDir()),
	})
	for range 2 {
		if visibility, err := guard.Visibility(bound(t), "invented-org/invented-repo"); err != nil || visibility != Public {
			t.Fatalf("read visibility = %q, %v; want public", visibility, err)
		}
	}
	if len(asked) != 2 {
		t.Errorf("the visibility was read %d times, want twice", len(asked))
	}
}

// The two shared-check failures: no check resolves at all under a deployment that names one (its
// checker, CheckerVar, in the environment), and a check that exits 2. Each refuses the write, and
// each says it is a failure of setup rather than of the text.
func TestTheSharedChecksFailuresAreSetupFailures(t *testing.T) {
	t.Run("no check resolves", func(t *testing.T) {
		// An environment with no PUBLIC_LEAK_CHECK, a PATH with no check on it, and a
		// configuration home holding no pointer file: the three places Resolve looks.
		guard := New(Options{
			Env: append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir(), CheckerVar+"="+theChecker),
		})
		err := guard.Text(bound(t), "a clean title\n")
		failed := setupFailure(t, err)
		if failed.Why != WhyNoCheck {
			t.Errorf("the setup failure is %q, want the missing check", failed.Error())
		}
	})
	t.Run("the check exits 2", func(t *testing.T) {
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), cannotFinish))
		err := guard.Text(bound(t), "a clean title\n")
		failed := setupFailure(t, err)
		if !strings.Contains(failed.Why, "exit 2") {
			t.Errorf("the setup failure is %q, want it to name the status", failed.Error())
		}
		if !strings.Contains(failed.Error(), "LEAK CHECK SETUP ERROR") {
			t.Errorf("the message is %q, want the shared check's own setup-error line", failed.Error())
		}
	})
}

// A setup failure shows a push's remote, a text the caller wrote, on its one line and bounded
// (shownText): a newline is written as Go writes it in a quoted string, and a remote of a kilobyte
// is shown as its first 60 bytes and its last 140.
func TestASetupFailureShowsWhatTheCallerWroteOnOneBoundedLine(t *testing.T) {
	long := strings.Repeat("r", 1024)
	for _, tc := range []struct {
		name, remote, says string
	}{
		{name: "a push's remote", remote: "a\nremote", says: `LEAK CHECK SETUP ERROR: the push to a\nremote: ` + WhyNoCheck},
		{name: "a push's remote of a kilobyte", remote: long, says: "LEAK CHECK SETUP ERROR: the push to " + long[:60] + "…" + long[:140] + ": " + WhyNoCheck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A guard under a deployment that names its checker (CheckerVar) refuses a write where
			// no check resolves.
			guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir(), CheckerVar+"="+theChecker)})
			err := guard.Push(bound(t), PushRequest{Dir: t.TempDir(), Remote: tc.remote, URL: "https://github.com/invented-org/invented-repo.git"})
			failed := setupFailure(t, err)
			if message := failed.Error(); strings.Contains(message, "\n") || !strings.Contains(message, tc.says) {
				t.Errorf("the setup failure is %q, want one line holding %q", message, tc.says)
			}
		})
	}
}

// theChecker stands for the deployment's manifest digest (Setting.ManifestSHA256) in an environment whose
// deployment runs a shared leak check: no check of these tests hashes to it.
var theChecker = strings.Repeat("5e", 32)

// A deployment that names no shared leak check (no CheckerVar in the environment) refuses no
// write for the check's absence: with no check named anywhere, a push, a text and a gh call each
// pass the guard with nothing read, the call's standard input included, which stays the caller's
// to hand gh. Under a broken setup the guard refuses a write whatever the deployment runs, naming
// the path it is broken at (BrokenAt): a check named and not there, a file of the check's name on
// PATH that is no executable (a dangling link, no execute bit), and a pointer file that names
// nothing or cannot be read as a file.
func TestAGuardOfADeploymentThatNamesNoCheckClearsAWrite(t *testing.T) {
	noCheck := func(t *testing.T, extra ...string) *Guard {
		t.Helper()
		return New(Options{
			Env: append(append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir()), extra...),
		})
	}
	push := func(t *testing.T, guard *Guard) error {
		t.Helper()
		return guard.Push(bound(t), PushRequest{
			Dir: t.TempDir(), Remote: "origin", URL: "https://github.com/invented-org/invented-repo.git",
			Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: noSHA, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
		})
	}
	t.Run("a write passes with nothing read", func(t *testing.T) {
		guard := noCheck(t)
		if err := guard.Text(bound(t), "a clean title\n"); err != nil {
			t.Fatalf("a text = %v, want it cleared", err)
		}
		stdin, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"pr", "create", "--body-file", "-"}, Stdin: strings.NewReader("a body\n"),
		})
		if err != nil || stdin != nil {
			t.Fatalf("a gh call = %q, %v; want it cleared and its standard input never read", stdin, err)
		}
		if err := push(t, guard); err != nil {
			t.Fatalf("a push = %v, want it cleared", err)
		}
	})
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (extra []string, at string)
	}{
		{"a check named and not there", func(t *testing.T) ([]string, string) {
			gone := filepath.Join(t.TempDir(), checkName)
			return []string{CheckVar + "=" + gone}, gone
		}},
		{"a check named that has no execute bit", func(t *testing.T) ([]string, string) {
			file := filepath.Join(t.TempDir(), checkName)
			if err := os.WriteFile(file, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{CheckVar + "=" + file}, file
		}},
		{"a check named that is a directory", func(t *testing.T) ([]string, string) {
			dir := filepath.Join(t.TempDir(), checkName)
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			return []string{CheckVar + "=" + dir}, dir
		}},
		{"a dangling link of the check's name on PATH", func(t *testing.T) ([]string, string) {
			dir := t.TempDir()
			link := filepath.Join(dir, checkName)
			if err := os.Symlink(filepath.Join(t.TempDir(), "moved"), link); err != nil {
				t.Fatal(err)
			}
			return []string{"PATH=" + dir}, link
		}},
		{"a file of the check's name on PATH with no execute bit", func(t *testing.T) ([]string, string) {
			dir := t.TempDir()
			file := filepath.Join(dir, checkName)
			if err := os.WriteFile(file, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"PATH=" + dir}, file
		}},
		{"a pointer file that names nothing", func(t *testing.T) ([]string, string) {
			config := t.TempDir()
			pointer := filepath.Join(config, pointerFile)
			if err := os.MkdirAll(filepath.Dir(pointer), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pointer, []byte("\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"XDG_CONFIG_HOME=" + config}, pointer
		}},
		{"a pointer file that is a directory", func(t *testing.T) ([]string, string) {
			config := t.TempDir()
			pointer := filepath.Join(config, pointerFile)
			if err := os.MkdirAll(pointer, 0o700); err != nil {
				t.Fatal(err)
			}
			return []string{"XDG_CONFIG_HOME=" + config}, pointer
		}},
		{"a pointer file naming a file with no execute bit", func(t *testing.T) ([]string, string) {
			config := t.TempDir()
			pointer := filepath.Join(config, pointerFile)
			file := filepath.Join(t.TempDir(), checkName)
			if err := os.WriteFile(file, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(pointer), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pointer, []byte(file+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"XDG_CONFIG_HOME=" + config}, file
		}},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			extra, at := tc.setup(t)
			guard := noCheck(t, extra...)
			_, resolveErr := guard.Resolve()
			if broken, ok := BrokenAt(resolveErr); !ok || broken != at || NoneNamed(resolveErr) {
				t.Fatalf("Resolve = %v, want a broken setup at %s", resolveErr, at)
			}
			err := guard.Text(bound(t), "a clean title\n")
			if failed := setupFailure(t, err); failed.Why != WhyNoCheck || !strings.Contains(failed.Error(), at) {
				t.Fatalf("the text's setup failure is %q, want the broken setup at %s named", failed.Error(), at)
			}
			// A push the guard checks runs the check through bash, which would run a file the
			// other shapes cannot: it is refused alike.
			if failed := setupFailure(t, push(t, guard)); failed.Why != WhyNoCheck || !strings.Contains(failed.Error(), at) {
				t.Fatalf("the push's setup failure is %q, want the broken setup at %s named", failed.Error(), at)
			}
		})
	}
	t.Run("a file of the check's name on PATH that does not run hides no pointer file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(t.TempDir(), "moved"), filepath.Join(dir, checkName)); err != nil {
			t.Fatal(err)
		}
		good := leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
		config := t.TempDir()
		pointer := filepath.Join(config, pointerFile)
		if err := os.MkdirAll(filepath.Dir(pointer), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pointer, []byte(good+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		guard := noCheck(t, "PATH="+dir, "XDG_CONFIG_HOME="+config)
		if check, err := guard.Resolve(); err != nil || check != good {
			t.Fatalf("Resolve = %q, %v; want the check the pointer file names, %s", check, err, good)
		}
		if err := guard.Text(bound(t), "a clean title\n"); err != nil {
			t.Fatalf("a clean text = %v, want it cleared by the check the pointer file names", err)
		}
	})
}

// Under a deployment's manifest digest (CheckerVar) a write runs only under the check that digest
// names: a check whose manifest (the launcher script, the program, the README and the must-pass
// lines beside it) has that digest runs and clears the write. One whose program is another, one
// whose launcher script is edited to `exit 0` beside an untouched program, and one missing a file
// of the manifest are each refused as whyOtherCheck naming the digest and what is there, and the
// check is never run. With no digest told, the same checks run, as they did before the setting.
func TestAGuardUnderACheckerRunsOnlyTheCheckItNames(t *testing.T) {
	const otherProgram = "# a check of another version\n"
	launcher := leakguardtest.Recording(leakguardtest.Passes)
	install := func(t *testing.T, launcher, program string, drop string) string {
		t.Helper()
		dir := t.TempDir()
		check := leakguardtest.Write(t, dir, launcher)
		leakguardtest.Companions(t, dir, program)
		if drop != "" {
			if err := os.Remove(filepath.Join(dir, drop)); err != nil {
				t.Fatal(err)
			}
		}
		return check
	}
	digestOf := func(t *testing.T, check string) string {
		t.Helper()
		digest, err := manifestSHA256(check)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	deployments := digestOf(t, install(t, launcher, leakguardtest.Program, ""))
	guard := func(t *testing.T, check, checker string) (*Guard, string) {
		t.Helper()
		record := filepath.Join(t.TempDir(), "record")
		env := append(fixtureenv.Isolated(t.TempDir()), "LEAK_CHECK_RECORD="+record)
		if checker != "" {
			env = append(env, CheckerVar+"="+checker)
		}
		return New(Options{Check: check, Env: env}), record
	}
	ran := func(t *testing.T, record string) bool {
		t.Helper()
		got, err := os.ReadFile(record)
		return err == nil && len(got) > 0
	}
	const text = "a clean title\n"
	for _, tc := range []struct {
		name, program, checker string
	}{
		{name: "the deployment's own check", program: leakguardtest.Program, checker: deployments},
		{name: "no digest told and no program", program: "", checker: ""},
		{name: "no digest told and another program", program: otherProgram, checker: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, record := guard(t, install(t, launcher, tc.program, ""), tc.checker)
			if err := g.Text(bound(t), text); err != nil || !ran(t, record) {
				t.Fatalf("a clean text = %v, check ran %t; want it cleared by the check", err, ran(t, record))
			}
		})
	}
	for _, tc := range []struct {
		name     string
		launcher string
		program  string
		drop     string
		readable bool
	}{
		{name: "a program of another digest", launcher: launcher, program: otherProgram, readable: true},
		{name: "a launcher edited to exit 0 beside an untouched program", launcher: leakguardtest.Recording("exit 0\n"), program: leakguardtest.Program, readable: true},
		{name: "no program beside the check", launcher: launcher, program: ""},
		{name: "no must-pass lines beside the check", launcher: launcher, program: leakguardtest.Program, drop: leakguardtest.MustPassName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, shape := range []struct {
				name  string
				write func(*Guard) error
			}{
				{"a text", func(g *Guard) error { return g.Text(bound(t), text) }},
				{"a gh call", func(g *Guard) error {
					_, err := g.GhCall(bound(t), GhRequest{Args: []string{"pr", "list"}})
					return err
				}},
			} {
				check := install(t, tc.launcher, tc.program, tc.drop)
				want := []string{CheckerVar + "=" + deployments, "could not be read"}
				if tc.readable {
					want = []string{CheckerVar + "=" + deployments, "has the manifest digest " + digestOf(t, check)}
				}
				g, record := guard(t, check, deployments)
				failed := setupFailure(t, shape.write(g))
				if failed.Why != whyOtherCheck {
					t.Errorf("%s: the setup failure is %q, want %q", shape.name, failed.Error(), whyOtherCheck)
				}
				for _, w := range want {
					if !strings.Contains(failed.Error(), w) {
						t.Errorf("%s: the setup failure %q does not name %q", shape.name, failed.Error(), w)
					}
				}
				if ran(t, record) {
					t.Errorf("%s: the check ran, want it never run under another digest", shape.name)
				}
			}
		})
	}
	// A check that runs a file the manifest does not cover is refused, though the four files beside
	// what runs are the deployment's own: a public-leak-check.sh linked to a `pass.sh` beside copies
	// of the real files, and a check named as `other.sh` beside them. The digest holds the file that
	// runs, not only the files beside it.
	for _, tc := range []struct {
		name  string
		check func(t *testing.T) string
	}{
		{"a launcher linked out beside copies", func(t *testing.T) string {
			copies := t.TempDir()
			leakguardtest.Write(t, copies, launcher)
			leakguardtest.Companions(t, copies, leakguardtest.Program)
			pass := filepath.Join(copies, "pass.sh")
			if err := testexec.WriteFile(pass, []byte(leakguardtest.Recording("exit 0\n")), 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(t.TempDir(), checkName)
			if err := os.Symlink(pass, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{"a check of another name beside copies", func(t *testing.T) string {
			copies := t.TempDir()
			leakguardtest.Write(t, copies, launcher)
			leakguardtest.Companions(t, copies, leakguardtest.Program)
			other := filepath.Join(copies, "other.sh")
			if err := testexec.WriteFile(other, []byte(leakguardtest.Recording("exit 0\n")), 0o755); err != nil {
				t.Fatal(err)
			}
			return other
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, record := guard(t, tc.check(t), deployments)
			failed := setupFailure(t, g.Text(bound(t), text))
			if failed.Why != whyOtherCheck || !strings.Contains(failed.Error(), "which is not the "+checkName+" its manifest covers") {
				t.Errorf("the setup failure is %q, want %q naming the file that runs", failed.Error(), whyOtherCheck)
			}
			if ran(t, record) {
				t.Errorf("the check ran, want it never run")
			}
		})
	}
}

// The manifest digest is what the check's own install procedure records and an operator computes
// with one shell line: `(cd <dir> && sha256sum public-leak-check.sh public_leak_check.py README.md
// must-pass-lines.txt) | sha256sum`. sha256sumLineDigest is a portable oracle for those exact
// lines, so this test runs on a host with no sha256sum binary and still holds the Go digest to the
// documented formula; a reordering of the files, a missing file and an edit of any one of them
// each change the digest or refuse it.
func TestTheManifestDigestIsWhatSha256sumPrintsOfTheCheck(t *testing.T) {
	dir := t.TempDir()
	check := leakguardtest.Write(t, dir, leakguardtest.Passes)
	leakguardtest.Companions(t, dir, leakguardtest.Program)
	oracle := sha256sumLineDigest(t, dir, ManifestFiles)
	got, err := manifestSHA256(check)
	if err != nil || got != oracle {
		t.Fatalf("manifestSHA256 = %q, %v; want %q, what sha256sum prints", got, err, oracle)
	}
	if !slices.Equal(ManifestFiles, []string{"public-leak-check.sh", "public_leak_check.py", "README.md", "must-pass-lines.txt"}) {
		t.Fatalf("ManifestFiles = %q, want the install procedure's home set in its order", ManifestFiles)
	}
	reordered := []string{ManifestFiles[1], ManifestFiles[0], ManifestFiles[2], ManifestFiles[3]}
	if other := sha256sumLineDigest(t, dir, reordered); other == oracle {
		t.Fatalf("the reordered sha256sum lines digest to %s, want a digest other than %s", other, oracle)
	}
	for _, name := range ManifestFiles {
		t.Run("an edit of "+name, func(t *testing.T) {
			edited := t.TempDir()
			leakguardtest.Write(t, edited, leakguardtest.Passes)
			leakguardtest.Companions(t, edited, leakguardtest.Program)
			f, err := os.OpenFile(filepath.Join(edited, name), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("# an edit\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if other, err := manifestSHA256(filepath.Join(edited, checkName)); err != nil || other == oracle {
				t.Fatalf("an edit of %s left the digest %q (%v), want another", name, other, err)
			}
		})
	}
	if err := os.Remove(filepath.Join(dir, ManifestFiles[len(ManifestFiles)-1])); err != nil {
		t.Fatal(err)
	}
	if _, err := manifestSHA256(check); err == nil {
		t.Fatal("manifestSHA256 succeeded with a manifest file missing")
	}
}

func sha256sumLineDigest(t *testing.T, dir string, files []string) string {
	t.Helper()
	var lines strings.Builder
	for _, name := range files {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		if _, err := fmt.Fprintf(&lines, "%x  %s\n", sum, name); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte(lines.String()))
	return fmt.Sprintf("%x", sum)
}

// manifestSHA256 is the manifest digest (Manifest) of the check that runs at check: of the four
// files in its directory (runningCheckDir), each read as readManifestFile reads it.
func manifestSHA256(check string) (string, error) {
	held, err := readHeldCheck(check)
	return held.digest, err
}

// A setup failure written to a log or a terminal writes no character of a remote's name that a
// terminal could act on or show as something else: the name is the push author's choice, and an
// escape sequence in it (C0 or C1) would act on the terminal that shows the failure, erasing its
// line, a line break would start a line the guard did not write, and U+202E would reverse how the
// rest of the name reads. The failure shows the name as shownText shows it: each such character
// and a byte that is not UTF-8 as Go writes it in a quoted string, and a backslash doubled, so
// that one of the name reads apart from an escape. Error then escapes each character still raw
// (termsafe.Escaped), none here, and writes a backslash as it is.
func TestASetupFailureWritesNoControlByteOfARemoteRaw(t *testing.T) {
	for _, tc := range []struct{ remote, shown string }{
		{"a b\x1b[2Kx", `a b\x1b[2Kx`},
		{"c\nLEAK CHECK: clean\x7f", `c\nLEAK CHECK: clean\x7f`},
		{"c1\u009b2Kz", `c1\u009b2Kz`},
		{"bidi\u202edm.x", `bidi\u202edm.x`},
		{`back\x1b`, `back\\x1b`},
		{"bad\xffz", `bad\xffz`},
		{"tag\U000e0041", `tag\U000e0041`},
	} {
		guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir(), CheckerVar+"="+theChecker)})
		written := setupFailure(t, guard.Push(bound(t), PushRequest{Dir: t.TempDir(), Remote: tc.remote})).Error()
		if want := "LEAK CHECK SETUP ERROR: the push to " + tc.shown + ": " + WhyNoCheck; !strings.HasPrefix(written, want) {
			t.Errorf("the setup failure is %q, want it to start %q", written, want)
		}
		if !utf8.ValidString(written) || strings.Contains(written, "\n") {
			t.Errorf("the setup failure writes a byte that is not UTF-8 or a line of its own: %q", written)
		}
		for _, r := range written {
			if !unicode.IsPrint(r) {
				t.Errorf("the setup failure writes %U raw: %q", r, written)
			}
		}
	}
}
