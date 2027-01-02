package dispatchlauncher

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
)

func checkSavedUUID(t *testing.T, key string, savedAt time.Time) {
	t.Helper()
	id, err := uuid.Parse(key)
	if err != nil || id.String() != key || id.Version() != 7 || id.Variant() != uuid.RFC4122 {
		t.Errorf("saved key %q is not a canonical RFC 9562 version 7 UUID", key)
		return
	}
	seconds, nanos := id.Time().UnixTime()
	if at := time.Unix(seconds, nanos); !at.Equal(savedAt) {
		t.Errorf("saved key time %s, want %s", at, savedAt)
	}
}

func TestReportSavesBeforeSending(t *testing.T) {
	for _, source := range []string{"inline", "stdin", "facts_only"} {
		t.Run(source, func(t *testing.T) {
			opts, _, trace := saveSetup(t)
			input := []byte(saveReportJSON)
			if source == "stdin" {
				var err error
				input, err = io.ReadAll(strings.NewReader(saveReportJSON))
				if err != nil {
					t.Fatal(err)
				}
			}
			if source == "facts_only" {
				input = []byte(`{"summary":"done"}`)
			}
			opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
				req.Header.Set("Authorization", "Bearer "+saveToken)
				key, saved := saveReadAtSend(t, trace, opts.SavedDir, req)
				trace.check(t, "file-sync", "dir-sync", "http")
				r, ok := saved.(launcherwire.SavedReport)
				if !ok {
					t.Error("saved request is not a report")
					return nil, io.ErrUnexpectedEOF
				}
				checkSavedUUID(t, key, saveTime)
				if r.Key != key || r.Issue != saveIssue || r.Attempt != saveAttempt || r.Launch != 2 || r.BindingID != saveBinding || r.Session != saveSession || r.Number != 1 || !r.SavedAt.Equal(saveTime) {
					t.Errorf("saved report has wrong identity: %+v", r)
				}
				if req.Method != "PUT" || req.URL.RequestURI() != saveReportPath || r.Method != "PUT" || r.Path != saveReportPath || req.Header.Get("Content-Type") != "application/json" {
					t.Errorf("request %s %s, saved %s %s", req.Method, req.URL, r.Method, r.Path)
				}
				body, err := io.ReadAll(req.Body)
				if err != nil || string(body) != r.Body {
					t.Errorf("send body differs from saved report: %q, %v", body, err)
				}
				if source != "facts_only" && !bytes.Equal(body, input) {
					t.Errorf("changed complete report bytes: %q", body)
				}
				if source == "facts_only" {
					var facts struct {
						Summary, Binding string
						Launch           uint64
						BindingID        string `json:"binding_id"`
					}
					if err := json.Unmarshal(body, &facts); err != nil || facts.Summary != "done" || facts.Launch != 2 || facts.BindingID != saveBinding {
						t.Errorf("facts-only report has wrong body: %s", body)
					}
				}
				return saveResponse(200, key, `{"status":"accepted"}`), nil
			})
			result, err := Report(t.Context(), opts, input)
			if err != nil || result.State != SendFinal {
				t.Fatalf("report result %+v, err %v", result, err)
			}
			trace.check(t, "file-sync", "dir-sync", "http", "file-sync", "dir-sync")
			data, err := os.ReadFile(filepath.Join(opts.SavedDir, result.Key+".answer.json"))
			var answer launcherwire.SavedAnswer
			if err != nil || json.Unmarshal(data, &answer) != nil || answer.Status != 200 || answer.Body != `{"status":"accepted"}` {
				t.Errorf("answer %s, error %v", data, err)
			}
		})
	}
}

