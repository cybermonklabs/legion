package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type heldFinding struct {
	taskSettlementFixture
	intent model.DeliveryIntent
	finish func()
}

func newHeldFinding(t *testing.T) heldFinding {
	t.Helper()
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	work := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-finding-implementer")
	f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented work", Commit: taskWorkflowHead, Body: "{}"})
	test := f.take(t, "test", f.team)
	tester := f.worker(t, "session-finding-tester")
	testBinding := f.confirmAt(t, test, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	view := f.workflow(t)
	if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work {
		t.Fatalf("the failed build started the fixes %+v, want one of %s", view.CIFailures, work)
	}
	fix, fixer := view.CIFailures[0].Fix, f.worker(t, tourRecipient)
	fixBinding := f.confirmAt(t, fix, fixer, taskWorkflowHead)
	finding := f.reportFor(t, test, testBinding, tester, report.Facts{
		Summary: "A case still fails", Verdict: "fail", FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: "{}",
	})
	intents, err := readDeliveryIntents(t.Context(), f.database.Pool, `state = 'pending' and event_id in (
		select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3)`, f.issue.Key, report.Event, finding.ID)
	if err != nil || len(intents) != 1 || !strings.HasPrefix(intents[0].DedupeID, taskFixFindingIntentPrefix) {
		t.Fatalf("the finding %s wrote the intents %+v (%v), want one of its own key", finding.ID, intents, err)
	}
	return heldFinding{taskSettlementFixture: f, intent: intents[0], finish: func() {
		t.Helper()
		f.reportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the fix", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"})
	}}
}

