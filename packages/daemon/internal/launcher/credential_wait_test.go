package launcher

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A start names the credential its role's gh files must hold, a review App token, while the files
// still hold the implement App's: no child starts while they do, and once the kubelet's projection
// writes the review App's hosts.yml the child starts. A start whose context ends first starts
// nothing and says why, and so does a start whose credential never comes, at the bound it names,
// while the container lives on, and a start whose hosts.yml is a named pipe, which the wait never
// waits on. A start already past its bound, or already stopped, starts nothing even where its
// files hold the credential, and nor does a start whose stop is read after its wait found the
// credential and before its child starts. A start whose stop and connection's end both stand is
// refused as stopped, even where the stop is read between the asks of the two, and so is the same
// start sent again. A start that names no credential starts at once. A launcher whose
// configuration names its gh directory (Config.GHDir) reads the files there and
// not under the start's LEGION_GH_OWNERS_DIR. Each case has its own files and its own launcher,
// and no case reads the clock against a span of its own: each waits for an answer, or for a read
// the start made, with testwait.Receive or testwait.Eventually, and reads what the answer says.
func TestALauncherStartsAChildOnlyOnceItsGhFilesHoldTheStartsCredential(t *testing.T) {
	// Not parallel: it writes the package variable credentialPoll, which every start's wait reads;
	// its cases run beside each other.
	saved := credentialPoll
	credentialPoll = testwait.Poll
	t.Cleanup(func() { credentialPoll = saved })

	t.Run("a start whose context ends first", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_implement", "implement")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan shimwire.LauncherStartResult, 1)
		go func() {
			done <- c.start(ctx, 1, root, credentialFor("ghs_review", time.Hour), startMark{received: time.Now()})
		}()
		cancel()
		got := testwait.Receive(t, "the answer of a start whose context ended", done)
		if got.OK || !strings.Contains(got.Error, "the role's gh files do not hold the credential of this start yet") {
			t.Fatalf("the start = %+v, want the refusal naming the role's gh files", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start whose credential never comes", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_implement", "implement")
		// The container lives on, so only the start's own bound can end its wait.
		done := make(chan shimwire.LauncherStartResult, 1)
		go func() {
			done <- c.start(context.Background(), 1, root, credentialFor("ghs_review", 200*time.Millisecond), startMark{received: time.Now()})
		}()
		got := testwait.Receive(t, "the answer of a start whose credential never comes", done)
		if got.OK || !strings.Contains(got.Error, "within its bound of 200ms") {
			t.Fatalf("the start = %+v, want the refusal naming its bound of 200ms", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start whose hosts.yml is a named pipe", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "sjawhar"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(root, "sjawhar", ghconfig.HostsFile), 0o600); err != nil {
			t.Fatal(err)
		}
		// No writer ever opens the pipe, so a read that waited on it would never end, and the
		// bound with it.
		done := make(chan shimwire.LauncherStartResult, 1)
		go func() {
			done <- c.start(context.Background(), 1, root, credentialFor("ghs_review", 200*time.Millisecond), startMark{received: time.Now()})
		}()
		got := testwait.Receive(t, "the answer of a start whose hosts.yml is a named pipe", done)
		if got.OK || !strings.Contains(got.Error, "within its bound of 200ms") {
			t.Fatalf("the start = %+v, want the refusal naming its bound of 200ms", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start past its bound when its files hold the credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_review", "review")
		// The reader read the start an hour ago, and its bound is a minute: what came before the
		// wait (the session's setup, a resume's lookup) spent it.
		got := c.start(context.Background(), 1, root, credentialFor("ghs_review", time.Minute), startMark{received: time.Now().Add(-time.Hour)})
		if got.OK || !strings.Contains(got.Error, "within its bound of 1m0s") {
			t.Fatalf("the start = %+v, want the refusal naming its bound of 1m0s", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start stopped when its files hold the credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_review", "review")
		// A stop of the start's generation was read after the start and before its wait began.
		stopped := make(chan struct{})
		close(stopped)
		got := c.start(context.Background(), 1, root, credentialFor("ghs_review", time.Hour), startMark{received: time.Now(), stopped: stopped})
		if got.OK || !strings.Contains(got.Error, "stop of generation 1") {
			t.Fatalf("the start = %+v, want the refusal naming the stop of generation 1", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start stopped after its files held the credential and before its child", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_review", "review")
		// The stop is read once the wait has found the token and the generation's command is
		// built, at the last moment before the check start makes immediately before the child:
		// only that check, where it stands, can see it.
		stopped := make(chan struct{})
		c.m.childStarting = func(startMark) { close(stopped) }
		got := c.start(context.Background(), 1, root, credentialFor("ghs_review", time.Hour), startMark{received: time.Now(), stopped: stopped})
		if got.OK || !strings.Contains(got.Error, "stop of generation 1") {
			t.Fatalf("the start = %+v, want the refusal naming the stop of generation 1", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start whose stop and connection's end both stand", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_review", "review")
		// A stop of the start's generation and then the end of its connection were both read
		// before the start's first check: the stop decides, every time.
		stopped, ended := make(chan struct{}), make(chan struct{})
		close(stopped)
		close(ended)
		credential := credentialFor("ghs_review", time.Hour)
		got := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: stopped, connectionEnded: ended})
		if got.OK || !strings.Contains(got.Error, "stop of generation 1") {
			t.Fatalf("the start = %+v, want the refusal naming the stop of generation 1", got)
		}
		// The same start sent again on a later connection, which neither stopped it nor ended: the
		// stop's refusal is remembered under its id, so it is refused as stopped and never runs,
		// though its files hold the credential.
		again := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})})
		if again.OK || !strings.Contains(again.Error, "stop of generation 1") {
			t.Fatalf("the same start sent again = %+v, want the remembered refusal naming the stop of generation 1", again)
		}
		c.requireNoChild(t)
	})

	t.Run("a start stopped between the asks of its stop and of its connection's end", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_review", "review")
		// The connection's end stands, and the stop is read once the first ask of the stop found
		// none, as a reader that reads a stop just before the connection's end closes both
		// between the two asks: the stop decides.
		stopped, ended := make(chan struct{}), make(chan struct{})
		close(ended)
		var once sync.Once
		c.m.stopAsked = func() { once.Do(func() { close(stopped) }) }
		credential := credentialFor("ghs_review", time.Hour)
		got := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: stopped, connectionEnded: ended})
		if got.OK || !strings.Contains(got.Error, "stop of generation 1") {
			t.Fatalf("the start = %+v, want the refusal naming the stop of generation 1", got)
		}
		// The same start sent again on a later connection is refused as stopped, from the refusal
		// remembered under its id, and never runs, though its files hold the credential.
		again := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})})
		if again.OK || !strings.Contains(again.Error, "stop of generation 1") {
			t.Fatalf("the same start sent again = %+v, want the remembered refusal naming the stop of generation 1", again)
		}
		c.requireNoChild(t)
	})

	t.Run("the files come to hold the credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_implement", "implement")
		// The read the case waits for before it writes the start's token: the wait's first, which
		// finds the implement App's.
		reads := make(chan bool, 1)
		c.m.credentialRead = func(matched bool) {
			select {
			case reads <- matched:
			default:
			}
		}
		done := make(chan shimwire.LauncherStartResult, 1)
		go func() {
			done <- c.start(context.Background(), 1, root, credentialFor("ghs_review", time.Hour), startMark{received: time.Now()})
		}()
		// The cases above show that no child starts while the files hold another token; this one
		// shows that the wait reads them again until they hold the start's.
		if matched := testwait.Receive(t, "the start's first read of its gh files", reads); matched {
			t.Fatal("the start's first read found the review App's token, which the files did not hold yet")
		}
		writeHosts(t, root, "ghs_review", "review")
		if got := testwait.Receive(t, "the answer of a start whose files came to hold its credential", done); !got.OK {
			t.Fatalf("the start = %+v, want it started", got)
		}
		// The start answers once the child runs; its first command may still be on its way.
		testwait.Eventually(t, "the started child to run", c.started)
	})

	t.Run("a start that names no credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, Config{})
		root := credentialFiles(t, "ghs_implement", "implement")
		if got := c.start(context.Background(), 1, root, nil, startMark{received: time.Now()}); !got.OK {
			t.Fatalf("the start with no credential = %+v, want it started at once", got)
		}
	})

	t.Run("a launcher whose configuration names its gh directory", func(t *testing.T) {
		t.Parallel()
		// The files under the start's LEGION_GH_OWNERS_DIR hold the implement App's token and the
		// configured directory's hold the review App's, so only a read of the configured one starts
		// the child before the start's bound of an hour.
		c := newCredentialCase(t, Config{GHDir: credentialFiles(t, "ghs_review", "review")})
		root := credentialFiles(t, "ghs_implement", "implement")
		done := make(chan shimwire.LauncherStartResult, 1)
		go func() {
			done <- c.start(context.Background(), 1, root, credentialFor("ghs_review", time.Hour), startMark{received: time.Now()})
		}()
		if got := testwait.Receive(t, "the answer of a start on the configured directory's credential", done); !got.OK {
			t.Fatalf("the start = %+v, want it started on the configured directory's credential", got)
		}
	})
}

