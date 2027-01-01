//go:build natslive

package gcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"

	"github.com/cybermonklabs/legion/packages/envoy/infra/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type stagedServer struct {
	name                   string
	dir                    string
	host                   string
	client, monitor, route int
	args, vars             []string
	restarts               int32
	startedAt              time.Time
	proc                   *cmdtest.Process
	stamps                 *stamper
}

type stamper struct {
	p      *cmdtest.Process
	mu     sync.Mutex
	seen   int
	stamps []time.Time
}

func stampOutput(p *cmdtest.Process) *stamper {
	st := &stamper{p: p}
	go func() {
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-p.Exited:
				st.read()
				return
			case <-tick.C:
				st.read()
			}
		}
	}()
	return st
}

func (st *stamper) read() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.p.Output.Len() == st.seen {
		return
	}
	out := st.p.Output.String()
	now := time.Now().UTC()
	for i := strings.IndexByte(out[st.seen:], '\n'); i >= 0; i = strings.IndexByte(out[st.seen:], '\n') {
		st.stamps = append(st.stamps, now)
		st.seen += i + 1
	}
}

func (st *stamper) first() time.Time {
	st.read()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.stamps[0]
}

func (st *stamper) log() []byte {
	st.read()
	st.mu.Lock()
	defer st.mu.Unlock()
	var out strings.Builder
	lines := strings.SplitAfter(st.p.Output.String()[:st.seen], "\n")
	for i, line := range lines[:len(st.stamps)] {
		out.WriteString(st.stamps[i].Format(time.RFC3339Nano) + " " + line)
	}
	return []byte(out.String())
}

type stagedHub struct {
	renders                map[string]*clusteredHubRender
	natsServer, release    string
	servers                []*stagedServer
	routePorts             []int
	passwordVar, routesVar string
}

func newStagedHub(t *testing.T, renders map[string]*clusteredHubRender, natsServer, password string) *stagedHub {
	t.Helper()
	return startStagedHub(t, func() *stagedHub {
		return prepareStagedHub(t, renders, natsServer, password)
	})
}

func startStagedHub(t *testing.T, prepare func() *stagedHub) *stagedHub {
	t.Helper()
	var h *stagedHub
	startFirstTime(t, "the staged hub", func() ([]*cmdtest.Process, error) {
		h = prepare()
		started := make([]*cmdtest.Process, 0, len(h.servers))
		for _, s := range h.servers {
			h.launch(t, s)
			started = append(started, s.proc)
		}
		for _, s := range h.servers {
			if err := h.awaitStarted(t, s); err != nil {
				return started, err
			}
		}
		return started, nil
	})
	h.awaitMesh(t)
	return h
}

func prepareStagedHub(t *testing.T, renders map[string]*clusteredHubRender, natsServer, password string) *stagedHub {
	t.Helper()
	r := renders["env"]
	require.Equal(t, r.authConf, renders["authorization"].authConf, "the stages change no user")
	host := testport.LoopbackIP().String()
	routePorts := reservePorts(t, 3)
	h := &stagedHub{renders: renders, natsServer: natsServer, release: r.release}
	var urls []string
	for i := range 3 {
		h.routePorts = append(h.routePorts, routePorts[i])
		urls = append(urls, fmt.Sprintf("nats://route:%s@127.0.0.1:%d", password, routePorts[i]))
	}
	h.passwordVar, h.routesVar = "NATS_ROUTE_PASSWORD="+password, "NATS_ROUTE_URLS=["+strings.Join(urls, ", ")+"]"
	for i := range 3 {
		s := &stagedServer{name: fmt.Sprintf("%s-%d", r.release, i), dir: t.TempDir(), host: host, route: routePorts[i]}
		s.args = routeServerArgs(t, r, s.dir, s.host, -1, -1)
		s.vars = []string{"SERVER_NAME=" + s.name, h.passwordVar, h.routesVar}
		h.writeConf(t, s, "env")
		h.servers = append(h.servers, s)
	}
	return h
}