// relayCheckedPast relays the finding with its check held until bound after the finding's creation has passed.
func (f heldFinding) relayCheckedPast(t *testing.T, bound time.Duration) {
	t.Helper()
	const left = 3 * time.Second
	if _, err := f.database.Pool.Exec(t.Context(), `
		with aged as (
			update delivery_intents set created_at = now() - make_interval(secs => $2) where id = $1 returning post_id
		)
		update comment_deliveries d set created_at = now() - make_interval(secs => $2) from aged where d.comment_id = aged.post_id
	`, f.intent.ID, (bound - left).Seconds()); err != nil {
		t.Fatalf("age the finding to its bound less %s: %v", left, err)
	}
	aged, err := readDeliveryIntents(t.Context(), f.database.Pool, `id = $1`, f.intent.ID)
	if err != nil || len(aged) != 1 {
		t.Fatalf("read the aged intent: %+v, %v", aged, err)
	}
	hold, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of the check: %v", err)
	}
	defer func() { _ = hold.Rollback(t.Context()) }()
	if _, err := hold.Exec(t.Context(), `lock table workflow_task_attempts in access exclusive mode`); err != nil {
		t.Fatalf("hold the read of the workflow: %v", err)
	}
	result := make(chan error, 1)
	go func() {
		outcome, err := f.served.background().RelayIntent(t.Context(), aged[0], nil, model.Fence{})
		if err == nil && !outcome.Settled {
			err = fmt.Errorf("the relay answered %+v, want the finding settled", outcome)
		}
		result <- err
	}()
	testwait.UntilBeforeAnswer(t, "the finding's check to wait for the workflow", "the relay", result, func() (bool, bool) {
		var waits bool
		if err := f.database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_locks where relation = 'workflow_task_attempts'::regclass and not granted
			               and database = (select oid from pg_database where datname = current_database()))
		`).Scan(&waits); err != nil {
			t.Fatalf("read who waits for the workflow: %v", err)
		}
		return waits, waits
	})
	if _, err := f.database.Pool.Exec(t.Context(), `
		select pg_sleep(greatest(extract(epoch from created_at + make_interval(secs => $2) - clock_timestamp())::float8, 0) + 0.1)
		from delivery_intents where id = $1
	`, f.intent.ID, bound.Seconds()); err != nil {
		t.Fatalf("wait for the finding's bound: %v", err)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatalf("let the check go on: %v", err)
	}
	if err := testwait.Receive(t, "the relay of the finding to end", result); err != nil {
		t.Fatal(err)
	}
}

// TestARetryOfAFindingThatArrivedIsSentUnderAKeyOfItsOwn: a finding reached its fixer, and a person
// sends it again in its mode and in another. Each Retry goes out, under its own key, so the listener
// drops neither as a repeat of the first send. Once the fix is finished, a Retry is refused.
func TestARetryOfAFindingThatArrivedIsSentUnderAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	f := newHeldFinding(t)
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		tourRecipient: {title: "fixer", capabilities: []string{"steer", "aside", "btw"}, answer: readAsBeforeOncePerKey},
	}, nil)
	listened := newListenerLog(t, listener.url)
	f.served.deps.Envoy = dispatchenvoy.New(listened.url, dispatchenvoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listened.url)))
	relaySeededIntents(t, f.served, f.database, f.intent.PostID)
	want := []string{f.intent.DedupeID}
	retry := func(mode string, number int) model.CommentDelivery {
		t.Helper()
		opened := decodeBody[model.CommentDelivery](t, wantStatus(t, "the Retry in "+mode,
			dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/comments/"+f.intent.PostID+"/deliveries",
				map[string]string{"target": f.intent.Target, "delivery": mode}, "alice"), http.StatusCreated))
		if opened.Attempt != number {
			t.Fatalf("the Retry in %s opened attempt %d, want %d", mode, opened.Attempt, number)
		}
		relaySeededIntents(t, f.served, f.database, f.intent.PostID)
		settled, err := loadCommentDelivery(t.Context(), f.database.Pool, f.intent.PostID, f.intent.Target, number)
		if err != nil {
			t.Fatalf("read the attempt of the Retry in %s: %v", mode, err)
		}
		return settled
	}
	for index, mode := range []string{f.intent.Delivery, "aside"} {
		number := index + 2
		want = append(want, model.CommentMentionIdempotencyKey(f.intent.PostID, f.intent.Target, f.intent.Delivery, number))
		if attempt := retry(mode, number); attempt.State != model.DeliveryStateSent || attempt.Duplicate {
			t.Errorf("the Retry in %s = %+v, want it sent and no repeat", mode, attempt)
		}
	}
	f.finish()
	if attempt := retry(f.intent.Delivery, 4); attempt.State != model.DeliveryStateFailed || deref(attempt.Error) != errStaleFixFinding.Error() {
		t.Errorf("the Retry after the fix = %+v, want it refused as stale", attempt)
	}
	var keys []string
	for _, send := range listened.since(0) {
		if send.path == "/v1/messages/send" {
			keys = append(keys, send.idempotencyKey)
		}
	}
	if !slices.Equal(keys, want) {
		t.Errorf("the listener took sends under %q, want %q", keys, want)
	}
}

func TestAFindingGoesOutOnlyWhileItsFixIsHeldAndItsBoundHasNotPassed(t *testing.T) {
	t.Parallel()
	const held, ended, checkedPastTheBound = "held", "ended", "held, and checked past the bound"
	for _, row := range []struct {
		fix              string
		gone             bool
		sends, published int
		state, failure   string
	}{
		{fix: held, sends: 1, state: model.DeliveryStateSent},
		{fix: ended, state: model.DeliveryStateFailed, failure: errStaleFixFinding.Error()},
		{fix: checkedPastTheBound, state: model.DeliveryStateFailed, failure: fmt.Sprintf(intentPastBoundFormat, 72)},
		{fix: held, gone: true, published: 1, state: model.DeliveryStateQueued},
		{fix: ended, gone: true, state: model.DeliveryStateFailed, failure: errStaleFixFinding.Error()},
		{fix: checkedPastTheBound, gone: true, state: model.DeliveryStateFailed, failure: contracts.NoLiveSession},
	} {
		t.Run(fmt.Sprintf("the fix is %s, its session gone %t", row.fix, row.gone), func(t *testing.T) {
			t.Parallel()
			f := newHeldFinding(t)
			var mu sync.Mutex
			var sent []string
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var send listenerwire.SendRequest
					if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
						t.Errorf("decode a send: %v", err)
					}
					mu.Lock()
					sent = append(sent, send.IdempotencyKey)
					mu.Unlock()
					WriteJSON(w, http.StatusOK, map[string]string{
						"event_id": "envelope-finding", "recipient": tourRecipient,
						"recipient_state": dispatchenvoy.StateLive, "state": dispatchenvoy.SendStateConnected,
					})
				case r.URL.Path == "/v1/registry/"+tourRecipient && !row.gone:
					WriteJSON(w, http.StatusOK, readAsBeforeLiveRow(tourRecipient,
						readAsBeforeSession{title: "fixer", capabilities: []string{"steer", "aside", "btw"}}))
				default:
					WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session " + tourRecipient, "state": dispatchenvoy.StateGone})
				}
			}))
			t.Cleanup(listener.Close)
			publisher := NewAgentPublishRecorder()
			f.served.deps.Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listener.URL)))
			f.served.deps.AgentPublisher = publisher
			bound := model.IntentSendWindow
			if row.gone {
				expireFindingTakeover(t, f.taskSettlementFixture, f.intent.ID)
				bound = model.IntentMaxRetryAge
			}
			switch row.fix {
			case ended:
				f.finish()
				fallthrough
			case held:
				relaySeededIntents(t, f.served, f.database, f.intent.PostID)
			case checkedPastTheBound:
				f.relayCheckedPast(t, bound)
			}

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, slices.Repeat([]string{f.intent.DedupeID}, row.sends)) {
				t.Errorf("the listener took the sends %q, want %d of %q", sent, row.sends, f.intent.DedupeID)
			}
			if published := publisher.Published(); len(published) != row.published {
				t.Errorf("the queue took %+v, want %d", published, row.published)
			}
			attempt := attemptOfPost(t, f.database, listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: f.intent.PostID}, 1)
			if attempt.state != row.state || !strings.HasPrefix(attempt.failure, row.failure) || (row.failure == "") != (attempt.failure == "") {
				t.Errorf("the finding's attempt reads %s with the reason %q, want %s with %q", attempt.state, attempt.failure, row.state, row.failure)
			}
		})
	}
}
