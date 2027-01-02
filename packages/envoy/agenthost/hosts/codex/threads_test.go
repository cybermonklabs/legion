package codex

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks"
	"github.com/sjawhar/envoy/agentsession"
)

const (
	threadA = "019b7a10-0000-7000-8000-00000000000a"
	threadB = "019b7a10-0000-7000-8000-00000000000b"
	pid     = 4242
	started = "98765"
)

type recordFixture struct {
	Executable *string `json:"codex_executable"`
	Home       string  `json:"codex_home"`
	Started    *string `json:"codex_started"`
	Cwd        string  `json:"cwd"`
	Session    string  `json:"session_id"`
	Source     *string `json:"source"`
	Transcript string  `json:"transcript_path"`
	Generation string  `json:"generation,omitempty"`
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func rollout(t *testing.T, home, thread string) string {
	t.Helper()
	path := filepath.Join(home, "sessions", "2027", "01", "02", "rollout-2027-01-02T14-00-00-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"session_meta"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fixture(home, thread, transcript, start string) recordFixture {
	source := "startup"
	return recordFixture{Home: home, Started: &start, Cwd: "/work/project", Session: thread, Source: &source, Transcript: transcript}
}

func threadIDs(threads []Thread) []string {
	var ids []string
	for _, th := range threads {
		ids = append(ids, th.ID)
	}
	return ids
}

func TestThreadsRegisterOnlyPersistedThreadsOfTheIncarnation(t *testing.T) {
	in := Incarnation{PID: pid, Started: started}
	cli := func(base string) string { return filepath.Join(base, "codex-sessions", "4242.json") }
	shared := func(base, thread string) string {
		return filepath.Join(base, "codex-sessions", "4242", thread+".json")
	}
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, base, home string)
		want  []string
	}{
		{"a persisted CLI thread registers", func(t *testing.T, base, home string) {
			writeJSONFile(t, cli(base), fixture(home, threadA, rollout(t, home, threadA), started))
		}, []string{threadA}},
		{"a CLI record whose rollout does not exist yet does not register", func(t *testing.T, base, home string) {
			writeJSONFile(t, cli(base), fixture(home, threadA, filepath.Join(home, "sessions", "missing.jsonl"), started))
		}, nil},
		{"a CLI record with no rollout path does not register", func(t *testing.T, base, home string) {
			writeJSONFile(t, cli(base), fixture(home, threadA, "", started))
		}, nil},
		{"a CLI record of an earlier incarnation of the pid does not register", func(t *testing.T, base, home string) {
			writeJSONFile(t, cli(base), fixture(home, threadA, rollout(t, home, threadA), "11111"))
		}, nil},
		{"an ended CLI thread does not register", func(t *testing.T, base, home string) {
			writeJSONFile(t, cli(base), fixture(home, threadA, rollout(t, home, threadA), started))
			writeJSONFile(t, filepath.Join(base, "codex-sessions", "4242."+threadA+".ended"), "")
		}, nil},
		{"a persisted shared thread registers", func(t *testing.T, base, home string) {
			record := fixture(home, threadA, rollout(t, home, threadA), started)
			record.Generation = "gen-1"
			writeJSONFile(t, shared(base, threadA), record)
		}, []string{threadA}},
		{"a shared thread whose generation ended does not register", func(t *testing.T, base, home string) {
			record := fixture(home, threadA, rollout(t, home, threadA), started)
			record.Generation = "gen-1"
			writeJSONFile(t, shared(base, threadA), record)
			writeJSONFile(t, shared(base, threadA)+"."+hex.EncodeToString([]byte("gen-1"))+".ended", "")
		}, nil},
		{"a shared record with no generation does not register", func(t *testing.T, base, home string) {
			writeJSONFile(t, shared(base, threadA), fixture(home, threadA, rollout(t, home, threadA), started))
		}, nil},
		{"a shared record filed under another thread does not register", func(t *testing.T, base, home string) {
			record := fixture(home, threadA, rollout(t, home, threadA), started)
			record.Generation = "gen-1"
			writeJSONFile(t, shared(base, threadB), record)
		}, nil},
		{"a shared record whose rollout is missing does not register", func(t *testing.T, base, home string) {
			record := fixture(home, threadA, filepath.Join(home, "none.jsonl"), started)
			record.Generation = "gen-1"
			writeJSONFile(t, shared(base, threadA), record)
		}, nil},
		{"shared threads and the CLI thread register together, in id order", func(t *testing.T, base, home string) {
			for _, thread := range []string{threadB, threadA} {
				record := fixture(home, thread, rollout(t, home, thread), started)
				record.Generation = "gen-" + thread
				writeJSONFile(t, shared(base, thread), record)
			}
		}, []string{threadA, threadB}},
		{"an unreadable record is passed over", func(t *testing.T, base, home string) {
			if err := os.MkdirAll(filepath.Join(base, "codex-sessions"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cli(base), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			base, home := t.TempDir(), t.TempDir()
			row.setup(t, base, home)
			got, err := Threads(base, in)
			if err != nil {
				t.Fatal(err)
			}
			if ids := threadIDs(got); !slices.Equal(ids, row.want) {
				t.Fatalf("registering threads = %v, want %v", ids, row.want)
			}
		})
	}
}

func TestThreadCarriesItsRecord(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	path := rollout(t, home, threadA)
	exe := "/opt/codex/bin/codex"
	record := fixture(home, threadA, path, started)
	record.Executable = &exe
	record.Generation = "gen-7"
	writeJSONFile(t, filepath.Join(base, "codex-sessions", "4242", threadA+".json"), record)
	got, err := Threads(base, Incarnation{PID: pid, Started: started})
	if err != nil || len(got) != 1 {
		t.Fatalf("Threads = %+v, %v", got, err)
	}
	want := Thread{ID: threadA, Home: home, Cwd: "/work/project", Transcript: path, Executable: exe, Source: "startup", Generation: "gen-7", Shared: true}
	if got[0] != want {
		t.Fatalf("thread = %+v\nwant     %+v", got[0], want)
	}
}

const fakeCodexVar = "CODEX_HOST_TEST_FAKE_CODEX"

func fakeCodex(t *testing.T, args ...string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), fakeCodexVar+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func runCodexStartHook(t *testing.T, base, home string, codexPID int, thread, transcript string) {
	t.Helper()
	input, err := json.Marshal(map[string]any{"session_id": thread, "cwd": "/work/project", "transcript_path": transcript, "source": "startup", "hook_event_name": "SessionStart"})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"PLUGIN_DATA": base, "CODEX_HOME": home, "HOME": home, "CODEX_CLI_PID": strconv.Itoa(codexPID)}
	lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := hooks.Run(ctx, []string{"codex-hook", "session-start"}, agentsession.Codex, lookup, bytes.NewReader(input), &out, &errOut, nil); err != nil {
		t.Fatalf("the Codex session-start hook failed: %v\n%s", err, errOut.String())
	}
	if strings.Contains(errOut.String(), "could not record the session id") {
		t.Fatalf("the Codex session-start hook did not record the thread:\n%s", errOut.String())
	}
}

func TestThreadsReadWhatTheSessionStartHookRecords(t *testing.T) {
	for _, row := range []struct {
		name   string
		args   []string
		shared bool
	}{
		{"CLI", nil, false},
		{"shared app server", []string{"app-server"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			base, home := t.TempDir(), t.TempDir()
			codexPID := fakeCodex(t, row.args...)
			in, err := IncarnationOf(codexPID)
			if err != nil {
				t.Fatal(err)
			}
			transcript := filepath.Join(home, "sessions", "rollout-2027-01-02T14-00-00-"+threadA+".jsonl")
			runCodexStartHook(t, base, home, codexPID, threadA, transcript)
			before, err := Threads(base, in)
			if err != nil || len(before) != 0 {
				t.Fatalf("before the rollout exists, Threads = %+v, %v; want none", before, err)
			}
			rollout(t, home, threadA)
			if err := os.Rename(filepath.Join(home, "sessions", "2027", "01", "02", filepath.Base(transcript)), transcript); err != nil {
				t.Fatal(err)
			}
			after, err := Threads(base, in)
			if err != nil || len(after) != 1 || after[0].ID != threadA || after[0].Shared != row.shared || after[0].Transcript != transcript {
				t.Fatalf("after the rollout exists, Threads = %+v, %v; want %s with shared=%t", after, err, threadA, row.shared)
			}
			other := Incarnation{PID: codexPID, Started: in.Started + "0"}
			if stale, err := Threads(base, other); err != nil || len(stale) != 0 {
				t.Fatalf("another incarnation of pid %d reads %+v, %v", codexPID, stale, err)
			}
		})
	}
}
