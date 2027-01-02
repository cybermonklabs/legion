package agentrun_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func shellText(output string, exit *int, ended string) string {
	if exit != nil {
		ended += fmt.Sprint(" ", *exit)
	}
	return fmt.Sprintf("%s, %q", ended, output)
}

func (v *viewer) asksShell(message, command string) string {
	v.r.t.Helper()
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": legionacp.MethodShell, "params": map[string]any{
		"sessionId": v.r.opened, "command": command, "_meta": map[string]any{legionacp.KeyDeliveryID: message},
	}})
	return fmt.Sprint(v.asked)
}

func (v *viewer) ranShell(asked, want string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	if refusal := v.refused[asked]; refusal != nil {
		if got := fmt.Sprintf("%d %v", refusal.Code, refusal.Data); !strings.Contains(got, want) {
			v.r.t.Fatalf("the command was refused with %s, want %s", got, want)
		}
		return
	}
	if string(v.answers[asked]) != want {
		v.r.t.Fatalf("the command got the answer %s, want %s", v.answers[asked], want)
	}
}

func prints(output string, err error) func(context.Context, string, io.Writer) error {
	return func(_ context.Context, _ string, to io.Writer) error {
		_, _ = io.WriteString(to, output)
		return err
	}
}

func untilEnded(output string) func(context.Context, string, io.Writer) error {
	return func(ctx context.Context, _ string, to io.Writer) error {
		_, _ = io.WriteString(to, output)
		<-ctx.Done()
		return ctx.Err()
	}
}

func untilLeft(output string) func(context.Context, string, io.Writer) error {
	return func(ctx context.Context, line string, to io.Writer) error {
		return fmt.Errorf("%w after %w", agentrun.ErrEndUnknown, untilEnded(output)(ctx, line, to))
	}
}

func TestACommandRunsOnceInTheAgentsDirectoryAlsoDuringATurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.settings.Environment = append(r.settings.Environment, "BASH_ENV=/startup", "ENV=/startup", "KEPT=1")
		r.launch()
		r.agent.Play = (*agentruntest.Turn).Hold
		r.turn("m-1", "Do it.")
		print := make(chan struct{})
		r.host.shell = func(_ context.Context, _ string, to io.Writer) error {
			saved, err := os.ReadFile(filepath.Join(r.dir, "shell.jsonl"))
			if err != nil || !strings.Contains(string(saved), `"m-2"`) {
				t.Errorf("the command started before its ID was on the disk: %s (%v)", saved, err)
			}
			<-print
			_, _ = io.WriteString(to, "On branch main\n")
			return nil
		}
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		first, again := writer.asksShell("m-2", "git status"), writer.asksShell("m-2", "git status")
		busy := writer.asksShell("m-3", "ls")
		writer.ranShell(busy, legionacp.ReasonShellBusy)
		watcher.wants(`m-2 runs "git status" by ` + ana)
		close(print)
		answer := `{"output":"On branch main","exitCode":0,"ended":"exit"}`
		writer.ranShell(first, answer)
		writer.ranShell(again, answer)
		writer.ranShell(writer.asksShell("m-2", "git status"), answer)
		watcher.wants(`m-2 runs "git status" by `+ana, `m-2 ran "git status" by `+ana+`: exit 0, "On branch main"`)
		ran := r.host.ran("/bin/bash")
		if len(ran) != 1 || ran[0].Argv[len(ran[0].Argv)-1] != "git status" || ran[0].Directory != r.settings.Directory || !ran[0].InHome {
			t.Fatalf("the launcher ran %+v, want one git status in %s, in the home of the agent", ran, r.settings.Directory)
		}
		if installed := r.host.ran("--target"); len(installed) != 1 || installed[0].InHome {
			t.Errorf("the launcher ran %+v, want one installer of skills, in a home of its own", installed)
		}
		both := append(slices.Clone(ran[0].Argv[:len(ran[0].Argv)-1]), "echo out; echo err >&2; exit 3")
		said, err := exec.Command(both[0], both[1:]...).Output()
		if exit := new(exec.ExitError); !errors.As(err, &exit) || exit.ExitCode() != 3 || string(said) != "out\nerr\n" {
			t.Errorf("a command printed %q and ended with %v, want both of its outputs and the code 3", said, err)
		}
		for _, variable := range ran[0].Environment {
			if strings.HasPrefix(variable, "BASH_ENV=") || strings.HasPrefix(variable, "ENV=") {
				t.Errorf("the command has %s, so a file runs before it", variable)
			}
		}
		if !slices.Contains(ran[0].Environment, "KEPT=1") {
			t.Errorf("the command has the environment %q, want the agent's", ran[0].Environment)
		}
		if got := r.prompts(); len(got) != 1 {
			t.Fatalf("the program got the prompts %q, want the one from before the command", got)
		}
	})
}

func TestHowACommandEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		shell func(context.Context, string, io.Writer) error
		after time.Duration
		end   bool
		want  string
	}{
		"with a code":             {prints("no\n", &agentrun.ExitError{Code: 3, Err: errors.New("exit 3")}), 0, false, `{"output":"no","exitCode":3,"ended":"exit"}`},
		"at the limit":            {untilEnded("a\n"), 120 * time.Second, false, `{"output":"a","ended":"limit"}`},
		"not at the limit":        {untilLeft("a\n"), 120 * time.Second, false, `{"output":"a","ended":"unknown"}`},
		"with the agent":          {untilEnded("a\n"), time.Second, true, `{"output":"a","ended":"closing"}`},
		"before it started":       {prints("", errors.New("no bash")), 0, false, `{"output":"","ended":"unknown"}`},
		"after more than fits":    {prints(strings.Repeat("é", 9_000), nil), 0, false, `{"output":"` + strings.Repeat("é", 8_000) + `","exitCode":0,"ended":"exit"}`},
		"after far more":          {prints(strings.Repeat("a", 1<<20), nil), 0, false, `{"output":"` + strings.Repeat("a", 8_000) + `","exitCode":0,"ended":"exit"}`},
		"after unseen characters": {prints(strings.Repeat("\x00", 32_000)+"late", nil), 0, false, `{"output":"","exitCode":0,"ended":"exit"}`},
		"after control sequences": {prints("a\x1b[1m\tb\r\nc\x00 \n\n", nil), 0, false, `{"output":"a[1m\tb\nc","exitCode":0,"ended":"exit"}`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.host.shell = tc.shell
				writer := r.viewAs(ana, "write")
				asked := writer.asksShell("m-1", "make")
				if tc.after > 0 {
					pass(tc.after - time.Millisecond)
					writer.mu.Lock()
					early := writer.answers[asked]
					writer.mu.Unlock()
					if early != nil {
						t.Fatalf("the command ended early with %s", early)
					}
					pass(time.Millisecond)
				}
				if tc.end {
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
				}
				writer.ranShell(asked, tc.want)
			})
		})
	}
}

func TestTheAgentReadsACommandAtItsNextTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		writer := r.viewAs(ana, "write")
		r.host.shell = prints("```\n", nil)
		writer.asksShell("m-1", "cat notes")
		r.host.shell = prints("", &agentrun.ExitError{Code: 2, Err: errors.New("exit 2")})
		writer.asksShell("m-2", "false")
		r.host.shell = prints(strings.Repeat("y", 9_000), nil)
		writer.asksShell("m-6", "yes")
		pass(time.Hour)
		wantPrompts(t, r)
		writer.prompt("m-3", "/compact")
		failed := false
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasSuffix(turn.Text(), "Go on.") && !failed {
				failed = true
				return agentruntest.Outcome{Error: &acp.RequestError{Code: -32603, Message: "no"}}.WithoutRow()
			}
			turn.Show()
			return agentruntest.Outcome{}
		}
		writer.prompt("m-4", "Go on.")
		pass(time.Hour)
		writer.prompt("m-5", "And now?")
		pass(time.Second)
		wantPrompts(t, r, "/compact", "Go on.", "This is a new try.", "Go on.", "And now?")
		got := r.prompts()
		if got[0] != "/compact" {
			t.Errorf("the command of the program came with more words: %q", got[0])
		}
		for _, prompt := range got[1:3] {
			for _, part := range []string{"!cat notes\n\n````\n```\n````", "!false\n\nThe command printed nothing.\n\nThe command ended with exit status 2.", "y\n```\n\nThe output was cut at 8000 characters."} {
				if !strings.Contains(prompt, part) {
					t.Errorf("the prompt %q does not tell %q", prompt, part)
				}
			}
		}
		if got[3] != "Go on." || got[4] != "And now?" {
			t.Errorf("the agent read the commands again: %q", got[3:])
		}
		for _, line := range writer.lines {
			if strings.HasPrefix(line, "in from") && strings.Contains(line, "!cat") {
				t.Errorf("the clients see the commands as words of the person: %s", line)
			}
		}
	})
}

