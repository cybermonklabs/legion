package leakguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const theProgram = "# stands for the shared check a read rule was proven against\n"

func TestAGhCallThatWritesNothingRunsTheSharedCheckAlone(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	args := []string{"search", "code", leakguardtest.RulesHost}
	proven := hexSHA256(theProgram)
	guardFor := func(t *testing.T, check, program string) (*Guard, *[]string) {
		t.Helper()
		asked := new([]string)
		script := leakguardtest.Write(t, t.TempDir(), check)
		if program != "" {
			if err := os.WriteFile(filepath.Join(filepath.Dir(script), checkProgram), []byte(program), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return New(Options{
			Check:      script,
			Visibility: answers(Public, asked),
			Env:        withRules(t, fixtureenv.Isolated(t.TempDir())),
		}), asked
	}
	ghCall := func(guard *Guard, ctx context.Context, writesNothing bool) (GhAnswer, error) {
		return guard.GhCall(ctx, GhRequest{Args: args, Repo: repo, Sent: &GhSent{}, WritesNothing: writesNothing, ProvenCheck: proven})
	}
	call := func(t *testing.T, ctx context.Context, check, program string, writesNothing bool) ([]string, GhAnswer, error) {
		t.Helper()
		guard, asked := guardFor(t, check, program)
		answer, err := ghCall(guard, ctx, writesNothing)
		return *asked, answer, err
	}
	t.Run("a read the check clears", func(t *testing.T) {
		if asked, answer, err := call(t, bound(t), passes, theProgram, true); err != nil || len(asked) != 0 || answer.Read != GhReadCheckedOnly {
			t.Fatalf("GhCall = %+v, %v, visibility asked of %q; want the read cleared by the check alone", answer, err, asked)
		}
	})
	t.Run("a read the check refuses", func(t *testing.T) {
		asked, _, err := call(t, bound(t), refuses, theProgram, true)
		refusal(t, err)
		if len(asked) != 0 {
			t.Fatalf("visibility asked of %q for a read the check refused", asked)
		}
	})
	t.Run("a read whose check cannot finish", func(t *testing.T) {
		_, _, err := call(t, bound(t), cannotFinish, theProgram, true)
		setupFailure(t, err)
	})
	t.Run("a read whose check runs past its bound", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		guard, asked := guardFor(t, "cat >/dev/null 2>&1\necho ready > "+shQuote(ready)+"\nexec sleep 86400\n", theProgram)
		ctx, pass, cancel := testwait.StandInDeadline(testwait.Context(t))
		done := make(chan struct{})
		t.Cleanup(func() {
			cancel()
			testwait.Receive(t, "the read whose check never answers to return during cleanup", done)
		})
		var err error
		var started time.Time
		go func() {
			defer close(done)
			started = time.Now()
			_, err = ghCall(guard, ctx, true)
		}()
		testwait.Until(t, "the read's shared check to report readiness before its hold", func() (bool, bool) {
			select {
			case <-done:
				t.Fatalf("the read answered before its check reported readiness: %v", err)
			default:
			}
			text, err := os.ReadFile(ready)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			ready := strings.TrimSpace(string(text)) == "ready"
			return ready, ready
		})
		pass(nil)
		testwait.Receive(t, "the read whose check never answers", done)
		if ctx.Err() != context.DeadlineExceeded {
			t.Fatalf("the call answered %s after it began: the caller's deadline did not stop the check",
				time.Since(started).Round(time.Millisecond))
		}
		deadline, _ := ctx.Deadline()
		failed := setupFailure(t, err)
		stoppedByItsBound(t, failed, deadline.Sub(started))
		if failed.Err != nil {
			t.Errorf("the setup failure carries %q beneath it, want the stop said once", failed.Err)
		}
		if len(*asked) != 0 {
			t.Fatalf("visibility asked of %q for a read whose check was stopped", *asked)
		}
	})
	for _, tc := range []struct {
		name          string
		program       string
		writesNothing bool
	}{
		{"a read under a check whose program is another file", theProgram + "# an edit\n", true},
		{"a read under a check with no program beside it", "", true},
		{"the same call as a write", theProgram, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked, answer, err := call(t, bound(t), passes, tc.program, tc.writesNothing)
			if report := refusal(t, err); len(report.Lines) != 1 || !namesClass(report.Lines[0], leakguardtest.RulesHostClass) {
				t.Fatalf("the refusal does not name the class: %v", report)
			}
			if !slices.Equal(asked, []string{repo}) || answer.Read != GhReadWhole {
				t.Fatalf("visibility asked of %q and the guard read %v, want %q asked once and the whole guard", asked, answer.Read, repo)
			}
		})
	}
}

