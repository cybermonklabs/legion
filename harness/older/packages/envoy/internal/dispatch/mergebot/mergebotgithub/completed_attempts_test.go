package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestCompletedAttemptsAreReadOnce(t *testing.T) {
	for _, initiallyRunning := range []bool{false, true} {
		name := "completed attempt"
		if initiallyRunning {
			name = "running attempt is refreshed before it completes"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var earlierReads atomic.Int32
			reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/workflows/ci.yaml/runs":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":21,"run_attempt":2,"head_sha":%q,"status":"completed","conclusion":"success","updated_at":"2026-12-07T09:30:00Z"}]}`, group)
					return true
				case "/repos/" + repo + "/actions/runs/21/attempts/1":
					n := earlierReads.Add(1)
					if initiallyRunning && n == 1 {
						_, _ = fmt.Fprintf(w, `{"id":21,"run_attempt":1,"head_sha":%q,"status":"in_progress"}`, group)
					} else {
						_, _ = fmt.Fprintf(w, `{"id":21,"run_attempt":1,"head_sha":%q,"status":"completed","conclusion":"failure","updated_at":"2026-12-07T09:00:00Z"}`, group)
					}
					return true
				}
				return false
			})
			calls, want := 2, int32(1)
			if initiallyRunning {
				calls, want = 3, 2
			}
			for range calls {
				runs, err := reads.MergeGroupRuns(t.Context(), repo, group)
				if err != nil || len(runs) != 2 {
					t.Fatalf("reading attempts: %+v, %v", runs, err)
				}
			}
			if got := earlierReads.Load(); got != want {
				t.Fatalf("completed attempt was re-read: %d HTTP reads; want %d", got, want)
			}
		})
	}
}
