package leakguard

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

const noSHA = "0000000000000000000000000000000000000000"

func answers(visibility Visibility, asked *[]string) func(context.Context, string) (Visibility, error) {
	return func(_ context.Context, slug string) (Visibility, error) {
		if asked != nil {
			*asked = append(*asked, slug)
		}
		return visibility, nil
	}
}

func guardWith(t *testing.T, visibility Visibility, extra ...string) *Guard {
	t.Helper()
	return New(Options{
		Visibility: answers(visibility, nil),
		RoleState:  t.TempDir(),
		Env:        withRules(t, append(fixtureenv.Isolated(t.TempDir()), extra...)),
	})
}

func withRules(t *testing.T, env []string) []string {
	t.Helper()
	return append(env, RulesFileVar+"="+leakguardtest.WriteRules(t, t.TempDir()))
}

func fixtureRules(t *testing.T) *RuleSet {
	t.Helper()
	rules, err := LoadRules([]byte(leakguardtest.Rules))
	if err != nil {
		t.Fatalf("the fixture rules did not compile: %v", err)
	}
	return rules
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

func reports(t *testing.T, lines []string, want ...string) {
	t.Helper()
	same := len(lines) == len(want)
	for i := 0; same && i < len(want); i++ {
		same = lines[i] == want[i] || strings.HasPrefix(lines[i], want[i]+": ")
	}
	if !same {
		t.Errorf("the report is %q, want a line of each of %q", lines, want)
	}
}

func namesClass(line, class string) bool {
	return strings.HasSuffix(line, ": "+class) || strings.Contains(line, ": "+class+": ")
}

func setupFailure(t *testing.T, err error) *SetupFailure {
	t.Helper()
	var failed *SetupFailure
	if !errors.As(err, &failed) {
		t.Fatalf("got %v, want a setup failure", err)
	}
	return failed
}

func TestEachEntryPointRefusesWhatTheRulesMatch(t *testing.T) {
	t.Parallel()
	cleanPush := PushRequest{
		Dir:     t.TempDir(),
		Remote:  "origin",
		URL:     "https://github.com/invented-org/invented-repo.git",
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: noSHA, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
	}
	namedPush := cleanPush
	namedPush.Updates = []Update{{LocalRef: "refs/heads/work", LocalSHA: noSHA, RemoteRef: "refs/heads/" + leakguardtest.RulesHost, RemoteSHA: noSHA}}
	for _, entry := range []struct {
		name    string
		checked func(ctx context.Context, guard *Guard, named bool) error
	}{
		{
			name: "Push",
			checked: func(ctx context.Context, guard *Guard, named bool) error {
				request := cleanPush
				if named {
					request = namedPush
				}
				return guard.Push(ctx, request)
			},
		},
		{
			name: "GhCall",
			checked: func(ctx context.Context, guard *Guard, named bool) error {
				args := []string{"pr", "create", "--title", "a clean title"}
				if named {
					args = []string{"pr", "create", "--title", "a title naming " + leakguardtest.RulesHost}
				}
				_, err := guard.GhCall(ctx, GhRequest{Args: args, Repo: "invented-org/invented-repo"})
				return err
			},
		},
		{
			name: "Text",
			checked: func(ctx context.Context, guard *Guard, named bool) error {
				text := "a clean title\n\na clean body\n"
				if named {
					text = "a clean title\n\na body naming " + leakguardtest.RulesHost + "\n"
				}
				return guard.Text(ctx, TextRequest{Repo: "invented-org/invented-repo", Text: text})
			},
		},
	} {
		t.Run(entry.name, func(t *testing.T) {
			ctx := bound(t)
			guard := guardWith(t, Public)
			if err := entry.checked(ctx, guard, false); err != nil {
				t.Fatalf("a clean write: %v", err)
			}
			refused := refusal(t, entry.checked(ctx, guardWith(t, Public), true))
			if refused.By != byRules {
				t.Errorf("a write naming a host was refused by %q, want the rules", refused.By)
			}
			if len(refused.Lines) != 1 || !namesClass(refused.Lines[0], leakguardtest.RulesHostClass) {
				t.Errorf("the report is %q, want one line naming the class", refused.Lines)
			}
		})
	}
}

func TestTheGhShapeScansWhatItBuffered(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, Public)
	body := "a body naming " + leakguardtest.RulesHost + "\n"
	answer, err := guard.GhCall(bound(t), GhRequest{
		Args:  []string{"pr", "create", "--body-file", "-"},
		Stdin: strings.NewReader(body),
		Repo:  "invented-org/invented-repo",
	})
	if string(answer.Stdin) != body {
		t.Errorf("the caller got %q back, want the bytes it gave", answer.Stdin)
	}
	refused := refusal(t, err)
	reports(t, refused.Lines, "the gh call's standard input: "+leakguardtest.RulesHostClass)
}

