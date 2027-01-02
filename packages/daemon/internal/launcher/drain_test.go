package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
		if err := os.WriteFile(filepath.Join(cfg.ActorMetadata, actorActivationFile), []byte("act-7f3a-1\n"), 0o400); err != nil {
			t.Fatal(err)
		}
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
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")

	terms <- syscall.SIGTERM
	frame := received(ctx, t, r.daemon.actor, r.done, "the drain after SIGTERM")
	drain, ok := frame.(shimwire.LauncherDrain)
	if !ok || drain.ID == "" || drain.Reason != shimwire.LauncherDrainSIGTERM || drain.ActiveTurns != 0 || drain.ActivationUID != "act-7f3a-1" {
		t.Fatalf("the actor link sent %#v after SIGTERM, want launcher_drain{id, reason: sigterm, activeTurns: 0, activationUid: act-7f3a-1}: the activation in the actor's SystemInfo directory", frame)
	}
	// The daemon's answer that it has the notice is a frame the actor link takes: the link stays up
	// and answers the next request on the same connection.
	if err := link.writer.WriteFrame(shimwire.LauncherDrainTaken{ID: drain.ID}); err != nil {
		t.Fatalf("the daemon's launcher_drain_taken: %v", err)
	}
	if err := link.writer.WriteFrame(shimwire.LauncherSavedList{ID: "list-after-taken"}); err != nil {
		t.Fatalf("the daemon's launcher_saved_list: %v", err)
	}
	if result, ok := received(ctx, t, r.daemon.actor, r.done, "the saved list after launcher_drain_taken").(shimwire.LauncherSavedListResult); !ok || result.ID != "list-after-taken" {
		t.Fatalf("after launcher_drain_taken the actor link answered %#v, want the saved list on the same connection", result)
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

// An actor's launcher catches the SIGTERM the kubelet sends its process, with no test hook, and
// reports it as a drain. The test holds a catch of its own, so a launcher that does not catch the
// signal leaves the test process running and the test fails for want of the drain. It runs alone,
// since the signal goes to every catch in the test process.
func TestTheActorLauncherCatchesTheProcesssSIGTERMAsADrain(t *testing.T) {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, nil)
	if hello := received(ctx, t, r.daemon.hellos, r.done, "the actor hello"); !hello.Actor {
		t.Fatalf("the first hello is %+v, want the actor hello", hello)
	}
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	received(ctx, t, r.daemon.links, r.done, "the actor link")

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the test's own catch of SIGTERM", guard)
	waiting, stopWaiting := context.WithTimeout(ctx, 10*time.Second)
	defer stopWaiting()
	frame := received(waiting, t, r.daemon.actor, r.done, "the drain after the process's SIGTERM")
	if drain, ok := frame.(shimwire.LauncherDrain); !ok || drain.ID == "" || drain.Reason != shimwire.LauncherDrainSIGTERM {
		t.Fatalf("the actor link sent %#v after the process's SIGTERM, want launcher_drain{reason: sigterm}", frame)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// A drain notice is kept until the daemon says it has it (launcher_drain_taken of its ID): while no
// connection is open, and while the open one's daemon does not take the actor's frames, it is not
// written; each connection whose daemon takes them gets it, the same notice each time, until the
// daemon answers; an answer naming another notice forgets nothing; after the answer no connection
// gets it. The control: a link that forgets the notice once it is written gives the second
// connection nothing, and the test fails there.
func TestAKeptDrainGoesOutOnEachActorConnectionUntilTheDaemonHasIt(t *testing.T) {
	t.Parallel()
	link := &poolLink{actor: true}
	kept, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM)
	if sent || err != nil || kept.ID == "" {
		t.Fatalf("a drain with no connection open: %+v, sent %t, %v; want a notice with an id, kept", kept, sent, err)
	}
	var older lockedBuffer
	olderWriter := shimwire.NewWriter(&older)
	link.attach(olderWriter, nil, false)
	if again, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM); sent || err != nil || again.ID != kept.ID {
		t.Fatalf("a drain on a connection whose daemon does not take it: %+v, sent %t, %v; want the kept notice %s, kept", again, sent, err, kept.ID)
	}
	if older.Len() != 0 {
		t.Fatalf("a connection whose daemon does not take the actor's frames got %q", older.String())
	}
	link.detach(olderWriter)
	for _, connection := range []string{"the first", "the second"} {
		var newer lockedBuffer
		newerWriter := shimwire.NewWriter(&newer)
		link.attach(newerWriter, nil, true)
		if frames := decodedFrames(t, newer.String()); len(frames) != 1 || frames[0] != kept {
			t.Fatalf("%s connection whose daemon takes the actor's frames, before the daemon said it has the notice, got %#v, want the kept notice %#v",
				connection, frames, kept)
		}
		link.detach(newerWriter)
	}
	if link.drainTaken("drain-of-another") {
		t.Fatal("an answer naming another notice forgot the kept one")
	}
	if !link.drainTaken(kept.ID) {
		t.Fatalf("the daemon's answer for %s did not forget the kept notice", kept.ID)
	}
	var later lockedBuffer
	link.attach(shimwire.NewWriter(&later), nil, true)
	if later.Len() != 0 {
		t.Fatalf("the notice the daemon has went out again: a later connection got %q", later.String())
	}
	next, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM)
	if !sent || err != nil || next.ID == kept.ID {
		t.Fatalf("a drain on an open connection after the last one was taken: %+v, sent %t, %v; want a new notice, sent", next, sent, err)
	}
	if frames := decodedFrames(t, later.String()); len(frames) != 1 || frames[0] != next {
		t.Fatalf("the open connection got %#v, want the new notice", frames)
	}
}