// A stop of the generation whose start waits for its role's gh files ends that wait: the launcher
// reads its daemon connection while the start waits, so the stop that follows a start its sender
// gave up on is not queued behind the wait for as long as the start's bound runs. The start
// answers its refusal, naming the stop, then the stop finds no child, and no child ever ran. The
// start's bound is ten minutes, longer than the wait for its answer may last, and an answer at the
// bound names the bound, not the stop.
func TestAStopEndsTheWaitOfItsGenerationsStartForItsCredential(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	start := waitingStart(g, 1, marker)
	g.send(start)
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	g.send(stop)
	requireStoppedStart(t, g.reply(), start.ID, 1)
	if stopped, ok := g.reply().(shimwire.LauncherStopResult); !ok || !stopped.OK || stopped.ID != stop.ID {
		t.Fatalf("stop result = %#v, want the stop obeyed with no child to end", stopped)
	}
	requireNeverRan(t, marker)
}

// A command the daemon sends between a start and its stop, a workspace read here, which the
// sandbox runtime sends on the same connection as the role's starts, leaves the stop to end the
// start's wait: the launcher's reader reads the stop whatever it has yet to hand on. The start
// answers its refusal naming the stop, then the read and the stop are answered, and no child ran.
func TestAStopEndsTheWaitOfItsGenerationsStartPastAWorkspaceReadBetweenThem(t *testing.T) {
	t.Parallel()
	// A directory outside the workspace layout, so the read is refused before any jj runs.
	g := newSessionRig(t, Config{Workspace: t.TempDir()})
	marker := filepath.Join(t.TempDir(), "marker")
	start := waitingStart(g, 1, marker)
	g.send(start)
	read := shimwire.WorkspaceWork{ID: "read-1", Issue: "LEGION-208", TimeoutMs: 120_000}
	g.send(read)
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	g.send(stop)
	requireStoppedStart(t, g.reply(), start.ID, 1)
	// The read answers from a goroutine of its own once serve hands it on, so its answer and the
	// stop's come in either order.
	var answeredRead, answeredStop bool
	for range 2 {
		switch got := g.reply().(type) {
		case shimwire.WorkspaceWorkResult:
			answeredRead = got.ID == read.ID
		case shimwire.LauncherStopResult:
			answeredStop = got.OK && got.ID == stop.ID
		default:
			t.Fatalf("the launcher answered %#v, want the read's answer and the stop's", got)
		}
	}
	if !answeredRead || !answeredStop {
		t.Fatalf("the read answered: %t, the stop obeyed: %t; want both", answeredRead, answeredStop)
	}
	requireNeverRan(t, marker)
}

