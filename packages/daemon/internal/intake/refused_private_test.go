package intake_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// refusedProject is the project of the daemon whose private creates its grant refuses.
	refusedProject = "CAPTURE"
	// refusedNotOpened is the line openPrivate logs for each create of a private consumer that did
	// not go through.
	refusedNotOpened = "intake: a private consumer was not opened"
	// refusedLeftOut is the words of the line a reading logs for a Dispatch consumer that is not
	// open and whose probe is unconfirmed, which it leaves out.
	refusedLeftOut = "is left out of the reading"
)

// refusedPublicIssue and refusedPrivateIssue are the subjects of CAPTURE-3's issue.updated in the
// public form and in the private form of CAPTURE.
var (
	refusedPublicIssue  = "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"
	refusedPrivateIssue = subjectforms.PrivateSubject(refusedProject, refusedPublicIssue)
)

// refusedRepositories records an issue on sjawhar/legion at main; a repository nothing has read
// GitHub for is answered as unread.
type refusedRepositories struct{}

func (refusedRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == "sjawhar/legion" {
		return workflow.Resolution{Repo: resolved, DefaultBranch: "main", GitHubRepo: resolved}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

// refusedHandler applies every fact it is given and commits nothing else: the daemon applied the
// fact once processed_events holds its event id.
type refusedHandler struct{}

func (refusedHandler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

// refusedRig is a hub (testnatscallout) that admits static users by its own configuration, each
// held to a grant the row gives, a notification stream carrying the private families, the pool
// facts are applied on, the consumers' spec logging to logs and trying a private create again every
// 100 ms, and an admission that holds the roots a reconcile reads behind Dispatch's log.
type refusedRig struct {
	hub       *testnatscallout.Hub
	admin     jetstream.JetStream
	pool      *pgxpool.Pool
	logs      *testlog.Buffer
	spec      intake.ConsumerSpec
	engine    *workflow.Engine
	admission *admit.Admission
	seeds     []string
}

// newRefusedRig starts a refusedRig whose hub admits one static user for each of grants, in order.
func newRefusedRig(t *testing.T, grants ...natsgrant.Permissions) *refusedRig {
	t.Helper()
	var options []testnatscallout.Option
	var seeds []string
	for _, grant := range grants {
		seed, public := testnkeys.User(t)
		seeds = append(seeds, seed)
		options = append(options, testnatscallout.WithStaticUser(public, grant))
	}
	hub := testnatscallout.Start(t, "daemon/-/*="+intake.GrantAccount, func(context.Context, string) (string, bool, time.Time, time.Time, error) {
		return "", false, time.Time{}, time.Time{}, errors.New("this hub admits its static users alone")
	}, options...)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: intake.GrantStream, Subjects: testnatscallout.NotificationStreamSubjects()}); err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	logs := &testlog.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: refusedProject, Repositories: refusedRepositories{}, Steps: config.DesignGateRootIssues.Steps()}, log)
	return &refusedRig{hub: hub, admin: admin, pool: intake.GrantPool(t), logs: logs,
		spec: intake.ConsumerSpec{Project: refusedProject, Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")},
			AckWait: 200 * time.Millisecond, NakDelay: 25 * time.Millisecond, PrivateRetry: 100 * time.Millisecond, Logger: log},
		engine: engine, admission: admit.New(records, engine, 1, refusedProject, log), seeds: seeds}
}

// connect opens JetStream as the rig's static user of index user.
func (r *refusedRig) connect(t *testing.T, user int) jetstream.JetStream {
	t.Helper()
	return intake.GrantConnectStatic(t, r.hub, r.seeds[user], fmt.Sprintf("static user %d", user), r.spec.Logger)
}

// publishIssue publishes CAPTURE-3's issue.updated, the captured fixture under event id id, on
// subject.
func (r *refusedRig) publishIssue(t *testing.T, subject, id string) *jetstream.PubAck {
	t.Helper()
	return intake.GrantPublish(t, r.admin, subject, intake.GrantEnvelopeWithID(t, intake.GrantIssueEnvelope(t), id))
}

// applied reports whether the daemon applied the fact of event id (processed_events).
func (r *refusedRig) applied(t *testing.T, id string) bool {
	t.Helper()
	return slices.Contains(intake.GrantAppliedEvents(t, r.pool), id)
}