func (h *stagedHub) writeConf(t *testing.T, s *stagedServer, stage string) {
	t.Helper()
	local := map[string]string{}
	if stage == "env" {
		for i, port := range h.routePorts {
			local[fmt.Sprintf("nats://%s-%d.%s-headless:6222", h.release, i, h.release)] = fmt.Sprintf("nats://127.0.0.1:%d", port)
		}
	}
	writeRouteServerConf(t, h.renders[stage], s.dir, "127.0.0.1", s.route, local)
}

func (h *stagedHub) launch(t *testing.T, s *stagedServer) {
	t.Helper()
	cmd := exec.Command(h.natsServer, s.args...)
	cmd.Env = append(withoutRouteVars(os.Environ()), append(s.vars, "TZ=UTC")...)
	s.proc = startLogged(t, s.name, cmd)
	s.stamps = stampOutput(s.proc)
}

func (h *stagedHub) awaitStarted(t *testing.T, s *stagedServer) error {
	t.Helper()
	if err := awaitReady(t, s.name, s.proc, listeningForRoutes(s.route)); err != nil {
		return fmt.Errorf("%s did not start: %w\n%s", s.name, err, s.proc.Output.String())
	}
	s.startedAt = s.stamps.first().Truncate(time.Second)
	out := s.proc.Output.String()
	s.client = natsListenPort(t, out, "Listening for client connections on "+s.host+":")
	s.monitor = natsListenPort(t, out, "Starting http monitor on "+s.host+":")
	return nil
}

func natsListenPort(t *testing.T, out, notice string) int {
	t.Helper()
	_, after, ok := strings.Cut(out, "[INF] "+notice)
	require.True(t, ok, "the server logged %q:\n%s", notice, out)
	value, _, _ := strings.Cut(after, "\n")
	port, err := strconv.Atoi(strings.TrimSpace(value))
	require.NoError(t, err, "the port in %q", notice+value)
	require.Positive(t, port, "the port in %q", notice+value)
	return port
}

func (h *stagedHub) reload(t *testing.T, stage string) {
	t.Helper()
	if stage == "authorization" {
		h.beforeAuthorization()
	}
	h.reloadEach(t, stage, "Reloaded server configuration", "Failed to reload server configuration")
	h.awaitMesh(t)
}

func (h *stagedHub) beforeAuthorization() {
	until := time.Now()
	for _, s := range h.servers {
		if at := s.startedAt.Add(11 * time.Second); at.After(until) {
			until = at
		}
	}
	time.Sleep(time.Until(until))
}

func (h *stagedHub) reloadRefused(t *testing.T, stage string) {
	t.Helper()
	h.reloadEach(t, stage, "Failed to reload server configuration", "Reloaded server configuration")
}

func (h *stagedHub) reloadEach(t *testing.T, stage, want, unwanted string) {
	t.Helper()
	for _, s := range h.servers {
		h.writeConf(t, s, stage)
		out := s.proc.Output.String()
		wantBefore, unwantedBefore := strings.Count(out, want), strings.Count(out, unwanted)
		require.NoError(t, s.proc.Cmd.Process.Signal(syscall.SIGHUP))
		within(t, s.name+" reloading onto "+stage, func() error {
			out := s.proc.Output.String()
			if strings.Count(out, unwanted) > unwantedBefore {
				t.Fatalf("%s logged %q on the %s nats.conf:\n%s", s.name, unwanted, stage, out)
			}
			if strings.Count(out, want) == wantBefore {
				return fmt.Errorf("%s has not logged %q yet", s.name, want)
			}
			return nil
		})
	}
}