// Two starts of one generation that both wait for their role's gh files, a start and one sent again
// under an id of its own, each end at the stop of that generation: each start keeps a mark of its
// own, so the answer of the first leaves the second's to the stop.
func TestAStopEndsTheWaitOfEachStartOfItsGenerationForItsCredential(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	first := waitingStart(g, 1, marker)
	second := first
	second.ID = "start-1-again"
	g.send(first)
	g.send(second)
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	g.send(stop)
	requireStoppedStart(t, g.reply(), first.ID, 1)
	requireStoppedStart(t, g.reply(), second.ID, 1)
	if stopped, ok := g.reply().(shimwire.LauncherStopResult); !ok || !stopped.OK || stopped.ID != stop.ID {
		t.Fatalf("stop result = %#v, want the stop obeyed with no child to end", stopped)
	}
	requireNeverRan(t, marker)
}

// The end of the daemon connection that sent a start ends that start's wait for its role's gh
// files: its sender is gone, so no child starts for it. The daemon's end stops sending, as a
// daemon that exits does; the start answers its refusal naming the connection's end, though its
// bound is a day; and the launcher dials the daemon again, where its first state holds no child.
// The refusal is not remembered: the same start sent again on the new connection waits anew, and
// its stop ends it.
func TestTheEndOfItsConnectionEndsTheWaitOfAStartForItsCredential(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	start := waitingStart(g, 1, marker)
	start.GitHubCredential.WaitMs = int(24 * time.Hour / time.Millisecond)
	g.send(start)
	first := g.roleConn
	sending, ok := first.conn.(interface{ CloseWrite() error })
	if !ok {
		t.Fatalf("the daemon end's connection is a %T, which cannot end its sending alone", first.conn)
	}
	if err := sending.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	answer := g.reply()
	if got, ok := answer.(shimwire.LauncherStartResult); !ok || got.OK || got.ID != start.ID || !strings.Contains(got.Error, "connection that sent this start ended") {
		t.Fatalf("the answer = %#v, want start %s's refusal naming the end of its connection", answer, start.ID)
	}
	if state := g.accept(); state.Child != nil {
		t.Fatalf("the launcher's first state on its next connection = %+v, want no child", state)
	}
	_ = first.conn.Close()
	g.send(start)
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	g.send(stop)
	requireStoppedStart(t, g.reply(), start.ID, 1)
	if stopped, ok := g.reply().(shimwire.LauncherStopResult); !ok || !stopped.OK || stopped.ID != stop.ID {
		t.Fatalf("stop result = %#v, want the stop obeyed with no child to end", stopped)
	}
	requireNeverRan(t, marker)
}