func TestAVisibilityThatCannotBeReadRefuses(t *testing.T) {
	t.Parallel()
	guard := New(Options{
		Visibility: func(context.Context, string) (Visibility, error) {
			return "", errors.New("gh api exited 1")
		},
		RoleState: t.TempDir(),
		Env:       withRules(t, fixtureenv.Isolated(t.TempDir())),
	})
	err := guard.Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"})
	failed := setupFailure(t, err)
	if !strings.Contains(failed.Why, "visibility") {
		t.Errorf("the setup failure is %q, want it to name the visibility", failed.Error())
	}
}

func TestAPrivateOrInternalDestinationSkipsTheRules(t *testing.T) {
	t.Parallel()
	for _, visibility := range []Visibility{Private, Internal} {
		t.Run(string(visibility), func(t *testing.T) {
			var asked []string
			guard := New(Options{
				Visibility: answers(visibility, &asked),
				RoleState:  t.TempDir(),
				Env:        withRules(t, fixtureenv.Isolated(t.TempDir())),
			})
			text := "a title naming " + leakguardtest.RulesHost + "\n"
			if err := guard.Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: text}); err != nil {
				t.Fatalf("a write to a %s repository: %v", visibility, err)
			}
			if len(asked) != 1 {
				t.Errorf("the visibility was read %d times, want once", len(asked))
			}
		})
	}
}

func TestVisibilityKeepsAnswersButNeverFailures(t *testing.T) {
	t.Parallel()
	t.Run("public", func(t *testing.T) {
		var reads int
		roleState := t.TempDir()
		env := append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+t.TempDir())
		read := func(context.Context, string) (Visibility, error) {
			reads++
			return Public, nil
		}
		for range 2 {
			visibility, err := New(Options{Visibility: read, RoleState: roleState, Env: env}).Visibility(bound(t), "invented-org/invented-repo")
			if err != nil || visibility != Public {
				t.Fatalf("read visibility = %q, %v; want public", visibility, err)
			}
		}
		if reads != 1 {
			t.Errorf("the visibility was read %d times, want once", reads)
		}
	})

	t.Run("private and internal", func(t *testing.T) {
		for _, expected := range []Visibility{Private, Internal} {
			t.Run(string(expected), func(t *testing.T) {
				var reads int
				roleState := t.TempDir()
				clock := &visibilityTestClock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
				env := append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+t.TempDir())
				read := func(context.Context, string) (Visibility, error) {
					reads++
					return expected, nil
				}
				for range 2 {
					visibility, err := New(Options{Visibility: read, Clock: clock, RoleState: roleState, Env: env}).Visibility(bound(t), "invented-org/invented-repo")
					if err != nil || visibility != expected {
						t.Fatalf("read visibility = %q, %v; want %q", visibility, err, expected)
					}
				}
				if reads != 1 {
					t.Errorf("the %s visibility was read %d times, want once", expected, reads)
				}
			})
		}
	})
}

func TestPushUsesTheRoleKeptVisibility(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		advance   time.Duration
		wantReads int
	}{
		{name: "within the bound", advance: 30 * time.Second, wantReads: 1},
		{name: "past the bound", advance: 2*time.Minute + 1*time.Second, wantReads: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, roleState := t.TempDir(), t.TempDir()
			env := append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+state)
			clock := &visibilityTestClock{now: t0}
			var reads int
			read := func(context.Context, string) (Visibility, error) {
				reads++
				return Private, nil
			}
			if visibility, err := New(Options{Visibility: read, Clock: clock, RoleState: roleState, Env: env}).Visibility(bound(t), "invented-org/invented-repo"); err != nil || visibility != Private {
				t.Fatalf("read visibility = %q, %v; want private", visibility, err)
			}
			clock.now = t0.Add(tc.advance)
			err := New(Options{
				Visibility: read,
				Clock:      clock,
				RoleState:  roleState,
				Env:        withRules(t, env),
			}).Push(bound(t), PushRequest{
				Dir:    t.TempDir(),
				Remote: "origin",
				URL:    "https://github.com/invented-org/invented-repo.git",
			})
			if err != nil {
				t.Fatalf("push after the visibility read: %v", err)
			}
			if reads != tc.wantReads {
				t.Errorf("the visibility was read %d times, want %d", reads, tc.wantReads)
			}
		})
	}
}

