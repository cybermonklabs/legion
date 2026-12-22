package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

const (
	noticeOutageIssue     = "LEGION-1"
	noticeOutageRetry     = fault.BackoffMost + time.Minute
	noticeOutageEnvoyDown = "Envoy could not store the notice"
)

func TestNoticePublishFailureSharesProjectOutage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer int
		posts  int
	}{
		{"accepted_without_take", http.StatusOK, 0},
		{"terminal_refusal", http.StatusRequestEntityTooLarge, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, false)
			board := &refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}
			r.runner.dispatch = board
			architectClaimOn(t, r.sup, noticeOutageIssue, supervise.StateWorking, "ses_arch")
			topic := architectTopic(t, noticeOutageIssue)
			id := r.queue(noticeOutageIssue, phaseFinished)
			const failures = 3
			calls, validatedKey := serveNoticeOutagePublish(r, topic, id, failures, tc.answer)

			r.run()
			for range failures - 1 {
				r.after(noticeOutageRetry)
			}
			r.run() // Drain the outage lane before changing the listener's answer.
			if got := calls.Load(); got != failures {
				t.Fatalf("the listener got %d publish attempts, want %d unsuccessful HTTP requests", got, failures)
			}
			if _, held := outboxRowOf(t, r.pool, id); !held {
				t.Fatal("the unsuccessful HTTP answers ended the notice before it could retry")
			}
			if board.postsTo(noticeOutageIssue) != 0 || alertsKeyed(r.alerts, id) != 0 {
				t.Fatal("the notice fell back while its publish could still retry")
			}
			checkNoticeOperationFailureLog(r, id, noticeOutageEnvoyDown)
			checkNoticeOutage(t, board, id, noticeOutageEnvoyDown, false)

			r.after(noticeOutageRetry)
			r.run()
			if got := calls.Load(); got != failures+1 {
				t.Fatalf("the listener got %d publish attempts, want a final request answered %d", got, tc.answer)
			}
			checkNoticeOutage(t, board, id, noticeOutageEnvoyDown, true)
			_, held := outboxRowOf(t, r.pool, id)
			if tc.answer == http.StatusOK {
				if !held {
					t.Fatal("the accepted HTTP answer ended the notice without a take receipt")
				}
				// The publish outage must already be over while this receipt is still owed.
				r.report(intake.NoticeReportTaken, topic, validatedKey)
				r.run()
				_, held = outboxRowOf(t, r.pool, id)
			}
			if posts, alerts := board.postsTo(noticeOutageIssue), alertsKeyed(r.alerts, id); held || posts != tc.posts || alerts != tc.posts {
				t.Fatalf("after the notice ended: row held %t, %d issue posts and %d alerts; want no row and %d of each fallback write", held, posts, alerts, tc.posts)
			}
			if len(board.joins) != 1 || len(board.ends) != 1 || calls.Load() != failures+1 {
				t.Errorf("finishing the notice added outage writes or publishes: joins %+v, ends %v, publishes %d", board.joins, board.ends, calls.Load())
			}
		})
	}
}