// A stop the launcher read before an answer it cannot write still ends its generation: the daemon
// sends a start that names no credential and that start's stop, and the connection breaks while
// the start is in hand (the daemon's end resets it once the launcher has read the stop). The
// start's child starts and its answer cannot be written, so serve returns before the stop's turn,
// and obeys the stop as it returns: the generation does not run on into the next connection.
func TestAStopReadBeforeAnAnswerTheLauncherCannotWriteEndsItsGeneration(t *testing.T) {
	t.Parallel()
	token := ownToken("launcher-token")
	end := listenForLauncher(t, token)
	managers, err := newManagers(Config{Connect: "tcp://" + end.Addr().String(), Token: token, Sandbox: "legion-legion-legion-208",
		Role: "tester", PodUID: "pod-1", PrivateDir: shortTempDir(t), Stderr: &lockedBuffer{}, StopGrace: time.Second}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	t.Cleanup(m.stopActive)
	// The daemon's end of the connection, handed to the seam once the case holds it. The seam
	// runs in start, before the child: it waits until the reader has read the stop, resets the
	// connection, and waits until the reader has seen it end, so the answer's write must fail.
	daemon := make(chan net.Conn, 1)
	m.childStarting = func(mark startMark) {
		<-mark.stopped
		conn := <-daemon
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		_ = conn.Close()
		<-mark.connectionEnded
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	served := make(chan error, 1)
	go func() { _, err := m.serve(ctx, end.Addr().String()); served <- err }()
	conn := acceptRole(t, end)
	conn.acknowledge()
	daemon <- conn.conn
	conn.send(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", "exec sleep 600"},
		Env: []string{"LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace")}})
	conn.send(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000})
	if err := testwait.Receive(t, "serve's return once the start's answer cannot be written", served); err == nil || !strings.HasPrefix(err.Error(), "answer ") {
		t.Fatalf("serve returned %v, want the failed write of the start's answer", err)
	}
	testwait.Eventually(t, "the stopped generation to end", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.child == nil && m.lastExit != nil && m.lastExit.Generation == 1
	})
}

