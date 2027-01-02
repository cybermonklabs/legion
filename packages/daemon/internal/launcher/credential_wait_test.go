package launcher

import (
	"context"
	"fmt"
	"maps"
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

func TestALauncherStartsAChildOnlyOnceItsGhFilesHoldTheStartsCredential(t *testing.T) {
	t.Parallel()
	withLauncher(t, func(cfg *Config) { cfg.credentialPoll = testwait.Poll })

	t.Run("a start whose context ends first", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, launcherFor(t, Config{}))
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
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_implement", "implement")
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
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "sjawhar"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(root, "sjawhar", ghconfig.HostsFile), 0o600); err != nil {
			t.Fatal(err)
		}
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
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_review", "review")
		got := c.start(context.Background(), 1, root, credentialFor("ghs_review", time.Minute), startMark{received: time.Now().Add(-time.Hour)})
		if got.OK || !strings.Contains(got.Error, "within its bound of 1m0s") {
			t.Fatalf("the start = %+v, want the refusal naming its bound of 1m0s", got)
		}
		c.requireNoChild(t)
	})

	t.Run("a start stopped when its files hold the credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_review", "review")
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
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_review", "review")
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
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_review", "review")
		stopped, ended := make(chan struct{}), make(chan struct{})
		close(stopped)
		close(ended)
		credential := credentialFor("ghs_review", time.Hour)
		got := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: stopped, connectionEnded: ended})
		if got.OK || !strings.Contains(got.Error, "stop of generation 1") {
			t.Fatalf("the start = %+v, want the refusal naming the stop of generation 1", got)
		}
		again := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})})
		if again.OK || !strings.Contains(again.Error, "stop of generation 1") {
			t.Fatalf("the same start sent again = %+v, want the remembered refusal naming the stop of generation 1", again)
		}
		c.requireNoChild(t)
	})

	t.Run("a start stopped between the asks of its stop and of its connection's end", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_review", "review")
		stopped, ended := make(chan struct{}), make(chan struct{})
		close(ended)
		var once sync.Once
		c.m.stopAsked = func() { once.Do(func() { close(stopped) }) }
		credential := credentialFor("ghs_review", time.Hour)
		got := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: stopped, connectionEnded: ended})
		if got.OK || !strings.Contains(got.Error, "stop of generation 1") {
			t.Fatalf("the start = %+v, want the refusal naming the stop of generation 1", got)
		}
		again := c.start(context.Background(), 1, root, credential, startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})})
		if again.OK || !strings.Contains(again.Error, "stop of generation 1") {
			t.Fatalf("the same start sent again = %+v, want the remembered refusal naming the stop of generation 1", again)
		}
		c.requireNoChild(t)
	})

	t.Run("the files come to hold the credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_implement", "implement")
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
		if matched := testwait.Receive(t, "the start's first read of its gh files", reads); matched {
			t.Fatal("the start's first read found the review App's token, which the files did not hold yet")
		}
		writeHosts(t, root, "ghs_review", "review")
		if got := testwait.Receive(t, "the answer of a start whose files came to hold its credential", done); !got.OK {
			t.Fatalf("the start = %+v, want it started", got)
		}
		testwait.Eventually(t, "the started child to run", c.started)
	})

	t.Run("a start that names no credential", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, launcherFor(t, Config{}))
		root := credentialFiles(t, "ghs_implement", "implement")
		if got := c.start(context.Background(), 1, root, nil, startMark{received: time.Now()}); !got.OK {
			t.Fatalf("the start with no credential = %+v, want it started at once", got)
		}
	})

	t.Run("a launcher whose configuration names its gh directory", func(t *testing.T) {
		t.Parallel()
		c := newCredentialCase(t, launcherFor(t, Config{GHDir: credentialFiles(t, "ghs_review", "review")}))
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

func TestCredentialRefreshUpdatesOnlyTheConfiguredGitHubDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	configured := filepath.Join(root, "tester", "gh")
	sibling := filepath.Join(root, "reviewer", "gh")
	writeHosts(t, configured, "ghs_before_refresh", "review")
	writeHosts(t, sibling, "ghs_sibling", "review")
	before := filesUnder(t, sibling)
	g := newSessionRig(t, Config{GHDir: configured})
	refresh := shimwire.LauncherRefreshGitHub{ID: "refresh-configured", GH: map[string]string{
		"sjawhar/hosts.yml":  ghconfig.Hosts("ghs_after_refresh"),
		"sjawhar/config.yml": "git_protocol: https\n",
	}}
	if answer, ok := g.answer(refresh).(shimwire.LauncherRefreshGitHubResult); !ok || !answer.OK || answer.ID != refresh.ID {
		t.Fatalf("credential refresh = %+v, want the configured directory updated", answer)
	}
	if token, err := ghconfig.DirToken(filepath.Join(configured, "sjawhar")); err != nil || token != "ghs_after_refresh" {
		t.Fatalf("the configured directory's token = %q, %v, want the refreshed credential", token, err)
	}
	if config, err := os.ReadFile(filepath.Join(configured, "sjawhar", "config.yml")); err != nil || string(config) != "git_protocol: https\n" {
		t.Fatalf("the configured directory's config.yml = %q, %v, want the refreshed configuration", config, err)
	}
	if after := filesUnder(t, sibling); !maps.Equal(after, before) {
		t.Fatal("the configured directory's credential refresh changed its sibling's files")
	}
	marker := filepath.Join(t.TempDir(), "started")
	start := g.childStart(1, marker, nil)
	start.Env = append(start.Env, "LEGION_GH_OWNERS_DIR="+sibling)
	start.GitHubCredential = credentialFor("ghs_after_refresh", 10*time.Second)
	if answer := g.start(start); !answer.OK {
		t.Fatalf("the start gated on the configured directory's refreshed credential = %+v, want it started", answer)
	}
	published(t, marker)
	g.stop(1)
}

//nolint:paralleltest // t.Chdir changes the process-wide working directory.
func TestCredentialRefreshWithoutARootLeavesTheWorkingDirectoryUntouched(t *testing.T) {
	root := t.TempDir()
	decoy := filepath.Join(root, "tester", "gh")
	writeHosts(t, decoy, "ghs_decoy", "review")
	before := filesUnder(t, root)
	t.Chdir(root)
	m := manager{role: "tester"}
	refresh := shimwire.LauncherRefreshGitHub{ID: "refresh-without-root", GH: map[string]string{
		"sjawhar/hosts.yml": ghconfig.Hosts("ghs_after_refresh"),
	}}
	answer := m.refreshGitHub(refresh)
	if answer.OK || answer.Error == "" || answer.ID != refresh.ID {
		t.Errorf("credential refresh without a root = %+v, want a refusal", answer)
	}
	if after := filesUnder(t, root); !maps.Equal(after, before) {
		t.Error("credential refresh without a root changed the working directory's files")
	}
	refresh.GH = nil
	if answer := m.refreshGitHub(refresh); !answer.OK || answer.Error != "" {
		t.Errorf("empty credential refresh = %+v, want an unchanged no-op", answer)
	}
}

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

func TestAStopEndsTheWaitOfItsGenerationsStartPastAWorkspaceReadBetweenThem(t *testing.T) {
	t.Parallel()
	g := newSessionRig(t, Config{Workspace: t.TempDir()})
	marker := filepath.Join(t.TempDir(), "marker")
	start := waitingStart(g, 1, marker)
	g.send(start)
	read := shimwire.WorkspaceWork{ID: "read-1", Issue: "LEGION-208", TimeoutMs: 120_000}
	g.send(read)
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	g.send(stop)
	requireStoppedStart(t, g.reply(), start.ID, 1)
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

func TestTheEndOfItsConnectionEndsTheWaitOfAStartForItsCredential(t *testing.T) {
	t.Parallel()
	withLauncher(t, func(cfg *Config) { cfg.redialClock = nil })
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
	go func() { _, err := m.serve(ctx, end.Addr().String(), testDialTCP); served <- err }()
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
	go func() { _, err := m.serve(ctx, end.Addr().String(), testDialTCP); served <- err }()
	conn := acceptRole(t, end)
	conn.acknowledge()
	conn.send(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", "exec sleep 600"},
		Env: []string{"LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace")}})
	conn.send(shimwire.LauncherHelloAck{})
	conn.send(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000})
	closed := make(chan struct{})
	reader := conn.raw()
	go func() {
		defer close(closed)
		for {
			if _, err := reader.ReadBytes('\n'); err != nil {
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
	go func() { _, _ = m.serve(ctx, end.Addr().String(), testDialTCP) }()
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

func TestIdleLaunchChecksAllGitHubFilesBeforeExecution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		secondary string
		canStart  bool
	}{
		{"stale_secondary", ghconfig.Hosts("ghs_secondary_fixture"), false},
		{"verified_secondary_removal", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const token = "ghs_constant_fixture"
			root := credentialFiles(t, token, "review")
			const hosts = "sjawhar/hosts.yml"
			const removed = "acme/hosts.yml"
			if err := os.Mkdir(filepath.Join(root, "acme"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, removed), []byte(tc.secondary), 0o600); err != nil {
				t.Fatal(err)
			}
			g := newSessionRig(t, Config{GHDir: root})
			if got := g.start(shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{"/bin/true"}}); !got.OK {
				t.Fatal("the initial generation failed to start")
			}
			if exit := g.awaitExit(1); exit.Code != 0 || exit.Signal != "" {
				t.Fatal("the initial generation did not exit normally")
			}
			credential := credentialFor(token, 300*time.Millisecond)
			credential.FileDigests = shimwire.GitHubFileDigests(map[string]string{hosts: ghconfig.Hosts(token), removed: ""})
			start := shimwire.LauncherStart{ID: "idle", Generation: 2, Argv: []string{"/bin/sleep", "60"}, GitHubCredential: credential}
			if err := start.Validate(); err != nil {
				t.Fatalf("the idle slot cannot ask to verify files before execution: %v", err)
			}
			got := g.start(start)
			if tc.canStart {
				if !got.OK || got.RunningGeneration != 2 {
					t.Fatalf("the verified file removal did not permit the new child: %v", got.Error)
				}
				g.stop(2)
			} else if got.OK || got.RunningGeneration != 0 || !strings.Contains(got.Error, "the role's gh files") {
				t.Fatal("the new child started with the previous role's secondary access")
			}
		})
	}
}

