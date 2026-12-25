package api

import (
	"io"
	"net/http"
	"strings"
	"testing"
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
						if _, err := io.WriteString(w, profileBody); err != nil {
							return err
						}
						if tc.overflow {
							_, err := io.WriteString(w, "q")
							return err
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
				if strings.Contains(recorder.Body.String(), strings.Repeat("p", 32)) {
					t.Error("oversized capture wrote profile bytes before refusing it")
				}
			} else if got := recorder.Body.String(); got != profileBody {
				t.Errorf("response did not deliver the complete %d-byte profile", len(profileBody))
			}
		})
	}
}
