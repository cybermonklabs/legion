package e2e

import (
	"bytes"
	binenc "encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestASignalDuringListenerStartupExitsCleanly(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		for _, role := range []string{"gateway", "driver"} {
			t.Run(role, func(t *testing.T) {
				r := newRig(t, m)
				n, command := int32(1), role
				if m == together {
					command = "run"
					if role == "driver" {
						// In one process the gateway subscribes before the driver starts.
						n++
					}
				}
				dsn, blocked := holdListenerStartup(t, r.dsn, n)
				r.proxyDSNFile = r.file("held-listener-dsn", dsn+"\n")
				if command == "gateway" {
					r.dsnFile = r.proxyDSNFile
				}
				p := r.spawn(command)
				testwait.ReceiveWithin(t, 30*time.Second, "the listener's startup packet", "the proxy must intercept the Postgres subscription", blocked)
				if m == together && role == "driver" {
					r.waitListening(p, r.gatewayAddr)
				}
				if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				testwait.ReceiveWithin(t, 10*time.Second, "process exit", "SIGTERM must stop the blocked listener startup", p.exited)
				if p.err != nil {
					t.Fatalf("%s exited with %v on SIGTERM during listener startup:\n%s", p.role, p.err, tail(p.log))
				}
				if output := tail(p.log); strings.Contains(output, "legion harness "+command+":") {
					t.Fatalf("%s printed a command error on SIGTERM:\n%s", p.role, output)
				}
			})
		}
	})
}

