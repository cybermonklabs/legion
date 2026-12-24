package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type engineJournalReaderFunc func(context.Context, string, int64) (engineevent.EngineEventsPage, error)

func (f engineJournalReaderFunc) EngineEventsAfter(ctx context.Context, project string, after int64) (engineevent.EngineEventsPage, error) {
	return f(ctx, project, after)
}

type engineTestJournal []json.RawMessage

func (j *engineTestJournal) EngineEventsAfter(_ context.Context, _ string, after int64) (engineevent.EngineEventsPage, error) {
	page := engineevent.EngineEventsPage{NextAfter: after}
	for _, wire := range *j {
		var fact engineFeedPosition
		if err := json.Unmarshal(wire, &fact); err != nil {
			return page, err
		}
		if fact.EventSeq > after {
			page.Events = append(page.Events, wire)
			page.NextAfter = fact.EventSeq
		}
	}
	return page, nil
}

func TestEngineFeedProjectsTheCurrentStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const project = "TEST"
	const subject = "notifications.dispatch.engine.TEST.TEST-215.issue.status_changed"
	var journal engineTestJournal
	w := &workflowRuntime{pool: pool, dispatchProject: project, engineEvents: &journal}
	var watermark int64
	status := func(event, revision, epoch int, mode, status string) []byte {
		return fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"issue.status_changed","issue_key":"TEST-215","project":"TEST","revision":%d,"run_epoch":%d,"mode":%q,"mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"backlog","new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":1}}`, event, event, revision, epoch, mode, status)
	}
	apply := func(ctx context.Context, wire []byte) {
		t.Helper()
		journal = append(journal, wire)
		if err := w.consumeEngineDelivery(ctx, &watermark, subject, wire); err != nil {
			t.Fatal(err)
		}
	}
	apply(ctx, status(1, 6, 2, "a2", "todo"))
	apply(ctx, status(2, 5, 1, "a1", "backlog"))
	got, found, err := record.ReadEngineIssue(ctx, pool, "TEST-215")
	if err != nil || !found || got.Mode != "a2" || got.Status != "todo" || got.RunEpoch != 2 || got.AppliedEventSeq != 1 || watermark != 2 {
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
	var watermark int64
	for _, notify := range []string{labels, status} {
		if err := w.consumeEngineDelivery(ctx, &watermark, "", []byte(notify)); err != nil {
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
	var scratchLog syncBuffer
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: url, log: &scratchLog})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("scratch Dispatch diagnostics:\n%s", scratchLog.String())
		}
	})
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
	if _, err := reader.Snapshot(ctx, project); err != nil {
		t.Fatalf("read the scratch Dispatch engine snapshot as the daemon: %v", err)
	}
	var logs syncBuffer
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("engine feed diagnostics:\n%s", logs.String())
		}
	})
	start := func() func() {
		t.Helper()
		consumer, err := openEngineFeed(ctx, js, project)
		if err != nil {
			t.Fatal(err)
		}
		w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: project, engineFeed: consumer,
			engineEvents: reader, dispatch: reader, log: slog.New(slog.NewTextHandler(&logs, nil))}
		running, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		replayed := make(chan struct{})
		go func() { done <- w.runEngineFeed(pg.Worker(running, pg.ClassFacts), replayed) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("stop engine feed: %v", err)
			}
		})
		t.Cleanup(stop)
		testwait.WithinPolling(t, 25*time.Second, testwait.Poll, "scratch Dispatch startup replay", func() bool {
			select {
			case <-replayed:
				return true
			default:
				return false
			}
		})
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
	if row, found, err := record.ReadEngineIssue(ctx, pool, key); err != nil || !found || !reflect.DeepEqual(row, original) {
		t.Fatalf("the stopped feed projected a later fact: %+v, found %v, error %v", row, found, err)
	}

	start()
	recovered := awaitStatus("backlog")
	if recovered.RunEpoch != original.RunEpoch+1 || recovered.Mode != original.Mode ||
		recovered.AppliedEventSeq <= original.AppliedEventSeq || recovered.Revision <= original.Revision {
		t.Fatalf("recovered Dispatch status did not move forward: before %+v, after %+v", original, recovered)
	}
}
