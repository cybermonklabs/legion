//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

const sessionsDefaultModel = "claude-opus-5-5"

func startSessionsListener(t *testing.T, logs, natsURL string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	held, port := heldSocket(t)
	command := exec.Command(binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=approved-version-news", "NATS_URLS=" + natsURL,
	}
	command.ExtraFiles = []*os.File{held}
	log := sessionsLog(t, logs, "listener.log", nil)
	command.Stdout, command.Stderr = log, log
	startSessionsProcess(t, "the Envoy listener", command)
	_ = held.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	sessionsAwait(t, "the Envoy listener's /healthz to answer healthy", 90*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}

func sessionsLog(t *testing.T, logs, name string, also io.Writer) io.Writer {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(logs, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { file.Close() })
	if also == nil {
		return file
	}
	return io.MultiWriter(file, also)
}

func startSessionsProcess(t *testing.T, what string, command *exec.Cmd) {
	t.Helper()
	if err := command.Start(); err != nil {
		t.Fatalf("start %s: %v", what, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-exited
		}
	})
}

func sessionsAwait(t *testing.T, what string, within time.Duration, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for %s", within, what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

type sessionsTranscript struct {
	envoy   []string
	user    []string
	inputs  []string
	calls   []sessionsCall
	results []string
}

type sessionsCall struct {
	name string
	args map[string]any
	text string
}

func sessionsReadTranscript(body []byte) sessionsTranscript {
	var read sessionsTranscript
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Message    *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		switch {
		case entry.Type == "custom_message" && entry.CustomType == "envoy-message":
			read.envoy = append(read.envoy, sessionsText(entry.Content))
			read.inputs = append(read.inputs, read.envoy[len(read.envoy)-1])
		case entry.Type == "message" && entry.Message != nil && entry.Message.Role == "user":
			read.user = append(read.user, sessionsText(entry.Message.Content))
			read.inputs = append(read.inputs, read.user[len(read.user)-1])
		case entry.Type == "message" && entry.Message != nil && entry.Message.Role == "assistant":
			var parts []struct {
				Type      string          `json:"type"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(entry.Message.Content, &parts)
			for _, part := range parts {
				if part.Type == "toolCall" {
					read.calls = append(read.calls, sessionsToolCall(part.Name, part.Arguments))
				}
			}
		case entry.Type == "message" && entry.Message != nil && entry.Message.Role == "toolResult":
			read.results = append(read.results, sessionsText(entry.Message.Content))
		}
	}
	return read
}

func sessionsText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &parts)
	said := make([]string, 0, len(parts))
	for _, part := range parts {
		said = append(said, part.Text)
	}
	return strings.Join(said, "\n")
}

func sessionsToolCall(name string, raw json.RawMessage) sessionsCall {
	var args map[string]any
	_ = json.Unmarshal(raw, &args)
	if path, _ := args["path"].(string); name == "write" && strings.HasPrefix(strings.TrimSpace(path), "xd://") {
		content, _ := args["content"].(string)
		var inner map[string]any
		_ = json.Unmarshal([]byte(content), &inner)
		return sessionsCall{name: strings.TrimPrefix(strings.TrimSpace(path), "xd://"), args: inner, text: content}
	}
	if code, _ := args["code"].(string); name == "eval" {
		return sessionsCall{name: name, args: args, text: code}
	}
	return sessionsCall{name: name, args: args, text: string(raw)}
}
