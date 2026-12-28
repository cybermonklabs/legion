package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
)

const controllerExecPath = "/api/v1/namespaces/legion/pods/issue/exec"

func TestControllerExecStreams(t *testing.T) {
	t.Parallel()
	upgrader := websocket.Upgrader{Subprotocols: []string{"v5.channel.k8s.io"}}
	argv := []string{"sh", "-c", "cat; echo stderr >&2; exit 42"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != controllerExecPath ||
			r.Header.Get("Authorization") != "Bearer controller-fixture" || query.Get("container") != "roles" ||
			query.Get("stdin") != "true" || query.Get("stdout") != "true" || query.Get("stderr") != "true" ||
			!reflect.DeepEqual(query["command"], argv) {
			t.Errorf("unexpected exec request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected exec request", http.StatusBadRequest)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		messageType, input, err := conn.ReadMessage()
		if err != nil || messageType != websocket.BinaryMessage || !bytes.Equal(input, []byte("\x00stdin")) {
			t.Errorf("stdin frame = %q, type %d, error %v", input, messageType, err)
			return
		}
		for _, frame := range []string{
			"\x01stdout",
			"\x02stderr",
			"\x03" + `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"42"}]}}`,
		} {
			if err := conn.WriteMessage(websocket.BinaryMessage, []byte(frame)); err != nil {
				t.Error(err)
				return
			}
		}
		if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	streams := remotecommand.StreamOptions{Stdin: strings.NewReader("stdin"), Stdout: &stdout, Stderr: &stderr}
	config := &rest.Config{Host: server.URL, BearerToken: "controller-fixture", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	err := controllerExec(ctx, config, "legion", "issue", "roles", argv, streams)
	if err != clicmd.ExitCode(42) || stdout.String() != "stdout" || stderr.String() != "stderr" {
		t.Fatalf("exec returned %v, stdout %q, stderr %q", err, &stdout, &stderr)
	}
}

func TestControllerExecCancelsConnection(t *testing.T) {
	t.Parallel()
	upgrader := websocket.Upgrader{Subprotocols: []string{"v5.channel.k8s.io"}}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	closed := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		cancel(errors.New("terminated signal received"))
		_, _, err = conn.ReadMessage()
		closed <- err
	}))
	defer server.Close()
	config := &rest.Config{Host: server.URL}
	deadline, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if err := controllerExec(deadline, config, "legion", "issue", "roles", []string{"sleep", "60"}, remotecommand.StreamOptions{Stdout: &bytes.Buffer{}}); err != clicmd.ExitCode(143) {
		t.Fatalf("exec returned %v, want exit status 143", err)
	}
	select {
	case err := <-closed:
		var closeError *websocket.CloseError
		if !errors.As(err, &closeError) {
			t.Fatalf("server did not observe a closed stream: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("server did not report the connection closing")
	}
}

func TestControllerExecReportsServerRefusal(t *testing.T) {
	t.Parallel()
	const message = `pods "foreign" is forbidden: controller cannot create resource "pods/exec"`
	methods := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods <- r.Method
		if r.URL.Path != "/api/v1/namespaces/legion/pods/foreign/exec" {
			t.Errorf("unexpected request to %s", r.URL.Path)
		}
		if r.Method == http.MethodGet {
			http.Error(w, "WebSocket upgrade unsupported", http.StatusBadRequest)
			return
		}
		http.Error(w, message, http.StatusForbidden)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	config := &rest.Config{Host: server.URL}
	err := controllerExec(ctx, config, "legion", "foreign", "roles", []string{"true"}, remotecommand.StreamOptions{Stdout: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), message) {
		t.Fatalf("exec error = %v, want %q", err, message)
	}
	close(methods)
	var got []string
	for method := range methods {
		got = append(got, method)
	}
	if !reflect.DeepEqual(got, []string{http.MethodGet, http.MethodPost}) {
		t.Fatalf("methods = %v, want WebSocket GET followed by SPDY POST", got)
	}
}

func TestControllerExecRejectsSPDYRedirect(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != controllerExecPath {
			t.Errorf("unexpected %s request to %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			http.Error(w, "WebSocket upgrade unsupported", http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("unexpected exec method %s", r.Method)
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		http.Redirect(w, r, "/api/v1/namespaces/legion/pods/issue", http.StatusSeeOther)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	config := &rest.Config{Host: server.URL}
	err := controllerExec(ctx, config, "legion", "issue", "roles", []string{"true"}, remotecommand.StreamOptions{Stdout: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "redirect not allowed") {
		t.Fatalf("exec error = %v, want a redirect refusal", err)
	}
}

func TestControllerExecRequiresExplicitTargetAndCommand(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	args := []string{"legion", "controller", "exec", "--namespace", "legion", "--pod", "issue", "--container", "roles"}
	if status := run(t.Context(), append(args, "true"), &stdout, &stderr); status != 2 || !strings.Contains(stderr.String(), "follows --") {
		t.Fatalf("missing delimiter: status %d, stderr %q", status, &stderr)
	}
	stdout.Reset()
	stderr.Reset()
	if status := run(t.Context(), append(args[:7:7], "--", "true"), &stdout, &stderr); status != 2 || !strings.Contains(stderr.String(), "give --namespace, --pod and --container") {
		t.Fatalf("missing container: status %d, stderr %q", status, &stderr)
	}
}