// A kept drain notice goes out only in the activation its SIGTERM came in. Agent Substrate writes a
// new activation UID at each resume while PID 1 runs, and stops only the signaled activation; a
// notice from activation A sent in activation B would tell the daemon that a running actor is
// stopping. So the notice names its activation; while the actor runs that activation, each
// connection gets it; once the actor runs another, the next connection gets nothing and the notice is
// gone; a SIGTERM in the new activation makes a new notice naming it, and a SIGTERM there while a
// stale notice is still kept makes a new notice too. The controls are the connection in the same
// activation, which gets the notice, and the link whose activation cannot be read, which keeps it. A
// link that never compares activations sends the stale notice to the connection in B, and the test
// fails there.
func TestAKeptDrainIsSentOnlyInTheActivationItsSIGTERMCameIn(t *testing.T) {
	t.Parallel()
	var activation atomic.Value
	activation.Store("act-a")
	link := &poolLink{actor: true, activation: func() (string, error) { return activation.Load().(string), nil }}
	kept, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM)
	if sent || err != nil || kept.ActivationUID != "act-a" {
		t.Fatalf("a drain with no connection open in activation act-a: %+v, sent %t, %v; want a kept notice naming act-a", kept, sent, err)
	}
	var same lockedBuffer
	sameWriter := shimwire.NewWriter(&same)
	link.attach(sameWriter, nil, true)
	if frames := decodedFrames(t, same.String()); len(frames) != 1 || frames[0] != kept {
		t.Fatalf("a connection in the notice's activation got %#v, want the kept notice %#v", frames, kept)
	}
	link.detach(sameWriter)

	activation.Store("act-b")
	var resumed lockedBuffer
	resumedWriter := shimwire.NewWriter(&resumed)
	link.attach(resumedWriter, nil, true)
	if resumed.Len() != 0 {
		t.Fatalf("a connection in activation act-b got %q: the notice of act-a went out after a resume", resumed.String())
	}
	if link.drainTaken(kept.ID) {
		t.Fatalf("the notice %s of act-a is still kept in activation act-b", kept.ID)
	}
	next, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM)
	if !sent || err != nil || next.ID == kept.ID || next.ActivationUID != "act-b" {
		t.Fatalf("a SIGTERM in activation act-b: %+v, sent %t, %v; want a new notice naming act-b, sent", next, sent, err)
	}
	if frames := decodedFrames(t, resumed.String()); len(frames) != 1 || frames[0] != next {
		t.Fatalf("the connection in act-b got %#v, want the new notice %#v", frames, next)
	}
	link.detach(resumedWriter)

	activation.Store("act-c")
	last, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM)
	if sent || err != nil || last.ID == next.ID || last.ActivationUID != "act-c" {
		t.Fatalf("a SIGTERM in activation act-c while the notice of act-b is kept: %+v, sent %t, %v; want a new kept notice naming act-c", last, sent, err)
	}

	unread := &poolLink{actor: true, activation: func() (string, error) { return "act-a", nil }}
	held, _, err := unread.sendDrain(shimwire.LauncherDrainSIGTERM)
	if err != nil || held.ActivationUID != "act-a" {
		t.Fatalf("a drain in activation act-a: %+v, %v; want a notice naming act-a", held, err)
	}
	unread.activation = func() (string, error) { return "", errors.New("activation-uid: permission denied") }
	var blind lockedBuffer
	unread.attach(shimwire.NewWriter(&blind), nil, true)
	if frames := decodedFrames(t, blind.String()); len(frames) != 1 || frames[0] != held {
		t.Fatalf("a connection whose activation cannot be read got %#v, want the kept notice %#v", frames, held)
	}
}

