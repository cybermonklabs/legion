package sandbox

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func secondRuntime(t *testing.T, g *rig, move func(*Options)) (restarted func() *Runtime) {
	t.Helper()
	opts := testOptions()
	opts.Conns = g.conns
	opts.Now = func() time.Time { return *g.now.Load() }
	opts.BootTimeout = g.opts.BootTimeout
	opts.MarkClient = g.opts.MarkClient
	if g.store != nil {
		opts.Store = g.store
	}
	move(&opts)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	r.gatewayClassBoot.Store(testGatewayClassBoot)
	g.startWatched(func() error { return r.start(g.ctx, g.clients) })
	return func() *Runtime {
		g.r = r
		return r
	}
}

func rigLauncherHello(g *rig, name, podUID string, role claim.Role) shimwire.LauncherHello {
	return shimwire.LauncherHello{Token: string(g.secret(roleSecretName(name, role)).Data[LauncherTokenFile]),
		Sandbox: name, Role: string(role), PodUID: podUID, LauncherID: "l-" + string(role), ActsAfterGiveUp: true}
}

type redialedLauncher struct {
	mu     sync.Mutex
	got    []shimwire.Frame
	hungUp chan struct{}
}

func redial(t *testing.T, g *rig, token claim.Token, running uint64, hangUp bool) *redialedLauncher {
	t.Helper()
	_, agent, ok := token.Cut()
	role := claim.Role(agent)
	if !ok {
		t.Fatalf("%s names no role", token)
	}
	name := SandboxName(token)
	pod := g.pod(name)
	if pod == nil || g.secret(roleSecretName(name, role)) == nil {
		t.Fatalf("%s has no pod or no launcher Secret to say hello from", token)
	}
	handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, name, string(pod.UID), role))
	if handler == nil {
		t.Fatalf("the resolver refused %s's launcher saying hello again from pod %s: %s", token, pod.UID, reason)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	l := &redialedLauncher{hungUp: make(chan struct{})}
	go l.serve(client, running, hangUp)
	return l
}

func redialWaiting(t *testing.T, g *rig, token claim.Token, running uint64, hangUp, waits bool) *redialedLauncher {
	t.Helper()
	_, agent, ok := token.Cut()
	role := claim.Role(agent)
	if !ok {
		t.Fatalf("%s names no role", token)
	}
	name := SandboxName(token)
	pod := g.pod(name)
	if pod == nil || g.secret(roleSecretName(name, role)) == nil {
		t.Fatalf("%s has no pod or no launcher Secret to say hello from", token)
	}
	hello := rigLauncherHello(g, name, string(pod.UID), role)
	hello.CredentialWait = waits
	handler, _, reason := g.r.LauncherResolver()(hello)
	if handler == nil {
		t.Fatalf("the resolver refused %s's launcher saying hello again from pod %s: %s", token, pod.UID, reason)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	l := &redialedLauncher{hungUp: make(chan struct{})}
	go l.serve(client, running, hangUp)
	return l
}

func (l *redialedLauncher) serve(conn net.Conn, running uint64, hangUp bool) {
	writer := shimwire.NewWriter(conn)
	if writer.WriteFrame(launcherFirstState(running)) != nil {
		return
	}
	frames := shimwire.NewReader(conn)
	for {
		line, err := frames.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		l.mu.Lock()
		l.got = append(l.got, frame)
		l.mu.Unlock()
		if _, start := frame.(shimwire.LauncherStart); start && hangUp {
			_ = conn.Close()
			close(l.hungUp)
			return
		}
		answers, _ := answerGeneration(frame, &running)
		for _, answer := range answers {
			_ = writer.WriteFrame(answer)
		}
	}
}

func (l *redialedLauncher) commands() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return commandsOf(l.got)
}

func commandsOf(frames []shimwire.Frame) string {
	var named []string
	for _, frame := range frames {
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			named = append(named, fmt.Sprintf("start %d", command.Generation))
		case shimwire.LauncherStop:
			named = append(named, fmt.Sprintf("stop %d", command.Generation))
		}
	}
	return strings.Join(named, ", ")
}
