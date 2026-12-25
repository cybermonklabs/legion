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

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

const noSHA = "0000000000000000000000000000000000000000"

const (
	passes       = leakguardtest.Passes
	refuses      = leakguardtest.Refuses
	cannotFinish = leakguardtest.CannotFinish
)

func answers(visibility Visibility, asked *[]string) func(context.Context, string) (Visibility, error) {
	return func(_ context.Context, slug string) (Visibility, error) {
		if asked != nil {
			*asked = append(*asked, slug)
		}
		return visibility, nil
	}
}

func guardWith(t *testing.T, check string, visibility Visibility, extra ...string) *Guard {
	t.Helper()
	return New(Options{
		Check:      check,
		Visibility: answers(visibility, nil),
		Env:        append(fixtureenv.Isolated(t.TempDir()), extra...),
	})
}

func bound(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func refusal(t *testing.T, err error) *Refusal {
	t.Helper()
	var refused *Refusal
	if !errors.As(err, &refused) {
		t.Fatalf("got %v, want a refusal", err)
	}
	return refused
}

func setupFailure(t *testing.T, err error) *SetupFailure {
	t.Helper()
	var failed *SetupFailure
	if !errors.As(err, &failed) {
		t.Fatalf("got %v, want a setup failure", err)
	}
	return failed
}

const takesV33CallForms = `case "$1" in
check-public-text | --commits | --tree | gh-guard | --help | -h)
	if [ "$#" -eq 2 ]; then
		echo 'LEAK CHECK ERROR: a call of two arguments is how a pre-push hook calls this check'
		exit 2
	fi
	;;
esac
` + passes

func TestEachEntryPointCallsTheSharedCheckInAFormItTakes(t *testing.T) {
	t.Parallel()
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
				return guard.Text(ctx, TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n\na clean body\n"})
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
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(takesV33CallForms)), Public,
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

func TestTheGhShapeBuffersStandardInputWhenTheCheckAsksForIt(t *testing.T) {
	t.Parallel()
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
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), asksForStdin), Public, "STANDIN_RECORD="+record)
	body := "a body gh reads on its standard input"
	answer, err := guard.GhCall(bound(t), GhRequest{
		Args:  []string{"pr", "create", "--body-file", "-"},
		Stdin: strings.NewReader(body),
	})
	if err != nil {
		t.Fatalf("a clean call: %v", err)
	}
	if string(answer.Stdin) != body {
		t.Errorf("the caller got %q back, want the bytes it gave", answer.Stdin)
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

func TestTheSharedChecksFailuresAreSetupFailures(t *testing.T) {
	t.Parallel()
	t.Run("no check resolves", func(t *testing.T) {
		guard := New(Options{
			Visibility: answers(Public, nil),
			Env:        append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir(), CheckerVar+"="+theChecker),
		})
		err := guard.Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"})
		failed := setupFailure(t, err)
		if failed.Why != WhyNoCheck {
			t.Errorf("the setup failure is %q, want the missing check", failed.Error())
		}
	})
	t.Run("the check exits 2", func(t *testing.T) {
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), cannotFinish), Public)
		err := guard.Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"})
		failed := setupFailure(t, err)
		if !strings.Contains(failed.Why, "exit 2") {
			t.Errorf("the setup failure is %q, want it to name the status", failed.Error())
		}
		if !strings.Contains(failed.Error(), "LEAK CHECK SETUP ERROR") {
			t.Errorf("the message is %q, want the shared check's own setup-error line", failed.Error())
		}
	})
}

func TestASetupFailureShowsWhatTheCallerWroteOnOneBoundedLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(t *testing.T) error
		says  string
	}{
		{
			name: "a push's remote",
			write: func(t *testing.T) error {
				guard := New(Options{Visibility: answers(Public, nil), Env: append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir(), CheckerVar+"="+theChecker)})
				return guard.Push(bound(t), PushRequest{Dir: t.TempDir(), Remote: "a\nremote", URL: "https://github.com/invented-org/invented-repo.git"})
			},
			says: `LEAK CHECK SETUP ERROR: the push to a\nremote: ` + WhyNoCheck,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := setupFailure(t, tc.write(t))
			if message := failed.Error(); strings.Contains(message, "\n") || !strings.Contains(message, tc.says) {
				t.Errorf("the setup failure is %q, want one line holding %q", message, tc.says)
			}
		})
	}
}

var theChecker = strings.Repeat("5e", 32)

func TestAGuardUnderACheckerRunsOnlyTheCheckItNames(t *testing.T) {
	t.Parallel()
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
		return New(Options{Check: check, Visibility: answers(Public, nil), Env: env}), record
	}
	ran := func(t *testing.T, record string) bool {
		t.Helper()
		got, err := os.ReadFile(record)
		return err == nil && len(got) > 0
	}
	text := TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"}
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

func TestTheManifestDigestIsWhatSha256sumPrintsOfTheCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	check := leakguardtest.Write(t, dir, leakguardtest.Passes)
	leakguardtest.Companions(t, dir, leakguardtest.Program)
	files := ManifestFiles(theTag)
	oracle := sha256sumLineDigest(t, dir, files)
	got, err := manifestSHA256(check)
	if err != nil || got != oracle {
		t.Fatalf("manifestSHA256 = %q, %v; want %q, what sha256sum prints", got, err, oracle)
	}
	if !slices.Equal(files, []string{"public-leak-check.sh", "public_leak_check.py", "README.md", "must-pass-lines.txt"}) {
		t.Fatalf("ManifestFiles = %q, want the install procedure's home set in its order", files)
	}
	reordered := []string{files[1], files[0], files[2], files[3]}
	if other := sha256sumLineDigest(t, dir, reordered); other == oracle {
		t.Fatalf("the reordered sha256sum lines digest to %s, want a digest other than %s", other, oracle)
	}
	for _, name := range files {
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
	if err := os.Remove(filepath.Join(dir, files[len(files)-1])); err != nil {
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

func manifestSHA256(check string) (string, error) {
	held, err := readHeldCheck(check, "")
	return held.digest, err
}