func (h *stagedHub) restart(t *testing.T, s *stagedServer) {
	t.Helper()
	require.NoError(t, s.proc.Cmd.Process.Signal(syscall.SIGKILL))
	s.proc.WaitExit(t, "SIGKILL")
	s.restarts++
	time.Sleep(time.Second)
	h.launch(t, s)
	require.NoError(t, h.awaitStarted(t, s))
	h.awaitMesh(t)
}

func (h *stagedHub) serverIDs(t *testing.T) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, s := range h.servers {
		var varz struct {
			ID string `json:"server_id"`
		}
		within(t, s.name+"'s /varz", func() error {
			return getJSON("http://"+net.JoinHostPort(s.host, strconv.Itoa(s.monitor))+"/varz", &varz)
		})
		ids[s.name] = varz.ID
	}
	return ids
}

func (h *stagedHub) awaitMesh(t *testing.T) {
	t.Helper()
	ids := h.serverIDs(t)
	within(t, "the three servers' mesh", func() error {
		for _, s := range h.servers {
			routez, err := routezOf(s.host, s.monitor)
			if err != nil {
				return err
			}
			peers := map[string]bool{}
			for _, route := range routez.Routes {
				peers[route.RemoteID] = true
			}
			for _, other := range h.servers {
				if other != s && !peers[ids[other.name]] {
					return fmt.Errorf("%s has no route to %s", s.name, other.name)
				}
			}
		}
		return nil
	})
}

func routezOf(host string, monitor int) (routes.Routez, error) {
	body, err := monitorGet("http://" + net.JoinHostPort(host, strconv.Itoa(monitor)) + "/routez")
	if err != nil {
		return routes.Routez{}, err
	}
	return routes.ParseRoutez(body)
}

func monitorGet(url string) ([]byte, error) {
	resp, err := monitorClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return body, nil
}

func (h *stagedHub) server(name string) *stagedServer {
	for _, s := range h.servers {
		if s.name == name {
			return s
		}
	}
	return nil
}

func (h *stagedHub) Cluster(context.Context) (routes.Cluster, error) {
	return routes.Cluster{Context: "local", Server: "https://127.0.0.1"}, nil
}

func (h *stagedHub) Volumes(context.Context) ([]string, error) { return []string{"config"}, nil }

func (h *stagedHub) Pods(context.Context) ([]routes.Pod, error) {
	var pods []routes.Pod
	for i, s := range h.servers {
		pods = append(pods, routes.Pod{Name: s.name, UID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), IP: "127.0.0.1", Ready: true,
			Updated: true, RouteEnv: true, RestartCount: s.restarts, StartedAt: s.startedAt})
	}
	return pods, nil
}

func (h *stagedHub) Monitor(_ context.Context, pod, path string) ([]byte, error) {
	s := h.server(pod)
	if s == nil {
		return nil, fmt.Errorf("no pod %s", pod)
	}
	return monitorGet("http://" + net.JoinHostPort(s.host, strconv.Itoa(s.monitor)) + path)
}

func (h *stagedHub) Log(_ context.Context, pod string) ([]byte, error) {
	s := h.server(pod)
	if s == nil {
		return nil, fmt.Errorf("no pod %s", pod)
	}
	return s.stamps.log(), nil
}

func (h *stagedHub) RouteExchange(ctx context.Context, pod string, send []byte) ([]byte, []byte, error) {
	s := h.server(pod)
	if s == nil {
		return nil, nil, fmt.Errorf("no pod %s", pod)
	}
	return routes.Exchange(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(s.route)), send)
}

func (h *stagedHub) Close() error { return nil }

type refusedVarz struct {
	routes.Source
	pod string
}

func (r refusedVarz) Monitor(ctx context.Context, pod, path string) ([]byte, error) {
	if pod == r.pod && path == "/varz" {
		return nil, fmt.Errorf("port-forward to %s refused", pod)
	}
	return r.Source.Monitor(ctx, pod, path)
}

type rotatedLog struct {
	routes.Source
	pod string
}