// A stop the reader has decoded but not yet queued as serve returns still ends its generation:
// the daemon sends a start that names no credential, a frame the launcher does not handle, and the
// start's stop. The reader holds the stop it decoded until the launcher has closed the
// connection, and the start's child starts only once the reader holds it, so serve returns on the
// frame it does not handle with that stop not yet in its queue. Serve closes the connection and
// waits for its reader to queue its last frame before it takes the stops left in its queue.
func TestAStopTheReaderDecodedAsServeReturnsEndsItsGeneration(t *testing.T) {
	t.Parallel()
	token := ownToken("launcher-token")
	end := listenForLauncher(t, token)
	managers, err := newManagers(Config{Connect: "tcp://" + end.Addr().String(), Token: token, Sandbox: "legion-legion-legion-208",
		Role: "tester", PodUID: "pod-1", PrivateDir: shortTempDir(t), Stderr: &lockedBuffer{}, StopGrace: time.Second}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	t.Cleanup(m.stopActive)
	held, release := make(chan struct{}), make(chan struct{})
	m.frameDecoded = func(frame shimwire.Frame) {
		if _, ok := frame.(shimwire.LauncherStop); ok {
			close(held)
			<-release
		}
	}
	m.childStarting = func(startMark) { <-held }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	served := make(chan error, 1)
	go func() { _, err := m.serve(ctx, end.Addr().String()); served <- err }()
	conn := acceptRole(t, end)
	conn.acknowledge()
	conn.send(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", "exec sleep 600"},
		Env: []string{"LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace")}})
	conn.send(shimwire.LauncherHelloAck{})
	conn.send(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000})
	// The reader is let go once the launcher has closed the connection: the case reads what the
	// launcher writes until its read fails.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, err := conn.reader.ReadBytes('\n'); err != nil {
				return
			}
		}
	}()
	testwait.Receive(t, "the launcher's close of its connection", closed)
	close(release)
	if err := testwait.Receive(t, "serve's return on the frame it does not handle", served); err == nil || !strings.Contains(err.Error(), "command: got shimwire.LauncherHelloAck") {
		t.Fatalf("serve returned %v, want its refusal of the frame it does not handle", err)
	}
	testwait.Eventually(t, "the stopped generation to end", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.child == nil && m.lastExit != nil && m.lastExit.Generation == 1
	})
}

