package launcher

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/podsafety"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func agentOrder(t *testing.T) (*manager, shimwire.LauncherStart, []string, string, *child) {
	t.Helper()
	m := agentManager(t)
	dir := generationDir(m.private, 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	text := filepath.Join(dir, "role.md")
	if err := os.WriteFile(text, []byte("role"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"/bin/true"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "a", RoleType: "implementer",
			Directory: state, RoleTextFile: text, Executable: trueCommand, SkillInstaller: trueCommand}}
	active := &child{generation: 7, dir: dir, agentSpawned: make(chan struct{}),
		runEnded: make(chan struct{}), done: make(chan struct{}), unproven: make(chan struct{})}
	return m, command, append(environmentIn(filepath.Join(state, "scratch")), "XDG_STATE_HOME="+state), dir, active
}

// environmentIn is the environment of the test with each directory that a start makes in dir, so that no start
// makes one in the caches of the person who runs the test.
func environmentIn(dir string) []string {
	env := os.Environ()
	for _, name := range podsafety.ScratchVariables {
		env = append(env, name+"="+filepath.Join(dir, name))
	}
	return env
}

func heldRunner(m *manager, run func(context.Context, agentrun.Host, agentrun.Daemon) error) {
	m.cfg.runAgent = func(ctx context.Context, _ agentrun.Settings, _ agentrun.Program, host agentrun.Host, daemon agentrun.Daemon, _ agentrun.Dispatch) error {
		return run(ctx, host, daemon)
	}
}

func TestAStartIsAnsweredWhenTheAgentProgramRunsAndNotWhenItsConversationOpens(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	spawned := make(chan struct{})
	heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
		if err != nil {
			return err
		}
		defer func() {
			end, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			_, _ = process.End(end), process.Close()
		}()
		close(spawned)
		<-ctx.Done()
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		answered <- m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})})
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("the start of a run whose program runs: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the program's process runs, and the start still waits for the conversation to open")
	}
	select {
	case <-active.agentSpawned:
	default:
		t.Error("the start was answered before the program ran")
	}
	testwait.Receive(t, "the runner's started program", spawned)
	cancel()
	<-active.runEnded
}

func TestEveryCommandOfAnOrderedRoleFindsItsDirectoriesAndTheGhExtensionsOnANewVolume(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	root := t.TempDir()
	m.cfg.roleFixedRoot = filepath.Join(root, "fixed")
	token, keys, tools := podTokenFileOf(m.cfg), roleKeyDirOf(m.cfg, m.role), filepath.Join(root, "bin")
	m.cfg.ghExtensions = filepath.Join(root, "gh-extensions")
	stack := filepath.Join(m.cfg.ghExtensions, "gh-stack")
	for _, made := range []string{filepath.Dir(token), keys, tools, stack} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(token, []byte(loginPodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(stack, "gh-stack"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const look = `[ -d "$TMPDIR" ] && [ -d "$XDG_CACHE_HOME" ] && [ -d "$XDG_DATA_HOME" ] && [ -d "$GOCACHE" ] &&
		[ -d "$GOMODCACHE" ] && [ -d "$BUN_INSTALL_CACHE_DIR" ] && mktemp -d >/dev/null &&
		"$XDG_DATA_HOME/gh/extensions/gh-stack/gh-stack" && found=yes
	echo "${found:-no}" >`
	first, program := filepath.Join(root, "first"), filepath.Join(root, "program")
	login := "#!/bin/sh\n" + look + `"` + first + `"` + "\necho " + loginThumbprint + "\n"
	if err := execfile.Write(filepath.Join(tools, agentSecretsBinary), []byte(login), 0o700); err != nil {
		t.Fatal(err)
	}
	told := []string{"PATH=" + tools + ":/usr/bin:/bin", agentSecretsKeyDirVariable + "=" + keys}
	for _, name := range podsafety.ScratchVariables {
		told = append(told, name+"="+filepath.Join(root, "volume", "scratch", name))
	}
	env = mergeEnv(env, told)
	command.Env = env
	active.login = NewAgentLogin(m, command)
	heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", look + `"$0"`, program}, Environment: env})
		if err != nil {
			return err
		}
		return errors.Join(process.Wait(), process.Close())
	})
	if err := m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	<-active.runEnded
	for what, file := range map[string]string{"the first command of the role": first, "the program": program} {
		found, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("%s did not run: %v", what, err)
		} else if string(found) != "yes\n" {
			t.Errorf("%s does not find every directory that its environment names and the gh extension on a new volume, %q", what, told)
		}
	}
}