func (r rotatedLog) Log(ctx context.Context, pod string) ([]byte, error) {
	log, err := r.Source.Log(ctx, pod)
	if err != nil || pod != r.pod {
		return log, err
	}
	_, rest, _ := strings.Cut(string(log), "\n")
	return []byte(rest), nil
}

func startPeer(t *testing.T, natsServer, name, routeHost string, routeTo []int) (*cmdtest.Process, string) {
	t.Helper()
	host := testport.LoopbackIP().String()
	var urls []string
	for _, port := range routeTo {
		urls = append(urls, fmt.Sprintf("nats://127.0.0.1:%d", port))
	}
	p := startRoutePeer(t, name, routeHost, func(route int) *exec.Cmd {
		return exec.Command(natsServer, "-n", name, "-a", host, "-p", "-1", "-m", "-1",
			"--cluster_name", "envoy-nats", "--cluster", "nats://"+net.JoinHostPort(routeHost, strconv.Itoa(route)),
			"--cluster_advertise", net.JoinHostPort(routeHost, strconv.Itoa(route)), "--routes", strings.Join(urls, ","))
	})
	monitor := natsListenPort(t, p.Output.String(), "Starting http monitor on "+host+":")
	return p, net.JoinHostPort(host, strconv.Itoa(monitor))
}

func startRoutePeer(t *testing.T, name, routeHost string, command func(route int) *exec.Cmd) *cmdtest.Process {
	t.Helper()
	var p *cmdtest.Process
	startFirstTime(t, name, func() ([]*cmdtest.Process, error) {
		route := reservePorts(t, 1)[0]
		var err error
		p, err = startReady(t, name, command(route), listeningForRoutesOn(routeHost, route))
		return []*cmdtest.Process{p}, err
	})
	return p
}

type poolPeer struct {
	proc    *cmdtest.Process
	monitor string
	route   int
	reload  func(t *testing.T, poolSize int)
}

func startPoolPeer(t *testing.T, natsServer, name, routeHost string, routeTo []int) poolPeer {
	t.Helper()
	host := testport.LoopbackIP().String()
	var urls []string
	for _, port := range routeTo {
		urls = append(urls, strconv.Quote(fmt.Sprintf("nats://127.0.0.1:%d", port)))
	}
	conf := filepath.Join(t.TempDir(), name+".conf")
	var (
		drawn []int
		route int
		p     *cmdtest.Process
	)
	write := func(t *testing.T, poolSize int) {
		t.Helper()
		listen := net.JoinHostPort(routeHost, strconv.Itoa(route))
		body := fmt.Sprintf("server_name: %q\nlisten: %q\nhttp: %q\ncluster {\n  name: envoy-nats\n  listen: %q\n  advertise: %q\n  routes: [%s]\n  pool_size: %d\n}\n",
			name, net.JoinHostPort(host, strconv.Itoa(drawn[0])), net.JoinHostPort(host, strconv.Itoa(drawn[1])),
			listen, listen, strings.Join(urls, ", "), poolSize)
		require.NoError(t, os.WriteFile(conf, []byte(body), 0o600))
	}
	startFirstTime(t, name, func() ([]*cmdtest.Process, error) {
		drawn = reservePortsOn(t, host, 2)
		route = reservePorts(t, 1)[0]
		write(t, 3)
		var err error
		p, err = startReady(t, name, exec.Command(natsServer, "-c", conf), listeningForRoutesOn(routeHost, route))
		return []*cmdtest.Process{p}, err
	})
	reload := func(t *testing.T, poolSize int) {
		t.Helper()
		seen := p.Output.Len()
		write(t, poolSize)
		require.NoError(t, p.Cmd.Process.Signal(syscall.SIGHUP))
		testwait.Until(t, name+" applying the route pool size "+strconv.Itoa(poolSize), func() (string, bool) {
			since := p.Output.String()[seen:]
			if strings.Contains(since, "Failed to reload server configuration") {
				t.Fatalf("%s refused its reload onto the route pool size %d:\n%s", name, poolSize, since)
			}
			return since, strings.Contains(since, "Reloaded: cluster") && strings.Contains(since, "Reloaded server configuration")
		})
	}
	return poolPeer{proc: p, monitor: net.JoinHostPort(host, strconv.Itoa(drawn[1])), route: route, reload: reload}
}