// reconcile reads the target and a reconcile's position, as the boot's reconcile reads them after
// its listing, with no error, and runs admission's reconcile over a listing of CAPTURE-9, which the
// daemon records nothing of, so the root is held behind its log until the position reaches the
// target. It answers the target.
func (r *refusedRig) reconcile(t *testing.T, consumers *intake.Consumers) int64 {
	t.Helper()
	read, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
	defer cancel()
	target, err := consumers.DispatchTarget(read)
	if err != nil {
		t.Fatalf("DispatchTarget: %v\n%s", err, r.logs)
	}
	position, err := consumers.ReconcilePosition(read)
	if err != nil {
		t.Fatalf("ReconcilePosition: %v\n%s", err, r.logs)
	}
	listed := []intake.DispatchIssue{intake.ListedIssue(dispatch.IssueSummary{
		Key: "CAPTURE-9", ResolvedRepo: "sjawhar/legion", Title: "held", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 2,
	})}
	if err := store.Transact(read, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, r.admission)
		if _, err := r.admission.Reconcile(ctx, tx, listed, target, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !r.admission.Held() || r.admission.Target() != target {
		t.Fatalf("after the reconcile at target %d over the position %+v, held = %v at target %d; want the root held at the target", target, position, r.admission.Held(), r.admission.Target())
	}
	return target
}

// release reads the poller's position (DispatchPosition) with no error and applies it through
// ApplyFact, as the hold poller does, under the fact id id, and answers it.
func (r *refusedRig) release(t *testing.T, consumers *intake.Consumers, id string) intake.DispatchConsumerPosition {
	t.Helper()
	read, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
	defer cancel()
	position, err := consumers.DispatchPosition(read)
	if err != nil {
		t.Fatalf("DispatchPosition: %v\n%s", err, r.logs)
	}
	if _, err := intake.ApplyFact(read, r.pool, "test", id, position, r.engine, r.admission); err != nil {
		t.Fatalf("apply the position %+v: %v", position, err)
	}
	return position
}

// lines is how many of the logs' lines hold every one of parts.
func (r *refusedRig) lines(parts ...string) int {
	return intake.GrantLogLines(r.logs.String(), parts...)
}

// heldWithout removes the creates whose consumer names match drop from the held grant.
func heldWithout(t *testing.T, drop func(name string) bool) natsgrant.Permissions {
	t.Helper()
	const creates = "$JS.API.CONSUMER.CREATE." + intake.GrantStream + "."
	removed := false
	grant := intake.GrantWithout(t, func(subject string) bool {
		rest, ok := strings.CutPrefix(subject, creates)
		name, _, _ := strings.Cut(rest, ".")
		if !ok || !drop(name) {
			return false
		}
		removed = true
		return true
	})
	if !removed {
		t.Fatal("the held grant holds no create the row drops, so the row shows nothing")
	}
	return grant
}

// privateConsumer reports whether name is one of CAPTURE's private consumers or their probes.
func privateConsumer(name string) bool {
	return strings.HasPrefix(name, "legion-go-"+refusedProject+"-private-")
}

// A private consumer's create that the grant refuses neither fails OpenConsumers nor stops the
// boot's readings or an admission hold, and is tried again; with PrivateRetry 100 ms:
//
//   - The grant refuses the private creates and their probes (a static user of the hub holding the
//     held grant without them): OpenConsumers waits for the concurrent first tries, and Run
//     tries each again, each refusal logged with its consumer and project at
//     least twice. DispatchTarget, ReconcilePosition and DispatchPosition answer with no error and
//     leave the private Dispatch consumers out, saying so. A root held behind its log (admit's
//     reconcile over them) is released once the public Dispatch consumers are caught up, the
//     position applied through intake.ApplyFact; the daemon applies a public Dispatch event
//     meanwhile; and Lag reads each private consumer as not open.
//   - The grant refuses the private creates but not their probes, with a private Dispatch event
//     of CAPTURE stored before the reading: the target counts it, the position is not idle at
//     ack floor 0, and the root stays held while a public event is applied. Once the hub admits
//     the private creates (a second static user holding the whole held grant, the daemon
//     connected again), the private consumer opens, applies the event, and the hold is released.
func TestARefusedPrivateCreateIsTriedAgainAndStopsNothing(t *testing.T) {
	t.Parallel()
	rows, err := natsgrant.DaemonConsumers(refusedProject)
	if err != nil {
		t.Fatalf("DaemonConsumers: %v", err)
	}
	var privates, privateDispatch []string
	for _, row := range rows {
		if row.Private {
			privates = append(privates, row.Name)
			if row.Dispatch {
				privateDispatch = append(privateDispatch, row.Name)
			}
		}
	}

	t.Run("the grant refuses the private creates and their probes", func(t *testing.T) {
		t.Parallel()
		rig := newRefusedRig(t, heldWithout(t, privateConsumer))
		js := rig.connect(t, 0)
		started := time.Now()
		consumers, err := intake.OpenConsumers(context.Background(), js, rig.pool, rig.spec)
		bound := 2 * intake.PrivateCreateBound // One private try plus time for the public opens.
		if took := time.Since(started); err != nil || took > bound {
			t.Fatalf("OpenConsumers with every private create refused = %v after %s, want it open within %s\n%s", err, took, bound, rig.logs)
		}
		public := rig.publishIssue(t, refusedPublicIssue, "dispatch-public-1")
		if target := rig.reconcile(t, consumers); target != int64(public.Sequence) {
			t.Fatalf("the target = %d, want the public Dispatch event's %d", target, public.Sequence)
		}
		for _, name := range privateDispatch {
			if rig.lines("level=WARN", refusedLeftOut, "consumer="+name, "reading=target") == 0 || rig.lines("level=WARN", refusedLeftOut, "consumer="+name, "reading=position") == 0 {
				t.Fatalf("no reading says it left %s out:\n%s", name, rig.logs)
			}
		}

		defer intake.GrantRun(t, consumers, refusedHandler{})()
		testwait.Eventually(t, "the public Dispatch event applied", func() bool { return rig.applied(t, "dispatch-public-1") })
		var position intake.DispatchConsumerPosition
		for i := 0; rig.admission.Held(); i++ {
			if i == 10 {
				t.Fatalf("the root is still held after ten readings, the last %+v, want it released once the public Dispatch consumers are caught up\n%s", position, rig.logs)
			}
			position = rig.release(t, consumers, fmt.Sprintf("release-%d", i))
		}
		if !position.Idle || position.AckFloorStream != int64(public.Sequence) {
			t.Fatalf("the position that released the root = %+v, want idle at the public event's %d", position, public.Sequence)
		}
		testwait.Eventually(t, "each private create refused and logged twice", func() bool {
			for _, name := range privates {
				if rig.lines("level=WARN", refusedNotOpened, "consumer="+name, "project="+refusedProject) < 2 {
					return false
				}
			}
			return true
		})
		read, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
		lags := consumers.Lag(read)
		cancel()
		for _, lag := range lags {
			notOpen := strings.HasPrefix(lag.Unavailable, "the consumer is not open: ")
			if notOpen != slices.Contains(privates, lag.Name) || (notOpen && lag.Waiting != 0) {
				t.Fatalf("the lag of %s = %+v, want the private consumers alone read as not open, with their last create's error", lag.Name, lag)
			}
		}
	})

	t.Run("the grant refuses the private creates but not their probes", func(t *testing.T) {
		t.Parallel()
		rig := newRefusedRig(t, heldWithout(t, func(name string) bool { return privateConsumer(name) && !strings.HasSuffix(name, "-probe") }), intake.GrantWithout(t, nil))
		stored := rig.publishIssue(t, refusedPrivateIssue, "dispatch-private-1")
		js := rig.connect(t, 0)
		consumers, err := intake.OpenConsumers(context.Background(), js, rig.pool, rig.spec)
		if err != nil {
			t.Fatalf("OpenConsumers with the private creates refused: %v", err)
		}
		if target := rig.reconcile(t, consumers); target != int64(stored.Sequence) {
			t.Fatalf("the target = %d, want the private Dispatch event's %d: a private consumer not open counts through its probe", target, stored.Sequence)
		}

		stop := intake.GrantRun(t, consumers, refusedHandler{})
		defer stop()
		rig.publishIssue(t, refusedPublicIssue, "dispatch-public-1")
		testwait.Eventually(t, "the public Dispatch event applied while the root is held", func() bool { return rig.applied(t, "dispatch-public-1") })
		if position := rig.release(t, consumers, "release-held"); position.Idle || position.AckFloorStream != 0 || !rig.admission.Held() {
			t.Fatalf("the position with the private event waiting on a consumer not open = %+v, held = %v; want not idle at ack floor 0, and the root held",
				position, rig.admission.Held())
		}
		if rig.applied(t, "dispatch-private-1") {
			t.Fatal("the private event was applied while its consumer's create was refused")
		}
		stop()
		js.Conn().Close()

		// The hub now admits the private creates: the daemon connects again as the second user.
		js = rig.connect(t, 1)
		consumers, err = intake.OpenConsumers(context.Background(), js, rig.pool, rig.spec)
		if err != nil {
			t.Fatalf("OpenConsumers with the whole held grant: %v", err)
		}
		defer intake.GrantRun(t, consumers, refusedHandler{})()
		testwait.Eventually(t, "the private event applied once its consumer opened", func() bool { return rig.applied(t, "dispatch-private-1") })
		var position intake.DispatchConsumerPosition
		for i := 0; rig.admission.Held(); i++ {
			if i == 10 {
				t.Fatalf("the root is still held after ten readings, the last %+v, want it released once the private consumer applied its event\n%s", position, rig.logs)
			}
			position = rig.release(t, consumers, fmt.Sprintf("release-%d", i))
		}
	})
}
