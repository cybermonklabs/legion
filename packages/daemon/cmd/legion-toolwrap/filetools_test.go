package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

func TestHeldFileToolsKeepSessionReadAcrossProcesses(t *testing.T) {
	bin := os.Getenv("LEGION_TEST_TOOLWRAP")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "legion-toolwrap")
		if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
			t.Fatalf("build toolwrap: %v\n%s", err, out)
		}
	} else if !filepath.IsAbs(bin) {
		var err error
		bin, err = testbuild.Runfile(os.Getenv("TEST_SRCDIR"), bin)
		if err != nil {
			t.Fatal(err)
		}
	}
	work := t.TempDir()
	records := t.TempDir()
	var reply int64
	call := func(session uuid.UUID, tool string, args map[string]string, wantStatus int, wantText string) {
		t.Helper()
		run := t.TempDir()
		reply += 2
		sessionDir := filepath.Join(records, session.String())
		if err := os.MkdirAll(sessionDir, 0o700); err != nil {
			t.Fatal(err)
		}
		callID := uuid.NewString()
		spec := toolwrap.Spec{
			Session: session, Call: callID, Reply: reply, Epoch: 1, File: tool, Dir: work,
			Record: filepath.Join(sessionDir, callID+".json"), Output: filepath.Join(run, "out"),
			Stdin: filepath.Join(run, "in"), Deadline: 2000,
		}
		input, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(spec.Stdin, input, 0o600); err != nil {
			t.Fatal(err)
		}
		var protocol bytes.Buffer
		if err := json.NewEncoder(&protocol).Encode(spec); err != nil {
			t.Fatal(err)
		}
		protocol.WriteString(toolwrap.GoLine)
		cmd := exec.CommandContext(t.Context(), bin)
		cmd.Stdin = &protocol
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("supervisor of %s: %v\n%s", tool, err, out)
		}
		record, err := toolwrap.ReadRecord(spec.Record)
		if err != nil || record == nil || record.ExitCode == nil || *record.ExitCode != wantStatus {
			t.Fatalf("%s: %#v, %v; want child exit %d", tool, record, err, wantStatus)
		}
		out, err := os.ReadFile(spec.Output)
		if err != nil || !strings.Contains(string(out), wantText) {
			t.Fatalf("%s: %q, %v; want %q", tool, out, err, wantText)
		}
		if wantStatus == 0 {
			// The real executor writes this only after appending the result.
			if err := toolwrap.CommitFileReceipt(sessionDir, callID, reply+1); err != nil {
				t.Fatal(err)
			}
		}
	}
	a, b := uuid.New(), uuid.New()
	path := map[string]string{"path": "f"}
	edit := map[string]string{"path": "f", "old_string": "beta", "new_string": "BETA"}
	patch := map[string]string{"input": "*** Begin Patch\n*** Update File: f\n@@ alpha\n-alpha\n+ALPHA\n*** End Patch"}
	call(a, "write", map[string]string{"path": "f", "content": "alpha\r\nbeta\r\n"}, 0, "wrote")
	call(a, "read", path, 0, "alpha")
	call(b, "edit", edit, 1, "no read record")
	call(b, "read", path, 0, "beta")
	call(a, "apply_patch", patch, 0, "M f")
	call(b, "edit", edit, 1, "changed since")
	call(b, "read", path, 0, "ALPHA")
	call(b, "edit", edit, 0, "replaced")
	got, err := os.ReadFile(filepath.Join(work, "f"))
	if err != nil || string(got) != "ALPHA\r\nBETA\r\n" {
		t.Fatalf("workspace file = %q, %v", got, err)
	}
	// Staging records are executor-wide, so another session can reclaim a killed
	// writer's staging file after the writer's session has ended.
	if info, err := os.Stat(filepath.Join(records, toolwrap.FileStages)); err != nil || !info.IsDir() {
		t.Fatalf("executor-wide staging records %s: %v, %v", toolwrap.FileStages, info, err)
	}
	for _, s := range []uuid.UUID{a, b} {
		if _, err := os.Lstat(filepath.Join(records, s.String(), toolwrap.FileStages)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("session %s has its own staging records: %v", s, err)
		}
	}
}
