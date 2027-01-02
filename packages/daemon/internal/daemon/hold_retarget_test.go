package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const earlierSource = intake.DispatchSource("the Dispatch consumer of the earlier stream")

type retargetRig struct {
	w         *workflowRuntime
	admission *admit.Admission
	logs      *syncBuffer
}

func newRetargetRig(t *testing.T, roots ...string) *retargetRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	for _, root := range roots {
		putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE",
			Title: root, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	}
	return &retargetRig{admission: admission, logs: logs, w: &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 5 * time.Millisecond,
	}}
}

func (r *retargetRig) hold(t *testing.T, root string, target intake.RecoveryBarrier) {
	t.Helper()
	reconcileAdmission(t, r.w.pool, r.admission, []dispatch.IssueSummary{
		{Key: root, ResolvedRepo: "sjawhar/legion", Title: root, Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, target, intake.DispatchConsumerPosition{})
	if !r.admission.HoldsIssue(root) {
		t.Fatalf("%s is not held behind %s", root, target)
	}
}

func (r *retargetRig) poll(t *testing.T, reader positionReader) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.w.pollHoldReleaseWith(ctx, reader); close(done) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the hold-release poll to return after its cancel", done)
	})
}

func captureConsumers(t *testing.T, r *retargetRig, configure func(*intake.ConsumerSpec)) (*intake.Consumers, jetstream.JetStream) {
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, workflowNATS(t)))
	if err != nil {
		t.Fatal(err)
	}
	spec := intake.ConsumerSpec{
		Project: "CAPTURE", AckWait: time.Second, NakDelay: time.Millisecond, Logger: r.w.log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "captureConsumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "captureConsumers"),
	}
	if configure != nil {
		configure(&spec)
	}
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, r.w.pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	return consumers, js
}

func TestAHoldBehindAnEarlierStreamIsReleasedThroughTheConsumerThatRuns(t *testing.T) {
	t.Parallel()
	r := newRetargetRig(t, "LEGION-EDGE")
	consumers, _ := captureConsumers(t, r, nil)
	r.hold(t, "LEGION-EDGE", intake.BarrierAt(earlierSource, 1000))
	r.poll(t, consumers)
	testwait.Eventually(t, "the hold released through the running consumer", func() bool { return !r.admission.Held() })
	if text := r.logs.String(); strings.Count(text, "a hold waits for a new Dispatch target") != 1 || !strings.Contains(text, "target=1000 next=0") {
		t.Errorf("the log does not say once that the hold took the target 0 in place of 1000:\n%s", text)
	}
}

type failingRankChange struct {
	*intake.Consumers
	t *testing.T
}

func (r failingRankChange) DispatchPosition(ctx context.Context, barrier intake.RecoveryBarrier) (intake.DispatchConsumerPosition, error) {
	ended, end := context.WithCancel(ctx)
	end()
	if err := r.SetRankProjects(ended, []string{"ACME"}); err == nil {
		r.t.Error("control: the change of the rank projects took effect, want it to fail")
	}
	return r.Consumers.DispatchPosition(ctx, barrier)
}

func TestAHoldIsReleasedWhileTheRankProjectsCannotBeChanged(t *testing.T) {
	t.Parallel()
	r := newRetargetRig(t, "LEGION-EDGE")
	consumers, _ := captureConsumers(t, r, nil)
	r.hold(t, "LEGION-EDGE", intake.BarrierAt(earlierSource, 1000))
	r.poll(t, failingRankChange{consumers, t})
	testwait.Eventually(t, "the hold released although each read follows a failed change of the rank projects", func() bool { return !r.admission.Held() })
}

type steppedReader struct {
	position chan intake.DispatchConsumerPosition
	asked    chan struct{}
	targets  chan intake.RecoveryBarrier
}

func (r steppedReader) DispatchPosition(ctx context.Context, _ intake.RecoveryBarrier) (intake.DispatchConsumerPosition, error) {
	select {
	case position := <-r.position:
		r.position <- position
		return position, nil
	case <-ctx.Done():
		return intake.DispatchConsumerPosition{}, ctx.Err()
	}
}

func (r steppedReader) DispatchTarget(ctx context.Context) (intake.RecoveryBarrier, error) {
	select {
	case r.asked <- struct{}{}:
	case <-ctx.Done():
		return intake.RecoveryBarrier{}, ctx.Err()
	}
	select {
	case target := <-r.targets:
		return target, nil
	case <-ctx.Done():
		return intake.RecoveryBarrier{}, ctx.Err()
	}
}

func TestAListingHeldWhileThePollReadsANewTargetIsNotReleasedByIt(t *testing.T) {
	t.Parallel()
	r := newRetargetRig(t, "LEGION-1", "LEGION-2")
	r.hold(t, "LEGION-1", intake.BarrierAt(earlierSource, 100))
	reader := steppedReader{position: make(chan intake.DispatchConsumerPosition, 1), asked: make(chan struct{}), targets: make(chan intake.RecoveryBarrier)}
	reader.position <- intake.DispatchConsumerPosition{AckFloorStream: 5, Source: heldSource}
	r.poll(t, reader)
	testwait.Receive(t, "the poll to read a new target", reader.asked)
	r.hold(t, "LEGION-2", intake.BarrierAt(heldSource, 7))
	reader.targets <- intake.BarrierAt(heldSource, 5)
	testwait.Receive(t, "the poll to read a target again, since a listing was held during the first read", reader.asked)
	for _, root := range []string{"LEGION-1", "LEGION-2"} {
		if !r.admission.HoldsIssue(root) {
			t.Fatalf("%s was released by a target read before LEGION-2 was held", root)
		}
	}
	reader.targets <- intake.BarrierAt(heldSource, 7)
	<-reader.position
	reader.position <- intake.DispatchConsumerPosition{AckFloorStream: 7, Source: heldSource}
	testwait.Eventually(t, "both holds released at the second target", func() bool { return !r.admission.Held() })
}

func TestADispatchReaderMadeAgainAsksForTheRosterAndTheRelist(t *testing.T) {
	t.Parallel()
	r := newRetargetRig(t)
	r.w.records, r.w.now, r.w.issueReconcileWake = record.NewStore(), time.Now, make(chan struct{}, 1)
	queue, err := newTaskIssueQueue(r.w, nil, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	consumers, js := captureConsumers(t, r, queue.configureIntake)
	asked := func(ch chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	asked(queue.roster)
	asked(r.w.issueReconcileWake)
	r.w.relistCovered()
	ctx := testwait.Context(t)
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	if asked(queue.roster) || asked(r.w.issueReconcileWake) {
		t.Fatal("control: an update of the running reader asked for a roster or a relist")
	}
	if err := js.DeleteConsumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-CAPTURE-dispatch"); err != nil {
		t.Fatal(err)
	}
	if err := consumers.SetRankProjects(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !asked(queue.roster) {
		t.Error("the reader made again asked for no roster")
	}
	if !asked(r.w.issueReconcileWake) {
		t.Error("the reader made again asked for no relist")
	}
	if status := js.Conn().Stats().Reconnects; status != 0 {
		t.Errorf("control: the connection was made %d times again, which asks for both by itself", status)
	}
}
