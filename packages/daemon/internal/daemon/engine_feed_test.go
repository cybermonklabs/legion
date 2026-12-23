package daemon

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEngineFeedProjectsTheCurrentStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const project = "TEST"
	const subject = "notifications.dispatch.engine.TEST.TEST-215.issue.status_changed"
	w := &workflowRuntime{pool: pool, dispatchProject: project}
	var watermark int64
	status := func(event, revision, epoch int, mode, status string) []byte {
		return fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"issue.status_changed","issue_key":"TEST-215","project":"TEST","revision":%d,"run_epoch":%d,"mode":%q,"mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"backlog","new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":1}}`, event, event, revision, epoch, mode, status)
	}
	apply := func(ctx context.Context, wire []byte) {
		t.Helper()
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

func TestEngineFeedReadsDispatchStatusAcrossRestart(t *testing.T) {
	pool := isolatedOutboxPool(t)
	url := workflowNATS(t)
	js := workflowJetStream(t, url)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: url})
	key := createScratchDispatchIssue(t, dispatch.base)
	const project = "LEGION"
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	brokerEnv := make(map[string]string)
	for _, entry := range sharedScratchBroker().withDaemonIdentity(nil) {
		key, value, _ := strings.Cut(entry, "=")
		brokerEnv[key] = value
	}
	client, err := EngineReadClient(config.Config{Project: project, DispatchURL: dispatch.base, DispatchTokenBroker: true},
		func(key string) string { return brokerEnv[key] }, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	start := func() func() {
		t.Helper()
		consumer, err := openEngineFeed(ctx, js, project)
		if err != nil {
			t.Fatal(err)
		}
		w := &workflowRuntime{pool: pool, dispatchProject: project, engineFeed: consumer, log: quietLogger(), dispatch: client}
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
