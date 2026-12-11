package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// heldStand is cipherd's held answer as serve polls it: no record, test_store as given, to the
// judge caller's bearer alone; polls counts the polls it answered.
func heldStand(t *testing.T, judgeToken string, testStore bool, polls *atomic.Int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/judge/held", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+judgeToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		polls.Add(1)
		_ = json.NewEncoder(w).Encode(wire.JudgeHeldResponse{Records: []wire.JudgeHeldRecord{}, TestStore: testStore})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// serveEnv is serve's settings against broker, with the admitted-keys file admitted.
func serveEnv(t *testing.T, dir, broker, admitted string, extra ...string) []string {
	t.Helper()
	return append(append(os.Environ(),
		"BROKER_JUDGE_MODEL_URL=https://model.example", "BROKER_JUDGE_MODEL=stand-in-model", "BROKER_JUDGE_MODEL_PROTOCOL=openai-chat",
		"BROKER_JUDGE_MODEL_AUDIENCE=https://model.example",
		"BROKER_JUDGE_DISPATCH_URL=https://dispatch.example", "BROKER_JUDGE_DISPATCH_TOKEN_FILE="+writeToken(t, dir, "dispatch", "dispatch-token"),
		"JUDGE_BROKER_URL="+broker, "JUDGE_BROKER_TOKEN_FILE="+writeToken(t, dir, "judge", "judge-caller-token"),
		"JUDGE_ADMITTED_FILE="+admitted,
	), extra...)
}

// TestServeServesUntilStoppedAndRefusesWhatItCannotRun: the built binary's serve reads its
// settings and the admitted-keys file, polls cipherd's held answer as the caller judge, logs
// "judge serving" once its first poll is read, and exits 0 on SIGTERM. It exits 1, naming
// BROKER_JUDGE_TEST_SKIP_CHECKS, when that setting is on and cipherd's answer says its store is no
// development store; and 2, naming the setting, for an admitted-keys file it cannot read.
func TestServeServesUntilStoppedAndRefusesWhatItCannotRun(t *testing.T) {
	binary := cmdtest.Build(t, "cipher-judge")
	dir := t.TempDir()
	admitted := filepath.Join(dir, "admitted.json")
	raw, err := json.Marshal(judge.AdmittedFile{Version: 1, Keys: []judge.AdmittedKey{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(admitted, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("serving until stopped", func(t *testing.T) {
		var polls atomic.Int64
		broker := heldStand(t, "judge-caller-token", false, &polls)
		cmd := exec.Command(binary, "serve")
		cmd.Env = serveEnv(t, dir, broker.URL, admitted)
		process := cmdtest.Start(t, "cipher-judge serve", cmd)
		process.WaitForOutput(t, "judge serving")
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
		if code := process.Cmd.ProcessState.ExitCode(); code != exitPassed || polls.Load() == 0 {
			t.Errorf("cipher-judge serve exited %d after %d polls; want 0 after at least one\n%s", code, polls.Load(), process.Output.String())
		}
	})

	for _, row := range []struct {
		name     string
		admitted string
		extra    []string
		exit     int
		names    string
	}{
		{"skip-checks beside a production store", admitted, []string{"BROKER_JUDGE_TEST_SKIP_CHECKS=true"}, exitFailed, "BROKER_JUDGE_TEST_SKIP_CHECKS"},
		{"an admitted-keys file that is not there", filepath.Join(dir, "none.json"), nil, exitUsage, "JUDGE_ADMITTED_FILE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var polls atomic.Int64
			broker := heldStand(t, "judge-caller-token", false, &polls)
			cmd := exec.Command(binary, "serve")
			cmd.Env = serveEnv(t, dir, broker.URL, row.admitted, row.extra...)
			out, err := cmd.CombinedOutput()
			exit := 0
			if exitErr := (*exec.ExitError)(nil); err != nil {
				if !errors.As(err, &exitErr) {
					t.Fatalf("run %s: %v\n%s", binary, err, out)
				}
				exit = exitErr.ExitCode()
			}
			if exit != row.exit || !strings.Contains(string(out), row.names) || strings.Contains(string(out), "judge serving") {
				t.Errorf("cipher-judge serve exited %d; want %d, naming %s, and never serving\n%s", exit, row.exit, row.names, out)
			}
		})
	}
}
