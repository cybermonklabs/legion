package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func decodedFrames(t *testing.T, written string) []shimwire.Frame {
	t.Helper()
	var frames []shimwire.Frame
	for _, line := range strings.Split(strings.TrimSuffix(written, "\n"), "\n") {
		if line == "" {
			continue
		}
		frame, err := shimwire.Decode([]byte(line))
		if err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

// An actor's launcher takes SIGTERM as a drain to report: it sends launcher_drain on its actor
// link, whose daemon takes the actor's frames, and goes on serving the role the adoption named,
// which still answers a command; Run returns only when its context ends.
func TestTheActorLauncherReportsSIGTERMAsADrainAndKeepsItsRoles(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	caught := make(chan chan<- os.Signal, 1)
	released := make(chan struct{})
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		cfg.actorSignals = func(terms chan<- os.Signal) func() {
			caught <- terms
			return func() { close(released) }
		}
	})
	terms := testwait.Receive(t, "the actor launcher's catch of SIGTERM", caught)
	if hello := received(ctx, t, r.daemon.hellos, r.done, "the actor hello"); !hello.Actor {
		t.Fatalf("the first hello is %+v, want the actor hello", hello)
	}
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	role := received(ctx, t, r.daemon.roles, r.done, "the controller's connection")

	terms <- syscall.SIGTERM
	frame := received(ctx, t, r.daemon.actor, r.done, "the drain after SIGTERM")
	if drain, ok := frame.(shimwire.LauncherDrain); !ok || drain != (shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM}) {
		t.Fatalf("the actor link sent %#v after SIGTERM, want launcher_drain{reason: sigterm, activeTurns: 0}", frame)
	}
	if err := role.writer.WriteFrame(shimwire.LauncherRefreshGitHub{ID: "refresh-after-sigterm", GH: map[string]string{"acme/hosts.yml": "gh-after"}}); err != nil {
		t.Fatalf("the controller's connection after SIGTERM: %v", err)
	}
	for {
		frame := received(ctx, t, role.frames, r.done, "the controller's answer after SIGTERM")
		if frame == nil {
			t.Fatal("the controller's connection ended after SIGTERM: the launcher stopped its role")
		}
		if result, ok := frame.(shimwire.LauncherRefreshGitHubResult); ok {
			if !result.OK {
				t.Fatalf("the controller answered %+v after SIGTERM, want OK", result)
			}
			break
		}
	}
	select {
	case err := <-r.done:
		t.Fatalf("Run returned after SIGTERM: %v", err)
	default:
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
	select {
	case <-released:
	default:
		t.Error("Run returned and still catches SIGTERM")
	}
}

// A drain the actor link cannot send now is kept: while no connection is open, and while the open
// one's daemon does not take the actor's frames, it is not written. The next connection whose
// daemon takes them gets it once; a drain while such a connection is open goes out at once.
func TestAKeptDrainGoesOutOnTheNextActorConnectionWhoseDaemonTakesIt(t *testing.T) {
	t.Parallel()
	link := &poolLink{actor: true}
	drain := shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM, ActiveTurns: 2}
	if sent, err := link.sendDrain(drain); sent || err != nil {
		t.Fatalf("a drain with no connection open: sent %t, %v; want it kept", sent, err)
	}
	var older lockedBuffer
	olderWriter := shimwire.NewWriter(&older)
	link.attach(olderWriter, nil, false)
	if sent, err := link.sendDrain(drain); sent || err != nil {
		t.Fatalf("a drain on a connection whose daemon does not take it: sent %t, %v; want it kept", sent, err)
	}
	if older.Len() != 0 {
		t.Fatalf("a connection whose daemon does not take the actor's frames got %q", older.String())
	}
	link.detach(olderWriter)
	var newer lockedBuffer
	link.attach(shimwire.NewWriter(&newer), nil, true)
	if frames := decodedFrames(t, newer.String()); len(frames) != 1 || frames[0] != drain {
		t.Fatalf("the next connection whose daemon takes the actor's frames got %#v, want the kept drain once", frames)
	}
	var later lockedBuffer
	laterWriter := shimwire.NewWriter(&later)
	link.attach(laterWriter, nil, true)
	if later.Len() != 0 {
		t.Fatalf("the drain went out twice: a later connection got %q", later.String())
	}
	if sent, err := link.sendDrain(drain); !sent || err != nil {
		t.Fatalf("a drain on an open connection whose daemon takes it: sent %t, %v; want it sent", sent, err)
	}
	if frames := decodedFrames(t, later.String()); len(frames) != 1 || frames[0] != drain {
		t.Fatalf("the open connection got %#v, want the drain", frames)
	}
}

// The drain counts the roles whose agent run has a turn running, and stops none of them: the role
// whose turn runs keeps its child, whose process gets no SIGTERM in five times the role's stop
// grace. The controls are the role whose agent run has no turn running and the idle role, which
// the count leaves out.
func TestTheDrainCountsTheRolesWhoseTurnRunsAndLeavesThemRunning(t *testing.T) {
	t.Parallel()
	termed := filepath.Join(t.TempDir(), "termed")
	trap := exec.Command("/bin/sh", "-c", `trap 'echo term > "$1"; exit 0' TERM; while :; do sleep 0.05; done`, "sh", termed)
	if err := trap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = trap.Process.Kill()
		_ = trap.Wait()
	})
	const grace = 200 * time.Millisecond
	turning := &manager{role: "architect", cfg: Config{StopGrace: grace}}
	turningChild := &child{generation: 3, pid: trap.Process.Pid, agentRun: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1", Turn: "turn-1"}}
	turning.child = turningChild
	between := &manager{role: "reviewer", cfg: Config{StopGrace: grace}}
	between.child = &child{generation: 2, agentRun: &shimwire.LauncherAgent{Session: "ses-2", Conversation: "ses-2"}}
	idle := &manager{role: "tester", cfg: Config{StopGrace: grace}}
	var written lockedBuffer
	link := &poolLink{actor: true}
	link.attach(shimwire.NewWriter(&written), nil, true)
	d := &drainer{link: link, logf: t.Logf}
	d.setManagers([]*manager{turning, between, idle})
	terms := make(chan os.Signal, 1)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := d.serve(ctx, terms)
	terms <- syscall.SIGTERM
	testwait.Eventually(t, "the drain on the actor link", func() bool { return written.Len() > 0 })
	<-time.After(5 * grace)
	cancel()
	<-done
	want := shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM, ActiveTurns: 1}
	if frames := decodedFrames(t, written.String()); len(frames) != 1 || frames[0] != want {
		t.Fatalf("the drain is %#v, want %#v: one role's turn runs", frames, want)
	}
	turning.mu.Lock()
	kept := turning.child == turningChild && turningChild.generation == 3
	turning.mu.Unlock()
	alive := syscall.Kill(trap.Process.Pid, 0) == nil
	_, err := os.Stat(termed)
	if !kept || !alive || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("five stop graces after the drain, the role keeps its child %t, the child's process (pid %d) runs %t, and it got no SIGTERM %t; want all three",
			kept, trap.Process.Pid, alive, errors.Is(err, os.ErrNotExist))
	}
}