// A stop the launcher refuses ends no start's wait: a start waits for its credential, and the
// daemon sends two stops of its generation with a grace of no time, which Validate refuses. The
// case writes the start's credential only once the reader has decoded the second stop, so the
// reader has handled the first in full before the wait can find the credential. The start then
// starts, each stop is refused as malformed, and the same start sent again is answered with the
// start it got, not with a refusal as stopped.
func TestAStopTheLauncherRefusesEndsNoStartsWait(t *testing.T) {
	t.Parallel()
	token := ownToken("launcher-token")
	end := listenForLauncher(t, token)
	managers, err := newManagers(Config{Connect: "tcp://" + end.Addr().String(), Token: token, Sandbox: "legion-legion-legion-208",
		Role: "tester", PodUID: "pod-1", PrivateDir: shortTempDir(t), Stderr: &lockedBuffer{}, StopGrace: time.Second}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	t.Cleanup(m.stopActive)
	second := make(chan struct{})
	m.frameDecoded = func(frame shimwire.Frame) {
		if stop, ok := frame.(shimwire.LauncherStop); ok && stop.ID == "stop-2" {
			close(second)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _, _ = m.serve(ctx, end.Addr().String()) }()
	conn := acceptRole(t, end)
	conn.acknowledge()
	root := t.TempDir()
	marker := filepath.Join(t.TempDir(), "started")
	start := shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", "touch " + marker + "; exec sleep 600"},
		Env:              []string{"LEGION_GH_OWNERS_DIR=" + root, "LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace")},
		GitHubCredential: credentialFor("ghs_review", 10*time.Minute)}
	conn.send(start)
	for _, id := range []string{"stop-1", "stop-2"} {
		conn.send(shimwire.LauncherStop{ID: id, Generation: 1, GraceMs: 0})
	}
	testwait.Receive(t, "the reader's decode of the second refused stop", second)
	writeHosts(t, root, "ghs_review", "review")
	if got, ok := conn.reply().(shimwire.LauncherStartResult); !ok || !got.OK || got.ID != start.ID {
		t.Fatalf("the start's answer = %#v, want it started once its credential was in its gh files", got)
	}
	for _, id := range []string{"stop-1", "stop-2"} {
		if got, ok := conn.reply().(shimwire.LauncherStopResult); !ok || got.OK || got.ID != id || !strings.Contains(got.Error, "graceMs is 0") {
			t.Fatalf("the answer to %s = %#v, want its refusal naming its graceMs", id, got)
		}
	}
	conn.send(start)
	if got, ok := conn.reply().(shimwire.LauncherStartResult); !ok || !got.OK || got.ID != start.ID {
		t.Fatalf("the same start sent again = %#v, want the start it got, not a refusal as stopped", got)
	}
	testwait.Eventually(t, "the started child to run", func() bool { _, err := os.Stat(marker); return err == nil })
}

func TestAProjectedCredentialCheckBelongsToTheLiveChild(t *testing.T) {
	t.Parallel()
	root := credentialFiles(t, "ghs_implement", "implement")
	c := newCredentialCase(t, Config{GHDir: root})
	check := shimwire.LauncherCredentialCheck{
		ID: "read-owner-slot", Generation: 1, HostsFile: "sjawhar/" + ghconfig.HostsFile,
		TokenDigest: shimwire.GitHubTokenDigest("ghs_review"),
	}
	if got := c.m.checkCredential(check); got.OK {
		t.Fatalf("a check without a running generation proved the slot ready: %+v", got)
	}
	if got := c.start(t.Context(), 1, root, nil, startMark{received: time.Now()}); !got.OK {
		t.Fatalf("start the generation to check: %+v", got)
	}
	if got := c.m.checkCredential(check); got.OK || got.Error != "" {
		t.Fatalf("the slot still holds the implement App, want not ready without a failed read: %+v", got)
	}
	writeHosts(t, root, "ghs_review", "review")
	if got := c.m.checkCredential(check); !got.OK || got.ID != check.ID {
		t.Fatalf("the same live child now reads the review App: %+v", got)
	}
	stale := check
	stale.Generation = 2
	if got := c.m.checkCredential(stale); got.OK {
		t.Fatalf("the live child's files proved readiness for another generation: %+v", got)
	}
	stale = check
	stale.HostsFile = "../hosts.yml"
	if got := c.m.checkCredential(stale); got.OK || got.Error == "" {
		t.Fatalf("a check outside the slot was not refused: %+v", got)
	}
}

// credentialExpiry is the expiry every case's hosts.yml names; nothing reads it.
var credentialExpiry = time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)

// credentialFiles is a role's gh directory of the case's own, whose default owner's hosts.yml
// holds token, the App app's: what a start's LEGION_GH_OWNERS_DIR or a launcher's Config.GHDir
// names.
func credentialFiles(t *testing.T, token, app string) string {
	t.Helper()
	root := t.TempDir()
	writeHosts(t, root, token, app)
	return root
}