func TestGhCallReportsEachStepAsItStartsIt(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	for _, tc := range []struct {
		name          string
		writesNothing bool
		want          []string
	}{
		{"a guarded write", false, []string{"check", "visibility, the check has run", "the visibility read", "rules, the check has run"}},
		{"a read the read rule skips", true, []string{"check"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "checked")
			script := leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(passes))
			if err := os.WriteFile(filepath.Join(filepath.Dir(script), checkProgram), []byte(theProgram), 0o600); err != nil {
				t.Fatal(err)
			}
			var events []string
			guard := New(Options{
				Check: script,
				Visibility: func(context.Context, string) (Visibility, error) {
					events = append(events, "the visibility read")
					return Public, nil
				},
				OnStep: func(step Step) {
					event := string(step)
					if _, err := os.Stat(record); err == nil {
						event += ", the check has run"
					}
					events = append(events, event)
				},
				RoleState: t.TempDir(),
				Env:       withRules(t, append(fixtureenv.Isolated(t.TempDir()), "LEAK_CHECK_RECORD="+record)),
			})
			_, err := guard.GhCall(bound(t), GhRequest{
				Args: []string{"pr", "comment", "1", "--body", "a body the rules pass"}, Repo: repo, Sent: &GhSent{},
				WritesNothing: tc.writesNothing, ProvenCheck: hexSHA256(theProgram),
			})
			if err != nil || !slices.Equal(events, tc.want) {
				t.Fatalf("GhCall = %v and told the steps %q, want no refusal and %q", err, events, tc.want)
			}
		})
	}
}

var theStop = regexp.MustCompile(`^the shared public leak check ran ` + saidTime + ` and was stopped by (?:its bound of ` + saidTime + `|a cancel)$`)

func sharedStop(t *testing.T, failed *SetupFailure) (ran, bound time.Duration, byBound bool) {
	t.Helper()
	said := theStop.FindStringSubmatch(failed.Why)
	if said == nil {
		t.Fatalf("the setup failure says %q, want the shared check stopped by its bound or a cancel", failed.Error())
	}
	ran = heard(t, said[1], said[2])
	if said[3] == "" {
		return ran, 0, false
	}
	return ran, heard(t, said[3], said[4]), true
}

const saidTime = `(\d+) (s|ms)`

func heard(t *testing.T, count, unit string) time.Duration {
	t.Helper()
	said, err := time.ParseDuration(count + unit)
	if err != nil {
		t.Fatal(err)
	}
	return said
}

func asSaid(t *testing.T, d time.Duration) time.Duration {
	t.Helper()
	count, unit, _ := strings.Cut(spoken(d), " ")
	return heard(t, count, unit)
}

func stoppedByItsBound(t *testing.T, failed *SetupFailure, ceiling time.Duration) {
	t.Helper()
	ran, bound, byBound := sharedStop(t, failed)
	if !byBound || bound > asSaid(t, ceiling) || ran < bound {
		t.Fatalf("the setup failure says %q, want the shared check stopped by a bound no longer than the caller's %s, after a run no shorter than its bound",
			failed.Error(), spoken(ceiling))
	}
}

func stoppedByACancel(t *testing.T, failed *SetupFailure, atLeast time.Duration) {
	t.Helper()
	ran, _, byBound := sharedStop(t, failed)
	if byBound || ran < asSaid(t, atLeast) {
		t.Fatalf("the setup failure says %q, want the shared check stopped by a cancel after a run no shorter than the %s it had run when the cancel came",
			failed.Error(), spoken(atLeast))
	}
}

func hexSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestAGhCallsBodyFileIsRead(t *testing.T) {
	t.Parallel()
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("the box is at "+leakguardtest.RulesHost+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "--body-file", args: []string{"pr", "comment", "1", "--body-file", body}},
		{name: "--notes-file", args: []string{"release", "create", "v0", "--notes-file", body}},
		{name: "-F body=@", args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "--method", "PATCH", "-F", "body=@" + body}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			_, err := guard.GhCall(bound(t), GhRequest{Args: tc.args, Repo: "invented-org/invented-repo"})
			if err == nil {
				t.Fatal("the call was cleared, so the file's text reaches GitHub unread")
			}
			report := refusal(t, err)
			if !strings.Contains(report.Error(), leakguardtest.RulesHostClass) {
				t.Fatalf("the refusal does not name the class: %v", report)
			}
		})
	}
}

func TestAGhCallsBodyFileThatCannotBeReadIsASetupFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	absent := filepath.Join(dir, "absent.md")
	huge := filepath.Join(dir, "huge.md")
	if err := os.WriteFile(huge, bytes.Repeat([]byte("a"), maxGhFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		args   []string
		want   string
		longer bool
	}{
		{
			name: "a file that is not there",
			args: []string{"pr", "comment", "1", "--body-file", absent},
			want: "the file --body-file names",
		},
		{
			name:   "a file past the bound",
			args:   []string{"release", "create", "v0", "--notes-file", huge},
			want:   "the file --notes-file names",
			longer: true,
		},
		{
			name: "a field's file that is not there",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "-F", "body=@" + absent},
			want: "the file -F names",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			_, err := guard.GhCall(bound(t), GhRequest{Args: tc.args, Repo: "invented-org/invented-repo"})
			failed := setupFailure(t, err)
			if !strings.Contains(failed.Error(), tc.want) {
				t.Fatalf("the failure is %q, want it to name the option in %q", failed, tc.want)
			}
			if says := strings.Contains(failed.Error(), maxGhFileSaid); says != tc.longer {
				t.Errorf("the failure is %q; that it says %q is %t, want %t", failed, maxGhFileSaid, says, tc.longer)
			}
		})
	}
}

func TestAGhCallsBodyFileOfStandardInputOpensNoFile(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	if _, err := guard.GhCall(bound(t), GhRequest{
		Args: []string{"pr", "comment", "1", "--body-file", "-"},
		Repo: "invented-org/invented-repo",
	}); err != nil {
		t.Fatalf("a call whose body is standard input: %v", err)
	}
}

func TestAGhCallsUploadTheGuardDoesNotReadIsASetupFailure(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"pr", "comment", "1", "--body", "hi", "--attach", "notes.svg"},
		{"issue", "create", "--title", "t", "--body", "b", "--attach=notes.svg#alt"},
		{"issue", "artifact", "edit", "142", "2", "--attach", "./flow.png"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			_, err := guard.GhCall(bound(t), GhRequest{Args: args, Repo: "invented-org/invented-repo"})
			failed := setupFailure(t, err)
			if !strings.Contains(failed.Error(), "--attach uploads the file it names, which this guard does not read") {
				t.Fatalf("the failure is %q, want it to name --attach", failed)
			}
		})
	}
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	for _, args := range [][]string{
		{"pr", "comment", "1", "--body", "hi"},
		{"repo", "clone", "invented-org/invented-repo", "--", "--attach", "notes.svg"},
	} {
		if _, err := guard.GhCall(bound(t), GhRequest{Args: args, Repo: "invented-org/invented-repo"}); err != nil {
			t.Fatalf("GhCall(%q): %v, want it cleared", args, err)
		}
	}
}

func TestAGhCallsCleanBodyFileIsCleared(t *testing.T) {
	t.Parallel()
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("the box is in the other room\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	if _, err := guard.GhCall(bound(t), GhRequest{
		Args: []string{"pr", "comment", "1", "--body-file", body},
		Repo: "invented-org/invented-repo",
	}); err != nil {
		t.Fatalf("a clean body file: %v", err)
	}
}

func TestTheFilesAGhCallWouldSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		args  []string
		want  []GhFile
		stdin StdinUse
		sent  bool
	}{
		{
			name: "a separate --body-file",
			args: []string{"pr", "comment", "1", "--body-file", "body.md"},
			want: []GhFile{{Option: "--body-file", Path: "body.md"}},
		},
		{
			name: "an attached --body-file",
			args: []string{"pr", "create", "--body-file=body.md"},
			want: []GhFile{{Option: "--body-file", Path: "body.md"}},
		},
		{
			name: "--notes-file",
			args: []string{"release", "create", "v0", "--notes-file", "notes.md"},
			want: []GhFile{{Option: "--notes-file", Path: "notes.md"}},
		},
		{
			name: "gh api's --input",
			args: []string{"api", "repos/invented-org/invented-repo/pulls", "--input", "request.json"},
			want: []GhFile{{Option: "--input", Path: "request.json"}},
		},
		{
			name: "gh agent-task create's --from-file",
			args: []string{"agent-task", "create", "--from-file", "task.md"},
			want: []GhFile{{Option: "--from-file", Path: "task.md"}},
		},
		{
			name: "a short -F whose value holds no =",
			args: []string{"pr", "comment", "1", "-F", "body.md"},
			want: []GhFile{{Option: "-F", Path: "body.md"}},
		},
		{
			name: "a short -F with its value attached",
			args: []string{"pr", "comment", "1", "-Fbody.md"},
			want: []GhFile{{Option: "-F", Path: "body.md"}},
		},
		{
			name: "a short -F with its value attached by an equals sign",
			args: []string{"pr", "create", "-F=body.md"},
			want: []GhFile{{Option: "-F", Path: "body.md"}},
		},
		{
			name: "a field read from a file",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "-F", "body=@body.md"},
			want: []GhFile{{Option: "-F", Path: "body.md", Field: "body"}},
		},
		{
			name: "a field read from a file, attached to -F by an equals sign",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "-F=body=@notes.md"},
			want: []GhFile{{Option: "-F", Path: "notes.md", Field: "body"}},
		},
		{
			name: "a GraphQL query read from a file, attached to -F by an equals sign",
			args: []string{"api", "graphql", "-F=query=@q.graphql"},
			want: []GhFile{{Option: "-F", Path: "q.graphql", Field: "query"}},
		},
		{
			name: "an attached --field read from a file",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "--field=body=@body.md"},
			want: []GhFile{{Option: "--field", Path: "body.md", Field: "body"}},
		},
		{
			name: "a separate --field read from a file",
			args: []string{"api", "graphql", "--field", "query=@query.graphql"},
			want: []GhFile{{Option: "--field", Path: "query.graphql", Field: "query"}},
		},
		{
			name: "a field read from a file, at the end of gh api's short cluster",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "-iF", "body=@body.md"},
			want: []GhFile{{Option: "-F", Path: "body.md", Field: "body"}},
		},
		{
			name: "a field read from a file, attached to gh api's short cluster",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "-iFbody=@notes.md"},
			want: []GhFile{{Option: "-F", Path: "notes.md", Field: "body"}},
		},
		{
			name: "the same file named twice",
			args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "-F", "body=@body.md", "--input", "body.md"},
			want: []GhFile{{Option: "-F", Path: "body.md", Field: "body"}},
		},
		{
			name: "gh workflow run's field read from a file",
			args: []string{"workflow", "run", "w.yml", "-F", "notes=@notes.md"},
			want: []GhFile{{Option: "-F", Path: "notes.md", Field: "notes"}},
		},
		{
			name: "another command's -F whose path holds an =@",
			args: []string{"pr", "create", "-F", "notes=@draft.md"},
			want: []GhFile{{Option: "-F", Path: "notes=@draft.md"}},
		},
		{name: "a field whose value is a literal", args: []string{"api", "x", "-F", "body=text"}},
		{name: "a raw field, which sends its value literally", args: []string{"api", "x", "-f", "body=@body.md"}},
		{name: "an attached raw field, which sends its value literally", args: []string{"api", "x", "-f=body=@body.md"}},
		{name: "a --field naming a project's field", args: []string{"project", "field-list", "1", "--field", "Status"}},
		{name: "a body option whose value is standard input", args: []string{"pr", "comment", "1", "--body-file", "-"}, stdin: StdinText, sent: true},
		{name: "a field read from standard input", args: []string{"api", "x", "-F", "body=@-"}, stdin: StdinField, sent: true},
		{name: "a long field read from standard input", args: []string{"api", "x", "--field", "body=@-"}, stdin: StdinField, sent: true},
		{name: "a field read from standard input, at the end of gh api's short cluster", args: []string{"api", "graphql", "-iF", "query=@-"}, stdin: StdinField, sent: true},
		{name: "gh api's short cluster ending in another option", args: []string{"api", "x", "-iXF", "body=@body.md"}},
		{name: "gh api's request body on standard input", args: []string{"api", "x", "--input", "-"}, stdin: StdinRequestBody, sent: true},
		{name: "gh api's attached request body on standard input", args: []string{"api", "x", "--input=-"}, stdin: StdinRequestBody, sent: true},
		{name: "release notes on standard input", args: []string{"release", "create", "v0", "--notes-file", "-"}, stdin: StdinText, sent: true},
		{name: "a short -F of standard input", args: []string{"pr", "comment", "1", "-F", "-"}, stdin: StdinText, sent: true},
		{
			name:  "a file beside standard input",
			args:  []string{"api", "x", "--input", "-", "-F", "body=@body.md"},
			want:  []GhFile{{Option: "-F", Path: "body.md", Field: "body"}},
			stdin: StdinRequestBody,
			sent:  true,
		},
		{name: "two options of standard input that differ", args: []string{"api", "x", "--input", "-", "-F", "body=@-"}, sent: true},
		{name: "one option of standard input twice", args: []string{"api", "x", "-F", "title=@-", "-F", "body=@-"}, stdin: StdinField, sent: true},
		{name: "a secret's env file", args: []string{"secret", "set", "NAME", "--env-file", "secrets.env"}},
		{name: "a template of the repository", args: []string{"pr", "create", "--template", "pull_request_template.md"}},
		{name: "a gist's positional files", args: []string{"gist", "create", "note.md"}},
		{name: "a short option whose own value is F", args: []string{"gist", "create", "-dF", "note.md"}},
		{name: "a short cluster whose last letter is the option", args: []string{"pr", "create", "-dF", "body.md"}},
		{name: "an option past a double dash", args: []string{"repo", "clone", "invented-org/invented-repo", "--", "--body-file", "body.md"}},
		{name: "standard input past a double dash", args: []string{"repo", "clone", "invented-org/invented-repo", "--", "--input", "-"}},
		{name: "an option with no value at all", args: []string{"pr", "comment", "1", "--body-file"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readGhArgv(tc.args); !slices.Equal(got.sent.Files, tc.want) || got.sent.stdinUse != tc.stdin || got.sent.StdinSent() != tc.sent {
				t.Fatalf("readGhArgv(%q) read the files %v and standard input %v, sent %t; want %v and %v, sent %t",
					tc.args, got.sent.Files, got.sent.stdinUse, got.sent.StdinSent(), tc.want, tc.stdin, tc.sent)
			}
		})
	}
}

