package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/google/pprof/profile"
)

func TestOperatorHeapChecksMemoryBeforeStartingCapture(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		headroom   uint64
		hasBudget  bool
		buckets    uint64
		hasBuckets bool
		wantStatus int
		wantCalls  int
	}{
		{"low cgroup headroom", 256 << 20, true, 2 << 20, true, http.StatusServiceUnavailable, 0},
		{"unreadable cgroup budget", 0, false, 2 << 20, true, http.StatusServiceUnavailable, 0},
		{"large profiler with room to encode", 1 << 30, true, 16 << 20, true, http.StatusOK, 1},
		{"same profiler without room to encode", 550 << 20, true, 16 << 20, true, http.StatusServiceUnavailable, 0},
		{"at encoding budget boundary", 592 << 20, true, 16 << 20, true, http.StatusOK, 1},
		{"one byte below encoding budget boundary", (592 << 20) - 1, true, 16 << 20, true, http.StatusServiceUnavailable, 0},
		{"small profiler with no surplus above reserve", 512 << 20, true, 2 << 20, true, http.StatusServiceUnavailable, 0},
		{"unreadable profiler size", 1 << 30, true, 0, false, http.StatusServiceUnavailable, 0},
		{"available memory and small profiler", 1 << 30, true, 2 << 20, true, http.StatusOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captures := 0
			server := NewServer("127.0.0.1", 0, Options{
				OperatorToken: testOperatorToken,
				heapProfileInputs: heapProfileInputs{
					readHeadroom: func() (uint64, bool) { return tc.headroom, tc.hasBudget },
					readBuckets:  func() (uint64, bool) { return tc.buckets, tc.hasBuckets },
					write: func(w io.Writer) error {
						captures++
						_, err := io.WriteString(w, "heap profile test payload")
						return err
					},
				},
			})
			recorder := recordOperatorHeap(server.Handler, newOperatorHeapRequest(http.MethodGet))
			if recorder.Code != tc.wantStatus || captures != tc.wantCalls {
				t.Fatalf("HTTP %d and %d captures, want HTTP %d and %d captures", recorder.Code, captures, tc.wantStatus, tc.wantCalls)
			}
		})
	}
}

func TestOperatorHeapRefusesAnOversizedCaptureBeforeWritingIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		buckets    uint64
		bodyLimit  int
		overflow   bool
		wantStatus int
	}{
		{"small profiler at the limit", 2 << 20, (4 << 20) + (512 << 10), false, http.StatusOK},
		{"small profiler over the limit", 2 << 20, (4 << 20) + (512 << 10), true, http.StatusServiceUnavailable},
		{"large profiler at the limit", 16 << 20, 8 << 20, false, http.StatusOK},
		{"large profiler over the limit", 16 << 20, 8 << 20, true, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profileBody := strings.Repeat("p", tc.bodyLimit)
			server := NewServer("127.0.0.1", 0, Options{
				OperatorToken: testOperatorToken,
				heapProfileInputs: heapProfileInputs{
					readHeadroom: func() (uint64, bool) { return 1 << 30, true },
					readBuckets:  func() (uint64, bool) { return tc.buckets, true },
					write: func(w io.Writer) error {
						if n, err := io.WriteString(w, profileBody); n != len(profileBody) || err != nil {
							t.Fatalf("initial write at the response limit = %d, %v; want %d bytes and no error", n, err, len(profileBody))
						}
						if tc.overflow {
							if n, err := io.WriteString(w, "q"); n != 0 || err == nil {
								t.Fatalf("extra byte write = %d, %v; want zero bytes and a refusal", n, err)
							}
						}
						return nil
					},
				},
			})
			recorder := recordOperatorHeap(server.Handler, newOperatorHeapRequest(http.MethodGet))
			if recorder.Code != tc.wantStatus {
				t.Fatalf("HTTP %d with %d bytes, want HTTP %d", recorder.Code, recorder.Body.Len(), tc.wantStatus)
			}
			if tc.overflow {
				if got := strings.TrimSpace(recorder.Body.String()); got != `{"error":"heap profile exceeds its response budget"}` {
					t.Errorf("want only the JSON refusal, got %d response bytes", recorder.Body.Len())
				}
			} else if got := recorder.Body.String(); got != profileBody {
				t.Errorf("response did not deliver the complete %d-byte profile", len(profileBody))
			}
		})
	}
}

func TestOperatorHeapStartsSocketDeadlineAfterEncoding(t *testing.T) {
	t.Parallel()
	server := NewServer("127.0.0.1", 0, Options{
		OperatorToken: testOperatorToken,
		heapProfileInputs: heapProfileInputs{
			readHeadroom: func() (uint64, bool) { return 1 << 30, true },
			readBuckets:  func() (uint64, bool) { return 2 << 20, true },
			write: func(w io.Writer) error {
				delay := time.NewTimer(6 * time.Second)
				defer delay.Stop()
				select {
				case <-delay.C:
					return pprof.WriteHeapProfile(w)
				case <-t.Context().Done():
					return t.Context().Err()
				}
			},
		},
	})
	listener := httptest.NewServer(server.Handler)
	t.Cleanup(listener.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, listener.URL+"/legion/v1/operator/heap", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := listener.Client().Do(request)
	if err != nil {
		t.Fatalf("heap capture that took longer than five seconds: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || int64(len(body)) != response.ContentLength {
		t.Fatalf("heap response = HTTP %d, %d of %d bytes, error %v; want a complete HTTP 200", response.StatusCode, len(body), response.ContentLength, err)
	}
	parsed, err := profile.ParseData(body)
	if err != nil || len(parsed.SampleType) == 0 {
		t.Fatalf("heap response did not contain a complete Go profile: %v", err)
	}
}

func TestOperatorHeapChecksSocketDeadlineSupportBeforeEncoding(t *testing.T) {
	t.Parallel()
	captures := 0
	server := NewServer("127.0.0.1", 0, Options{
		OperatorToken: testOperatorToken,
		heapProfileInputs: heapProfileInputs{
			readHeadroom: func() (uint64, bool) { return 1 << 30, true },
			readBuckets:  func() (uint64, bool) { return 2 << 20, true },
			write: func(io.Writer) error {
				captures++
				return nil
			},
		},
	})
	recorder := httptest.NewRecorder()
	server.Handler.ServeHTTP(recorder, newOperatorHeapRequest(http.MethodGet))
	if recorder.Code != http.StatusServiceUnavailable || captures != 0 {
		t.Fatalf("writer without deadline support got HTTP %d and %d captures; want 503 and zero captures", recorder.Code, captures)
	}
}