func TestASetupFailureShowsWhatTheCallerWroteOnOneBoundedLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	long := strings.Repeat("r", 1024)
	for _, tc := range []struct {
		name  string
		write func(t *testing.T) error
		says  string
	}{
		{
			name: "the path of a file a gh call sends",
			write: func(t *testing.T) error {
				_, err := guardWith(t, Public).GhCall(bound(t), GhRequest{
					Args: []string{"pr", "create", "--body-file", filepath.Join(dir, "body\nnotes.md")},
					Repo: "invented-org/invented-repo",
				})
				return err
			},
			says: "the file --body-file names, " + dir + `/body\nnotes.md, could not be opened: no such file or directory`,
		},
		{
			name: "the path of the rule file",
			write: func(t *testing.T) error {
				guard := New(Options{
					Visibility: answers(Public, nil),
					Env:        append(fixtureenv.Isolated(t.TempDir()), RulesFileVar+"="+filepath.Join(dir, "rules\nfile.toml")),
				})
				return guard.Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"})
			},
			says: "the private-name rule file " + dir + `/rules\nfile.toml, which ` + RulesFileVar + " names, could not be opened",
		},
		{
			name: "a slug",
			write: func(t *testing.T) error {
				return guardWith(t, Public).Text(bound(t), TextRequest{Repo: "invented-org/a\nb", Text: "a clean title\n"})
			},
			says: `the destination invented-org/a\nb is no repository GitHub serves`,
		},
		{
			name: "a slug of a kilobyte",
			write: func(t *testing.T) error {
				return guardWith(t, Public).Text(bound(t), TextRequest{Repo: "invented-org/" + long, Text: "a clean title\n"})
			},
			says: "the destination invented-org/" + long[:47] + "…" + long[:140] + " is no repository GitHub serves",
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

func TestAGuardRunsTheRulesAlone(t *testing.T) {
	t.Parallel()
	noCheck := func(t *testing.T, extra ...string) *Guard {
		t.Helper()
		return New(Options{
			Visibility: answers(Public, nil),
			Env:        withRules(t, append(append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir()), extra...)),
		})
	}
	t.Run("a clean text passes", func(t *testing.T) {
		if err := noCheck(t).Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"}); err != nil {
			t.Fatalf("a clean text = %v, want it cleared", err)
		}
	})
	t.Run("the rules refuse a text", func(t *testing.T) {
		err := noCheck(t).Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a title\na body naming " + leakguardtest.RulesHost + "\n"})
		if refused := refusal(t, err); refused.By != byRules {
			t.Fatalf("the refusal is by %q, want the deployment's private-name rules", refused.By)
		}
	})
	t.Run("a clean gh call passes and its body comes back", func(t *testing.T) {
		const body = "a clean body\n"
		answer, err := noCheck(t).GhCall(bound(t), GhRequest{
			Args: []string{"pr", "create", "--body-file", "-"}, Stdin: strings.NewReader(body), Repo: "invented-org/invented-repo",
		})
		if err != nil || string(answer.Stdin) != body || answer.Read != GhReadWhole {
			t.Fatalf("a clean gh call = %+v, %v; want it cleared, its body handed back whole and the guard run whole", answer, err)
		}
	})
	t.Run("the rules refuse a gh call's body on standard input", func(t *testing.T) {
		for _, req := range []GhRequest{
			{Args: []string{"pr", "create", "--body-file", "-"}},
			{Args: []string{"pr", "create", "--body-file", "-"}, Sent: stdinParse("--body-file", "", StdinText)},
		} {
			req.Stdin, req.Repo = strings.NewReader("a body naming "+leakguardtest.RulesHost+"\n"), "invented-org/invented-repo"
			_, err := noCheck(t).GhCall(bound(t), req)
			if refused := refusal(t, err); refused.By != byRules {
				t.Fatalf("the refusal of %+v is by %q, want the deployment's private-name rules", req, refused.By)
			}
		}
	})
	t.Run("a read is guarded whole", func(t *testing.T) {
		var asked []string
		guard := New(Options{
			Visibility: answers(Public, &asked),
			Env:        withRules(t, append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir())),
		})
		answer, err := guard.GhCall(bound(t), GhRequest{Args: []string{"pr", "list"}, Repo: "invented-org/invented-repo", Sent: &GhSent{}})
		if err != nil || answer.Read != GhReadWhole || len(asked) != 1 {
			t.Fatalf("a read = %+v, %v after %d visibility reads; want it cleared by the whole guard, one read", answer, err, len(asked))
		}
	})
	t.Run("a push passes and the rules still read it", func(t *testing.T) {
		git, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		push := func(t *testing.T, message string) error {
			t.Helper()
			home, repo := t.TempDir(), filepath.Join(t.TempDir(), "repo")
			fixture := fixturegit.Isolated(t, home)
			fixture.Run(filepath.Dir(repo), fixturegit.InitWorkTree(repo, "main")...)
			noAutoMaintenance(fixture, "git", repo)
			fixture.Run(repo, "git", "commit", "--allow-empty", "--quiet", "-m", message)
			head := fixture.Run(repo, "git", "rev-parse", "HEAD")
			return noCheck(t, "PATH="+filepath.Dir(git)).Push(bound(t), PushRequest{
				Dir: repo, Remote: "origin", URL: destinationAt(t, fixture, repo),
				Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
			})
		}
		if err := push(t, "a commit of nothing in particular"); err != nil {
			t.Fatalf("a clean push = %v, want it cleared", err)
		}
		if refused := refusal(t, push(t, "a commit naming "+leakguardtest.RulesHost)); refused.By != byRules {
			t.Fatalf("the refusal of the push is by %q, want the deployment's private-name rules", refused.By)
		}
	})
	t.Run("with no rule file named either, a write passes with nothing read", func(t *testing.T) {
		var asked []string
		guard := New(Options{
			Visibility: answers(Public, &asked),
			Env:        append(fixtureenv.Isolated(t.TempDir()), "PATH="+t.TempDir()),
		})
		if err := guard.Text(bound(t), TextRequest{Repo: "invented-org/invented-repo", Text: "a title naming " + leakguardtest.RulesHost + "\n"}); err != nil {
			t.Fatalf("a text = %v, want it cleared", err)
		}
		answer, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"pr", "create", "--body-file", "-"}, Stdin: strings.NewReader("a body naming " + leakguardtest.RulesHost + "\n"), Repo: "invented-org/invented-repo",
		})
		if err != nil || answer.Stdin != nil || answer.Read != GhReadNoRules {
			t.Fatalf("a gh call = %+v, %v; want it cleared with no rule named and its standard input never read", answer, err)
		}
		if len(asked) != 0 {
			t.Fatalf("the visibility of %q was read, want none with no rule file named", asked)
		}
	})
}

