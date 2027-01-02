package e2e

import (
	"bytes"
	"context"
	binenc "encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestASignalDuringListenerStartupExitsCleanly(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		for _, role := range []struct{ name, subscriber string }{{"gateway", "gateway"}, {"driver", "wake"}} {
			t.Run(role.name, func(t *testing.T) {
				r := newRig(t, m)
				command := role.name
				if m == together {
					command = "run"
				}
				dsn, blocked := holdListenerStartup(t, r.dsn, role.subscriber)
				r.proxyDSNFile = r.file("held-listener-dsn", dsn+"\n")
				if command == "gateway" {
					r.dsnFile = r.proxyDSNFile
				}
				p := r.spawn(command)
				testwait.ReceiveWithin(t, 30*time.Second, "the listener's startup packet", "the proxy must intercept the Postgres subscription", blocked)
				if m == together && role.name == "driver" {
					r.waitListening(p, r.gatewayAddr)
				}
				if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				testwait.ReceiveWithin(t, 10*time.Second, "process exit", "SIGTERM must stop the blocked listener startup", p.exited)
				if p.err != nil {
					t.Fatalf("%s exited with %v on SIGTERM during listener startup:\n%s", p.role, p.err, tail(p.log))
				}
				if output := tail(p.log); strings.Contains(output, "legion-harness "+command+":") {
					t.Fatalf("%s printed a command error on SIGTERM:\n%s", p.role, output)
				}
			})
		}
	})
}

func holdListenerStartup(t *testing.T, dsn, subscriber string) (string, <-chan struct{}) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	upstream := u.Host
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	u.Host = listener.Addr().String()
	params := u.Query()
	params.Set("sslmode", "disable")
	u.RawQuery = params.Encode()
	blocked := make(chan struct{})
	target := []byte("\x00application_name\x00legion-harness listen " + subscriber + "\x00")
	var held atomic.Bool
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var size [4]byte
				if _, err := io.ReadFull(conn, size[:]); err != nil {
					return
				}
				n := binenc.BigEndian.Uint32(size[:])
				if n < 8 || n > 10000 {
					return
				}
				startup := make([]byte, n)
				copy(startup, size[:])
				if _, err := io.ReadFull(conn, startup[4:]); err != nil {
					return
				}
				if bytes.Contains(startup, target) && held.CompareAndSwap(false, true) {
					close(blocked)
					_, _ = io.Copy(io.Discard, conn)
					return
				}
				server, err := net.DialTimeout("tcp", upstream, time.Second)
				if err != nil {
					return
				}
				defer server.Close()
				if _, err := server.Write(startup); err != nil {
					return
				}
				go func() {
					_, _ = io.Copy(server, conn)
					_ = server.Close()
				}()
				_, _ = io.Copy(conn, server)
			}()
		}
	}()
	return u.String(), blocked
}

const smokePrompt = "Run the bash command `echo legion-smoke-$((6*7))`, then tell me exactly what it printed."

func TestASmokeTurnAgainstTheModelGateway(t *testing.T) {
	r := newRig(t, together)
	callID, logged := smokeTurn(t, r, 30*time.Second)
	requests := r.model.requests(t)
	if len(requests) != 2 {
		t.Fatalf("the gateway got %d requests; want two", len(requests))
	}
	if requests[0].Rule != "smoke-turn" || requests[1].Rule != "smoke-turn" {
		t.Fatalf("the gateway matched rules %q and %q; want smoke-turn twice", requests[0].Rule, requests[1].Rule)
	}
	if results := requests[0].toolResults(); len(results) != 0 {
		t.Fatalf("the first gateway request already has tool results: %+v", results)
	}
	results := requests[1].toolResults()
	if len(results) != 1 || results[0].call != callID || results[0].isError {
		t.Fatalf("the second gateway request sent %+v; want one successful result of bash call %s", results, callID)
	}
	want := []event.Content{{Type: "text", Text: "legion-smoke-42\n"}}
	if notice := r.groupOnlyNotice("run"); notice != "" {
		want = append(want, event.Content{Type: "text", Text: event.HarnessNotice(notice)})
	}
	if !reflect.DeepEqual(logged.Result.Content, want) {
		t.Fatalf("the logged bash result's content is %+v; want %+v", logged.Result.Content, want)
	}
	texts := make([]string, 0, len(want))
	for _, item := range want {
		texts = append(texts, item.Text)
	}
	if sent := []resultItem{{Type: "text", Text: strings.Join(texts, "\n")}}; !slices.Equal(results[0].items, sent) {
		t.Fatalf("the model got the bash result as %+v; want %+v", results[0].items, sent)
	}
}

