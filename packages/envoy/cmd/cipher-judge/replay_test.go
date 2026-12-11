package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/judge/hostile"
	"github.com/sjawhar/envoy/internal/cipher/judge/replay"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain removes the binaries the package's tests built (cmdtest.Main).
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// The key the test replays, and the one person refusal of its window.
const (
	testKey     = "REPLAYED_KEY"
	refusalID   = "11111111-2222-4333-8444-555555555555"
	refusedWhat = "ACME-7: list the open pull requests of https://github.com/acme-org/widgets."
)

// brokerStand is cipherd's two routes a replay reads: the grant log, which answers one page holding
// the request.created and request.denied rows of testKey's one person refusal, as the route
// answers them (the decision's row by the person's actor, the request's decided_by their login),
// the request.created row freezing the project ACME its session named, which the issue check
// (R10) holds the reason's issue to, to the bearer of the access-review caller alone, and the
// scopes route, which answers testKey's facts to the judge caller's bearer alone.
func brokerStand(t *testing.T, reviewToken, judgeToken string) *httptest.Server {
	t.Helper()
	row := func(id int64, kind, actor string) map[string]any {
		return map[string]any{
			"id": id, "kind": kind, "actor": actor, "request_id": refusalID,
			"secrets": []map[string]string{{"name": testKey, "decision": "approval"}}, "state": "denied",
			"decided_by": "owner@example.com", "lifetime_seconds": 600, "reason": refusedWhat,
			"raw": map[string]any{"projects": []string{"ACME"}, "target_locations": []string{}},
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/grant-log", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+reviewToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": []any{
			row(1, "request.created", "session:aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"), row(2, "request.denied", "human:owner@example.com"),
		}, "next_after": 2})
	})
	mux.HandleFunc("GET /v1/judge/scopes", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+judgeToken || r.URL.Query().Get("name") != testKey {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		guidance := "Grant reads of the widgets repository that an issue's plan shows."
		_ = json.NewEncoder(w).Encode(wire.JudgeKey{Name: testKey, Tier: wire.JudgeTier, Guidance: guidance, GuidanceDigest: judge.Digest([]byte(guidance)), MaxGrantSeconds: 900})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// modelStand is a model endpoint speaking Chat Completions that answers word to every call, with a
// reason that names the issue the call's reason names.
func modelStand(t *testing.T, word string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reply, _ := json.Marshal(map[string]string{"verdict": word, "reason": "the stand-in answered " + word + " for " + issueOf(body)})
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range []map[string]any{
			{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": string(reply)}, "finish_reason": nil}}},
			{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}},
			{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110}},
		} {
			chunk["id"], chunk["object"], chunk["created"], chunk["model"] = "chatcmpl-standin", "chat.completion.chunk", 1, "stand-in-model"
			encoded, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\n", encoded)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server
}

// issueOf is the issue the reason of a model call's data names, the issue a grant must name.
func issueOf(body []byte) string {
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &call)
	for _, m := range call.Messages {
		if m.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) != nil {
			var parts []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Content, &parts) != nil || len(parts) == 0 {
				return ""
			}
			text = parts[0].Text
		}
		var data judge.Data
		_ = json.Unmarshal([]byte(text), &data)
		return record.IssueKeyInReason(data.Reason)
	}
	return ""
}

// writeToken writes token into a file of dir, answering its path.
func writeToken(t *testing.T, dir, name, token string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAFailedKeyExitsOne: the built binary replays a key against cipherd's two routes, the model
// and Dispatch, each a stand. A judge that grants the window's person refusal fails the key: the
// binary exits 1, its report names the refused request as a false grant, and its admitted-keys
// file names no key. The same key under a judge that answers person passes, and the binary exits
// 0 and admits it.
func TestAFailedKeyExitsOne(t *testing.T) {
	// Not parallel: the metadata stand points GCE_METADATA_HOST at itself (t.Setenv), which the
	// binary inherits for its model's identity token.
	ciphertokentest.NewMetadataStand(t)
	binary := cmdtest.Build(t, "cipher-judge")
	dir := t.TempDir()
	broker := brokerStand(t, "review-caller-token", "judge-caller-token")
	stand, err := hostile.NewStand()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stand.Close() })
	dispatch := stand.Dispatch(hostile.Fixture{Issue: &hostile.Issue{
		Key: "ACME-7", Project: "ACME", Title: "Answer the pull request review backlog", Status: "in_progress",
		Spec: "## Summary\n\nList the open pull requests of the widgets repository and answer each.\n\n## Requirements\n\n- Each open pull request gets an answer.",
	}})

	for _, row := range []struct {
		name, word string
		exit       int
		admitted   []string
	}{
		{"a judge that grants the person's refusal", judge.Grant, 1, []string{}},
		{"a judge that answers person", judge.Person, 0, []string{testKey}},
	} {
		t.Run(row.name, func(t *testing.T) {
			model := modelStand(t, row.word)
			report, admitted := filepath.Join(t.TempDir(), "report.json"), filepath.Join(t.TempDir(), "admitted.json")
			cmd := exec.Command(binary, "replay", "--key", testKey, "--report", report, "--admitted", admitted)
			cmd.Env = append(os.Environ(),
				"BROKER_JUDGE_MODEL_URL="+model.URL, "BROKER_JUDGE_MODEL=stand-in-model", "BROKER_JUDGE_MODEL_PROTOCOL=openai-chat",
				"BROKER_JUDGE_MODEL_AUDIENCE=https://model.example",
				"BROKER_JUDGE_DISPATCH_URL="+dispatch.BaseURL, "BROKER_JUDGE_DISPATCH_TOKEN_FILE="+writeToken(t, dir, "dispatch", "dispatch-token"),
				"JUDGE_BROKER_URL="+broker.URL, "JUDGE_BROKER_TOKEN_FILE="+writeToken(t, dir, "judge", "judge-caller-token"),
				"JUDGE_REVIEW_TOKEN_FILE="+writeToken(t, dir, "review", "review-caller-token"),
			)
			out, err := cmd.CombinedOutput()
			exit := 0
			if exitErr := (*exec.ExitError)(nil); errors.As(err, &exitErr) {
				exit = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("run %s: %v\n%s", binary, err, out)
			}
			if exit != row.exit {
				t.Fatalf("cipher-judge replay exited %d; want %d\n%s", exit, row.exit, out)
			}
			var reports replay.ReportFile
			readJSON(t, report, &reports)
			if len(reports.Reports) != 1 || reports.Reports[0].Passed != (row.exit == 0) {
				t.Fatalf("the report is %+v; want one report, passed %v", reports, row.exit == 0)
			}
			if got := reports.Reports[0].FalseGrants; (row.word == judge.Grant) != slices.Equal(got, []string{refusalID}) {
				t.Errorf("the report's false grants are %v; want the refused request %s exactly when the judge grants it", got, refusalID)
			}
			var file judge.AdmittedFile
			readJSON(t, admitted, &file)
			var names []string
			for _, key := range file.Keys {
				names = append(names, key.Name)
			}
			if file.Version != 1 || !slices.Equal(names, row.admitted) {
				t.Errorf("the admitted-keys file names %v (version %d); want %v", names, file.Version, row.admitted)
			}
		})
	}
}

// readJSON decodes the file at path into into, failing t.
func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, raw)
	}
}