func TestTheFilesTheCallerParsedAreTheFilesRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	named := filepath.Join(dir, "named.md")
	unnamed := filepath.Join(dir, "unnamed.md")
	for _, path := range []string{named, unnamed} {
		if err := os.WriteFile(path, []byte("the box is at "+leakguardtest.RulesHost+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a file the argv never spells is read", func(t *testing.T) {
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
		_, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"pr", "create", "-dF", unnamed},
			Repo: "invented-org/invented-repo",
			Sent: &GhSent{Files: []GhFile{{Option: "--body-file", Path: unnamed}}},
		})
		if report := refusal(t, err); !strings.Contains(report.Error(), leakguardtest.RulesHostClass) {
			t.Fatalf("the refusal does not name the class: %v", report)
		}
	})
	t.Run("a caller that parsed no file reads none", func(t *testing.T) {
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
		if _, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"pr", "comment", "1", "--body-file", named},
			Repo: "invented-org/invented-repo",
			Sent: &GhSent{},
		}); err != nil {
			t.Fatalf("a call whose caller parsed no file: %v", err)
		}
	})
	t.Run("a caller that parsed nothing gets the table", func(t *testing.T) {
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
		_, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"pr", "comment", "1", "--body-file", named},
			Repo: "invented-org/invented-repo",
		})
		if report := refusal(t, err); !strings.Contains(report.Error(), leakguardtest.RulesHostClass) {
			t.Fatalf("the refusal does not name the class: %v", report)
		}
	})
}

