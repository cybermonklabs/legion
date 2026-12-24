package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type clockedEngineWaits struct {
	t          *testing.T
	w          *workflowRuntime
	ctx        context.Context
	start, now time.Time
	seq        int
	wakes      chan string
}

func newClockedEngineWaits(t *testing.T) *clockedEngineWaits {
	t.Helper()
	w, _, _ := newEngineRequestFixture(t)
	start := w.clockNow().UTC().Truncate(time.Microsecond)
	r := &clockedEngineWaits{t: t, w: w, ctx: pg.Worker(t.Context(), pg.ClassFacts), start: start, now: start, seq: 10, wakes: make(chan string, 32)}
	w.now = func() time.Time { return r.now }
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send":
			var delivery struct {
				Target string `json:"target_session"`
				Key    string `json:"idempotency_key"`
			}
			if json.NewDecoder(req.Body).Decode(&delivery) != nil || !strings.HasPrefix(delivery.Key, "engine-wait:") {
				t.Errorf("invalid wait delivery: %+v", delivery)
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			r.wakes <- delivery.Target + ":" + delivery.Key
			_, _ = rw.Write([]byte(`{"event_id":"wake-event"}`))
		case req.Method == http.MethodGet &&
			strings.HasPrefix(req.URL.Path, "/api/v2/issues/TEST-") &&
			req.URL.Query().Get("exclude") == "artifacts":
			issue := strings.TrimPrefix(req.URL.Path, "/api/v2/issues/")
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":10}`, issue)
		case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/v2/issues/TEST-") && strings.HasSuffix(req.URL.Path, "/session-facts"):
			var fact engineevent.EngineSessionFactRequest
			if json.NewDecoder(req.Body).Decode(&fact) != nil {
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":12,"result":null}`, fact.RequestID)
		default:
			t.Errorf("wait processing unexpectedly called %s %s", req.Method, req.URL.Path)
			http.NotFound(rw, req)
		}
	}))
	t.Cleanup(server.Close)
	w.outbox.notices = notify.New(server.URL, "")
	client := dispatch.New(server.URL, 1, nil)
	w.dispatch, w.engineFacts = client, client
	w.githubAPI, w.outbox.githubAPI = server.URL+"/github", server.URL+"/github"
	return r
}

func (r *clockedEngineWaits) transact(fn func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.w.pool, fn); err != nil {
		r.t.Fatal(err)
	}
}

func (r *clockedEngineWaits) attempt(number int) record.SessionAttempt {
	r.t.Helper()
	issue := fmt.Sprintf("TEST-%d", number)
	attempt := record.SessionAttempt{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", number), Issue: issue,
		Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: "architect", Claim: "claim-" + issue, IntentAt: r.now}
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST", Status: "in_progress", Mode: "a2", RunEpoch: 2, ModeEpoch: 1, Revision: 10, AppliedEventSeq: 10}); err != nil {
			return err
		}
		if _, _, err := record.WantSessionAttempt(ctx, tx, attempt); err != nil {
			return err
		}
		attempt.SessionID = "architect-" + issue
		if _, _, err := record.StartSessionAttempt(ctx, tx, attempt.ID, 1, attempt.SessionID); err != nil {
			return err
		}
		_, _, err := record.RunSessionAttempt(ctx, tx, attempt.ID, 1, attempt.SessionID, r.now)
		return err
	})
	return attempt
}

func (r *clockedEngineWaits) declare(attempt record.SessionAttempt, id string, deadline time.Duration, predicate record.WaitPredicate) string {
	r.t.Helper()
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		w := record.EngineWait{ID: id, Issue: attempt.Issue, SessionID: attempt.SessionID,
			WaitingOn: predicate.Type, DeclaredAt: r.now, Deadline: r.now.Add(deadline), EndsOn: []record.WaitPredicate{predicate}}
		stored, ok, err := record.DeclareEngineWait(ctx, tx, attempt.Claim, w)
		if err != nil || !ok || stored.AttemptID != attempt.ID || stored.State != "open" {
			r.t.Fatalf("declare %s for %s: %+v, accepted=%t, %v", id, attempt.Issue, stored, ok, err)
		}
		return nil
	})
	return attempt.SessionID + ":engine-wait:" + attempt.ID + ":" + id
}

func (r *clockedEngineWaits) event(issue, kind, payload string) {
	r.t.Helper()
	r.seq++
	wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":%q,"issue_key":%q,"project":"TEST","revision":%d,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":%s}`,
		r.seq, r.seq, kind, issue, r.seq, r.now.Format(time.RFC3339Nano), payload)
	if err := r.w.applySequencedEngineEvent(r.ctx, wire); err != nil {
		r.t.Fatal(err)
	}
}

func (r *clockedEngineWaits) settle(minutes int, want ...string) {
	r.t.Helper()
	r.now = r.start.Add(time.Duration(minutes) * time.Minute)
	if _, err := r.w.settleEngineWaits(r.ctx, make(engineDeliveryRetries)); err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for len(r.wakes) > 0 {
		got = append(got, <-r.wakes)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("at minute %d sent %v; want exactly %v", minutes, got, want)
	}
}

func TestQueueStillWakesOnlyItsOwnArchitectsAtTheirDeadlines(t *testing.T) {
	t.Parallel()
	r := newClockedEngineWaits(t)
	one, two, three := r.attempt(215), r.attempt(216), r.attempt(217)
	kind := "merge_queue.entry_changed"
	declare := func(a record.SessionAttempt, id, entry string) string {
		return r.declare(a, id, 180*time.Minute, record.WaitPredicate{Type: kind, ID: entry})
	}
	first := declare(one, "still", "E1")
	second := declare(two, "still", "E2")
	third := declare(three, "still", "E3")
	r.settle(0)
	r.settle(169)
	r.now = r.start.Add(170 * time.Minute)
	r.event(two.Issue, kind, `{"entry_id":"E2","state":"building"}`)
	r.event(three.Issue, "comment.created", `{"body":"A new comment is not queue progress."}`)
	r.event(three.Issue, "issue.labels_changed", `{"legion":true}`)
	r.settle(170, second)
	second = declare(two, "after-group-start", "E2")
	r.settle(179)
	r.settle(180, first, third)
	r.settle(349)
	r.settle(350, second)
	r.settle(351)
}

func TestReviewWaitWakesItsArchitectAndOnlyForTheBoundRoundOrDeadline(t *testing.T) {
	t.Parallel()
	r := newClockedEngineWaits(t)
	a := r.attempt(215)
	const kind = "review.ready_changed"
	const current = "00000000-0000-4000-8000-000000000021"
	const older = "00000000-0000-4000-8000-000000000020"
	predicate := record.WaitPredicate{Type: kind, ID: current}
	deadline := r.declare(a, "review-ci", 30*time.Minute, predicate)
	r.settle(0)
	r.event(a.Issue, kind, `{"round_id":"`+older+`","state":"ready"}`)
	r.settle(29)
	r.settle(31, deadline)
	confirmed := r.declare(a, "review-ci-recheck", 3*time.Hour, predicate)
	r.event(a.Issue, kind, `{"round_id":"`+older+`","state":"ready"}`)
	r.settle(120)
	r.event(a.Issue, kind, `{"round_id":"`+current+`","state":"ready"}`)
	r.settle(121, confirmed)
}
