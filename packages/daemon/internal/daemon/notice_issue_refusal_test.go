package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestNoticeIssuePostRefusalEndsItsOutage(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		name := "permanently_refused"
		if !refused {
			name = "retry_accepted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, false)
			board := &noticeOutageIssueBoard{
				refusingNoticeBoard: refusingNoticeBoard{postingDispatch: postingDispatch{t: t}},
				postErr:             &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch cannot post the notice now"},
			}
			r.runner.dispatch = board
			architectClaimOn(t, r.sup, noticeOutageIssue, supervise.StateWorking, "ses_arch")
			r.listener.refuse(architectTopic(t, noticeOutageIssue), notify.ErrRefusedByHolder{Holder: "ses_arch"})
			id := r.queue(noticeOutageIssue, phaseFinished)
			r.run()
			r.run()
			if _, held := outboxRowOf(t, r.pool, id); !held || len(board.attempts) != 1 || board.postsTo(noticeOutageIssue) != 0 || alertsKeyed(r.alerts, id) != 1 {
				t.Fatalf("after Dispatch's 503: row held %t, attempts %d, posts %d, alerts %d; want the issue post owed and its alert already sent once",
					held, len(board.attempts), board.postsTo(noticeOutageIssue), alertsKeyed(r.alerts, id))
			}
			checkNoticeOutage(t, &board.refusingNoticeBoard, id, "UNAVAILABLE", false)
			if len(board.joins) == 1 && board.joins[0].Kind != "notice-issue" {
				t.Errorf("outage joined as %+v, want the fallback issue post", board.joins[0])
			}

			board.postErr = nil
			wantPosts := 1
			if refused {
				board.postErr = &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "the issue no longer exists"}
				wantPosts = 0
			}
			r.after(noticeOutageRetry)
			r.run()
			if _, held := outboxRowOf(t, r.pool, id); held {
				t.Errorf("after the second Dispatch answer %v, notice row %d still owes its fallback post", board.postErr, id)
			}
			for range 2 {
				r.after(noticeOutageRetry)
			}
			checkNoticeOutage(t, &board.refusingNoticeBoard, id, "UNAVAILABLE", true)
			if len(board.attempts) != 2 || board.postsTo(noticeOutageIssue) != wantPosts {
				t.Errorf("after draining: %d post attempts and %d stored posts, want the original and its one retry with %d stored posts",
					len(board.attempts), board.postsTo(noticeOutageIssue), wantPosts)
			}
			marker, key := fmt.Sprintf("<!-- legion-outbox:%d -->", id), fmt.Sprintf("legion-LEGION-outbox-%d", id)
			for _, attempt := range board.attempts {
				if attempt.issue != noticeOutageIssue || !strings.HasSuffix(attempt.body, marker) || attempt.key != key {
					t.Errorf("fallback post %+v; want issue %s, marker %q and idempotency key %q", attempt, noticeOutageIssue, marker, key)
				}
			}
			if attempts, accepted := r.alerts.state(); attempts != 1 || len(accepted) != 1 || alertsKeyed(r.alerts, id) != 1 {
				t.Errorf("the fallback made %d alert attempts and stored %+v; want exactly one alert for the original row %d", attempts, accepted, id)
			}
		})
	}
}

type noticeOutageIssueBoard struct {
	refusingNoticeBoard
	postErr  error
	attempts []struct{ issue, body, key string }
}

func (d *noticeOutageIssueBoard) PostMessage(ctx context.Context, issue, body, key string) error {
	d.attempts = append(d.attempts, struct{ issue, body, key string }{issue, body, key})
	if d.postErr != nil {
		return d.postErr
	}
	return d.refusingNoticeBoard.PostMessage(ctx, issue, body, key)
}