func TestAShortClusterOutsideGhAPIIsNoField(t *testing.T) {
	t.Parallel()
	body := fieldFile(t, "notes=draft.md", "the "+leakguardtest.PairName+" and the "+leakguardtest.PairWord)
	args := []string{"pr", "create", "-dF", body}
	for _, record := range readGhArgv(args).records {
		if strings.HasPrefix(record.Label, "the gh call's field ") {
			t.Fatalf("readGhArgv(%q) made the field record %q", args, record.Label)
		}
	}
	err := ghFieldCall(t, GhRequest{Args: args, Sent: &GhSent{Files: []GhFile{{Option: "--body-file", Path: body}}}})
	reports(t, refusal(t, err).Lines, body+": "+leakguardtest.PairClass)
}

func TestGhAPIShortClusterQueryReadsOneLiteralAtATime(t *testing.T) {
	t.Parallel()
	apart := graphQLMutation("the "+leakguardtest.PairName+" notes", "a "+leakguardtest.PairWord+" aside")
	together := graphQLMutation("a clean title", "the "+leakguardtest.PairName+" and the "+leakguardtest.PairWord)
	refusedWhole(t, apart)
	for _, tc := range []struct {
		name string
		args func(query string) []string
	}{
		{"-iF query=", func(query string) []string { return []string{"api", "graphql", "-iF", "query=" + query} }},
		{"-iFquery=", func(query string) []string { return []string{"api", "graphql", "-iFquery=" + query} }},
		{"-if query=", func(query string) []string { return []string{"api", "graphql", "-if", "query=" + query} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleared(t, ghFieldCall(t, GhRequest{Args: tc.args(apart)}))
			err := ghFieldCall(t, GhRequest{Args: tc.args(together)})
			reports(t, refusal(t, err).Lines, "the gh call's field query, GraphQL string 3: "+leakguardtest.PairClass)
		})
	}
}

func TestGhAPIGraphQLStandardInputIsReadByTheFieldsThatTakeIt(t *testing.T) {
	t.Parallel()
	apart := graphQLMutation("the "+leakguardtest.PairName+" notes", "a "+leakguardtest.PairWord+" aside")
	escaped := graphQLMutation("the "+strings.Replace(leakguardtest.PairName, "l", `\u006c`, 1)+" and the "+leakguardtest.PairWord, "a clean body")
	refusedWhole(t, apart)
	if strings.Contains(escaped, leakguardtest.PairName) {
		t.Fatalf("the query %q spells the name in its own bytes, so it proves nothing", escaped)
	}
	const stdin = "the gh call's standard input"
	for _, tc := range []struct {
		name string
		sent *GhSent
	}{
		{"read out of the argv", nil},
		{"named by the caller's parse", stdinParse("--field", "body", StdinField)},
	} {
		t.Run("another field's input is text, "+tc.name, func(t *testing.T) {
			err := ghFieldCall(t, GhRequest{Args: []string{"api", "graphql", "-F", "body=@-"}, Stdin: strings.NewReader(apart), Sent: tc.sent})
			reports(t, refusal(t, err).Lines, stdin+": "+leakguardtest.PairClass)
		})
	}
	t.Run("a query and another field are read both ways", func(t *testing.T) {
		args := []string{"api", "graphql", "-F", "query=@-", "-F", "body=@-"}
		err := ghFieldCall(t, GhRequest{Args: args, Stdin: strings.NewReader(apart)})
		reports(t, refusal(t, err).Lines, stdin+": "+leakguardtest.PairClass)
		err = ghFieldCall(t, GhRequest{Args: args, Stdin: strings.NewReader(escaped)})
		reports(t, refusal(t, err).Lines, stdin+", GraphQL string 2: "+leakguardtest.PairClass)
	})
	t.Run("a query no option is known for", func(t *testing.T) {
		sent := stdinParse("--field", graphQLQuery, StdinField)
		sent.UsesStdin(StdinRequestBody)
		if sent.stdinUse != StdinUnknown || !sent.StdinSent() {
			t.Fatalf("the parse %+v names a use of standard input, or sends none, so this row proves nothing", sent)
		}
		call := func(query string) GhRequest {
			return GhRequest{Args: []string{"api", "graphql", "-F", "query=@-"}, Stdin: strings.NewReader(query), Sent: sent}
		}
		cleared(t, ghFieldCall(t, call(apart)))
		reports(t, refusal(t, ghFieldCall(t, call(escaped))).Lines, stdin+", GraphQL string 2: "+leakguardtest.PairClass)
	})
}