func TestAStartWhoseDirectoriesAreNotMadeInTimeIsRefused(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	m.cfg.volumeCommandBound = 300 * time.Millisecond
	tools := t.TempDir()
	if err := execfile.Write(filepath.Join(tools, "mkdir"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	heldRunner(m, func(context.Context, agentrun.Host, agentrun.Daemon) error {
		t.Error("the runner ran without the directories of the role")
		return nil
	})
	began := time.Now()
	err := m.startAgentRun(t.Context(), command, mergeEnv(env, []string{"PATH=" + tools + ":/usr/bin:/bin"}), dir, active, startMark{stopped: make(chan struct{})})
	if err == nil || !strings.Contains(err.Error(), "mkdir -p") || !strings.Contains(err.Error(), "did not end in 300ms") {
		t.Errorf("the start answered %v, want a refusal that names the command and its limit", err)
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Errorf("the start was refused after %s", took)
	}
	<-active.runEnded
}

func TestOnlyOhMyPiFindsItsStateDirectoryInTheStateHome(t *testing.T) {
	t.Parallel()
	for program, want := range map[string]bool{shimwire.AgentProgramOhMyPi: true, shimwire.AgentProgramClaudeCode: false} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			command.Agent.Program = program
			env = append(env, "HOME="+t.TempDir(), "OMP_PROFILE=legion", "PI_CODING_AGENT_DIR=",
				ompsessions.StorageVariable+"="+ompsessions.SQLStorage)
			active.sessions = "postgres://unused"
			state := filepath.Join(shimwire.EnvValue(env, "XDG_STATE_HOME"), "omp", "profiles", "legion")
			found := make(chan error, 1)
			m.cfg.runAgent = func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon, agentrun.Dispatch) error {
				_, err := os.Stat(state)
				found <- err
				return nil
			}
			err := m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})})
			select {
			case missing := <-found:
				if want != (missing == nil) || missing != nil && !errors.Is(missing, os.ErrNotExist) {
					t.Errorf("at the start of the program, %s: %v, want it there: %v", state, missing, want)
				}
			default:
				t.Fatalf("the run never came to the program: %v", err)
			}
		})
	}
}

// A launcher in a tmux pane makes no directory that the role's environment names: under a pane user that
// environment can name a cache in the daemon user's home, which the pane user may not enter. A launcher in a pod
// still makes them, and a start whose directories cannot be made is refused there.
func TestALauncherInAPaneMakesNoDirectoryOfTheRoleAndOneInAPodDoes(t *testing.T) {
	t.Parallel()
	for name, pane := range map[string]bool{"in a tmux pane": true, "in a pod": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			if pane {
				m.cfg.PaneDispatch = noPaneLogin
			}
			tools, called := t.TempDir(), filepath.Join(t.TempDir(), "mkdir")
			refused := "#!/bin/sh\necho \"$@\" >>" + called + "\necho \"mkdir: cannot create directory '/home/daemon': Permission denied\" >&2\nexit 1\n"
			if err := execfile.Write(filepath.Join(tools, "mkdir"), []byte(refused), 0o700); err != nil {
				t.Fatal(err)
			}
			told := []string{"PATH=" + tools + ":/usr/bin:/bin"}
			for _, variable := range podsafety.ScratchVariables {
				told = append(told, variable+"="+filepath.Join("/home/daemon", variable))
			}
			ran := make(chan struct{})
			heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
				process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
				if err != nil {
					return err
				}
				defer func() {
					end, done := context.WithTimeout(context.Background(), time.Second)
					defer done()
					_, _ = process.End(end), process.Close()
				}()
				close(ran)
				<-ctx.Done()
				return nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			err := m.startAgentRun(ctx, command, mergeEnv(env, told), dir, active, startMark{stopped: make(chan struct{})})
			cancel()
			<-active.runEnded
			made, _ := os.ReadFile(called)
			ranAtAll := false
			select {
			case <-ran:
				ranAtAll = true
			default:
			}
			switch {
			case pane && (err != nil || !ranAtAll):
				t.Errorf("the start in a pane answered %v and ran the runner: %t, want the run", err, ranAtAll)
			case pane && len(made) > 0:
				t.Errorf("the launcher in a pane ran mkdir for the role: %q", made)
			case !pane && (err == nil || !strings.Contains(err.Error(), "make the directories") || ranAtAll):
				t.Errorf("the start in a pod answered %v and ran the runner: %t, want a refusal before the run", err, ranAtAll)
			case !pane && len(made) == 0:
				t.Error("the launcher in a pod did not run mkdir for the role")
			}
		})
	}
}