// A notice that waited for a connection counts the active turns when it is written, not at the
// SIGTERM: two turns began while no connection was open, and the notice the next connection gets
// counts them. The control: a link that keeps the count of the SIGTERM sends 0, and the test fails.
func TestAKeptDrainCountsTheTurnsWhenItIsSent(t *testing.T) {
	t.Parallel()
	link := &poolLink{actor: true}
	var turns atomic.Int64
	link.countTurns(func() int { return int(turns.Load()) })
	if kept, sent, err := link.sendDrain(shimwire.LauncherDrainSIGTERM); sent || err != nil || kept.ActiveTurns != 0 {
		t.Fatalf("a drain with no connection open and no turn: %+v, sent %t, %v; want it kept, counting no turn", kept, sent, err)
	}
	turns.Store(2)
	var written lockedBuffer
	link.attach(shimwire.NewWriter(&written), nil, true)
	frames := decodedFrames(t, written.String())
	if len(frames) != 1 {
		t.Fatalf("the next connection got %#v, want the kept notice", frames)
	}
	if drain, ok := frames[0].(shimwire.LauncherDrain); !ok || drain.ActiveTurns != 2 {
		t.Fatalf("the kept notice went out as %#v, want it to count the 2 turns running when it was sent", frames[0])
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
	frames := decodedFrames(t, written.String())
	if len(frames) != 1 {
		t.Fatalf("the actor link got %#v, want one drain", frames)
	}
	if drain, ok := frames[0].(shimwire.LauncherDrain); !ok || drain.Reason != shimwire.LauncherDrainSIGTERM || drain.ActiveTurns != 1 {
		t.Fatalf("the drain is %#v, want reason sigterm and 1 active turn: one role's turn runs", frames[0])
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

// The actor link takes launcher_end_children and answers launcher_children_ended of its ID on the
// same connection. A launcher that is not PID 1 ends nothing, says so, does not exit, and serves
// the next request.
func TestTheActorLinkAnswersAnEndOfChildrenAndALauncherNotPIDOneEndsNone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var exited atomic.Bool
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		if err := os.WriteFile(filepath.Join(cfg.ActorMetadata, actorActivationFile), []byte("act-7f3a-1\n"), 0o400); err != nil {
			t.Fatal(err)
		}
		cfg.fencedExit = func() { exited.Store(true) }
	})
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if err := link.writer.WriteFrame(shimwire.LauncherEndChildren{ID: "end-1", ActivationUID: "act-7f3a-1"}); err != nil {
		t.Fatal(err)
	}
	answer, ok := received(ctx, t, r.daemon.actor, r.done, "the answer to launcher_end_children").(shimwire.LauncherChildrenEnded)
	if !ok || answer.ID != "end-1" || answer.Ended || !strings.Contains(answer.Error, "PID 1") {
		t.Fatalf("the actor link answered %#v, want launcher_children_ended{id: end-1} that ended nothing since it is not PID 1", answer)
	}
	if err := link.writer.WriteFrame(shimwire.LauncherSavedList{ID: "list-after-end"}); err != nil {
		t.Fatal(err)
	}
	if result, ok := received(ctx, t, r.daemon.actor, r.done, "the saved list after launcher_end_children").(shimwire.LauncherSavedListResult); !ok || result.ID != "list-after-end" {
		t.Fatalf("after launcher_end_children the actor link answered %#v, want the saved list on the same connection", result)
	}
	if exited.Load() {
		t.Fatal("a launcher that ended nothing exited")
	}
}