func peerID(t *testing.T, monitor string) string {
	t.Helper()
	var varz struct {
		ID string `json:"server_id"`
	}
	within(t, "the peer's /varz", func() error { return getJSON("http://"+monitor+"/varz", &varz) })
	return varz.ID
}

func routedTo(h *stagedHub, ip, id string) (bool, error) {
	for _, s := range h.servers {
		if ok, err := routedBy(s, ip, id); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func routedBy(s *stagedServer, ip, id string) (bool, error) {
	routez, err := routezOf(s.host, s.monitor)
	if err != nil {
		return false, err
	}
	for _, route := range routez.Routes {
		if (ip != "" && route.IP == ip) || (id != "" && route.RemoteID == id) {
			return true, nil
		}
	}
	return false, nil
}

func findingNames(report routes.Report, verdict routes.Verdict, pod string, parts ...string) bool {
	for _, f := range report.Findings {
		if f.Verdict != verdict || (pod != "" && f.Pod != pod) {
			continue
		}
		all := true
		for _, part := range parts {
			all = all && strings.Contains(f.Detail, part)
		}
		if all {
			return true
		}
	}
	return false
}

func serverLine(pid string, at time.Time, level, message string) string {
	return "[" + pid + "] " + at.UTC().Format("2006/01/02 15:04:05.000000") + " [" + level + "] " + message
}

func removedRouteLine(password string) string {
	url := "nats://" + "route" + ":" + password
	return "Removed route " + url + "@10.0.0.1:6222"
}

func dialFrom(t *testing.T, local string, port int) net.Conn {
	t.Helper()
	dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(local)}}
	conn, err := dialer.DialContext(testwait.Context(t), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func awaitAnswers(t *testing.T, conn net.Conn) {
	t.Helper()
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, conn.SetDeadline(deadline))
	}
}

type fakeRoute struct {
	conn net.Conn
	pong chan struct{}
	done chan struct{}
}

func dialFakeRoute(t *testing.T, local string, port int, user, pass, name string) *fakeRoute {
	t.Helper()
	id := "NFAKE" + strings.ToUpper(strconv.FormatInt(time.Now().UnixNano(), 36))
	connect, err := json.Marshal(map[string]any{"echo": true, "verbose": false, "pedantic": false, "user": user, "pass": pass,
		"tls_required": false, "headers": true, "name": id, "cluster": "envoy-nats", "dynamic": false, "lnoc": true})
	require.NoError(t, err)
	conn := dialFrom(t, local, port)
	_, err = conn.Write([]byte("CONNECT " + string(connect) + "\r\n"))
	require.NoError(t, err)
	reader := bufio.NewReader(conn)
	awaitAnswers(t, conn)
	first, err := reader.ReadString('\n')
	require.NoError(t, err)
	var info map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(first), "INFO ")), &info))
	for _, key := range []string{"nonce", "compression", "route_pool_size", "route_pool_idx", "connect_urls", "auth_required"} {
		delete(info, key)
	}
	info["server_id"], info["server_name"], info["gossip_mode"] = id, name, 1
	info["ip"] = "nats-route://" + net.JoinHostPort(local, "1") + "/"
	infoOut, err := json.Marshal(info)
	require.NoError(t, err)
	require.NoError(t, conn.SetDeadline(time.Time{}))
	_, err = conn.Write([]byte("INFO " + string(infoOut) + "\r\nPING\r\n"))
	require.NoError(t, err)
	f := &fakeRoute{conn: conn, pong: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(f.done)
		ponged := false
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			switch strings.TrimSpace(line) {
			case "PING":
				_, _ = conn.Write([]byte("PONG\r\n"))
			case "PONG":
				if !ponged {
					ponged = true
					close(f.pong)
				}
			}
		}
	}()
	return f
}

