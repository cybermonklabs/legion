package dispatchlauncher

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func TestReportPendingSendsOnce(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status          int
		echo, body, why string
	}{
		{"lost", 0, "", "", "no answer"},
		{"missing_key", 200, "", `{}`, "echo"},
		{"wrong_key", 200, "6548a8ea-6f72-4818-9db8-16158587d568", `{}`, "echo"},
		{"503_no_code", 503, "same", `{"error":"fixture-token-never-serialized"}`, "503"},
		{"temporary", 503, "same", `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"}`, "pull request identity"},
		{"authentication", 401, "same", `{"code":"BAD_LOGIN","error":"fixture-token-never-serialized"}`, "worker login"},
		{"wrong_refusal", 403, "6548a8ea-6f72-4818-9db8-16158587d568", `{"code":"UNRELATED_REFUSAL","error":"fixture-token-never-serialized"}`, "echo"},
		{"replayed_without_answer", 200, "same", `{"code":"ANSWER_NOT_KEPT"}`, "not kept"},
		{"committed_without_answer", 409, "same", `{"code":"KEY_COMMITTED"}`, "committed"},
		{"in_flight", 409, "same", `{"code":"KEY_IN_FLIGHT"}`, "in flight"},
		{"forbidden", 403, "same", `{"code":"RUN_REPORT_FORBIDDEN"}`, "403"},
		{"historical", 200, "same", `{"status":"historical"}`, "launch is over"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, _, trace := saveSetup(t)
			var output bytes.Buffer
			opts.Output = &output
			opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
				key, _ := saveReadAtSend(t, trace, opts.SavedDir, req)
				if tc.status == 0 {
					return nil, fmt.Errorf("network error: %s", saveToken)
				}
				echo := tc.echo
				if echo == "same" {
					echo = key
				}
				return saveResponse(tc.status, echo, tc.body), nil
			})
			result, err := Report(t.Context(), opts, []byte(saveReportJSON))
			text := output.String()
			if err != nil || result.State != SendPending || result.Key == "" || !strings.Contains(text, result.Key) || !strings.Contains(text, "unconfirmed") || !strings.Contains(text, tc.why) || !strings.Contains(text, "end the turn") || strings.Contains(text, saveToken) {
				t.Errorf("report result %+v, err %v, output %q", result, err, text)
			}
			trace.check(t, "file-sync", "dir-sync", "http")
			if _, err := os.Stat(filepath.Join(opts.SavedDir, result.Key+".answer.json")); !os.IsNotExist(err) {
				t.Errorf("pending answer left an answer file: %v", err)
			}
		})
	}
}

func TestSendSavedReplaysOriginalRequest(t *testing.T) {
	opts, clock, trace := saveSetup(t)
	var originalKey string
	opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
		originalKey, _ = saveReadAtSend(t, trace, opts.SavedDir, req)
		return nil, io.ErrUnexpectedEOF
	})
	original, err := Report(t.Context(), opts, []byte(saveReportJSON))
	if err != nil || original.State != SendPending || originalKey != original.Key || originalKey == "" {
		t.Fatalf("could not make a pending request: %+v, %v", original, err)
	}
	data, err := os.ReadFile(filepath.Join(opts.SavedDir, originalKey+".json"))
	if err != nil {
		t.Fatal(err)
	}
	request, err := launcherwire.DecodeSavedRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	doer := saveDoer(func(req *http.Request) (*http.Response, error) {
		trace.add("replay")
		body, err := io.ReadAll(req.Body)
		if err != nil || string(body) != saveReportJSON || req.Method != "PUT" || req.URL.RequestURI() != saveReportPath || req.Header.Get("Idempotency-Key") != originalKey || req.GetBody != nil {
			t.Errorf("replay %s %s (%s), body %q, err %v", req.Method, req.URL, req.Header.Get("Idempotency-Key"), body, err)
		}
		return saveResponse(200, originalKey, `{"status":"historical"}`), nil
	})
	result, err := SendSaved(t.Context(), doer, clock, "http://dispatch.test", request, true)
	if err != nil || result.State != SendFinal || result.Answer.Body != `{"status":"historical"}` || result.Key != originalKey {
		t.Errorf("launcher send %+v, %v", result, err)
	}
	trace.check(t, "file-sync", "dir-sync", "http", "replay")
}

type saveBlockingBody struct {
	entered chan struct{}
	closed  chan struct{}
	onClose func()
	once    sync.Once
}

func (b *saveBlockingBody) Read([]byte) (int, error) {
	close(b.entered)
	<-b.closed
	return 0, io.ErrUnexpectedEOF
}

func (b *saveBlockingBody) Close() error {
	b.once.Do(func() { b.onClose(); close(b.closed) })
	return nil
}

func TestSavedSendUsesOneDeadline(t *testing.T) {
	for _, stage := range []string{"headers", "body"} {
		t.Run(stage, func(t *testing.T) {
			opts, clock, trace := saveSetup(t)
			atSend := make(chan struct{})
			deliverHeaders := make(chan struct{})
			closedAt := make(chan time.Time, 1)
			body := &saveBlockingBody{entered: make(chan struct{}), closed: make(chan struct{}), onClose: func() { closedAt <- clock.Now() }}
			opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
				trace.add("http")
				close(atSend)
				select {
				case <-req.Context().Done():
					closedAt <- clock.Now()
					return nil, req.Context().Err()
				case <-deliverHeaders:
					resp := saveResponse(200, req.Header.Get("Idempotency-Key"), "")
					resp.Body = body
					return resp, nil
				}
			})
			done := saveRun(t.Context(), func(ctx context.Context) (SendResult, error) { return Report(ctx, opts, []byte(saveReportJSON)) })
			saveReceive(t, atSend)
			if d := saveReceive(t, clock.registered); d != 30*time.Second {
				t.Errorf("send scheduled for %s", d)
			}
			clock.advance(29 * time.Second)
			if stage == "body" {
				close(deliverHeaders)
				saveReceive(t, body.entered)
			}
			select {
			case got := <-done:
				t.Fatalf("ended after 29 seconds: %+v", got)
			default:
			}
			clock.advance(time.Second)
			got := saveReceive(t, done)
			if got.err != nil || got.result.State != SendPending || !strings.Contains(got.result.Detail, "timed out") {
				t.Errorf("deadline result %+v", got)
			}
			if got.result.Sent != (stage == "body") {
				t.Errorf("sent = %t after %s timeout", got.result.Sent, stage)
			}
			if at := saveReceive(t, closedAt); at.Sub(saveTime) != 30*time.Second {
				t.Errorf("%s closed at %s, want 30s", stage, at.Sub(saveTime))
			}
			select {
			case d := <-clock.registered:
				t.Errorf("a second HTTP deadline was scheduled: %s", d)
			default:
			}
			trace.check(t, "file-sync", "dir-sync", "http")
		})
	}
}