func TestACommandThatRanInACrashHasNoKnownEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m-0", "Begin.").next()
		pass(time.Second)
		r.host.shell = untilEnded("half\n")
		r.viewAs(ana, "write").asksShell("m-1", "make release")
		crashed := filepath.Join(r.dir, "crashed")
		saved, err := os.ReadFile(filepath.Join(r.dir, "shell.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(crashed, saved, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(crashed, filepath.Join(r.dir, "shell.jsonl")); err != nil {
			t.Fatal(err)
		}
		ended := `m-1 ran "make release" by ` + ana + `: unknown, ""`
		for range 2 {
			r.launch()
			writer := r.viewAs(ana, "write")
			if got := writer.earlier(); ended != "" && !slices.Contains(got, ended) {
				t.Fatalf("after the new start the clients have the lines %q, want %s", got, ended)
			} else if ended == "" && slices.ContainsFunc(got, func(line string) bool { return strings.HasPrefix(line, "m-1") }) {
				t.Fatalf("the second new start tells of the command again: %q", got)
			}
			writer.ranShell(writer.asksShell("m-1", "make release"), `{"output":"","ended":"unknown"}`)
			if err := r.end(); err != nil {
				t.Fatal(err)
			}
			ended = ""
		}
		if ran := r.host.ran("/bin/bash"); len(ran) != 1 {
			t.Fatalf("the command ran %d times", len(ran))
		}
		r.launch()
		r.viewAs(ana, "write").prompt("m-2", "Go on.")
		pass(time.Second)
		if got := r.prompts(); len(got) != 2 || !strings.Contains(got[1], "How the command ended is not known") {
			t.Fatalf("the program got %q, want that the end of the command is not known", got)
		}
	})
}

func TestNoCommandStartsWhileTurnAdmissionIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ran = `{"output":"ok","exitCode":0,"ended":"exit"}`
		r := start(t)
		r.host.shell = prints("ok\n", nil)
		writer := r.viewAs(ana, "write")
		writer.ranShell(writer.asksShell("m-1", "true"), ran)
		closeAdmission(t, r)
		wantAdmissionClosed(t, writer, writer.asksShell("m-2", "true"))
		inputCame(t, r)
		writer.ranShell(writer.asksShell("m-1", "true"), ran)
		if got := r.host.ran("/bin/bash"); len(got) != 1 {
			t.Fatalf("%d commands ran, want the one from before the close", len(got))
		}
		openAdmission(t, r)
		writer.ranShell(writer.asksShell("m-2", "true"), ran)
	})
}

func TestAMessageThatCarriedACommandKeepsItsWriter(t *testing.T) {
	for name, joins := range map[string]bool{"with a block for each": false, "in one text with it": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if joins {
					r.joinsTexts()
				}
				r.launch()
				r.host.shell = prints("ok\n", nil)
				writer := r.viewAs(ana, "write")
				writer.asksShell("m-1", "true")
				writer.prompt("m-2", "Do it.")
				pass(time.Second)
				writer.saw("m-2: Do it., by "+ana, "m-2 is saved")
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				if got, want := r.viewAs(ana, "write").earlier(), "in from "+ana+": Do it."; !slices.Contains(got, want) {
					t.Errorf("after a new start the clients have %q, want %q", got, want)
				}
			})
		})
	}
}

func TestAnotherConversationDoesNotReadOfACommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.host.shell = prints("ok\n", nil)
		r.viewAs(ana, "write").asksShell("m-1", "true")
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.opened = ""
		r.launch()
		r.viewAs(ana, "write").prompt("m-2", "Do it.")
		wantTexts(t, r, "Do it.")
	})
}

func TestAMessageThatCarriedACommandGoesInOnceOverARestart(t *testing.T) {
	for name, joins := range map[string]bool{"with a block for each": false, "in one text with it": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if joins {
					r.joinsTexts()
				}
				r.launch()
				writer := r.viewAs(ana, "write")
				r.host.shell = prints("ok\n", nil)
				writer.asksShell("m-1", "true")
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if !strings.Contains(turn.Text(), "Do it.") {
						return turn.Reply("OK")
					}
					time.Sleep(10 * time.Millisecond)
					turn.Show()
					return turn.Hold()
				}
				writer.prompt("m-2", "Do it.")
				pass(50 * time.Millisecond)
				r.dies()
				pass(time.Minute)
				writer = r.viewAs(ana, "write")
				writer.ended(writer.prompt("m-2", "Do it."), `{"stopReason":"_interrupted"}`)
				if got := r.prompts(); len(got) != 2 || strings.Contains(got[1], "Do it.") || strings.Contains(got[1], "!true") {
					t.Fatalf("the program got %q, want m-2 and the command once, and then the interrupted work", got)
				}
				wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
				pass(time.Second)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				said := r.view("watch").earlier()
				for _, line := range said {
					if strings.HasPrefix(line, "in from "+ana) && strings.Contains(line, "!true") {
						t.Errorf("after a new start the command stands as the person's own words: %s", line)
					}
				}
				if !slices.Contains(said, "in from "+ana+": Do it.") {
					t.Errorf("after a new start the clients have %q, want the person's message", said)
				}
			})
		})
	}
}

func TestAMessageThatCarriedACommandAndIsFoundLateTellsItOnce(t *testing.T) {
	for name, dies := range map[string]bool{"in the same run": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.host.shell = prints("ok\n", nil)
				var late *agentruntest.Turn
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if strings.Contains(turn.Text(), "Do it.") {
						late = turn
						return agentruntest.Overloaded().WithoutRow()
					}
					return turn.Reply("OK")
				}
				r.launch()
				writer := r.viewAs(ana, "write")
				writer.asksShell("m-1", "true")
				writer.ended(writer.prompt("m-2", "Do it."), `{"stopReason":"_failed"}`)
				if dies {
					r.crash()
				}
				late.Show()
				if dies {
					r.launch()
					writer = r.viewAs(ana, "write")
					if got, want := writer.earlier(), "in from "+ana+": Do it."; !slices.Contains(got, want) {
						t.Errorf("after the new start the clients have %q, want %q", got, want)
					}
				}
				pass(time.Minute)
				writer.ended(writer.prompt("m-3", "Go on."), `{"stopReason":"end_turn"}`)
				if got := r.prompts(); len(got) != 2 || !strings.Contains(got[0], "!true") || got[1] != "Go on." {
					t.Fatalf("the program got %q, want the command with m-2 only", got)
				}
			})
		})
	}
}

func TestACommandThatCannotBeSavedDoesNotRun(t *testing.T) {
	apart := filepath.Join(t.TempDir(), "apart")
	if err := os.WriteFile(apart, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, stands := range map[string]func(file string) error{
		"beside a directory": func(file string) error { return os.Mkdir(file, 0o700) },
		"beside a symlink":   func(file string) error { return os.Symlink(apart, file) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				file := filepath.Join(r.dir, "shell.jsonl")
				if err := stands(file); err != nil {
					t.Fatal(err)
				}
				r.host.shell = prints("ok\n", nil)
				writer := r.viewAs(ana, "write")
				writer.ranShell(writer.asksShell("m-1", "true"), "-32603")
				if ran := r.host.ran("/bin/bash"); len(ran) != 0 {
					t.Fatalf("the launcher ran %+v and has no record of it", ran)
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				writer.ranShell(writer.asksShell("m-1", "true"), `{"output":"ok","exitCode":0,"ended":"exit"}`)
			})
		})
	}
}
