package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEngineFeedProjectsTheCurrentStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const project = "TEST"
	status := func(event, revision, epoch int, mode, status string) []byte {
		return fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"issue.status_changed","issue_key":"TEST-215","project":"TEST","revision":%d,"run_epoch":%d,"mode":%q,"mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"backlog","new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":1}}`, event, event, revision, epoch, mode, status)
	}
	apply := func(ctx context.Context, wire []byte) {
		t.Helper()
		if _, err := applyEngineFeedEvent(ctx, pool, project, wire); err != nil {
			t.Fatal(err)
		}
	}
	apply(ctx, status(4, 6, 2, "a2", "todo"))
	apply(ctx, status(5, 5, 1, "a1", "backlog"))
	got, found, err := record.ReadEngineIssue(ctx, pool, "TEST-215")
	if err != nil || !found || got.Mode != "a2" || got.Status != "todo" || got.RunEpoch != 2 || got.AppliedEventSeq != 4 {
		t.Fatalf("typed status projection = %+v, found %t, error %v", got, found, err)
	}
}

func TestEngineFeedOrdersEqualRevisionFactsBeforeProjecting(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const header = `"issue_key":"TEST-215","project":"TEST","revision":10,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z"`
	status := `{"event_id":"ordered-1","event_seq":1,"type":"issue.status_changed",` + header + `,"payload":{"new_status":"testing"}}`
	labels := `{"event_id":"ordered-2","event_seq":2,"type":"issue.labels_changed",` + header + `,"payload":{"legion":true}}`
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/engine/events" || r.URL.Query().Get("project") != "TEST" || r.URL.Query().Get("after") != "0" {
			http.Error(w, "wrong engine replay", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"events":[%s,%s],"next_after":2}`, status, labels)
	}))
	defer journal.Close()
	w := &workflowRuntime{pool: pool, dispatchProject: "TEST", engineEvents: dispatch.New(journal.URL, 1, nil)}
	for _, notify := range []string{labels, status} {
		if err := w.applyEngineDelivery(ctx, []byte(notify)); err != nil {
			t.Fatal(err)
		}
	}
	got, found, err := record.ReadEngineIssue(ctx, pool, "TEST-215")
	if err != nil || !found || got.Status != "testing" || !got.Legion || got.Revision != 10 || got.AppliedEventSeq != 2 {
		t.Fatalf("reversed same-revision notifications lost a fact: %+v, found %t, error %v", got, found, err)
	}
}

func TestEngineFeedReadsDispatchStatusAcrossRestart(t *testing.T) {
	pool := isolatedOutboxPool(t)
	url := workflowNATS(t)
	js := workflowJetStream(t, url)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: url})
	key := createScratchDispatchIssue(t, dispatch.base)
	const project = "LEGION"
	env := make(map[string]string)
	for _, entry := range sharedScratchBroker().withDaemonIdentity(nil) {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	reader, err := EngineReadClient(config.Config{Project: project, DispatchURL: dispatch.base, DispatchTokenBroker: true},
		func(key string) string { return env[key] }, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	start := func() func() {
		t.Helper()
		consumer, err := openEngineFeed(ctx, js, project)
		if err != nil {
			t.Fatal(err)
		}
		w := &workflowRuntime{pool: pool, dispatchProject: project, engineFeed: consumer, engineEvents: reader, log: quietLogger()}
		running, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.runEngineFeed(pg.Worker(running, pg.ClassFacts)) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("stop engine feed: %v", err)
			}
		})
		t.Cleanup(stop)
		return stop
	}
	changeStatus := func(status string) {
		t.Helper()
		code, body := dispatchAnswerAs(t, dispatch.base, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]string{"status": status}, asPerson)
		if code != http.StatusOK {
			t.Fatalf("set %s to %s: %d %s", key, status, code, body)
		}
	}
	awaitStatus := func(status string) record.EngineIssue {
		t.Helper()
		var row record.EngineIssue
		testwait.Eventually(t, "the durable engine feed to read "+status, func() bool {
			var found bool
			var err error
			row, found, err = record.ReadEngineIssue(ctx, pool, key)
			if err != nil {
				t.Fatal(err)
			}
			return found && row.Status == status
		})
		return row
	}

	stop := start()
	changeStatus("todo")
	original := awaitStatus("todo")
	if original.Mode != "a1" || original.RunEpoch != 1 || original.Revision == 0 || original.AppliedEventSeq == 0 {
		t.Fatalf("first Dispatch status projection has the wrong identity: %+v", original)
	}
	stop()
	changeStatus("backlog")
	if row, found, err := record.ReadEngineIssue(ctx, pool, key); err != nil || !found || row != original {
		t.Fatalf("the stopped feed projected a later fact: %+v, found %v, error %v", row, found, err)
	}

	start()
	recovered := awaitStatus("backlog")
	if recovered.RunEpoch != original.RunEpoch+1 || recovered.Mode != original.Mode ||
		recovered.AppliedEventSeq <= original.AppliedEventSeq || recovered.Revision <= original.Revision {
		t.Fatalf("recovered Dispatch status did not move forward: before %+v, after %+v", original, recovered)
	}
}

func TestEngineWaitOrderE4(t *testing.T) {
	for _, tc := range []struct {
		name, predicate, predicateID, issue, otherIssue, payload, otherPayload string
	}{
		{
			name: "person answer", predicate: "ask.answered",
			predicateID: "00000000-0000-4000-8000-000000000021", issue: "TEST-215", otherIssue: "TEST-215",
			payload:      `{"ask_id":"00000000-0000-4000-8000-000000000021","asker_session":"architect-session","obligation_id":null}`,
			otherPayload: `{"ask_id":"00000000-0000-4000-8000-000000000022","asker_session":"architect-session","obligation_id":null}`,
		},
		{
			name: "child status", predicate: "issue.status_changed", predicateID: "TEST-216", issue: "TEST-216", otherIssue: "TEST-217",
			payload: `{"old_status":"in_progress","new_status":"done","writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":2}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			at := w.clockNow()
			wait := record.EngineWait{ID: "wait-for-dispatch", Issue: "TEST-215", SessionID: "architect-session",
				WaitingOn: tc.name, Deadline: at.Add(time.Hour), DeclaredAt: at,
				EndsOn: []record.WaitPredicate{{Type: tc.predicate, ID: tc.predicateID}}}
			const token = "legion-test-test-215-architect"
			const attempt = "00000000-0000-4000-8000-000000000018"
			transact := func(fn func(pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, w.pool, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
					t.Fatal(err)
				}
			}
			apply := func(seq int, issue, payload string) {
				t.Helper()
				wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":%q,"issue_key":%q,"project":"TEST","revision":%d,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":%s}`,
					seq, seq, tc.predicate, issue, seq, at.Add(time.Second).UTC().Format(time.RFC3339Nano), payload)
				if _, err := applyEngineFeedEvent(ctx, w.pool, "TEST", wire); err != nil {
					t.Fatal(err)
				}
			}
			if tc.predicate == "issue.status_changed" {
				apply(13, "TEST-218", tc.payload)
			}
			transact(func(tx pgx.Tx) error {
				a := record.SessionAttempt{ID: attempt, Issue: wait.Issue, Revision: 10, RunEpoch: 2, ModeEpoch: 1,
					Role: "architect", Claim: token, IntentAt: at}
				if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, attempt, 1, wait.SessionID); err != nil {
					return err
				}
				if _, _, err := record.RunSessionAttempt(ctx, tx, attempt, 1, wait.SessionID, at); err != nil {
					return err
				}
				registered, ok, err := record.DeclareEngineWait(ctx, tx, token, wait)
				if err != nil || !ok || registered.State != "open" {
					t.Fatalf("register typed wait: %+v, %t, %v", registered, ok, err)
				}
				return record.MarkEngineWaitFact(ctx, tx, record.EngineWaitKey{AttemptID: attempt, WaitID: wait.ID}, at)
			})

			otherPayload := tc.otherPayload
			if otherPayload == "" {
				otherPayload = tc.payload
			}
			apply(11, tc.otherIssue, otherPayload)
			transact(func(tx pgx.Tx) error {
				ready, err := record.ReadyEngineWaits(ctx, tx, at.Add(time.Second))
				if err == nil && len(ready) != 0 {
					t.Fatalf("wrong event made the wait ready: %v", ready)
				}
				return err
			})

			apply(12, tc.issue, tc.payload)
			transact(func(tx pgx.Tx) error {
				ready, err := record.ReadyEngineWaits(ctx, tx, at.Add(time.Second))
				if err != nil {
					return err
				}
				want := record.EngineWaitKey{AttemptID: attempt, WaitID: wait.ID}
				if len(ready) != 1 || ready[0] != want {
					t.Fatalf("the matching event, after declaration and before its readiness check, gave %v; want %v", ready, want)
				}
				woke, err := record.ResolveEngineWait(ctx, tx, attempt, wait.ID, at.Add(time.Second))
				if err == nil && !woke {
					t.Fatal("readiness did not wake the registered attempt")
				}
				return err
			})
		})
	}
}