func TestARefusalWritesNoControlByteOfAPathRaw(t *testing.T) {
	t.Parallel()
	const text = "the runner answers at " + leakguardtest.RulesHost
	labels := []struct{ label, shown string }{
		{"a b\x1b[2Kx.md", `a b\x1b[2Kx.md`},
		{"c\nLEAK CHECK: clean\x7f.md", `c\nLEAK CHECK: clean\x7f.md`},
		{"c1\u009b2Kz.md", `c1\u009b2Kz.md`},
		{"bidi\u202edm.x.txt", `bidi\u202edm.x.txt`},
		{`back\x1b.md`, `back\\x1b.md`},
		{"bad\xffz.md", `bad\xffz.md`},
		{"tag\U000e0041.md", `tag\U000e0041.md`},
	}
	records := make([]Record, 0, len(labels))
	lines := make([]string, 0, len(labels))
	for _, label := range labels {
		records = append(records, Record{Label: label.label, Text: text})
		lines = append(lines, leakguardtest.ReportLine(label.shown, leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, text))
	}
	refused := refusal(t, fixtureRules(t).Check(bound(t), "the write", records...))
	if !slices.Equal(refused.Lines, lines) {
		t.Fatalf("the report is %q, want %q", refused.Lines, lines)
	}
	written := refused.Error()
	for _, line := range lines {
		if !strings.Contains(written, "\n  "+line) {
			t.Errorf("the refusal is %q, want it to hold %q", written, "\n  "+line)
		}
	}
	if !utf8.ValidString(written) || strings.Count(written, "\n") != len(refused.Lines) {
		t.Errorf("the refusal writes a byte that is not UTF-8 or a line of its own: %q", written)
	}
	for _, r := range written {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Errorf("the refusal writes %U raw: %q", r, written)
		}
	}
}
