package intake_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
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
	// refusedHoldWaits identifies a position warning about an unread private filter.
	refusedHoldWaits = "an admission hold waits for a confirmed reading"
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
	feed      dispatchtest.Feed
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
	r := &refusedRig{hub: hub, admin: admin, pool: intake.GrantPool(t), logs: logs,
		spec: intake.ConsumerSpec{Project: refusedProject, Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")},
			AckWait: 200 * time.Millisecond, NakDelay: 25 * time.Millisecond, PrivateRetry: 100 * time.Millisecond, Logger: log},
		engine: engine, admission: admit.New(records, engine, 1, refusedProject, log), seeds: seeds}
	r.spec.ReadDispatchEvent, r.spec.ReadDispatchProjectEvent = r.feed.Read, r.feed.Read
	return r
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
	return intake.GrantPublish(t, r.admin, subject, storedGrantEnvelope(t, &r.feed, refusedProject+"-3", id, intake.GrantIssueEnvelope(t)))
}

// applied reports whether the daemon applied the fact of event id (processed_events).
func (r *refusedRig) applied(t *testing.T, id string) bool {
	t.Helper()
	return slices.Contains(intake.GrantAppliedEvents(t, r.pool), id)
}

// target reads DispatchTarget, as the boot's reconcile reads it after its listing, with no error.
func (r *refusedRig) target(t *testing.T, consumers *intake.Consumers) int64 {
	t.Helper()
	read, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
	defer cancel()
	target, err := consumers.DispatchTarget(read)
	if err != nil {
		t.Fatalf("DispatchTarget: %v\n%s", err, r.logs)
	}
	return target
}

