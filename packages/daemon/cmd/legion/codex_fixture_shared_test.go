package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

func codexFixturePrograms(t *testing.T) (codex, bun string) {
	t.Helper()
	codex = os.Getenv("LEGION_TEST_CODEX")
	if codex == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the namespace test target did not supply the pinned Codex executable")
		}
		t.Skip("set LEGION_TEST_CODEX to the native Codex binary from .codex-pin")
	}
	codex, err := filepath.Abs(codex)
	if err != nil {
		t.Fatal(err)
	}
	bun, err = exec.LookPath("bun")
	if err != nil {
		t.Fatalf("the namespace test requires the pinned Bun executable: %v", err)
	}
	bun, err = filepath.Abs(bun)
	if err != nil {
		t.Fatal(err)
	}
	return codex, bun
}

func requireCodexSandbox(t *testing.T, ctx context.Context, binary string, env []string) {
	t.Helper()
	sandbox := exec.CommandContext(ctx, binary, "sandbox", "/bin/true")
	sandbox.Env = env
	if output, err := sandbox.CombinedOutput(); err != nil {
		t.Fatalf("this machine cannot start the sandbox of Codex, which needs unprivileged user namespaces: %v: %s", err, output)
	}
}

func codexFixtureRoot(t *testing.T) (root string, write func(name, body string, mode os.FileMode) string) {
	t.Helper()
	parent := os.Getenv("TEST_TMPDIR")
	if parent == "" {
		parent = "/var/tmp"
	}
	dir, err := os.MkdirTemp(parent, "legion-codex-child-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return root, func(name, body string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := execfile.Write(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
}

func codexFixtureQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

const codexFixtureNoProjectDocs = "--config project_doc_max_bytes=0"

func codexWithoutProjectDocs(write func(name, body string, mode os.FileMode) string, binary string) string {
	return write("launch-codex", "#!/bin/sh\nexec "+codexFixtureQuote(binary)+" "+codexFixtureNoProjectDocs+" \"$@\"\n", 0o700)
}

func startCodexFixtureWorker(t *testing.T, ctx context.Context, worker *exec.Cmd) *nativeBridgeRig {
	t.Helper()
	client, bridge := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = bridge.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	worker.Env = append(worker.Env, "GIT_ALLOW_PROTOCOL=file")
	worker.WaitDelay = 2 * time.Second
	var diagnostics bytes.Buffer
	worker.Stdout, worker.Stderr = bridge, &diagnostics
	input, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(input, bridge)
		_ = input.Close()
	}()
	done := make(chan error, 1)
	go func() {
		err := worker.Run()
		defer bridge.Close()
		if err != nil {
			err = fmt.Errorf("native worker: %w: %s", err, diagnostics.String())
		}
		done <- err
	}()
	rig := &nativeBridgeRig{t: t, conn: client, frames: json.NewDecoder(client), done: done}
	rig.negotiate()
	return rig
}

func stopCodexFixtureWorker(t *testing.T, rig *nativeBridgeRig) {
	t.Helper()
	rig.send(map[string]string{"type": "shutdown"})
	var after bytes.Buffer
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(&after, rig.conn)
		close(drained)
	}()
	// The worker's context bounds this wait: it kills a worker that does not stop.
	err := <-rig.done
	_ = rig.conn.Close()
	<-drained
	if after.Len() > 0 {
		t.Logf("the native worker wrote after the shutdown: %s", after.String())
	}
	if err != nil {
		t.Fatalf("shut down native worker: %v", err)
	}
}

func codexFixtureCall(body fixtureModelRequest, id, toolName, symbol string, args any) map[string]any {
	encoded, _ := json.Marshal(args)
	if tool, namespace, ok := body.tool(toolName); ok && tool.Type == "function" {
		item := map[string]any{"type": "function_call", "id": "fc_" + id, "call_id": id, "name": toolName, "arguments": string(encoded)}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	// Code Mode can invoke deferred MCP tools absent from the exec description.
	if tool, namespace, ok := body.tool("exec"); ok && tool.Type == "custom" {
		item := map[string]any{"type": "custom_tool_call", "id": "ctc_" + id, "call_id": id, "name": "exec", "input": "text(await tools." + symbol + "(" + string(encoded) + "));"}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	return nil
}

func readInboxDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read inbox dir %s: %v", dir, err)
	}
	return entries
}

func assertWaitingEmpty(t *testing.T, waitingDir string) {
	t.Helper()
	entries, err := os.ReadDir(waitingDir)
	if err != nil {
		t.Fatalf("read waiting dir %s: %v", waitingDir, err)
	}
	for _, e := range entries {
		t.Errorf("waiting/ not empty after final prompt: %s", e.Name())
	}
}