func TestGhStandardInputIsReadAsTheCommandUsesIt(t *testing.T) {
	t.Parallel()
	escaped := `{"body":"the ` + leakguardtest.PairName + ` and the \u006d` + leakguardtest.PairWord[1:] + `"}`
	if leakguardtest.PairWord[0] != 'm' || strings.Contains(escaped, leakguardtest.PairWord) {
		t.Fatalf("the document %q spells the word in its own bytes, so it proves nothing", escaped)
	}
	plain := "the " + leakguardtest.PairName + " and the " + leakguardtest.PairWord
	const stdin = "the gh call's standard input"
	for _, tc := range []struct {
		name   string
		args   []string
		use    StdinUse
		fields []string
	}{
		{"a field of gh workflow run past -R", []string{"-R", "invented-org/invented-repo", "workflow", "run", "w.yml", "-F", "x=@-"}, StdinField, []string{"x"}},
		{"gh pr create's -F", []string{"pr", "create", "-F", "-"}, StdinText, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if argv := readGhArgv(tc.args); argv.sent.stdinUse != tc.use || !slices.Equal(argv.sent.stdinFields, tc.fields) || argv.sent.Files != nil {
				t.Fatalf("readGhArgv(%q) read standard input as %v, by the fields %q, and the files %v; want %v, by %q, and no file", tc.args, argv.sent.stdinUse, argv.sent.stdinFields, argv.sent.Files, tc.use, tc.fields)
			}
			cleared(t, ghFieldCall(t, GhRequest{Args: tc.args, Stdin: strings.NewReader(escaped)}))
			reports(t, refusal(t, ghFieldCall(t, GhRequest{Args: tc.args, Stdin: strings.NewReader(plain)})).Lines, stdin+": "+leakguardtest.PairClass)
		})
	}
	t.Run("the same document of no known use is read decoded", func(t *testing.T) {
		err := ghFieldCall(t, GhRequest{Args: []string{"pr", "create", "-F", "-"}, Stdin: strings.NewReader(escaped), Sent: &GhSent{}})
		reports(t, refusal(t, err).Lines, stdin+", JSON .body: "+leakguardtest.PairClass)
	})
}

func TestGhLeafOptionTablesAreTheirHelps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		help string
		leaf *ghLeaf
	}{
		{"api.txt", &ghAPILeaf},
		{"workflow_run.txt", &ghWorkflowRunLeaf},
	} {
		t.Run(strings.Join(tc.leaf.path, " "), func(t *testing.T) {
			help, err := os.ReadFile(filepath.Join("..", "..", "cmd", "legion", "testdata", "gh-help", tc.help))
			if err != nil {
				t.Fatal(err)
			}
			long, short, options := map[string]bool{}, []byte{}, 0
			flags := false
			for line := range strings.Lines(string(help)) {
				line = strings.TrimSuffix(line, "\n")
				if line != "" && line[0] != ' ' {
					flags = line == "FLAGS" || line == "INHERITED FLAGS"
					continue
				}
				names, _, _ := strings.Cut(strings.TrimLeft(line, " "), "  ")
				words := strings.Fields(names)
				if !flags || len(words) == 0 || !strings.HasPrefix(words[0], "-") {
					continue
				}
				letter, hasShort := strings.CutSuffix(words[0], ",")
				if hasShort {
					words = words[1:]
				}
				options++
				if len(words) < 2 {
					continue
				}
				long[words[0]] = true
				if hasShort {
					short = append(short, strings.TrimPrefix(letter, "-")...)
				}
			}
			if options == 0 {
				t.Fatalf("%s lists no option under FLAGS or INHERITED FLAGS, so it was not read", tc.help)
			}
			if !maps.Equal(long, tc.leaf.long) {
				t.Errorf("the long options of %s that take a value are %q, and the table holds %q", tc.help, slices.Sorted(maps.Keys(long)), slices.Sorted(maps.Keys(tc.leaf.long)))
			}
			table := []byte(tc.leaf.short)
			slices.Sort(short)
			slices.Sort(table)
			if string(short) != string(table) {
				t.Errorf("the short options of %s that take a value are %q, and the table holds %q", tc.help, short, table)
			}
		})
	}
}