// reconcile reads a reconcile's position, as the boot's reconcile reads it after its target, with
// no error, and runs admission's reconcile at target over a listing of CAPTURE-9, which the daemon
// records nothing of, so the root is held behind its log until the position reaches the target.
func (r *refusedRig) reconcile(t *testing.T, consumers *intake.Consumers, target int64) {
	t.Helper()
	read, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
	defer cancel()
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

// privateRows returns the three private durables and their Dispatch issue consumer.
func privateRows(t *testing.T) (privates []natsgrant.DaemonConsumer, privateDispatch natsgrant.DaemonConsumer) {
	t.Helper()
	rows, err := natsgrant.DaemonConsumers(refusedProject)
	if err != nil {
		t.Fatalf("DaemonConsumers: %v", err)
	}
	for _, row := range rows {
		if row.Private {
			privates = append(privates, row)
			if row.Holds(refusedPrivateIssue) {
				privateDispatch = row
			}
		}
	}
	if len(privates) != 3 || privateDispatch.Probe == "" {
		t.Fatalf("private consumers = %+v, want issues and project updates with probes, and wake", privates)
	}
	return privates, privateDispatch
}

// A private consumer's create that the grant refuses neither fails OpenConsumers nor stops the
// boot's readings or an admission hold, and is tried again. The grant refuses the private creates
// but not their probes (a static user of the hub holding the held grant without the creates), with
// a private Dispatch event of CAPTURE stored before the reading, and PrivateRetry is 100 ms:
// OpenConsumers waits for the concurrent first tries alone, Run tries each create again, each
// refusal logged with its consumer and project at least twice, and Lag reads each private consumer
// as not open. The target counts the private event, the position is not idle at ack floor 0, and
// the root stays held while a public event is applied. Once the hub admits the private creates (a
// second static user holding the whole held grant, the daemon connected again), the private
// consumer opens, applies the event, and the hold is released.
func TestARefusedPrivateCreateIsTriedAgainAndStopsNothing(t *testing.T) {
	t.Parallel()
	privates, _ := privateRows(t)
	rig := newRefusedRig(t, heldWithout(t, func(name string) bool { return privateConsumer(name) && !strings.HasSuffix(name, "-probe") }), intake.GrantWithout(t, nil))
	stored := rig.publishIssue(t, refusedPrivateIssue, "dispatch-1001")
	js := rig.connect(t, 0)
	started := time.Now()
	consumers, err := intake.OpenConsumers(context.Background(), js, rig.pool, rig.spec)
	bound := 2 * intake.PrivateCreateBound // One private try plus time for the public opens.
	if took := time.Since(started); err != nil || took > bound {
		t.Fatalf("OpenConsumers with every private create refused = %v after %s, want it open within %s\n%s", err, took, bound, rig.logs)
	}
	target := rig.target(t, consumers)
	if target != int64(stored.Sequence) {
		t.Fatalf("the target = %d, want the private Dispatch event's %d: a private consumer not open counts through its probe", target, stored.Sequence)
	}
	rig.reconcile(t, consumers, target)

	stop := intake.GrantRun(t, consumers, refusedHandler{})
	defer stop()
	rig.publishIssue(t, refusedPublicIssue, "dispatch-1000")
	testwait.Eventually(t, "the public Dispatch event applied while the root is held", func() bool { return rig.applied(t, "dispatch-1000") })
	if position := rig.release(t, consumers, "release-held"); position.Idle || position.AckFloorStream != 0 || !rig.admission.Held() {
		t.Fatalf("the position with the private event waiting on a consumer not open = %+v, held = %v; want not idle at ack floor 0, and the root held",
			position, rig.admission.Held())
	}
	if rig.applied(t, "dispatch-1001") {
		t.Fatal("the private event was applied while its consumer's create was refused")
	}
	testwait.Eventually(t, "each private create refused and logged twice", func() bool {
		for _, row := range privates {
			if rig.lines("level=WARN", refusedNotOpened, "consumer="+row.Name, "project="+refusedProject) < 2 {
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
		private := slices.ContainsFunc(privates, func(row natsgrant.DaemonConsumer) bool { return row.Name == lag.Name })
		if notOpen != private || (notOpen && lag.Waiting != 0) {
			t.Fatalf("the lag of %s = %+v, want the private consumers alone read as not open, with their last create's error", lag.Name, lag)
		}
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
	testwait.Eventually(t, "the private event applied once its consumer opened", func() bool { return rig.applied(t, "dispatch-1001") })
	var position intake.DispatchConsumerPosition
	for i := 0; rig.admission.Held(); i++ {
		if i == 10 {
			t.Fatalf("the root is still held after ten readings, the last %+v, want it released once the private consumer applied its event\n%s", position, rig.logs)
		}
		position = rig.release(t, consumers, fmt.Sprintf("release-%d", i))
	}
}

// refusedConnection lets a test restore a grant while keeping the Consumers and their target.
// The test switches the client only while intake is stopped and no reading is in progress.
type refusedConnection struct{ jetstream.JetStream }

func (r *refusedConnection) NewInbox() string { return r.Conn().NewInbox() }

func (r *refusedConnection) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return r.Conn().RequestMsgWithContext(ctx, msg)
}

// The hub refuses both private creates and the Dispatch probe. The target reads the public
// event. The hold waits while intake applies that event. With the grant restored, the private
// Dispatch probe finds the backlog that intake must apply to release the hold.
func TestAHoldWaitsOnAPrivateFilterTheDaemonCannotRead(t *testing.T) {
	t.Parallel()
	_, privateDispatch := privateRows(t)
	rig := newRefusedRig(t, heldWithout(t, privateConsumer), intake.GrantWithout(t, nil))
	connection := &refusedConnection{JetStream: rig.connect(t, 0)}
	rig.spec.ProbeConn = connection
	consumers, err := intake.OpenConsumers(context.Background(), connection, rig.pool, rig.spec)
	if err != nil {
		t.Fatalf("OpenConsumers with every private create and probe refused: %v\n%s", err, rig.logs)
	}
	public := rig.publishIssue(t, refusedPublicIssue, "dispatch-1000")
	rig.publishIssue(t, refusedPrivateIssue, "dispatch-1001")
	target := rig.target(t, consumers)
	if target != int64(public.Sequence) {
		t.Fatalf("DispatchTarget with private probes refused = %d, want public event's %d\n%s", target, public.Sequence, rig.logs)
	}
	rig.reconcile(t, consumers, target)

	stop := intake.GrantRun(t, consumers, refusedHandler{})
	defer stop()
	testwait.Eventually(t, "the public Dispatch event applied while the root is held", func() bool { return rig.applied(t, "dispatch-1000") })
	if position := rig.release(t, consumers, "release-unread"); !position.Unread || position.Reached(target) || !rig.admission.Held() {
		t.Fatalf("the position with private filters unread and the public event applied = %+v, held = %v; want unread and held\n%s",
			position, rig.admission.Held(), rig.logs)
	}
	row := privateDispatch
	if got := rig.lines("level=WARN", "the reconcile target omits its filter", "consumer="+row.Name, "probe="+row.Probe, "project="+refusedProject); got != 1 {
		t.Fatalf("%d target warnings name %s and its probe %s, want one\n%s", got, row.Name, row.Probe, rig.logs)
	}
	if got := rig.lines("level=WARN", refusedHoldWaits, "consumer="+row.Name, "probe="+row.Probe, "project="+refusedProject); got != 2 {
		t.Fatalf("%d warnings say the hold waits on %s and its probe %s, want one for each reading\n%s", got, row.Name, row.Probe, rig.logs)
	}
	stop()
	connection.JetStream = rig.connect(t, 1)
	if position := rig.release(t, consumers, "release-readable"); position.Unread || !position.CatchUpPending || position.Reached(target) || !rig.admission.Held() {
		t.Fatalf("position after private probes confirm, without intake = %+v, held = %v; want catch-up pending and held",
			position, rig.admission.Held())
	}
	defer intake.GrantRun(t, consumers, refusedHandler{})()
	testwait.Eventually(t, "the private backlog applied after the grant is restored", func() bool { return rig.applied(t, "dispatch-1001") })
	var position intake.DispatchConsumerPosition
	for i := 0; rig.admission.Held(); i++ {
		if i == 10 {
			t.Fatalf("the root is still held after ten readings, the last %+v, want it released once the private backlog is applied\n%s", position, rig.logs)
		}
		position = rig.release(t, consumers, fmt.Sprintf("release-%d", i))
	}
	if position.Unread || position.CatchUpPending || !position.Reached(target) {
		t.Fatalf("the position that released the root = %+v, want caught up to target %d", position, target)
	}
}

// A later target may include a private filter that a standing hold's target omitted.
// Admission can still be holding at its original target. It must wait for that filter's
// events to be applied, including an event the later target found after the first reading.
func TestASecondTargetKeepsTheStandingHoldsCatchUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		secondTarget bool
	}{
		{name: "control: no second target reading", secondTarget: false},
		{name: "a second target reading while the hold stands", secondTarget: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRefusedRig(t, heldWithout(t, privateConsumer), intake.GrantWithout(t, nil))
			connection := &refusedConnection{JetStream: rig.connect(t, 0)}
			rig.spec.ProbeConn = connection
			consumers, err := intake.OpenConsumers(t.Context(), connection, rig.pool, rig.spec)
			if err != nil {
				t.Fatalf("OpenConsumers with every private create and probe refused: %v\n%s", err, rig.logs)
			}
			private := rig.publishIssue(t, refusedPrivateIssue, "dispatch-1001")
			target := rig.target(t, consumers)
			if target != 0 {
				t.Fatalf("first target = %d, want zero with the private probe refused", target)
			}
			rig.reconcile(t, consumers, target)
			if position := rig.release(t, consumers, "release-unread"); !position.Unread || !rig.admission.Held() {
				t.Fatalf("released or failed to report the filter unread at %+v", position)
			}
			later := rig.publishIssue(t, refusedPrivateIssue, "dispatch-1002")
			connection.JetStream = rig.connect(t, 1)
			if row.secondTarget {
				second := rig.target(t, consumers)
				if second != int64(later.Sequence) || rig.admission.Target() != target {
					t.Fatalf("second target = %d, admission target = %d; want %d and %d", second, rig.admission.Target(), later.Sequence, target)
				}
			}
			position := rig.release(t, consumers, "release-after")
			if !rig.admission.Held() && !rig.applied(t, "dispatch-1001") {
				t.Fatalf("the hold was released at %+v while the private event stored before its reading (seq %d) is not applied", position, private.Sequence)
			}
			if position.Unread || !position.CatchUpPending || position.Reached(target) || !rig.admission.Held() {
				t.Fatalf("readable private filter with intake stopped = %+v, held = %v; want catch-up pending and held", position, rig.admission.Held())
			}
			defer intake.GrantRun(t, consumers, refusedHandler{})()
			testwait.Eventually(t, "both private events applied", func() bool {
				return rig.applied(t, "dispatch-1001") && rig.applied(t, "dispatch-1002")
			})
			var reads int
			testwait.Eventually(t, "the admission hold released", func() bool {
				reads++
				position = rig.release(t, consumers, fmt.Sprintf("release-caught-up-%d", reads))
				return !rig.admission.Held()
			})
			if !position.Reached(target) {
				t.Fatalf("the position that released the hold = %+v, want caught up to target %d", position, target)
			}
		})
	}
}

// If a later target omits a filter again, catching up to its first confirmed sequence
// does not release the hold. The next confirmed probe must cover the newly stored event.
func TestASecondOmissionWaitsForANewPrivateProbe(t *testing.T) {
	t.Parallel()
	_, privateDispatch := privateRows(t)
	rig := newRefusedRig(t, heldWithout(t, privateConsumer), intake.GrantWithout(t, nil))
	refused, allowed := rig.connect(t, 0), rig.connect(t, 1)
	connection := &refusedConnection{JetStream: refused}
	rig.spec.ProbeConn = connection
	secondWaiting, applySecond := make(chan struct{}), make(chan struct{})
	var prepared atomic.Int32
	// Pause the second event outside its transaction so the hold poll can still apply.
	rig.spec.AckWait = testwait.Remaining(t)
	rig.spec.PrepareRepository = func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
		switch prepared.Add(1) {
		case 1:
			return issue, nil
		case 2:
			close(secondWaiting)
		}
		select {
		case <-applySecond:
			return issue, nil
		case <-ctx.Done():
			return issue, ctx.Err()
		}
	}
	consumers, err := intake.OpenConsumers(t.Context(), connection, rig.pool, rig.spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v\n%s", err, rig.logs)
	}
	first := rig.publishIssue(t, refusedPrivateIssue, "dispatch-1001")
	target := rig.target(t, consumers)
	if target != 0 {
		t.Fatalf("first target = %d, want zero with the private probe refused", target)
	}
	rig.reconcile(t, consumers, target)
	connection.JetStream = allowed
	if position := rig.release(t, consumers, "release-first-confirmation"); position.Unread || !position.CatchUpPending || !rig.admission.Held() {
		t.Fatalf("position with the first event confirmed = %+v, held = %v; want catch-up pending and held", position, rig.admission.Held())
	}

	second := rig.publishIssue(t, refusedPrivateIssue, "dispatch-1002")
	connection.JetStream = refused
	if got := rig.target(t, consumers); got != target {
		t.Fatalf("second target = %d, want %d with the private probe refused again", got, target)
	}
	unread := rig.release(t, consumers, "release-second-omission")
	connection.JetStream = allowed
	defer intake.GrantRun(t, consumers, refusedHandler{})()
	testwait.Receive(t, "the second private event waiting in preparation", secondWaiting)
	stream, err := rig.admin.Stream(t.Context(), intake.GrantStream)
	if err != nil {
		t.Fatalf("read the test stream: %v", err)
	}
	testwait.Eventually(t, "the first private event acknowledged", func() bool {
		return intake.GrantConsumerInfo(t, stream, privateDispatch.Name).AckFloor.Stream == first.Sequence
	})
	if !rig.applied(t, "dispatch-1001") || rig.applied(t, "dispatch-1002") {
		t.Fatal("want only the first private event applied while the second waits")
	}
	position := rig.release(t, consumers, "release-at-first-sequence")
	if position.Unread || !position.CatchUpPending || position.Reached(target) || !rig.admission.Held() {
		t.Fatalf("position with the second event still waiting = %+v, held = %v; want catch-up pending and held", position, rig.admission.Held())
	}
	if !unread.Unread || unread.Reached(target) {
		t.Fatalf("position after the second omission with the probe refused = %+v; want unread and behind target %d", unread, target)
	}
	close(applySecond)
	intake.GrantAssertAcknowledged(t, stream, privateDispatch.Name, second)
	if !rig.applied(t, "dispatch-1002") {
		t.Fatal("the second private event was acknowledged without being applied")
	}
	if position := rig.release(t, consumers, "release-at-second-sequence"); !position.Reached(target) || rig.admission.Held() {
		t.Fatalf("position after the second event applied = %+v, held = %v; want the target reached and the hold released", position, rig.admission.Held())
	}
}