func (f *fakeRoute) awaitPong(t *testing.T) {
	t.Helper()
	select {
	case <-f.pong:
	case <-f.done:
		select {
		case <-f.pong:
		default:
			t.Fatal("the server closed the fake route before it answered its PING")
		}
	case <-testwait.Context(t).Done():
		t.Fatal("the server did not answer the fake route's PING before this binary's waits gave up")
	}
}

func (f *fakeRoute) close() {
	_ = f.conn.Close()
	<-f.done
}

func (f *fakeRoute) localPort() string { return strconv.Itoa(f.conn.LocalAddr().(*net.TCPAddr).Port) }

func refusedRouteLogin(t *testing.T, local string, port int) string {
	t.Helper()
	dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(local)}}
	conn, err := dialer.DialContext(testwait.Context(t), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the refused route: %v", err)
		}
	}()
	_, err = conn.Write([]byte(`CONNECT {"verbose":false,"pedantic":false,"tls_required":false,"name":"stranger","cluster":"envoy-nats"}` + "\r\nPING\r\n"))
	require.NoError(t, err)
	awaitAnswers(t, conn)
	reader := bufio.NewReader(conn)
	info, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(info, "INFO "), info)
	answer, _ := reader.ReadString('\n')
	return strings.TrimSpace(answer)
}

func strayAddressDialer() net.Dialer {
	return net.Dialer{LocalAddr: &net.TCPAddr{IP: testport.LoopbackIP()}}
}

func requireNoStrayReaches(t *testing.T, name, host string, port int) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	named := fmt.Sprintf(`"server_name":%q`, name)
	own := net.JoinHostPort(host, strconv.Itoa(port))
	require.Contains(t, firstLine(t, own), named, "control: the INFO %s sends at %s names it", name, own)
	stray := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	dialer := strayAddressDialer()
	conn, err := dialer.DialContext(testwait.Context(t), "tcp", stray)
	if err != nil {
		require.ErrorIs(t, err, syscall.ECONNREFUSED, "a dial of %s was neither taken nor refused, so whether it reaches %s is unknown", stray, name)
		t.Logf("a client at %s reaches nothing (%v); %s listens at %s", stray, err, name, own)
		return
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the stray connection: %v", err)
		}
	}()
	awaitAnswers(t, conn)
	reader := bufio.NewReader(conn)
	prefix, err := reader.Peek(1)
	if errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) {
		require.Contains(t, firstLine(t, own), named, "control: %s still greets a client at %s first", name, own)
		t.Logf("a client at %s reaches a listener that closes without a greeting, not %s, which listens at %s", stray, name, own)
		return
	}
	require.NoError(t, err, "the listener at %s sent no first byte. Whether it is %s is unknown", stray, name)
	if prefix[0] == 0 {
		frame, err := http2.NewFramer(nil, reader).ReadFrame()
		require.NoError(t, err, "the listener at %s sent an invalid HTTP/2 frame", stray)
		settings, ok := frame.(*http2.SettingsFrame)
		if !ok {
			t.Fatalf("the listener at %s sent %T, not an HTTP/2 SETTINGS greeting", stray, frame)
		}
		require.False(t, settings.IsAck(), "the listener at %s sent a SETTINGS acknowledgement, not a server greeting", stray)
		t.Logf("a client at %s reaches an HTTP/2 listener, not %s, which listens at %s", stray, name, own)
		return
	}
	info, err := reader.ReadString('\n')
	require.NoError(t, err, "the listener at %s sent no whole line. Whether it is %s is unknown", stray, name)
	require.NotContains(t, info, named, "a client at %s reached %s, which listens at %s", stray, name, own)
	t.Logf("a client at %s reaches another listener, not %s, which listens at %s", stray, name, own)
}