func TestNoticeWakeFailureSharesProjectOutage(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{false, true} {
		name := "start_failed"
		if queued {
			name = "start_already_queued"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, false)
			board := &refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}
			r.runner.dispatch = board
			architectClaimOn(t, r.sup, noticeOutageIssue, supervise.StateQueued, "ses_arch")
			topic := architectTopic(t, noticeOutageIssue)
			r.listener.unhold(topic)
			const cause = "the start's read of the role is unavailable"
			wake := &noticeOutageStartRecords{Store: r.runner.records, err: errors.New(cause)}
			if queued {
				r.queueStartLater(noticeOutageIssue)
				wake.err = nil
			}
			r.runner.records = wake
			id := r.queue(noticeOutageIssue, phaseFinished)
			r.run()
			r.after(noticeOutageRetry)
			r.run()
			if keeps := r.listener.keepsTo(topic); len(keeps) != 1 || wake.calls < 2 {
				t.Fatalf("Envoy got %v keep requests and Legion attempted %d starts; want one kept publish and repeated start attempts", keeps, wake.calls)
			}
			if _, held := outboxRowOf(t, r.pool, id); !held {
				t.Fatal("the notice must still be queued while its recipient has not started")
			}
			if queued {
				if starts := architectStartsOf(t, r.pool, noticeOutageIssue); len(starts) != 1 {
					t.Fatalf("starts of the architect = %+v, want the one already queued: the notice queues no second one", starts)
				}
			} else {
				checkNoticeOperationFailureLog(r, id, cause)
				checkNoticeOutage(t, board, id, cause, false)
			}

			// Envoy kept the notice but nobody started to take it. At the notice's
			// bound the start is no longer owed, even though it never succeeded.
			before := wake.calls
			r.after(noticeBound + time.Minute)
			r.run()
			if _, held := outboxRowOf(t, r.pool, id); held || wake.calls != before || board.postsTo(noticeOutageIssue) != 1 || alertsKeyed(r.alerts, id) != 1 {
				t.Errorf("after the notice's bound: row held %t, start attempts %d (was %d), posts %d, alerts %d; want no start retry, one post and one alert, and the row finished",
					held, wake.calls, before, board.postsTo(noticeOutageIssue), alertsKeyed(r.alerts, id))
			}
			if queued {
				if len(board.joins) != 0 || len(board.ends) != 0 {
					t.Errorf("waiting for the queued start wrote outage joins %+v and ends %v; want none", board.joins, board.ends)
				}
			} else {
				checkNoticeOutage(t, board, id, cause, true)
			}
		})
	}
}

func TestNoticeRoutingWaitDoesNotJoinOutage(t *testing.T) {
	t.Parallel()
	for _, paused := range []bool{false, true} {
		name := "no_live_holder"
		if paused {
			name = "project_paused"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, false)
			board := &refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}
			r.runner.dispatch = board
			architectClaimOn(t, r.sup, noticeOutageIssue, supervise.StateWorking, "ses_arch")
			id := r.queue(noticeOutageIssue, phaseFinished)
			answer := http.StatusNotFound
			if paused {
				answer = http.StatusOK
				if _, err := r.pool.Exec(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', $1, 'operator', 'hold notice delivery')`, r.clock); err != nil {
					t.Fatal(err)
				}
			}
			calls, _ := serveNoticeOutagePublish(r, architectTopic(t, noticeOutageIssue), id, 0, answer)
			r.run()
			r.after(noticeOutageRetry)
			r.run()
			if paused {
				if n := calls.Load(); n != 0 {
					t.Fatalf("the paused notice tried to publish %d times, want no attempt under the pause", n)
				}
				if _, err := r.pool.Exec(t.Context(), `update project_pauses set ended_at = $1, ended_by_kind = 'operator', ended_by_session = ''
					where project = 'LEGION' and ended_at is null`, r.clock); err != nil {
					t.Fatal(err)
				}
				r.run()
				if n := calls.Load(); n != 1 {
					t.Fatalf("the resumed project tried to publish %d times, want the paused notice's first attempt", n)
				}
			} else if n := calls.Load(); n < 2 {
				t.Fatalf("the listener answered no holder only %d times, want repeated attempts", n)
			}
			r.run()
			if _, held := outboxRowOf(t, r.pool, id); !held || board.postsTo(noticeOutageIssue) != 0 || alertsKeyed(r.alerts, id) != 0 {
				t.Errorf("notice %d: held %t, posts %d, alerts %d; want the original notice waiting, without fallback", id, held, board.postsTo(noticeOutageIssue), alertsKeyed(r.alerts, id))
			}
			if len(board.joins) != 0 || len(board.ends) != 0 {
				t.Errorf("routine waiting wrote outage joins %+v and ends %v; want none", board.joins, board.ends)
			}
		})
	}
}

