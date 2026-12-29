//go:build twobuild

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitCLIObservationAccountsForAttempts(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		attempts int
		timeouts int
		refusals int
		final    bool
	}{
		{name: "timeout then success", attempts: 2, timeouts: 1},
		{name: "refused then no answer", attempts: 2, timeouts: 1, refusals: 1},
		{name: "final refusal", attempts: 1, refusals: 1, final: true},
		{name: "run stops", attempts: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var attempts atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				attempt := attempts.Add(1)
				if test.name == "run stops" || test.name == "timeout then success" && attempt == 1 || test.name == "refused then no answer" && attempt > 1 {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if test.refusals > 0 {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"code":"EDIT_QUEUE_FULL"}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer upstream.Close()
			server := &waitServer{dispatchProcess: &dispatchProcess{port: upstream.Listener.Addr().(*net.TCPAddr).Port}, name: "observer", build: "fixture"}
			script := fmt.Sprintf(`
const mode = %q;
async function attempt(bounded) {
  return fetch(process.env.DISPATCH_URL + "/api/v1/issues/AUD-1/comments", {
    method: "POST",
    body: '{"body":"stored"}',
    headers: {"Content-Type":"application/json", "Idempotency-Key":'"019b6a3a-0000-7000-8000-000000000001"', "X-Dispatch-User":"alice"},
    signal: bounded ? AbortSignal.timeout(100) : undefined
  });
}
try {
  if (mode === "timeout then success") {
    try { await attempt(true); } catch {}
    const response = await attempt(false);
    if (!response.ok) process.exit(2);
  } else if (mode === "refused then no answer") {
    await attempt(false);
    try { await attempt(true); } catch {}
    process.exit(1);
  } else {
    await attempt(false);
    process.exit(1);
  }
} catch { process.exit(1); }
`, test.name)
			cli := &waitCLI{program: bun, argv: []string{"-e", script}, homes: t.TempDir()}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			if test.name == "run stops" {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), time.Second)
			}
			defer cancel()
			write := waitWrite{issue: "AUD-1", effect: "comment"}
			code, said := cli.run(ctx, server, &write)
			if write.keyError != "" || write.attempts != test.attempts || write.timeouts != test.timeouts || write.refusals != test.refusals || write.definitiveRefusal != test.final {
				t.Fatalf("observed %+v, want attempts %d, timeouts %d, refusals %d, final refusal %t; exit %d, output %q", write, test.attempts, test.timeouts, test.refusals, test.final, code, said)
			}
			if test.name == "timeout then success" && code != 0 {
				t.Fatalf("successful retry exited %d: %s", code, said)
			}
		})
	}
}

func TestWaitWebObservationAccountsForAttempts(t *testing.T) {
	web := newWaitWeb(t)
	for _, test := range []struct {
		name                         string
		bound                        time.Duration
		answer                       func(attempt int32) string
		stored, final                bool
		timeouts                     int
		refusedAtLeast, triedAtLeast int
	}{
		{name: "final refusal", bound: waitWebDrain + 3*time.Second, final: true, refusedAtLeast: 1, triedAtLeast: 1,
			answer: func(int32) string { return "refuse" }},
		{name: "refused then no answer", bound: waitWebDrain + 4*time.Second, refusedAtLeast: 1, triedAtLeast: 2,
			answer: func(attempt int32) string {
				if attempt == 1 {
					return "refuse"
				}
				return "drop"
			}},
		{name: "timeout then success", bound: 3 * waitWebDrain, stored: true, timeouts: 1, triedAtLeast: 2,
			answer: func(attempt int32) string {
				if attempt == 1 {
					return "hang"
				}
				return "store"
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch test.answer(attempts.Add(1)) {
				case "refuse":
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"error":"busy","code":"EDIT_QUEUE_FULL"}`))
				case "drop":
					panic(http.ErrAbortHandler)
				case "hang":
					<-r.Context().Done()
				default:
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{}`))
				}
			}))
			defer upstream.Close()
			server := &waitServer{dispatchProcess: &dispatchProcess{port: upstream.Listener.Addr().(*net.TCPAddr).Port}, name: "observer", build: "fixture"}
			ctx, cancel := context.WithTimeout(t.Context(), test.bound)
			defer cancel()
			drive := newWaitDrive()
			stored := drive.webWrite(ctx, web.person(t, ctx), server, "fixture", "comment", time.Now(), &waitIssue{key: "AUD-1"}, "comment",
				http.MethodPost, "/api/v1/issues/AUD-1/comments", `{"body":"stored"}`)
			write := drive.writes[0]
			if stored != test.stored || write.clientOK != test.stored || write.definitiveRefusal != test.final || write.timeouts != test.timeouts ||
				write.refusals < test.refusedAtLeast || write.attempts < test.triedAtLeast || write.attempts != int(attempts.Load()) {
				t.Fatalf("observed %+v after %d requests, want stored %t, final refusal %t, timeouts %d, at least %d refusals in at least %d attempts",
					write, attempts.Load(), test.stored, test.final, test.timeouts, test.refusedAtLeast, test.triedAtLeast)
			}
		})
	}
}
