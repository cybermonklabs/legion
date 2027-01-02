package prclose

import (
	"net/http"
	"testing"
	"time"
)

func TestACloseGitHubAppliedUnderA5xxAnswerIsRecordedWithItsEvent(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"done", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			at := r.now.Add(-time.Minute)
			if status == "in_progress" {
				at = r.now.Add(-8 * 24 * time.Hour)
			}
			key := r.seedClose(1, status, at)
			if status == "in_progress" {
				r.priority(key, false)
			}
			r.github.mu.Lock()
			r.github.loseCloseAnswer = true
			r.github.mu.Unlock()

			r.pass()
			r.assertGitHubState(1, "closed")
			r.assertCloseCounts(1, key, 1, 1, 0)

			r.now = r.now.Add(5 * time.Minute)
			r.pass()
			r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
			r.assertCloseCounts(1, key, 1, 1, 1)
			var dropped bool
			must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null from pull_request_closes where number = 1`).Scan(&dropped))
			if dropped {
				t.Error("the attempt was dropped although Dispatch's own PATCH closed the pull request")
			}
		})
	}
}