func TestReportSavedSizeBoundary(t *testing.T) {
	for _, extra := range []int{0, 1} {
		name := "fits"
		if extra == 1 {
			name = "one_byte_over"
		}
		t.Run(name, func(t *testing.T) {
			opts, _, trace := saveSetup(t)
			opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
				key, request := saveReadAtSend(t, trace, opts.SavedDir, req)
				if extra != 0 {
					t.Error("an oversized request reached HTTP")
				}
				info, err := os.Stat(filepath.Join(opts.SavedDir, key+".json"))
				if err != nil || info.Size() != 983040 {
					t.Errorf("saved size info %v, err %v", info, err)
				}
				body, readErr := io.ReadAll(req.Body)
				if saved, ok := request.(launcherwire.SavedReport); readErr != nil || !ok || saved.Body != string(body) || !strings.Contains(saved.Body, strings.Repeat("x", 982000)) {
					t.Errorf("report was truncated or changed, got %d bytes", len(body))
				}
				return nil, io.ErrUnexpectedEOF
			})
			const body = `{"summary":"","launch":2,"binding_id":"4924f69d-3de3-457a-b07a-2770fb52cd36"}`
			const envelope = `{"v":1,"kind":"report","key":"00000000-0000-0000-0000-000000000000","method":"PUT","path":"/api/v2/issues/DEMO-14/runs/418a58cb-d832-4fe7-806a-da3ef5244904/reports","body":"{\"summary\":\"\",\"launch\":2,\"binding_id\":\"4924f69d-3de3-457a-b07a-2770fb52cd36\"}","issue":"DEMO-14","attempt":"418a58cb-d832-4fe7-806a-da3ef5244904","launch":2,"binding_id":"4924f69d-3de3-457a-b07a-2770fb52cd36","session":"2e63f560-e9cd-491e-93d2-2874b5b45591","saved_at":"2027-01-01T01:02:03.456Z","number":1}`
			input := strings.Replace(body, `"summary":""`, `"summary":"`+strings.Repeat("x", 983040-len(envelope)+extra)+`"`, 1)
			_, err := Report(t.Context(), opts, []byte(input))
			if extra == 0 {
				if err != nil {
					t.Fatalf("the exact limit failed: %v", err)
				}
				trace.check(t, "file-sync", "dir-sync", "http")
				return
			}
			if err == nil || !strings.Contains(err.Error(), "983041") || !strings.Contains(err.Error(), "983040") {
				t.Errorf("oversize refusal must give both sizes: %v", err)
			}
			trace.check(t)
			saveNoRequests(t, opts.SavedDir)
		})
	}
}

func TestReportRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, input, detail string
		managed             bool
		exit                int
	}{
		{"unmanaged", saveReportJSON, "not in a managed session (ENVOY_LAUNCHER_SOCKET is not set)", false, 1},
		{"wrong_binding", `{"summary":"done","binding_id":"another-binding"}`, "binding_id", true, 1},
		{"worker_session", `{"summary":"done","session":null}`, "session", true, 1},
		{"unknown_field", `{"summary":"done","Authorization":"fixture-token-never-serialized"}`, "unknown field", true, 2},
		{"invalid_json", `{`, "JSON", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, _, trace := saveSetup(t)
			if !tc.managed {
				opts.SocketPath = ""
			}
			opts.Doer = saveDoer(func(*http.Request) (*http.Response, error) {
				trace.add("http")
				return nil, io.ErrUnexpectedEOF
			})
			_, err := Report(t.Context(), opts, []byte(tc.input))
			var exited interface{ ExitCode() int }
			if !errors.As(err, &exited) || exited.ExitCode() != tc.exit || !strings.Contains(err.Error(), tc.detail) {
				t.Errorf("refusal = %v, want exit %d with %q", err, tc.exit, tc.detail)
			}
			trace.check(t)
			saveNoRequests(t, opts.SavedDir)
		})
	}
}

func TestReportPermanentRefusal(t *testing.T) {
	opts, _, trace := saveSetup(t)
	opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
		trace.add("http")
		return saveResponse(409, req.Header.Get("Idempotency-Key"), `{"code":"RUN_REPORT_CONFLICT","error":"Dispatch already holds different facts"}`), nil
	})
	result, err := Report(t.Context(), opts, []byte(saveReportJSON))
	var exited interface{ ExitCode() int }
	if result.State != SendRefused || !errors.As(err, &exited) || exited.ExitCode() != 1 || !strings.Contains(err.Error(), "Dispatch already holds different facts") {
		t.Errorf("refused output %+v, error %v", result, err)
	}
	trace.check(t, "file-sync", "dir-sync", "http", "file-sync", "dir-sync")
}

func saveNoRequests(t *testing.T, dir string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != "task.json" {
		t.Errorf("unexpected state files: %v, %v", files, err)
	}
}