func (r *rig) groupOnlyNotice(role string) string {
	r.t.Helper()
	r.mu.Lock()
	p := r.procs[role]
	r.mu.Unlock()
	if p == nil {
		r.t.Fatalf("no %s process", role)
	}
	data, err := os.ReadFile(p.log)
	if err != nil {
		r.t.Fatal(err)
	}
	const start, end = "Only process-group cleanup is available on this executor: ", " Tools that leave the group can survive a stop."
	_, after, ok := strings.Cut(string(data), start)
	if !ok {
		return ""
	}
	reason, _, ok := strings.Cut(after, end)
	if !ok || strings.Contains(reason, "\n") {
		r.t.Fatalf("%s logged an unfinished group-only notice: %q", role, start+after)
	}
	return start + reason + end
}

func smokeTurn(t *testing.T, r *rig, limit time.Duration) (string, event.ToolResult) {
	t.Helper()
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	end := c.prompt(sid, smokePrompt, "").wait(t, limit)
	evs := r.events(sid)
	var replies []string
	for _, ev := range ofKind(evs, event.KindModelReply) {
		reply := decode[event.ModelReply](t, ev)
		replies = append(replies, text(reply.Items))
		t.Logf("model_reply seq %d: model %s, api %s, finish %s, usage %+v", ev.Seq, reply.Model, reply.API, reply.Finish, reply.Usage)
	}
	var bashCall string
	var bashResult event.ToolResult
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		plan := decode[event.ToolPlanned](t, ev)
		_, res, ok := resultOf(t, evs, plan.CallID)
		t.Logf("%s %s: %s %q", plan.Name, plan.Args, res.Status, resultText(res))
		if ok && plan.Name == "bash" && strings.Contains(resultText(res), "legion-smoke-42") {
			bashCall, bashResult = plan.CallID, res
		}
	}
	t.Logf("the turn ended %+v; the model said: %q", end, replies)
	if end.Code != string(event.CodeDone) || bashCall == "" || !strings.Contains(strings.Join(replies, "\n"), "legion-smoke-42") {
		t.Fatalf("the smoke turn ended %s, ran bash with the expected output: %v; want done, the command run, and its output reported", end.Code, bashCall != "")
	}
	return bashCall, bashResult
}