var credentialExpiry = time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)

func credentialFiles(t *testing.T, token, app string) string {
	t.Helper()
	root := t.TempDir()
	writeHosts(t, root, token, app)
	return root
}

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

func credentialFor(token string, wait time.Duration) *shimwire.LauncherGitHubCredential {
	return &shimwire.LauncherGitHubCredential{HostsFile: "sjawhar/" + ghconfig.HostsFile, TokenDigest: shimwire.GitHubTokenDigest(token),
		WaitMs: int(wait / time.Millisecond)}
}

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

func (c *credentialCase) start(ctx context.Context, generation uint64, root string, credential *shimwire.LauncherGitHubCredential,
	mark startMark) shimwire.LauncherStartResult {
	return c.m.start(ctx, shimwire.LauncherStart{ID: fmt.Sprintf("start-%d", generation), Generation: generation,
		Argv: []string{"/bin/sh", "-c", "touch " + c.marker + "; sleep 30"}, Env: []string{"LEGION_GH_OWNERS_DIR=" + root},
		GitHubCredential: credential}, mark)
}

func (c *credentialCase) started() bool {
	_, err := os.Stat(c.marker)
	return err == nil
}

func (c *credentialCase) requireNoChild(t *testing.T) {
	t.Helper()
	if c.started() || c.m.child != nil {
		t.Fatal("a child ran on gh files that did not hold the start's credential, or for a start that had ended")
	}
}

func waitingStart(g *rig, generation uint64, marker string) shimwire.LauncherStart {
	start := g.childStart(generation, marker, nil)
	start.Env = append(start.Env, "LEGION_GH_OWNERS_DIR="+g.t.TempDir())
	start.GitHubCredential = credentialFor("ghs_never_written", 10*time.Minute)
	return start
}

func requireStoppedStart(t *testing.T, answer shimwire.Frame, id string, generation uint64) {
	t.Helper()
	got, ok := answer.(shimwire.LauncherStartResult)
	if !ok || got.OK || got.ID != id || !strings.Contains(got.Error, fmt.Sprintf("stop of generation %d", generation)) {
		t.Fatalf("the answer = %#v, want start %s's refusal naming the stop of generation %d", answer, id, generation)
	}
}

func requireNeverRan(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the stopped start ran its child")
	}
}