// writeHosts writes the default owner's hosts.yml under root for token, whole, renamed over the
// one before, as the kubelet's projection of the role's Secret replaces it.
func writeHosts(t *testing.T, root, token, app string) {
	t.Helper()
	dir := filepath.Join(root, "sjawhar")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	written := filepath.Join(dir, ".hosts.yml.new")
	if err := os.WriteFile(written, []byte(ghconfig.Render(token, app, credentialExpiry).Hosts), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(written, filepath.Join(dir, ghconfig.HostsFile)); err != nil {
		t.Fatal(err)
	}
}

// credentialFor is a start's credential for the default owner's hosts.yml holding token, with
// wait as its bound.
func credentialFor(token string, wait time.Duration) *shimwire.LauncherGitHubCredential {
	return &shimwire.LauncherGitHubCredential{HostsFile: "sjawhar/" + ghconfig.HostsFile, TokenDigest: shimwire.GitHubTokenDigest(token),
		WaitMs: int(wait / time.Millisecond)}
}

// credentialCase is a case's own single-role launcher, started on directly as no connection
// starts it, and the marker its child creates when it runs.
type credentialCase struct {
	m      *manager
	marker string
}

func newCredentialCase(t *testing.T, cfg Config) *credentialCase {
	t.Helper()
	m := &manager{cfg: cfg, role: "controller", private: t.TempDir(), requests: map[string]request{}}
	t.Cleanup(m.stopActive)
	return &credentialCase{m: m, marker: filepath.Join(t.TempDir(), "started")}
}

// start runs a start of generation whose child creates the case's marker and sleeps, with root as
// its LEGION_GH_OWNERS_DIR, naming credential (nil for none), as its reader marked it (mark).
func (c *credentialCase) start(ctx context.Context, generation uint64, root string, credential *shimwire.LauncherGitHubCredential,
	mark startMark) shimwire.LauncherStartResult {
	return c.m.start(ctx, shimwire.LauncherStart{ID: fmt.Sprintf("start-%d", generation), Generation: generation,
		Argv: []string{"/bin/sh", "-c", "touch " + c.marker + "; sleep 30"}, Env: []string{"LEGION_GH_OWNERS_DIR=" + root},
		GitHubCredential: credential}, mark)
}

// started says whether the case's child has run.
func (c *credentialCase) started() bool {
	_, err := os.Stat(c.marker)
	return err == nil
}

// requireNoChild fails t where a start the case answered with a refusal ran a child.
func (c *credentialCase) requireNoChild(t *testing.T) {
	t.Helper()
	if c.started() || c.m.child != nil {
		t.Fatal("a child ran on gh files that did not hold the start's credential, or for a start that had ended")
	}
}

// waitingStart is a start of generation on g's launcher naming a credential its gh files never
// come to hold, under a bound of ten minutes, so only a stop of its generation ends its wait while
// the test waits for its answer. Its child, which must never run, would create marker.
func waitingStart(g *rig, generation uint64, marker string) shimwire.LauncherStart {
	start := g.childStart(generation, marker, nil)
	start.Env = append(start.Env, "LEGION_GH_OWNERS_DIR="+g.t.TempDir())
	start.GitHubCredential = credentialFor("ghs_never_written", 10*time.Minute)
	return start
}

// requireStoppedStart fails t unless answer is start id's refusal naming the stop of generation.
func requireStoppedStart(t *testing.T, answer shimwire.Frame, id string, generation uint64) {
	t.Helper()
	got, ok := answer.(shimwire.LauncherStartResult)
	if !ok || got.OK || got.ID != id || !strings.Contains(got.Error, fmt.Sprintf("stop of generation %d", generation)) {
		t.Fatalf("the answer = %#v, want start %s's refusal naming the stop of generation %d", answer, id, generation)
	}
}

// requireNeverRan fails t where the child that would create marker ran.
func requireNeverRan(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the stopped start ran its child")
	}
}