// A SIGTERM's drain notice says when PID 1 got the signal, and the notice sent again on a later
// connection keeps that time, so a daemon that takes the notice late counts the drain from the
// signal. The control is a notice that names no time: the test fails at its first check.
func TestADrainNoticeSaysWhenItsSIGTERMCameAndKeepsItWhenSentAgain(t *testing.T) {
	t.Parallel()
	link := &poolLink{actor: true}
	before := time.Now()
	kept, _, err := link.sendDrain(shimwire.LauncherDrainSIGTERM)
	if err != nil || kept.Signaled.Before(before.Add(-time.Second)) || kept.Signaled.After(time.Now().Add(time.Second)) {
		t.Fatalf("the drain notice is %+v, %v; want the time of its SIGTERM, about %s", kept, err, before.UTC().Format(time.RFC3339Nano))
	}
	time.Sleep(20 * time.Millisecond)
	var later lockedBuffer
	link.attach(shimwire.NewWriter(&later), nil, true)
	frames := decodedFrames(t, later.String())
	if len(frames) != 1 {
		t.Fatalf("the later connection got %#v, want the kept notice", frames)
	}
	if again, ok := frames[0].(shimwire.LauncherDrain); !ok || !again.Signaled.Equal(kept.Signaled) {
		t.Fatalf("the notice sent again is %#v, want the time of the first SIGTERM %s", frames[0], kept.Signaled.Format(time.RFC3339Nano))
	}
}

// PID 1 that ended every other process of its activation keeps its answer, and exits only on the
// daemon's receipt of it: until then it answers each launcher_end_children of that activation with
// the kept answer, on the same connection and after a reconnect, and ends no process again; it
// refuses each adoption; and a receipt of another activation leaves it running. The control is the
// PID 1 that exits right after its answer: the test fails at the first check that it still runs.
func TestPIDOneKeepsItsEndedAnswerUntilTheDaemonsReceipt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var exited atomic.Bool
	var ends atomic.Int32
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		cfg.fencedExit = func() { exited.Store(true) }
		cfg.endChildren = func(end shimwire.LauncherEndChildren) shimwire.LauncherChildrenEnded {
			ends.Add(1)
			return shimwire.LauncherChildrenEnded{ID: end.ID, ActivationUID: "act-1", Ended: end.ActivationUID == "act-1"}
		}
	})
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	ask := func(link *fakeActorLink, id string) {
		t.Helper()
		if err := link.writer.WriteFrame(shimwire.LauncherEndChildren{ID: id, ActivationUID: "act-1"}); err != nil {
			t.Fatal(err)
		}
		answer, ok := received(ctx, t, r.daemon.actor, r.done, "the answer to "+id).(shimwire.LauncherChildrenEnded)
		if !ok || answer.ID != id || !answer.Ended || answer.ActivationUID != "act-1" {
			t.Fatalf("PID 1 answered %#v, want launcher_children_ended{id: %s} that ended the processes of act-1", answer, id)
		}
	}
	running := func(link *fakeActorLink, id string) {
		t.Helper()
		if err := link.writer.WriteFrame(shimwire.LauncherSavedList{ID: id}); err != nil {
			t.Fatal(err)
		}
		if result, ok := received(ctx, t, r.daemon.actor, r.done, "the saved list "+id).(shimwire.LauncherSavedListResult); !ok || result.ID != id {
			t.Fatalf("PID 1 answered %#v, want the saved list %s", result, id)
		}
		if exited.Load() {
			t.Fatal("PID 1 exited before the daemon's receipt of its answer")
		}
	}
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	ask(link, "end-1")
	running(link, "list-1")
	ask(link, "end-2")
	if got := ends.Load(); got != 1 {
		t.Fatalf("PID 1 ended the processes of its activation %d times, want once, with the kept answer after that", got)
	}
	_ = link.conn.Close()
	again := received(ctx, t, r.daemon.links, r.done, "the actor link after the daemon's connection ended")
	if refused, ok := received(ctx, t, r.daemon.actor, r.done, "the answer to the adoption on the new link").(shimwire.LauncherAdoptResult); !ok || refused.OK {
		t.Fatalf("PID 1 answered the adoption after it ended its processes with %#v, want a refusal", refused)
	}
	ask(again, "end-3")
	if err := again.writer.WriteFrame(shimwire.LauncherChildrenEndedTaken{ID: "end-3", ActivationUID: "act-2"}); err != nil {
		t.Fatal(err)
	}
	running(again, "list-2")
	if err := again.writer.WriteFrame(shimwire.LauncherChildrenEndedTaken{ID: "end-3", ActivationUID: "act-1"}); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "PID 1's exit on the daemon's receipt", exited.Load)
	if got := ends.Load(); got != 1 {
		t.Fatalf("PID 1 ended the processes of its activation %d times, want once", got)
	}
}