// Holding only the target LISTEN connection lets the process finish its other startup steps.
func holdListenerStartup(t *testing.T, dsn string, nth int32) (string, <-chan struct{}) {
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
	var seen atomic.Int32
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
				if bytes.Contains(startup, []byte("\x00application_name\x00legion harness listen\x00")) && seen.Add(1) == nth {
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

// One turn of `legion harness run` through the Anthropic Messages API. Bazel always uses the
// local model fixture; so does plain Go unless the live gateway is configured. To run the live
// smoke, set LEGION_TEST_PG_DSN to a scratch Postgres server and set the three variables below.
//
//	LEGION_HARNESS_E2E_GATEWAY_URL=http://api.model-gateway.internal:4000
//	LEGION_HARNESS_E2E_GATEWAY_KEY_FILE=/var/run/model-gateway-key/key
//	LEGION_HARNESS_E2E_GATEWAY_MODEL=claude-sonnet-5-5
//
// From packages/daemon:
//
//	go test -count=1 -v -run '^TestASmokeTurnAgainstTheModelGateway$' ./internal/agentsession/e2e
func TestASmokeTurnAgainstTheModelGateway(t *testing.T) {
	testdb.RequireUnderBazel(t)
	url, key, model := os.Getenv("LEGION_HARNESS_E2E_GATEWAY_URL"), os.Getenv("LEGION_HARNESS_E2E_GATEWAY_KEY_FILE"), os.Getenv("LEGION_HARNESS_E2E_GATEWAY_MODEL")
	live := os.Getenv("TEST_SRCDIR") == "" && (url != "" || key != "" || model != "")
	if live && (url == "" || key == "" || model == "" || os.Getenv("LEGION_TEST_PG_DSN") == "") {
		t.Fatal("live smoke needs LEGION_HARNESS_E2E_GATEWAY_URL, LEGION_HARNESS_E2E_GATEWAY_KEY_FILE, LEGION_HARNESS_E2E_GATEWAY_MODEL, and LEGION_TEST_PG_DSN")
	}
	r := newRig(t, together)
	prompt, wantOutput := "audit-transfer", "transferred"
	if live {
		prompt, wantOutput = "Run the bash command `echo legion-smoke-$((6*7))`, then tell me exactly what it printed.", "legion-smoke-42"
		r.file("models.yaml", fmt.Sprintf(`providers:
  gateway:
    api: anthropic-messages
    base_url: %s
    token_file: %s
    account: e2e
    api_version: "2023-06-01"
roles:
  default: [gateway/%s]
`, url, key, model))
		r.file("agents/worker.md", fmt.Sprintf("---\nname: worker\ndescription: The smoke turn's agent.\nmodel: gateway/%s\n---\nYou are a careful assistant. Use the tools you are given.\n", model))
	} else {
		r.file("work/audit-transfer-go", "")
	}
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	end := c.prompt(sid, prompt, "").wait(t, 5*time.Minute)
	evs := r.events(sid)
	var replies []string
	for _, ev := range ofKind(evs, event.KindModelReply) {
		reply := decode[event.ModelReply](t, ev)
		replies = append(replies, text(reply.Items))
		t.Logf("model_reply seq %d: model %s, api %s, finish %s, usage %+v", ev.Seq, reply.Model, reply.API, reply.Finish, reply.Usage)
	}
	ran := false
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		plan := decode[event.ToolPlanned](t, ev)
		_, res, ok := resultOf(t, evs, plan.CallID)
		t.Logf("%s %s: %s %q", plan.Name, plan.Args, res.Status, resultText(res))
		ran = ran || (ok && plan.Name == "bash" && strings.Contains(resultText(res), wantOutput))
	}
	t.Logf("the turn ended %+v; the model said: %q", end, replies)
	if end.Code != string(event.CodeDone) || !ran || !strings.Contains(strings.Join(replies, "\n"), wantOutput) {
		t.Fatalf("the smoke turn ended %s, ran bash with the expected output: %v; want done, the command run, and its output reported", end.Code, ran)
	}
	if !live {
		// The fixture's answer is scripted. Check that the harness sent the actual Bash output
		// back to the model rather than relying on that answer to prove it received the result.
		testwait.Eventually(t, "the model to receive the Bash output", func() bool {
			for _, req := range r.model.forRule(t, prompt) {
				for _, result := range req.toolResults() {
					if !result.isError && strings.Contains(result.text, wantOutput) {
						return true
					}
				}
			}
			return false
		})
	}
}

// text is the text of items' message parts.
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
			// Every part receives the same deployment file; each command must select its role.
			config := r.file("topology.yaml", fmt.Sprintf(`harness:
  models:
    %s
  agents_dir: %q
  record_dir: %q
  output_dir: %q
  toolwrap: %q
  executor:
    workdir: %q
`, strings.ReplaceAll(strings.TrimSuffix(string(models), "\n"), "\n", "\n    "),
				r.agentsDir, r.recordDir, r.outputDir, binary(t, "legion-toolwrap"), r.workDir))
			executor = r.spawnCommand("executor", r.workDir, append(r.args("executor"), "--config", config))
			driver = r.spawnCommand("driver", r.workDir, append(r.args("driver"), "--config", config))
			gateway = r.spawnCommand("gateway", r.workDir, append(r.args("gateway"), "--config", config))
			r.waitListening(gateway, r.gatewayAddr)
			// A standalone driver may serve the prompt as soon as it sees the executor's
			// registration. A gateway that mistakenly runs all parts has no registry row.
			testwait.Eventually(t, "the standalone executor or an active in-process executor", func() bool {
				_, err := r.log.ResolveExecutor(r.ctx, executorID)
				return err == nil || auditProcessFiles(t, gateway.pid())[filepath.Join(r.recordDir, ".lock")]
			})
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
		toolParent, _ := auditProcessRelation(t, rec.Supervisor)
		holder := r.auditHead(sid).LeaseOwner
		same := auditOwnsListener(t, gateway.pid(), r.gatewayAddr) &&
			strings.HasSuffix(holder, fmt.Sprintf("-%d", gateway.pid())) && toolParent == gateway.pid()
		if m == together && !same {
			t.Fatalf("the default run used more than one process: gateway command pid %d, lease holder %q, executor pid %d", gateway.pid(), holder, toolParent)
		}
		if m == apart {
			if same {
				t.Fatal("the split commands ran in one process")
			}
			if !auditOwnsListener(t, gateway.pid(), r.gatewayAddr) ||
				!strings.HasSuffix(holder, fmt.Sprintf("-%d", driver.pid())) ||
				toolParent != executor.pid() || !auditOwnsListener(t, executor.pid(), r.executorAddr) {
				t.Fatalf("split roles do not match the three processes: gateway %d, driver %d (lease %q), executor %d (tool supervisor parent %d)",
					gateway.pid(), driver.pid(), holder, executor.pid(), toolParent)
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
	base := fmt.Sprintf("/proc/%d", pid)
	sockets := auditProcessFiles(t, pid)
	hexPort := fmt.Sprintf(":%04X", n)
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
			if len(f) > 9 && strings.HasSuffix(f[1], hexPort) && f[3] == "0A" && sockets["socket:["+f[9]+"]"] {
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
