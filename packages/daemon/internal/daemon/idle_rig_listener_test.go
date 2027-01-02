package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/presence"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const readServiceRecordPeriod = 30 * time.Second

const roleServiceReady = testwait.Span(30 * time.Second)

type idleRigListener struct {
	t      *testing.T
	url    string
	socket *os.File
	cmd    *exec.Cmd
	port   int
	log    string
	stop   func()
}

func startIdleRigListener(t *testing.T, natsURL, machine string, env ...string) *idleRigListener {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	narrowNotificationStream(t, conn)
	testbuild.ProvisionFixtureBuckets(t, natsURL, "-private-projects-synced", "-role-stores")
	writeReadServiceRecord(t, conn)
	startRoleService(t, natsURL, tokenFile(t, testnkeys.ServiceToken(signInRoleService, time.Now().Add(time.Hour))))
	socket, port := heldSocket(t)
	return startProvisionedListener(t, natsURL, machine, socket, port, env...)
}

func narrowNotificationStream(t *testing.T, conn *nats.Conn) {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("ENVOY_NOTIFICATIONS")
	if errors.Is(err, nats.ErrStreamNotFound) {
		return
	}
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	info.Config.Subjects = append(envoybustest.StreamConfig().Subjects, "notifications.envoy.notice.*.*")
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatalf("leave the role mailboxes out of the notification stream: %v", err)
	}
}

func writeReadServiceRecord(t *testing.T, conn *nats.Conn) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	since := time.Now().Add(-time.Hour)
	write := func() error {
		last, err := presence.LastServiceRecord(ctx, conn, native.ReadServiceKey)
		if err != nil {
			return err
		}
		_, err = presence.WriteServiceRecord(ctx, conn, native.ReadServiceKey,
			presence.ServiceRecord{Since: since, StoredAt: time.Now().Add(-time.Second), Revision: last.Revision})
		return err
	}
	if err := write(); err != nil {
		stop()
		t.Fatalf("write the record of the read service: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(readServiceRecordPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := write(); err != nil && ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "idle rig: write the record of the read service: %v\n", err)
				}
			}
		}
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
}

func startRoleService(t *testing.T, natsURL, tokenPath string, env ...string) {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/role-service")
	free, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("find a free port for the role service: %v", err)
	}
	address := free.Addr().String()
	_ = free.Close()
	service, logs := exec.Command(binary), &syncBuffer{}
	service.Stdout, service.Stderr = logs, logs
	service.Env = append([]string{"NATS_URLS=" + natsURL, natscred.ServiceTokenFileEnvVar + "=" + tokenPath, "ENVOY_ROLE_LISTEN_ADDR=" + address}, env...)
	if err := service.Start(); err != nil {
		t.Fatalf("start the role service: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = service.Wait()
	}()
	t.Cleanup(func() {
		_ = service.Process.Kill()
		<-ended
		if t.Failed() {
			t.Logf("the role service logged:\n%s", logs)
		}
	})
	client := &http.Client{Timeout: 5 * time.Second}
	testwait.Eventually(t, "the role service to be ready", func() bool {
		select {
		case <-ended:
			t.Fatalf("the role service ended before it was ready: %v", service.ProcessState)
		default:
		}
		response, err := client.Get("http://" + address + "/readyz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}, roleServiceReady)
}

func startProvisionedListener(t *testing.T, natsURL, machine string, socket *os.File, port int, env ...string) *idleRigListener {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	home := testtmp.Dir(t, "listener.log")
	logs := filepath.Join(home, "listener.log")
	file, err := os.Create(logs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		tail, omitted, err := idleRigLogTail(logs)
		switch {
		case err != nil:
			t.Logf("the Envoy listener's log %s could not be read back: %v", logs, err)
		case tail == "":
			t.Logf("the Envoy listener's log %s is empty: the listener wrote nothing to it", logs)
		case omitted > 0:
			t.Logf("the Envoy listener's log %s, its last %d bytes, %d earlier bytes left out:\n%s", logs, len(tail), omitted, tail)
		default:
			t.Logf("the Envoy listener's log %s, whole, %d bytes:\n%s", logs, len(tail), tail)
		}
	})
	t.Cleanup(func() { _ = file.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = home
	cmd.Env = append(append(os.Environ(),
		"HOME="+home, "PORT="+fmt.Sprint(port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID="+machine, "NATS_URLS="+natsURL), env...)
	cmd.ExtraFiles = []*os.File{socket}
	cmd.Stdout, cmd.Stderr = file, file
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start the Envoy listener: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	l := &idleRigListener{t: t, url: "http://127.0.0.1:" + fmt.Sprint(port), socket: socket, cmd: cmd, port: port, log: logs}
	var once sync.Once
	l.stop = func() {
		once.Do(func() {
			cancel()
			pid := cmd.Process.Pid
			testwait.Until(t, fmt.Sprintf("the Envoy listener (pid %d) to end after its kill (the reading is its state in /proc)", pid), func() (string, bool) {
				select {
				case <-done:
					return "ended", true
				default:
					return idleRigProcessState(pid), false
				}
			})
		})
	}
	t.Cleanup(l.stop)
	idleRigEventually(t, "the Envoy listener answering /healthz healthy", func() bool {
		replies, cancelReplies := replyContext(t)
		defer cancelReplies()
		request, err := http.NewRequestWithContext(replies, http.MethodGet, l.url+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var body struct {
			Status string `json:"status"`
		}
		if json.NewDecoder(response.Body).Decode(&body) != nil {
			return false
		}
		return body.Status == "healthy"
	})
	return l
}

func idleRigProcessState(pid int) string {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return fmt.Sprintf("/proc/%d/status: %v", pid, err)
	}
	state := "no State line"
	for line := range strings.SplitSeq(string(status), "\n") {
		if strings.HasPrefix(line, "State:") {
			state = strings.TrimSpace(line)
		}
	}
	wchan, err := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", pid))
	if err != nil {
		return state
	}
	return state + ", wchan " + string(wchan)
}

func (l *idleRigListener) publish(body map[string]any) (int, string) {
	l.t.Helper()
	return l.stored("/v1/messages/publish", body)
}

func (l *idleRigListener) send(body map[string]any) (int, string) {
	l.t.Helper()
	return l.stored("/v1/messages/send", body)
}

func (l *idleRigListener) stored(path string, body map[string]any) (int, string) {
	l.t.Helper()
	var status int
	var answer string
	testwait.Holds(testwait.Remaining(l.t), testwait.Poll, func() bool {
		status, answer = l.call(path, body)
		return status != http.StatusServiceUnavailable || !strings.Contains(answer, `"code":"maybe_stored"`)
	})
	return status, answer
}

func (l *idleRigListener) call(path string, body map[string]any) (int, string) {
	l.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	replies, cancelReplies := replyContext(l.t)
	defer cancelReplies()
	request, err := http.NewRequestWithContext(replies, http.MethodPost, l.url+path, bytes.NewReader(encoded))
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	return l.answer(request)
}

func (l *idleRigListener) answer(request *http.Request) (int, string) {
	l.t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		l.t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		l.t.Fatal(err)
	}
	return response.StatusCode, string(read)
}
