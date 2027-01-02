package agentrun_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestSocketSaysNotOpenUntilTheConversationIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.gate = make(chan struct{})
		r.launch()
		conversation := r.follow("")
		if _, notOpen := conversation.next().(launcherwire.ConversationNotOpen); !notOpen {
			t.Fatal("the conversation is not open, and the socket does not say so")
		}
		wantRefused(t, r.turn("m1", "Do it.").next(), launcherwire.RefusalNotOpen)
		close(r.host.gate)
		open, ok := conversation.next().(launcherwire.ConversationOpen)
		if !ok || open.Conversation == "" || open.Conversation != r.daemon.last().Conversation || open.Cwd != r.settings.Directory {
			t.Fatalf("got the line %+v, want the open conversation %+v", open, r.daemon.last())
		}
		if identity := r.identity(); identity.Session != open.Conversation || identity.Issue != "LEG-7" || identity.Role != "architect" || identity.Saved != r.settings.Saved {
			t.Fatalf("got the identity %+v", identity)
		}
	})
}

func TestSkillsComeBeforeTheProgram(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		want := []string{"/opt/legion/bin/activate-role", "--role", "implementer", "--host", "claude", "--target", r.agent.ConfigDir + "/skills"}
		if got := r.host.commands[0].Argv; !slices.Equal(got, want) {
			t.Fatalf("the first command is %q, want %q", got, want)
		}
	})
}

func TestAProgramThatHasTheSkillsOfItsRoleStartsWithoutAnInstaller(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.settings.SkillInstaller = ""
		r.launch()
		if r.daemon.last().Conversation == "" {
			t.Fatal("the program opened no conversation")
		}
		if first := r.host.commands[0].Argv; !slices.Equal(first, []string{"claude-agent-acp"}) {
			t.Fatalf("the first command is %q, want the program", first)
		}
	})
}

func TestProgramDoesNotStartWithoutItsSkills(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.fail = errors.New("exit status 1: no such role")
		r.launch()
		if err := r.over(); !errors.Is(err, r.host.fail) {
			t.Fatalf("the runner returned %v, want the reason of the installer", err)
		}
		if r.host.process != nil {
			t.Fatal("the program started without the skills of its role")
		}
		if len(r.daemon.states) != 0 {
			t.Fatalf("the daemon heard of the states %+v of an agent that did not start", r.daemon.states)
		}
	})
}

func TestConversationThatTheProgramDoesNotKnowIsAnErrorOfItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.opened = "00000000-0000-4000-8000-000000000000"
		r.launch()
		if err := r.over(); !errors.Is(err, agentrun.ErrConversationGone) {
			t.Fatalf("the runner returned %v, want ErrConversationGone", err)
		}
		for _, request := range r.agent.Requests() {
			if request.Method == acp.AgentMethodSessionNew {
				t.Fatal("the runner opened a new conversation in the place of the lost one")
			}
		}
	})
}

func TestOrderWithoutAConversationOpensANewOne(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]bool{"after an interrupted turn": false, "after a failed turn": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch runs++; {
					case runs == 1 && fails:
						return agentruntest.Overloaded()
					case runs == 1:
						turn.Announce("a call of the old conversation")
						return turn.Hold()
					case runs == 2:
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				old := r.opened
				r.crash()
				r.opened = ""
				r.launch()
				if r.opened == old || r.opened == "" {
					t.Fatalf("the runner is in the conversation %q after the order for a new one, and was in %q", r.opened, old)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				if answer, started := r.turn("m2", "Something else.").within(time.Second).(launcherwire.TurnStarted); !started {
					t.Fatalf("a message in the new conversation got the answer %+v, want that it started: the work of the old conversation is not owed here", answer)
				}
				r.crash()
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "Something else.", "was interrupted")
				if prompt := r.prompts()[2]; strings.Contains(prompt, "a call of the old conversation") {
					t.Fatalf("the prompt in the new conversation is %q", prompt)
				}
			})
		})
	}
}

func TestOrderToEndTheAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.last = make(chan struct{})
		release := sync.OnceFunc(func() { close(r.host.last) })
		defer release()
		r.daemon.dispatchAway(true)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(report())
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.stop()
		synctest.Wait()
		wantRefused(t, r.turn("m2", "And this.").next(), launcherwire.RefusalClosing)
		select {
		case err := <-r.ended:
			t.Fatalf("the runner returned %v while a process of the program was left", err)
		default:
		}
		r.daemon.dispatchAway(false)
		release()
		if err := r.over(); err != nil {
			t.Fatalf("the runner returned %v after the order to end", err)
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		if len(r.daemon.reports) == 0 {
			t.Fatal("the saved report was not sent at the end of the agent")
		}
	})
}

func TestEndOfTheProgramEndsTheRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		wantPrompts(t, r, "Do it.")
	})
}

func TestSecondLauncherLeavesTheFirstOneAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.settings.Run = "g1"
	r.settings.Socket = socketPath(t)
	first, err := net.Listen("unix", r.settings.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	kept, err := journal.Open(r.settings.Journal, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = kept.Close() }()

	if err := agentrun.Run(t.Context(), r.settings, r.program(), r.host, r.daemon, r.daemon); !errors.Is(err, journal.ErrInUse) {
		t.Fatalf("a second launcher of the agent returned %v, want ErrInUse", err)
	}
	if len(r.host.commands) != 0 || len(r.daemon.states) != 0 {
		t.Fatalf("a second launcher ran %+v and told the daemon %+v", r.host.commands, r.daemon.states)
	}
	conn, err := net.Dial("unix", r.settings.Socket)
	if err != nil {
		t.Fatalf("a second launcher took the socket of the first one, so the agent reaches nobody: %v", err)
	}
	_ = conn.Close()
}

func TestARunIsRefusedWhereTheDirectoryOfItsSocketIsASymlink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.settings.Run = "g1"
	r.settings.Socket = socketPath(t)
	if err := os.WriteFile(r.settings.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(r.dir, "link")
	if err := os.Symlink(filepath.Dir(r.settings.Socket), link); err != nil {
		t.Fatal(err)
	}
	program, there := r.program(), r.settings.Socket
	r.settings.Socket = filepath.Join(link, "agent.sock")
	ctx, end := context.WithTimeout(t.Context(), 10*time.Second)
	defer end()
	if err := agentrun.Run(ctx, r.settings, program, r.host, r.daemon, r.daemon); err == nil || !strings.Contains(err.Error(), link+" is a symlink") {
		t.Errorf("the run returned %v, want a refusal that names the symlink %s", err, link)
	}
	if info, err := os.Lstat(there); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the file behind the symlink: %v, %v, want it as it was", info, err)
	}
}

func TestJournalIsFreeAfterAFailedStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.fail = errors.New("no skills")
		r.launch()
		if err := r.over(); err == nil {
			t.Fatal("the runner returned no error without its skills")
		}
		r.host.fail = nil
		r.launch()
		if r.opened == "" {
			t.Fatalf("the agent does not start again after a failed start: %v", r.over())
		}
	})
}

func TestChangeWithoutTheSyncOfItsDirectoryIsDoneOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var log logged
		r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "m1" {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.watch = func() { _ = os.Chmod(r.settings.Journal, 0o300) }
		t.Cleanup(func() { _ = os.Chmod(r.settings.Journal, 0o700) })
		r.launch()
		if directory, err := os.Open(r.settings.Journal); err == nil {
			_ = directory.Close()
			t.Skip("this user can read each directory, so the sync of the journal's directory cannot fail here")
		}
		if r.opened == "" {
			t.Fatalf("the runner took a change that is on the disk for a failed one, and the agent does not start: %v", r.over())
		}
		r.turn("m1", "m1").next()
		if answer, busy := r.turn("m2", "m2").next().(launcherwire.TurnBusy); !busy {
			t.Fatalf("the answer busy is on the disk, and the plugin got %+v", answer)
		}
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		r.turn("m3", "m3").next()
		pass(time.Second)
		r.turn("m2", "m2").next()
		pass(time.Hour)
		if prompts := r.prompts(); !slices.Equal(prompts, []string{"m1", "m3", "m2"}) {
			t.Fatalf("each turn is on the disk once, and the program got the prompts %q", prompts)
		}
		wantReasons(t, r, launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(log.String(), "only the sync of its directory failed") {
			t.Fatalf("the log does not say that a sync failed:\n%s", log.String())
		}
	})
}