func TestAStopThatComesWhileTheConversationOpensEndsTheRun(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	opening := make(chan context.Context, 1)
	heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
		if err != nil {
			return err
		}
		defer func() {
			end, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			_, _ = process.End(end), process.Close()
		}()
		opening <- ctx
		<-ctx.Done()
		return nil
	})
	mark := startMark{stopped: make(chan struct{})}
	answered := make(chan error, 1)
	go func() { answered <- m.startAgentRun(context.Background(), command, env, dir, active, mark) }()
	life := <-opening
	close(mark.stopped)
	select {
	case <-life.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a stop came while the conversation was opening, and the run went on")
	}
	<-answered
	<-active.runEnded
}

func TestACallOfTheRunnerLeavesWhenItsCallerSays(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	m.writer, m.agentRuns = shimwire.NewWriter(sender), true
	m.agentCalls = &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := m.agentCall(ctx, "a-call-nobody-reads", endedTurn("a-call-nobody-reads", 7))
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the call left with %v, want its caller's deadline", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the call of the runner holds its caller while nobody reads the daemon's connection")
	}
	wrote := make(chan error, 1)
	go func() { wrote <- m.state() }()
	select {
	case err := <-wrote:
		if err == nil {
			t.Error("the launcher's state was written while a call's frame still held the writer")
		}
	case <-time.After(agentEndBound + 5*time.Second):
		t.Error("the launcher's state waits behind the frame of a call whose caller has left: the shared writer was never released")
	}
}