func text(items []event.Item) string {
	var parts []string
	for _, item := range items {
		for _, p := range item.Content {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
	}
	return strings.Join(parts, "")
}

func TestOneBinaryDefaultAndSplit(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		var gateway, driver, executor *proc
		if m == together {
			gateway = r.start("run")
			driver, executor = gateway, gateway
		} else {
			models, err := os.ReadFile(r.modelsFile)
			if err != nil {
				t.Fatal(err)
			}
			config := r.file("topology.yaml", fmt.Sprintf(`harness:
  models:
    %s
  agents_dir: %q
  record_dir: %q
  output_dir: %q
  toolwrap: %q
`, strings.ReplaceAll(strings.TrimSuffix(string(models), "\n"), "\n", "\n    "),
				r.agentsDir, r.recordDir, r.outputDir, binary(t, "legion-toolwrap")))
			executor = r.spawnCommand("executor", r.workDir, append(r.args("executor"), "--config", config))
			driver = r.spawnCommand("driver", r.workDir, append(r.args("driver"), "--config", config))
			gateway = r.spawnCommand("gateway", r.workDir, append(r.args("gateway"), "--config", config))
			r.waitListening(gateway, r.gatewayAddr)
			testwait.Eventually(t, "the standalone executor or an active in-process executor", func() bool {
				_, err := r.log.ResolveExecutor(r.ctx, executorID)
				return err == nil || auditProcessFiles(t, gateway.pid())[filepath.Join(r.recordDir, ".lock")]
			})
			if auditOwnsListener(t, gateway.pid(), r.gatewayAddr) &&
				auditProcessFiles(t, gateway.pid())[filepath.Join(r.recordDir, ".lock")] && r.auditOwnsWake(gateway.pid()) {
				t.Fatal("the split commands ran in one process")
			}
		}
		c := r.dial()
		sid := r.session(c)
		turn := c.prompt(sid, "audit-transfer", "")
		start := r.waitEvent(sid, "the topology test's tool to start", event.KindToolStarted, nil)
		call := decode[event.ToolStarted](t, start).CallID
		rec := testwait.Until(t, "the topology test's tool to be running", func() (toolwrap.Record, bool) {
			got, ok := r.record(sid, call)
			return got, ok && got.State == toolwrap.StateRunning
		})
		// The session's reaper forks each tool's supervisor, and the executor starts the reaper:
		// the process that ran the tool is the supervisor's grandparent, with the reaper between.
		reaper, _ := auditProcessRelation(t, rec.Supervisor)
		if comm := auditProcessName(t, reaper); comm != "legion-toolreap" {
			t.Fatalf("the tool supervisor's parent %d is %q, not the session's reaper", reaper, comm)
		}
		toolOwner, _ := auditProcessRelation(t, reaper)
		holder := r.auditHead(sid).LeaseOwner
		same := auditOwnsListener(t, gateway.pid(), r.gatewayAddr) &&
			strings.HasSuffix(holder, fmt.Sprintf("-%d", gateway.pid())) && toolOwner == gateway.pid()
		if m == together && !same {
			t.Fatalf("the default run used more than one process: gateway command pid %d, lease holder %q, executor pid %d (the parent of reaper %d)", gateway.pid(), holder, toolOwner, reaper)
		}
		if m == apart {
			if same {
				t.Fatal("the split commands ran in one process")
			}
			if !auditOwnsListener(t, gateway.pid(), r.gatewayAddr) ||
				!strings.HasSuffix(holder, fmt.Sprintf("-%d", driver.pid())) ||
				toolOwner != executor.pid() || !auditOwnsListener(t, executor.pid(), r.executorAddr) {
				t.Fatalf("split roles do not match the three processes: gateway %d, driver %d (lease %q), executor %d (the tool's reaper %d has parent %d)",
					gateway.pid(), driver.pid(), holder, executor.pid(), reaper, toolOwner)
			}
		}
		r.file("work/audit-transfer-go", "")
		if end := turn.wait(t, 10*time.Second); end.Code != string(event.CodeDone) {
			t.Fatalf("turn in %s topology ended %s, want done", m, end.Code)
		}
	})
}

func auditOwnsListener(t *testing.T, pid int, addr string) bool {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	hexPort := fmt.Sprintf(":%04X", n)
	return auditOwnsSocket(t, pid, func(local, _, state string) bool {
		return strings.HasSuffix(local, hexPort) && state == "0A"
	})
}

func (r *rig) auditOwnsWake(pid int) bool {
	r.t.Helper()
	server, err := url.Parse(r.dsn)
	if err != nil {
		r.t.Fatal("invalid test database URL")
	}
	serverPort, err := strconv.Atoi(server.Port())
	if err != nil {
		r.t.Fatal("the test database URL names no port")
	}
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(r.ctx))
	clients := testwait.Until(r.t, "the driver's LISTEN connection", func() ([]int32, bool) {
		var ports []int32
		if err := conn.QueryRow(r.ctx, `select coalesce(array_agg(client_port), '{}') from pg_stat_activity
			where datname = current_database() and application_name = $1 and client_port is not null`,
			"legion-harness listen wake").Scan(&ports); err != nil {
			r.t.Fatal(err)
		}
		return ports, len(ports) > 0
	})
	serverHex := fmt.Sprintf(":%04X", serverPort)
	for _, client := range clients {
		clientHex := fmt.Sprintf(":%04X", client)
		if auditOwnsSocket(r.t, pid, func(local, remote, state string) bool {
			return strings.HasSuffix(local, clientHex) && strings.HasSuffix(remote, serverHex) && state == "01"
		}) {
			return true
		}
	}
	return false
}

func auditOwnsSocket(t *testing.T, pid int, matches func(local, remote, state string) bool) bool {
	t.Helper()
	base := fmt.Sprintf("/proc/%d", pid)
	sockets := auditProcessFiles(t, pid)
	for _, table := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(filepath.Join(base, "net", table))
		if os.IsNotExist(err) && table == "tcp6" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) > 9 && matches(f[1], f[2], f[3]) && sockets["socket:["+f[9]+"]"] {
				return true
			}
		}
	}
	return false
}

func auditProcessFiles(t *testing.T, pid int) map[string]bool {
	t.Helper()
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	fds, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	paths := make(map[string]bool, len(fds))
	for _, fd := range fds {
		path, err := os.Readlink(filepath.Join(dir, fd.Name()))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		paths[path] = true
	}
	return paths
}
