//go:build cipher_renew_trace

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readRenewalTrace(t *testing.T, output string) []map[string]string {
	t.Helper()
	var records []map[string]string
	for line := range strings.Lines(output) {
		var record map[string]string
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode actual flushed trace: %v", err)
		}
		records = append(records, record)
	}
	return records
}

func TestRenewTraceCapacityKeepsFirstAndCountsEveryLoss(t *testing.T) {
	t.Parallel()
	s := &renewalTraceStore{origin: time.Now()}
	for n := range renewalTraceCapacity + 3 {
		s.add(renewalTraceRecord{id: "enrollment", ordinal: uint64(n + 1), event: "attempt", at: s.origin})
	}
	var output bytes.Buffer
	s.flush(&output)
	records := readRenewalTrace(t, output.String())
	if len(records) != renewalTraceCapacity+1 {
		t.Fatalf("flushed %d lines, want %d", len(records), renewalTraceCapacity+1)
	}
	for n, r := range records[:renewalTraceCapacity] {
		if r["ordinal"] != strconv.Itoa(n+1) {
			t.Fatalf("record %d = %v: an early record was overwritten", n, r)
		}
	}
	footer := records[len(records)-1]
	if footer["event"] != "footer" || footer["dropped"] != "3" || footer["records"] != strconv.Itoa(renewalTraceCapacity) {
		t.Fatalf("footer = %v", footer)
	}
}

func TestRenewTraceRealLoopPreservesSamplesAndDistinguishesNoCall(t *testing.T) {
	// Not parallel: renewalSession sets the environment and this test replaces renewalTraces.
	old := renewalTraces
	renewalTraces = &renewalTraceStore{origin: time.Now()}
	t.Cleanup(func() { renewalTraces = old })
	fake := clocktest.New(renewStart)
	expires := renewStart.Add(3*time.Second + 5*time.Nanosecond)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("trace-control-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			if err := os.Remove(tokenFile); err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": expires})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "not live"})
	}))
	defer srv.Close()
	c, signer, id, _ := renewalSession(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan int, 1)
	go func() { result <- renewLoop(ctx, c, signer, id, tokenFile, leasetime.Production(), io.Discard, fake) }()
	firstWake := renewStart.Add((3*time.Second + 5*time.Nanosecond) / leasetime.RenewDivisor)
	awaitRenewWait(t, fake, result, "actual successful traced renewal", firstWake)
	fake.Set(firstWake)
	secondWake := firstWake.Add(leasetime.Production().BackoffInitial)
	awaitRenewWait(t, fake, result, "actual local token-file failure", secondWake)
	if err := os.WriteFile(tokenFile, []byte("trace-control-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.Set(secondWake)
	if code := testwait.Receive(t, "traced real loop exit", result); code != exitRenewRefused {
		t.Fatalf("loop exit = %d, want %d", code, exitRenewRefused)
	}
	var output bytes.Buffer
	flushRenewalTrace(&output)
	records := readRenewalTrace(t, output.String())
	answers := map[string]string{}
	var gotNow, gotExpiry, gotSleep string
	for _, r := range records {
		switch r["event"] {
		case "answer":
			answers[r["ordinal"]] = r["class"]
			if r["ordinal"] == "1" {
				gotExpiry = r["expires_ns"]
			}
		case "now":
			gotNow = r["wall_ns"]
			if r["mono_ns"] != "" {
				t.Fatalf("fake Now falsely claims a monotonic reading: %v", r)
			}
		case "sleep":
			if r["ordinal"] == "1" {
				gotSleep = r["requested_ns"]
			}
		}
	}
	if answers["1"] != "ok" || answers["2"] != "token_unread_no_call" || answers["3"] != "http_terminal" {
		t.Fatalf("actual loop classes = %v", answers)
	}
	if gotNow != traceNS(renewStart.UnixNano()) || gotExpiry != traceNS(expires.UnixNano()) || gotSleep != traceNS(int64(firstWake.Sub(renewStart))) {
		t.Fatalf("samples Now=%s expiry=%s sleep=%s", gotNow, gotExpiry, gotSleep)
	}
	if calls.Load() != 2 || strings.Contains(output.String(), "trace-control-token") || strings.Contains(output.String(), tokenFile) {
		t.Fatalf("calls=%d, want two, and trace must contain no token or token path", calls.Load())
	}
}
