package daemon

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestPollHoldReleaseReleasesASecondHoldTheSamePositionReaches(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	root := dispatch.IssueSummary{Key: "CAPTURE-1", ResolvedRepo: liveRepo, Title: "edge", Status: "todo", Rank: "A", HandedOver: true}
	seedHoldReleaseRoot(t, pool, records, root)
	feed := openHoldReleaseDispatch(t, pool, log)
	hold := func(seq int64) {
		t.Helper()
		root.LastSeq = seq
		reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{root}, 5, intake.DispatchConsumerPosition{})
		if !admission.Held() {
			t.Fatalf("Held() = false after a listing at sequence %d behind the stream, want it held", seq)
		}
		feed.giveUpUpdate(t, pool, records, root)
	}
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 10 * time.Millisecond,
		consumers: feed.consumers, dispatch: feed.client,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	hold(2)
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	testwait.Eventually(t, "the first hold released", func() bool { return !admission.Held() })
	testwait.Eventually(t, "the poll's closing pass after the first release", func() bool {
		var closed bool
		if err := pool.QueryRow(context.Background(), `select exists(select 1 from processed_events
			where source = 'dispatch' and event_id like 'dispatch-position:CAPTURE:test-boot:closing:%')`).Scan(&closed); err != nil {
			t.Fatalf("read the poll's closing pass: %v", err)
		}
		return closed
	})

	release := reader.park()
	hold(3)
	release()
	testwait.Eventually(t, "the second hold released by the same position", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}
