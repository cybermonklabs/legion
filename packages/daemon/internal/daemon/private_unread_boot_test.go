package daemon

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A daemon whose NATS user lacks the creates of its private consumers and of their probes still
// finishes its boot's reconcile, starts its intake and applies public events, while the admission
// hold waits on the private Dispatch filters it cannot read (R4 of dispatch://INFRA-6180: "A
// refused create of a private consumer is logged and tried again. Neither refusal stops the
// daemon." A probe of a private filter is a consumer of the table under private.<P>., so a refused
// probe create is such a refusal: dispatch://INFRA-6180/comment/da621f62-1041-4302-a4f6-d22903f532dd).
//
// The daemon connects by a seed whose static user holds the held grant for CAPTURE with
// `_INBOX.>` for its replies and without every call on a private consumer of the table (the
// creates of the private consumers and of their probes among them). It opens its consumers as the
// boot does (workflowRuntime.connect), a public Dispatch event is stored, and the boot's
// reconcile probe ("list Dispatch issues for admission") runs as `legion start` runs it
// (bootprobe.Run over readinessAttempt(w.reconcile, …, reconcileTransient)), within a minute.
//
//   - Control: with the probes' creates allowed (only the private consumers' own creates refused),
//     the boot's reconcile finishes, the intake applies the public event, and the hold releases.
//   - With the probes' creates refused too, the boot's reconcile finishes within the minute, the
//     admission is held, the intake applies the public event, and the hold is still held after the
//     hold poller has read the position many times.
func TestTheBootStartsTheIntakeWhileAPrivateDispatchFilterIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		probesRefused bool
	}{
		{name: "control: the private probes answer"},
		{name: "the private consumers' creates and their probes' creates are refused", probesRefused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			seed, key := testnkeys.User(t)
			grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"CAPTURE"}, tokenAccount)
			if err != nil {
				t.Fatalf("WithinProjects: %v", err)
			}
			grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool {
				return strings.Contains(subject, "-private-") && (row.probesRefused || !strings.Contains(subject, "-probe."))
			})
			for i, subject := range grant.Subscribe {
				if subject == natsgrant.InboxPrefix(tokenAccount)+".>" {
					grant.Subscribe[i] = "_INBOX.>"
				}
			}
			hub := testnatscallout.Start(t, tokenServices, readServiceToken, testnatscallout.WithStaticUser(key, grant))
			admin, err := jetstream.New(hub.Admin(t))
			if err != nil {
				t.Fatalf("open JetStream as the hub's admin: %v", err)
			}
			if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: testnatscallout.NotificationStreamSubjects()}); err != nil {
				t.Fatalf("create the notification stream: %v", err)
			}

			logs := &syncBuffer{}
			w := grantWorkflow(t, logs)
			if err := w.connect(ctx, daemonGrantConfig(hub.URL()), natsConnection{seed: seed}); err != nil {
				t.Fatalf("connect the daemon and open its consumers: %v\n%s", err, logs)
			}
			t.Cleanup(w.closeNATS)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, w.log)
			admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", w.log)
			w.engine, w.admission, w.handlers = engine, admission, []intake.Handler{engine, admission}
			w.dispatch = &filteringDispatch{summaries: []dispatch.IssueSummary{
				{Key: "CAPTURE-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 2},
			}}
			w.dispatchProject, w.bootID, w.holdPollInterval = "CAPTURE", "test-boot", 20*time.Millisecond

			repo := "sjawhar/legion"
			person := map[string]string{"kind": "user", "id": "a-person"}
			if _, err := admin.Publish(ctx, "notifications.dispatch.issue.CAPTURE.CAPTURE-701.issue.updated",
				retainedIssueEnvelope(t, "CAPTURE-701", 701, 2, "todo", person, &repo)); err != nil {
				t.Fatalf("publish the public Dispatch event: %v", err)
			}

			boot, cancelBoot := context.WithTimeout(ctx, time.Minute)
			defer cancelBoot()
			fast := bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 10 * time.Millisecond}
			if err := bootprobe.Run(boot, "list Dispatch issues for admission", fast, w.log,
				readinessAttempt(w.reconcile, 5*time.Second, reconcileTransient)); err != nil {
				t.Fatalf("the boot's reconcile did not finish within a minute (%v), so the daemon never starts its intake and applies no public event; R4 says a refused create of a private consumer stops nothing, and a probe of a private filter is such a consumer\n%s", err, logs)
			}
			if !admission.Held() {
				t.Fatalf("after the boot's reconcile the admission is not held, want it held behind the listing\n%s", logs)
			}

			var applied atomic.Int32
			run, cancel := context.WithCancel(ctx)
			consumed := make(chan error, 1)
			go func() {
				consumed <- w.consumers.Run(run, applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
					if _, ok := fact.(intake.DispatchIssue); ok {
						applied.Add(1)
					}
					return intake.Result{}, nil
				}))
			}()
			polled := make(chan struct{})
			go func() { w.pollHoldRelease(run); close(polled) }()
			t.Cleanup(func() {
				cancel()
				<-polled
				select {
				case <-consumed:
				case <-time.After(10 * time.Second):
				}
			})
			for deadline := time.Now().Add(time.Minute); applied.Load() == 0; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(deadline) {
					select {
					case err := <-consumed:
						t.Fatalf("the intake applied no public Dispatch event in a minute; Run returned %v\n%s", err, logs)
					default:
						t.Fatalf("the intake applied no public Dispatch event in a minute; Run still runs\n%s", logs)
					}
				}
			}
			if !row.probesRefused {
				testwait.Eventually(t, "the hold to release once every Dispatch filter is read and applied", func() bool { return !admission.Held() })
				return
			}
			time.Sleep(time.Second) // fifty polls of the hold poller
			if !admission.Held() {
				t.Fatalf("the hold released while the private Dispatch filters were unread\n%s", logs)
			}
		})
	}
}