func TestASlowDaemonThatKeepsReadingDoesNotLoseItsConnection(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	m.writer, m.agentRuns = shimwire.NewWriter(sender), true
	m.agentCalls = &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	progress := make(chan struct{}, 64)
	read := make(chan error, 1)
	go func() {
		block := make([]byte, 8)
		for {
			n, err := receiver.Read(block)
			if err != nil {
				read <- err
				return
			}
			progress <- struct{}{}
			if block[n-1] == '\n' {
				read <- nil
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := m.agentCall(ctx, "slow-daemon", endedTurn("slow-daemon", 7))
		answered <- err
	}()
	testwait.Receive(t, "the daemon reads the first bytes", progress)
	cancel()
	if err := testwait.Receive(t, "the caller leaves", answered); !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled call answered %v", err)
	}
	if err := testwait.Receive(t, "the daemon finishes its slow read", read); err != nil {
		t.Fatalf("the daemon read %d further chunks after cancellation, but the healthy slow connection ended: %v", len(progress), err)
	}
}

func TestAnUnwrittenCallClosesItsConnectionAtTheRunEndBound(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	m.writer, m.agentRuns = shimwire.NewWriter(sender), true
	m.agentCalls = &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	answered := make(chan error, 1)
	go func() {
		_, err := m.agentCall(ctx, "unread-at-the-bound", endedTurn("unread-at-the-bound", 7))
		answered <- err
	}()
	if err := testwait.Receive(t, "the call's cancelled caller", answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the unread call answered %v", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- m.state() }()
	if err := testwait.Receive(t, "the unread connection ends and releases the writer", ended); err == nil {
		t.Error("the state was written on a connection its peer never reads")
	}
	if elapsed := time.Since(start); elapsed < agentEndBound {
		t.Errorf("the unread connection ended after %s, before the run-end bound %s", elapsed, agentEndBound)
	}
}

// TestACallMadeAfterTheReaderEndedIsRefused covers the order F5 leaves open once the reader's end no
// longer waits for the command loop: the reader of a connection has ended, serve has not yet reached
// its cleanup because a start holds it, and the runner makes a new call. Nothing can answer it, so
// it must be refused at once rather than wait for an answer that cannot come.
func TestACallMadeAfterTheReaderEndedIsRefused(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	calls := &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(sender), true, calls
	m.agentCallsEnded(calls)
	refused := make(chan error, 1)
	go func() {
		_, err := m.agentCall(context.Background(), "a-call-after-the-reader",
			endedTurn("a-call-after-the-reader", 7))
		refused <- err
	}()
	select {
	case err := <-refused:
		if err == nil {
			t.Error("a call made after the connection's reader ended was taken, and nothing can answer it")
		}
	case <-time.After(10 * time.Second):
		t.Error("a call made after the connection's reader ended waits for an answer that cannot come")
	}
}

// TestAnAnswerOfAnEndedConnectionReachesNoCallOfTheNextOne covers the second half of F5: the reader
// of the old connection hands over a late answer while the next connection already carries a call of
// the same ID. The old answer belongs to a call that has ended, so it must not close or answer the
// call of the connection that is up now.
func TestAnAnswerOfAnEndedConnectionReachesNoCallOfTheNextOne(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(io.Discard, receiver)
	}()
	earlier := &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(sender), true, earlier
	m.agentCallsEnded(earlier)
	now := &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	m.mu.Lock()
	m.agentCalls = now
	m.mu.Unlock()
	const id = "a-call-of-both-connections"
	answered := make(chan shimwire.Frame, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		answer, err := m.agentCall(ctx, id, endedTurn(id, 8))
		if err != nil {
			t.Errorf("the call of the connection that is up: %v", err)
		}
		answered <- answer
	}()
	for waited := 0; ; waited++ {
		m.mu.Lock()
		open := len(now.waits)
		m.mu.Unlock()
		if open == 1 {
			break
		}
		if waited > 2000 {
			t.Fatal("the call of the connection that is up never waited for an answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.agentAnswerFrame(earlier)(shimwire.LauncherTurnEndedAnswer{ID: id, Error: "the answer of the connection that ended"})
	select {
	case answer := <-answered:
		t.Fatalf("the call of the connection that is up was answered with %#v, which came over the connection that had ended", answer)
	case <-time.After(200 * time.Millisecond):
	}
	m.agentAnswerFrame(now)(shimwire.LauncherTurnEndedAnswer{ID: id, Error: "the answer of this connection"})
	select {
	case answer := <-answered:
		said, ok := answer.(shimwire.LauncherTurnEndedAnswer)
		if !ok || said.Error != "the answer of this connection" {
			t.Fatalf("the call was answered with %#v, want the answer of the connection that is up", answer)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the answer of the connection that is up never reached its call")
	}
	_ = sender.Close()
	<-read
}

func TestTheEndOfTheConnectionEndsEveryCallOfTheRunner(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.acknowledged = make(chan struct{})
	fromLauncher, toLauncher := net.Pipe()
	defer func() { _, _ = fromLauncher.Close(), toLauncher.Close() }()
	held, release := make(chan struct{}), make(chan struct{})
	m.childStarting = func(startMark) { close(held); <-release }
	served := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, err := m.serve(ctx, "test", func(context.Context, string) (net.Conn, error) { return toLauncher, nil })
		served <- err
	}()
	reader, writer := shimwire.NewReader(fromLauncher), shimwire.NewWriter(fromLauncher)
	frames := make(chan shimwire.Frame, 64)
	go func() {
		defer close(frames)
		for {
			frame, err := readFrame(reader)
			if err != nil {
				return
			}
			frames <- frame
		}
	}()
	if hello := testwait.Receive(t, "the launcher's hello", frames); hello == nil {
		t.Fatal("the connection ended before the launcher said hello")
	}
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{AgentRuns: true}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/true"}}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the start reaching the launcher's child", held)
	answered := make(chan error, 1)
	go func() {
		_, err := m.agentCall(context.Background(), "a-call-of-the-runner",
			endedTurn("a-call-of-the-runner", 1))
		answered <- err
	}()
	for waiting := true; waiting; {
		select {
		case frame, open := <-frames:
			if !open {
				t.Fatal("the connection ended before the call of the runner reached it")
			}
			_, carries := frame.(shimwire.LauncherTurnEnded)
			waiting = !carries
		case err := <-answered:
			t.Fatalf("the call of the runner ended before it reached the connection: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("the call of the runner never reached the connection")
		}
	}
	_ = fromLauncher.Close()
	if err := testwait.Receive(t, "the call of the runner after the connection ended", answered); err == nil {
		t.Error("the call was answered although the connection that carried it had ended")
	}
	close(release)
	cancel()
	testwait.Receive(t, "the launcher's serve after its context ended", served)
}

// TestNoEnvoySessionReachesTheProgramOfARun holds the rule of the contract: the session of an agent
// of the new way is the ID of its ACP conversation. A start that carries ENVOY_SESSION_ID must not
// pass it to the program; everything else of the role's environment passes.
func TestNoEnvoySessionReachesTheProgramOfARun(t *testing.T) {
	t.Parallel()
	m, command, env, dir, _ := agentOrder(t)
	const told = envoySessionVariable + "=a-session-of-the-old-way"
	const kept = "ENVOY_SESSION_ROLE=tester"
	env = append(env, told, kept)
	settings, program, err := m.agentSettings(command, env, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for what, given := range map[string][]string{"the runner's settings": settings.Environment, "the command of the program": program.Command().Environment} {
		if slices.Contains(given, told) {
			t.Errorf("%s carry %s: the agent would register under that session and report its turns under the ID of its conversation", what, told)
		}
		if !slices.Contains(given, kept) {
			t.Errorf("%s do not carry %s, so this case cannot tell one variable from another", what, kept)
		}
	}
	if !slices.Contains(commandEnvironment(env), told) {
		t.Errorf("a command of the role no longer carries %s, which the old way names its session by", told)
	}
}