// serveNoticeOutagePublish answers the first failures with HTTP 503, then answers with status.
func serveNoticeOutagePublish(r *coreRig, topic string, id int64, failures int32, status int) (*atomic.Int32, string) {
	r.t.Helper()
	key := rowKey(r.t, r.pool, id)
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var publish listenerwire.PublishRequest
		if err := json.NewDecoder(req.Body).Decode(&publish); err != nil || req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" ||
			publish.Topic != topic || publish.DedupeKey != key ||
			publish.SourceSession != "legion-daemon:LEGION" || publish.Keep == nil || !*publish.Keep || publish.KeepFor == "" {
			r.t.Errorf("unexpected listener request %s %s: %+v (%v)", req.Method, req.URL.Path, publish, err)
			http.Error(w, "unexpected notice request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		answer := status
		if calls.Add(1) <= failures {
			answer = http.StatusServiceUnavailable
		}
		switch answer {
		case http.StatusOK:
			_, _ = fmt.Fprint(w, `{"holder":"ses_arch"}`)
		case http.StatusNotFound:
			writeUnclaimed(w, "no session holds the architect's role")
		case http.StatusServiceUnavailable:
			w.WriteHeader(answer)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": noticeOutageEnvoyDown})
		case http.StatusRequestEntityTooLarge:
			w.WriteHeader(answer)
			_, _ = fmt.Fprint(w, `{"error":"the notice exceeds Envoy's message limit"}`)
		}
	}))
	_ = server.Listener.Close() // Use a loopback address reserved for this test.
	var err error
	server.Listener, err = testport.ListenLoopback()
	if err != nil {
		r.t.Fatal(err)
	}
	server.Start()
	r.t.Cleanup(server.Close)
	r.runner.notices = notify.New(server.URL, "").WithSourceSession(dispatch.DaemonSession("LEGION"))
	return &calls, key
}

func checkNoticeOutage(t *testing.T, board *refusingNoticeBoard, id int64, cause string, closed bool) {
	t.Helper()
	if len(board.joins) != 1 {
		t.Errorf("notice %d: Dispatch got %d outage joins, want one for %q: %+v", id, len(board.joins), cause, board.joins)
		return
	}
	join := board.joins[0]
	if join.Project != "LEGION" || join.Subject != noticeOutageIssue || join.Episode != id || join.Item <= 0 || !strings.Contains(join.LastError, cause) {
		t.Errorf("outage join %+v; want project LEGION, issue %s, original row %d and cause %q", join, noticeOutageIssue, id, cause)
	}
	if closed && (len(board.ends) != 1 || board.ends[0] != join.Item) || !closed && len(board.ends) != 0 {
		t.Errorf("outage for notice %d, item %d: end calls %v, want exactly one end of this item iff closed (%t)", id, join.Item, board.ends, closed)
	}
}

func checkNoticeOperationFailureLog(r *coreRig, id int64, cause string) {
	r.t.Helper()
	logs := r.logged.String()
	for _, line := range textLines(logs, cause) {
		if strings.Contains(line, fmt.Sprintf(" row=%d ", id)) && (strings.Contains(line, " level=WARN ") || strings.Contains(line, " level=ERROR ")) {
			return
		}
	}
	r.t.Errorf("notice %d's failure %q had no warning or error; want more than a routine wait:\n%s", id, cause, logs)
}

// noticeOutageStartRecords is the record store whose read of a role's run, the core's start's read
// of the claim it starts (startSessionEnded), answers err, counting the calls.
type noticeOutageStartRecords struct {
	record.Store
	err   error
	calls int
}

func (s *noticeOutageStartRecords) RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue record.Issue, role claim.Role) (record.RoleRun, error) {
	s.calls++
	if s.err != nil {
		return record.RoleRun{}, s.err
	}
	return s.Store.RoleRun(ctx, tx, token, issue, role)
}
