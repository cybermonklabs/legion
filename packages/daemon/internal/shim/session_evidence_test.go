package shim_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestSessionEvidenceKeepsTheAppendedPromptAndWholeAgentEnd(t *testing.T) {
	t.Parallel()
	const session = "019d0000-0000-7000-8000-000000000123"
	const prompt = "Role prompt\n\nTest the UTF-8 marker é and preserve trailing space. \n"
	// Nothing in the shim's decoded AgentEnd contains this child pointer or the original spacing.
	raw := append([]byte(`{ "type" : "agent_end", "messages" : [{"childSessionId":"019d0000-0000-7000-8000-000000000234","content":"`), bytes.Repeat([]byte("x"), 2<<20)...)
	plain := []byte(" \t{ \"type\" : \"agent_end\", \"messages\" : [] }\t ")
	raw = append(raw, []byte(`"}] }`)...)
	promptFile := filepath.Join(t.TempDir(), "prompt.md")
	frames := filepath.Join(t.TempDir(), "frames.jsonl")
	lines := append([]string{string(plain)}, chunkLines(raw)...)
	if err := os.WriteFile(frames, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(promptFile, []byte(prompt), 0600); err != nil {
		t.Fatal(err)
	}
	testdb.RequireUnderBazel(t)
	dsn, dsnFile := testdb.DSNFile(t, "legion_shim_evidence_test")
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	for _, optIn := range []bool{false, true} {
		path := socketPath(t)
		daemon := listen(t, path)
		cfg := config(t, path, newOMP(t))
		cfg.Argv = []string{"/bin/sh", "-c", `printf '{"type":"fake_ready","pid":%s}\n' "$$"; while IFS= read -r line; do case "$line" in *fake_go*) cat "$LEGION_TEST_RPC_FRAMES";; esac; done`, "fixture", "--append-system-prompt", promptFile}
		cfg.Env = append(cfg.Env, "OMP_SESSION_SQL_DSN_FILE="+dsnFile, "LEGION_TEST_RPC_FRAMES="+frames)
		if optIn {
			cfg.SessionEvidenceID = session
		}
		worker := run(t, cfg, newClock())
		p := daemon.accept(t)
		p.open(t)
		p.sendLine(t, `{"type":"fake_go"}`)
		for range 2 {
			if frame := p.nextWhole(t); typeOf(frame) != shimwire.TypeAgentEnd {
				t.Fatalf("daemon got %T, want an agent_end", frame)
			}
		}
		worker.stop(t)
		if !optIn {
			var absent bool
			if err := db.QueryRow(t.Context(), `select to_regclass('public.legion_session_evidence') is null`).Scan(&absent); err != nil || !absent {
				t.Fatalf("an ordinary shim touched the evidence table: absent=%v, err=%v", absent, err)
			}
			continue
		}
		rows, err := db.Query(t.Context(), `select launch_id::text, sequence, kind, payload from public.legion_session_evidence where session_id=$1 order by sequence`, session)
		if err != nil {
			t.Fatal(err)
		}
		var launch string
		for i, want := range []struct {
			kind  string
			bytes []byte
		}{{"composed_prompt", []byte(prompt)}, {"agent_end", plain}, {"agent_end", raw}} {
			if !rows.Next() {
				t.Fatalf("no row for %s: %v", want.kind, rows.Err())
			}
			var id, kind string
			var sequence int
			var received []byte
			if err := rows.Scan(&id, &sequence, &kind, &received); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				launch = id
			}
			if id == "" || id != launch || sequence != i || kind != want.kind || !bytes.Equal(received, want.bytes) {
				t.Fatalf("row %d: launch=%q sequence=%d kind=%q, payload %d bytes (want %d exact bytes)", i, id, sequence, kind, len(received), len(want.bytes))
			}
		}
		if rows.Next() || rows.Err() != nil {
			t.Fatalf("unexpected additional evidence or read failure: %v", rows.Err())
		}
		rows.Close()
	}
}

func TestSessionEvidenceDoesNotExtendTheStdoutDrain(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
	_, dsnFile := testdb.DSNFile(t, "legion_shim_evidence_drain")
	promptFile := filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(promptFile, []byte("Test prompt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := socketPath(t)
	daemon := listen(t, path)
	cfg := config(t, path, newOMP(t))
	cfg.Argv = []string{"/bin/sh", "-c", `printf '{"type":"fake_ready","pid":%s}\n' "$$"; while IFS= read -r line; do case "$line" in *fake_go*) (sleep 8) & exit 0;; esac; done`, "fixture", "--append-system-prompt", promptFile}
	cfg.Env = append(cfg.Env, "OMP_SESSION_SQL_DSN_FILE="+dsnFile)
	cfg.SessionEvidenceID = "019d0000-0000-7000-8000-000000000123"
	worker := run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)
	start := time.Now()
	p.sendLine(t, `{"type":"fake_go"}`)
	worker.awaitExit(t)
	if elapsed := time.Since(start); elapsed >= 3*time.Second {
		t.Fatalf("evidence added a second stdout drain budget: shim exited after %v; want the ordinary one-second drain", elapsed)
	}
}