// hangingPrivateProbes holds each private Dispatch probe whose create subject is in subjects until
// its context ends when hang is set.
type hangingPrivateProbes struct {
	jetstream.JetStream
	subjects []string
	hang     bool
}

func (h *hangingPrivateProbes) NewInbox() string { return h.Conn().NewInbox() }

func (h *hangingPrivateProbes) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	if h.hang && slices.Contains(h.subjects, msg.Subject) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.Conn().RequestMsgWithContext(ctx, msg)
}

// The private Dispatch probes (of the issue filter and of the project-update filter) can time out
// on their own while the target reading still has time left. The reading then omits each filter.
// If the reading itself times out, it returns an error and leaves catch-up tracking unchanged.
func TestATargetWhoseContextEndsDuringAPrivateProbeIsAnError(t *testing.T) {
	// Not parallel: its rows order the reading's own bound, 800 ms or 6 s, against the private probe's 2 s bound (probeBound), wall-clock bounds the load of tests beside it can cross.
	privates, _ := privateRows(t)
	var probed []natsgrant.DaemonConsumer
	var subjects []string
	for _, row := range privates {
		if row.Probe != "" {
			probed = append(probed, row)
			subjects = append(subjects, row.ProbeCreateSubject())
		}
	}
	namesProbe := func(err error) bool {
		return slices.ContainsFunc(probed, func(row natsgrant.DaemonConsumer) bool { return strings.Contains(err.Error(), row.Probe) })
	}
	for _, row := range []struct {
		name    string
		bound   time.Duration
		wantErr bool
	}{
		{name: "control: the probe's own bound ends it", bound: 6 * time.Second, wantErr: false},
		{name: "the reading's context ends first", bound: 800 * time.Millisecond, wantErr: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRefusedRig(t, heldWithout(t, privateConsumer), intake.GrantWithout(t, nil))
			js := rig.connect(t, 0)
			probes := &hangingPrivateProbes{JetStream: js, subjects: subjects, hang: true}
			rig.spec.ProbeConn = probes
			consumers, err := intake.OpenConsumers(t.Context(), js, rig.pool, rig.spec)
			if err != nil {
				t.Fatalf("OpenConsumers: %v\n%s", err, rig.logs)
			}
			public := rig.publishIssue(t, refusedPublicIssue, "dispatch-1000")
			read, cancel := context.WithTimeout(t.Context(), row.bound)
			target, err := consumers.DispatchTarget(read)
			cancel()
			warnings := rig.lines("level=WARN", "the reconcile target omits its filter")
			if row.wantErr {
				if err == nil {
					t.Fatalf("DispatchTarget answered target %d with no error from a reading whose context ended during the private probe", target)
				}
				if !errors.Is(err, intake.ErrTargetUnconfirmed) || !errors.Is(err, context.DeadlineExceeded) ||
					!namesProbe(err) || target != 0 || warnings != 0 {
					t.Fatalf("DispatchTarget = %d, %v with %d omit warnings, want no target, an unconfirmed private probe deadline error, and no omit warning", target, err, warnings)
				}
			} else {
				if err != nil {
					t.Fatalf("DispatchTarget = %v, want the private filter left out and a target", err)
				}
				if target != int64(public.Sequence) || warnings != len(probed) {
					t.Fatalf("DispatchTarget = %d with %d omit warnings, want the public sequence %d and one omit warning for each of the %d private Dispatch filters", target, warnings, public.Sequence, len(probed))
				}
			}

			// Restore only the probe so the private event cannot be applied during the next reading.
			probes.JetStream = rig.connect(t, 1)
			probes.hang = false
			rig.publishIssue(t, refusedPrivateIssue, "dispatch-1001")
			position := rig.release(t, consumers, "read-after-target")
			if position.Unread || position.CatchUpPending != !row.wantErr {
				t.Fatalf("readable private filter with its consumer unopened = %+v, want catch-up pending = %v", position, !row.wantErr)
			}
		})
	}
}