func TestAJsonBodysEscapesAreRead(t *testing.T) {
	t.Parallel()
	escaped := `{"body": "the box is at \u0061mber-kite.\u0073till-meadow.ts.\u006eet"}`
	if strings.Contains(escaped, leakguardtest.RulesHost) {
		t.Fatal("the fixture spells the host in the document's own bytes, so it proves nothing")
	}
	t.Run("gh api --input", func(t *testing.T) {
		body := filepath.Join(t.TempDir(), "request.json")
		if err := os.WriteFile(body, []byte(escaped), 0o600); err != nil {
			t.Fatal(err)
		}
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
		_, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "--method", "PATCH", "--input", body},
			Repo: "invented-org/invented-repo",
		})
		report := refusal(t, err)
		reports(t, report.Lines, body+", JSON .body: "+leakguardtest.RulesHostClass)
	})
	t.Run("the buffered standard input", func(t *testing.T) {
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), leakguardtest.Reading(0, "")), Public)
		_, err := guard.GhCall(bound(t), GhRequest{
			Args:  []string{"api", "repos/invented-org/invented-repo/pulls/1", "--method", "PATCH", "--input", "-"},
			Stdin: strings.NewReader(escaped),
			Repo:  "invented-org/invented-repo",
		})
		report := refusal(t, err)
		reports(t, report.Lines, "the gh call's standard input, JSON .body: "+leakguardtest.RulesHostClass)
	})
	t.Run("a JSON body naming nothing is cleared", func(t *testing.T) {
		body := filepath.Join(t.TempDir(), "request.json")
		if err := os.WriteFile(body, []byte(`{"body": "the box is in the other \u0072oom"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
		if _, err := guard.GhCall(bound(t), GhRequest{
			Args: []string{"api", "repos/invented-org/invented-repo/pulls/1", "--input", body},
			Repo: "invented-org/invented-repo",
		}); err != nil {
			t.Fatalf("a clean JSON body: %v", err)
		}
	})
}

func TestStandardInputPastTheBoundIsASetupFailure(t *testing.T) {
	t.Parallel()
	const size = maxGhFile + 4096
	whole := make([]byte, size)
	for i := range whole {
		whole[i] = 'a' + byte(i%26)
	}
	for _, tc := range []struct {
		name       string
		check      string
		visibility Visibility
		refused    bool
	}{
		{"a check that asks, to a public destination", leakguardtest.Reading(0, ""), Public, true},
		{"a check that asks, to a private destination", leakguardtest.Reading(0, ""), Private, true},
		{"a check that clears without asking, to a public destination", passes, Public, true},
		{"a check that clears without asking, to a private destination", passes, Private, false},
		{"no shared check, to a public destination", "", Public, true},
		{"no shared check, to a private destination", "", Private, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check, extra := "", []string{"PATH=" + t.TempDir()}
			if tc.check != "" {
				check, extra = leakguardtest.Write(t, t.TempDir(), tc.check), nil
			}
			stdin := bytes.NewReader(whole)
			answer, err := guardWith(t, check, tc.visibility, extra...).GhCall(bound(t), GhRequest{
				Args:  []string{"pr", "create", "--body-file", "-"},
				Stdin: stdin,
				Repo:  "invented-org/invented-repo",
			})
			if !tc.refused {
				if err != nil || answer.Stdin != nil || answer.Read != GhReadWhole {
					t.Fatalf("GhCall = %d bytes back, read %v, %v; want it cleared by the whole guard with its input unread", len(answer.Stdin), answer.Read, err)
				}
				if stdin.Len() != size {
					t.Errorf("the guard took %d bytes of the caller's input, want it whole for gh", size-stdin.Len())
				}
				return
			}
			failed := setupFailure(t, err)
			if !strings.Contains(failed.Error(), "standard input is longer than") {
				t.Fatalf("the failure is %q, want it to name the bound", failed)
			}
			if !answer.StdinRest || len(answer.Stdin) == 0 || len(answer.Stdin) > maxGhFile+1 {
				t.Fatalf("GhCall handed back %d bytes, the rest unread %t; want the bytes the guard read, at most %d, and the rest unread", len(answer.Stdin), answer.StdinRest, maxGhFile+1)
			}
			rest, err := io.ReadAll(stdin)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(append(slices.Clone(answer.Stdin), rest...), whole) {
				t.Errorf("the %d bytes the guard handed back and the %d it left unread are not the caller's input of %d bytes in order", len(answer.Stdin), len(rest), size)
			}
		})
	}
}