func firstLine(t *testing.T, address string) string {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", address)
	require.NoError(t, err)
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the INFO connection: %v", err)
		}
	}()
	awaitAnswers(t, conn)
	line, err := bufio.NewReader(conn).ReadString('\n')
	require.NoError(t, err)
	return line
}

func strayRouteLogin(t *testing.T, s *stagedServer) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.route)))
	require.NoError(t, err)
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the stray route: %v", err)
		}
	}()
	_, err = conn.Write([]byte(`CONNECT {"user":"route","pass":"` + strings.Repeat("s", 32) + `","verbose":false,"pedantic":false,"name":"stray"}` + "\r\nPING\r\n"))
	require.NoError(t, err)
	awaitAnswers(t, conn)
	reader := bufio.NewReader(conn)
	_, err = reader.ReadString('\n')
	require.NoError(t, err)
	_, _ = reader.ReadString('\n')
}

func clientLine(t *testing.T, s *stagedServer, text string) string {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", net.JoinHostPort(s.host, strconv.Itoa(s.client)))
	require.NoError(t, err)
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the forged-line client: %v", err)
		}
	}()
	_, err = conn.Write([]byte(`CONNECT {"verbose":false,"pedantic":false,"protocol":1}` + "\r\nPING\r\n"))
	require.NoError(t, err)
	awaitAnswers(t, conn)
	reader := bufio.NewReader(conn)
	_, err = reader.ReadString('\n')
	require.NoError(t, err)
	pong, _ := reader.ReadString('\n')
	_, err = conn.Write([]byte("-ERR " + text + "\r\n"))
	require.NoError(t, err)
	_, _ = reader.ReadString('\n')
	return strings.TrimSpace(pong)
}

type rotatedAt struct {
	routes.Source
	marker string
}

func (r rotatedAt) Log(ctx context.Context, pod string) ([]byte, error) {
	log, err := r.Source.Log(ctx, pod)
	if err != nil {
		return log, err
	}
	at := strings.LastIndex(string(log), r.marker)
	if at < 0 {
		return log, nil
	}
	return log[strings.LastIndex(string(log[:at]), "\n")+1:], nil
}

type restartOnLog struct {
	*stagedHub
	t   *testing.T
	pod string
	did bool
}

func (r *restartOnLog) Log(ctx context.Context, pod string) ([]byte, error) {
	if pod == r.pod && !r.did {
		r.did = true
		r.restart(r.t, r.server(pod))
	}
	return r.stagedHub.Log(ctx, pod)
}

type bareOnLog struct {
	*stagedHub
	t    *testing.T
	pod  string
	from string
	conn net.Conn
	read []byte
}

func (b *bareOnLog) Log(ctx context.Context, pod string) ([]byte, error) {
	if pod == b.pod && b.conn == nil {
		s := b.server(pod)
		b.conn = dialFrom(b.t, b.from, s.route)
		prefix := []byte("] " + b.from + ":" + strconv.Itoa(b.conn.LocalAddr().(*net.TCPAddr).Port) + " - rid:")
		// The wait reads the log the check is given, whose lines the stamper has read whole, and
		// cuts it after the first whole line that logs the connection's creation.
		b.read = testwait.Until(b.t, "the bare connection's creation in the log", func() ([]byte, bool) {
			current, err := b.stagedHub.Log(ctx, pod)
			require.NoError(b.t, err)
			at := 0
			for line := range bytes.Lines(current) {
				at += len(line)
				if bytes.Contains(line, prefix) && bytes.HasSuffix(line, []byte(" - Route connection created\n")) {
					return current[:at], true
				}
			}
			return nil, false
		})
		return b.read, nil
	}
	log, err := b.stagedHub.Log(ctx, pod)
	if pod == b.pod {
		b.read = log
	}
	return log, err
}
