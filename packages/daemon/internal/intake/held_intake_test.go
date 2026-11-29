package intake_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const heldIntakeProject = "CAPTURE"
const heldRoleExceptions = "notifications.envoy.exceptions.notifications.role."

type grantEntry struct{ direction, subject string }

// heldDaemonGrantCalls maps each held permission to the daemon call that needs it. The daemon
// sends its own notices over HTTP, so it needs no core NATS publish permission.
func heldDaemonGrantCalls(table []natsgrant.DaemonConsumer) map[grantEntry]string {
	calls := map[grantEntry]string{
		{"subscribe", natsgrant.InboxPrefix(intake.GrantAccount) + ".>"}:                      "receive JetStream API replies and name the probes' delivery subjects",
		{"subscribe", heldRoleExceptions + ">"}:                                               "SubscribeRoleExceptions, public lane",
		{"subscribe", subjectforms.PrivateSubject(heldIntakeProject, heldRoleExceptions+">")}: "SubscribeRoleExceptions, private lane",
	}
	stream := intake.GrantStream
	for _, row := range table {
		calls[grantEntry{"publish", "$JS.API.CONSUMER.INFO." + stream + "." + row.Name}] = "read consumer info on open and for Lag, position and the sweep"
		calls[grantEntry{"publish", "$JS.API.CONSUMER.CREATE." + stream + "." + row.Name + "." + row.Filter}] = "create or restore a durable with its single filter"
		calls[grantEntry{"publish", "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + row.Name}] = "pull the next message in Run"
		calls[grantEntry{"publish", "$JS.ACK." + stream + "." + row.Name + ".>"}] = "acknowledge, nak or terminate a delivery"
		if row.Probe != "" {
			calls[grantEntry{"publish", "$JS.API.CONSUMER.CREATE." + stream + "." + row.Probe + "." + row.Filter}] = "create a direct probe for DispatchTarget or position"
		}
	}
	return calls
}

func requireHeldGrantCalls(t *testing.T, table []natsgrant.DaemonConsumer) {
	t.Helper()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{heldIntakeProject}, intake.GrantAccount)
	if err != nil {
		t.Fatal(err)
	}
	calls := heldDaemonGrantCalls(table)
	for _, direction := range []struct {
		name     string
		subjects []string
	}{{"publish", grant.Publish}, {"subscribe", grant.Subscribe}} {
		for _, subject := range direction.subjects {
			entry := grantEntry{direction.name, subject}
			if calls[entry] == "" {
				t.Errorf("the held grant allows %s of %s, which heldDaemonGrantCalls does not map", entry.direction, entry.subject)
			}
			delete(calls, entry)
		}
	}
	for entry, call := range calls {
		t.Errorf("the held grant lacks %s of %s for %s", entry.direction, entry.subject, call)
	}
	if denied := slices.Concat(grant.PublishDeny, grant.SubscribeDeny); len(denied) != 0 {
		t.Errorf("the held grant denies %q, want allow lists alone", denied)
	}
}

// TestTheIntakeRunsThroughTheAuthServiceUnderAHeldEntry exercises the daemon's real NATS calls
// under the held and unscoped token grants, the earlier token grant, and the static seed grant.
// Only the earlier token grant refuses a call: the subscription to the private exception lane.
func TestTheIntakeRunsThroughTheAuthServiceUnderAHeldEntry(t *testing.T) {
	// Lag's production info requests have a two-second bound. Do not add competing rows.
	table, err := natsgrant.DaemonConsumers(heldIntakeProject)
	if err != nil {
		t.Fatal(err)
	}
	requireHeldGrantCalls(t, table)
	for _, row := range []struct {
		name, service                                         string
		static, tokenInbox, privateExceptions, refusedPrivate bool
	}{
		{name: "held daemon", service: "daemon/-/-", tokenInbox: true, privateExceptions: true},
		{name: "unscoped daemon", service: "daemon/-/*", tokenInbox: true, privateExceptions: true},
		{name: "earlier token grant", service: "daemon/-/*", static: true, tokenInbox: true, refusedPrivate: true},
		{name: "seed grant", service: "daemon/-/*", static: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const person = "held-intake-person"
			options := []testnatscallout.Option{
				testnatscallout.WithExchange(map[string]testnatscallout.ExchangeEntry{intake.GrantAccount: {Person: person, Projects: []string{heldIntakeProject}}}),
				testnatscallout.WithDispatch(testnatscallout.Dispatch{Seen: map[string][]string{heldIntakeProject: {person}}, MemberKinds: map[string]string{person: "full"}}),
			}
			var seed string
			if row.static {
				var key string
				seed, key = testnkeys.User(t)
				options = append(options, testnatscallout.WithStaticUser(key, natsgrant.Daemon()))
			}
			hub := testnatscallout.Start(t, row.service+"="+intake.GrantAccount, intake.GrantToken, options...)
			logs := &testlog.Buffer{}
			spec := intake.GrantConsumerSpec(logs)
			// A normal NAK fits inside the first hour. The two-hour retry below falls past
			// the retention cutoff, without shortening the stream's actual retention.
			spec.RetentionMargin = natsgrant.NotificationStreamMaxAge - time.Hour
			urls := []string{hub.URL()}
			dial := []nats.Option{nats.Timeout(10 * time.Second), natsauth.LogEvents(spec.Logger)}
			var conn *nats.Conn
			var err error
			if row.static {
				if row.tokenInbox {
					dial = append(dial, nats.CustomInboxPrefix(natsgrant.InboxPrefix(intake.GrantAccount)))
				}
				conn, err = natsauth.Connect(urls, seed, t.Name(), dial...)
			} else {
				conn, err = natsauth.ConnectService(urls, intake.GrantTokenFile(t), natsauth.ServiceTokenFileKey, t.Name(),
					append(dial, natsauth.ReconnectForever())...)
			}
			if err != nil {
				t.Fatalf("connect the daemon: %v\n%s", err, hub.ServiceLog())
			}
			t.Cleanup(conn.Close)
			t.Cleanup(func() { requireHeldRefusals(t, logs, hub, row.refusedPrivate) })
			admin := hub.Admin(t)
			requireRoleExceptions(t, admin, conn, row.tokenInbox, row.privateExceptions)
			if row.refusedPrivate {
				testwait.Eventually(t, "the daemon logging the refused private subscription", func() bool {
					return strings.Contains(logs.String(), "NATS refused the daemon the private role-exception lane")
				})
			}
			exerciseHeldIntake(t, admin, conn, spec, table)
		})
	}
}

// requireRoleExceptions proves the roles' public subscription works on every connection. Only
// the current token grants also deliver the private report.
func requireRoleExceptions(t *testing.T, admin, conn *nats.Conn, token, private bool) {
	t.Helper()
	received := make(chan string, 2)
	subs, err := natsauth.SubscribeRoleExceptions(conn, heldIntakeProject, token, func(data []byte) { received <- string(data) })
	if err != nil {
		t.Fatalf("subscribe to role exceptions: %v", err)
	}
	t.Cleanup(func() {
		for _, sub := range subs {
			_ = sub.Unsubscribe()
		}
	})
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush role exception subscriptions: %v", err)
	}
	public := heldRoleExceptions + "example"
	for _, report := range []struct{ subject, data string }{
		{public, "public report"}, {subjectforms.PrivateSubject(heldIntakeProject, public), "private report"},
	} {
		if err := admin.Publish(report.subject, []byte(report.data)); err != nil {
			t.Fatalf("publish %s: %v", report.subject, err)
		}
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush role exception reports: %v", err)
	}
	want := []string{"public report"}
	got := []string{testwait.Receive(t, "a role exception report", received)}
	if private {
		want = append(want, "private report")
		got = append(got, testwait.Receive(t, "the second role exception report", received))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("role exception reports = %q, want %q", got, want)
	}
}

// requireHeldRefusals counts violations in the server and daemon logs separately. The earlier
// token grant must log its one refused subscription at WARN, naming the private lane.
func requireHeldRefusals(t *testing.T, logs *testlog.Buffer, hub *testnatscallout.Hub, refusedPrivate bool) {
	t.Helper()
	if strings.Contains(logs.String(), "probe is unconfirmed") {
		t.Errorf("an intake probe was unconfirmed:\n%s", logs.String())
	}
	var warnings []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "NATS refused the daemon the private role-exception lane") {
			warnings = append(warnings, line)
		}
	}
	refusals := intake.GrantRefusals(logs, hub.ServerLog())
	if !refusedPrivate {
		if refusals != "" || len(warnings) != 0 {
			t.Errorf("unexpected permission violations:\n%s\n%s", refusals, strings.Join(warnings, "\n"))
		}
		return
	}
	lane := subjectforms.PrivateSubject(heldIntakeProject, heldRoleExceptions+">")
	if len(warnings) != 1 || !strings.Contains(warnings[0], "level=WARN") || !strings.Contains(warnings[0], lane) {
		t.Errorf("private exception warnings = %q, want one WARN for %s", warnings, lane)
	}
	if strings.Contains(refusals, "\n") || !strings.Contains(refusals, "Subscription Violation") || !strings.Contains(refusals, lane) {
		t.Errorf("permission violations = %q, want one server log line for the refused subscribe to %s", refusals, lane)
	}
}

func exerciseHeldIntake(t *testing.T, adminConn, conn *nats.Conn, spec intake.ConsumerSpec, table []natsgrant.DaemonConsumer) {
	t.Helper()
	ctx := t.Context()
	admin, err := jetstream.New(adminConn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{
		Name: intake.GrantStream, Subjects: testnatscallout.NotificationStreamSubjects(), MaxAge: natsgrant.NotificationStreamMaxAge,
	})
	if err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	pool := intake.GrantPool(t)
	open := func() *intake.Consumers {
		t.Helper()
		consumers, err := intake.OpenConsumers(ctx, js, pool, spec)
		if err != nil {
			t.Fatalf("OpenConsumers: %v", err)
		}
		return consumers
	}
	open()
	requireHeldConsumerTable(t, stream, table)

	wake := heldConsumerFor(t, table, intake.GrantWakeSubject)
	drift := intake.GrantConsumerInfo(t, stream, wake.Name).Config
	drift.FilterSubject = "notifications.legion.other"
	if _, err := stream.UpdateConsumer(ctx, drift); err != nil {
		t.Fatalf("change the wake consumer's filter as admin: %v", err)
	}
	consumers := open()
	requireHeldConsumerTable(t, stream, table)

	const issueSubject = "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"
	issue := intake.GrantIssueEnvelope(t)
	dispatchRow := heldConsumerFor(t, table, issueSubject)
	wakeEnvelope := func(id string) []byte {
		return intake.GrantEnvelope(t, id, "envoy", fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))
	}
	last := map[string]*jetstream.PubAck{}
	var applied []string
	publish := func(subject, id string, data []byte) *jetstream.PubAck {
		t.Helper()
		consumer := heldConsumerFor(t, table, subject)
		ack := intake.GrantPublish(t, admin, subject, intake.GrantEnvelopeWithID(t, data, id))
		last[consumer.Name] = ack
		applied = append(applied, id)
		return ack
	}
	publishBoth := func(subject, id string, data []byte) *jetstream.PubAck {
		publish(subject, "public-"+id, data)
		return publish(subjectforms.PrivateSubject(spec.Project, subject), "private-"+id, data)
	}
	publishBoth(issueSubject, "issue", issue)
	mergeHolds := publishBoth(intake.GrantDocumentSubject(spec.Project, record.MergeHoldsDocument, "artifact.version"), "merge-holds",
		intake.GrantDocumentEnvelope(t, spec.Project, "artifact.version", true))
	publish("notifications.github.sjawhar.legion.pr.42", "github", intake.GrantGitHubEnvelope(t, "pr-opened.json"))
	publishBoth(intake.GrantWakeSubject, "wake", wakeEnvelope("wake"))
	for _, row := range table {
		intake.GrantAwaitWaiting(t, stream, row.Name, 1)
	}
	lags := consumers.Lag(ctx)
	if len(lags) != len(table) {
		t.Fatalf("Lag returned %d rows, want %d", len(lags), len(table))
	}
	for i, lag := range lags {
		if lag.Name != table[i].Name || lag.Waiting != 1 || !lag.OldestAt.IsZero() || lag.Unavailable != "" {
			t.Fatalf("Lag = %+v, want %s with one waiting and no ack-floor time yet", lag, table[i].Name)
		}
	}
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target != int64(mergeHolds.Sequence) {
		t.Fatalf("DispatchTarget = %d, %v; want the last Dispatch event at %d, not the later wakes", target, err, mergeHolds.Sequence)
	}
	behind, err := consumers.ReconcilePosition(ctx)
	if err != nil || behind.Reached(target) {
		t.Fatalf("ReconcilePosition = %+v, %v; want behind target %d", behind, err, target)
	}
	if pos, err := consumers.DispatchPosition(ctx); err != nil || pos.Reached(target) {
		t.Fatalf("DispatchPosition before Run = %+v, %v; want behind target %d", pos, err, target)
	}

	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: spec.Project, Steps: config.DesignGateRootIssues.Steps()}, spec.Logger)
	admission := admit.New(records, engine, 1, spec.Project, spec.Logger)
	const root = "CAPTURE-900"
	repo := spec.Repositories[0].String()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutIssue(ctx, tx, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
			Project: spec.Project, Title: "held root", Tree: root, Phase: phase.Admitted, Generation: 1,
			Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	}); err != nil {
		t.Fatalf("seed the root behind the listing: %v", err)
	}
	listed := intake.ListedIssue(dispatch.IssueSummary{Key: root, ResolvedRepo: repo, Title: "held root", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{listed}, target, behind); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile against the pending Dispatch events: %v", err)
	}
	if !admission.Held() || admission.Target() != target {
		t.Fatalf("admission held = %t at %d, want a hold at %d", admission.Held(), admission.Target(), target)
	}

	var githubFailed bool // Only the one GitHub consumer calls this branch, once at a time.
	stop := intake.GrantRun(t, consumers, intake.GrantHandler(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		switch fact.(type) {
		case intake.DispatchIssue, intake.MergeHoldsChanged, intake.ListenerWake:
		case intake.PullRequestOpened:
			if !githubFailed {
				githubFailed = true
				return intake.Result{}, errors.New("fail the first GitHub delivery so intake naks it")
			}
		default:
			return intake.Result{}, fmt.Errorf("unexpected intake fact %T", fact)
		}
		return intake.Result{}, nil
	}))
	defer stop()
	for _, row := range table {
		intake.GrantAssertAcknowledged(t, stream, row.Name, last[row.Name])
	}
	stop()
	slices.Sort(applied)
	if got := intake.GrantAppliedEvents(t, pool); !slices.Equal(got, applied) {
		t.Fatalf("applied events = %q, want %q", got, applied)
	}
	caught, err := consumers.DispatchPosition(ctx)
	if err != nil || !caught.Idle || !caught.Reached(target) {
		t.Fatalf("DispatchPosition after intake = %+v, %v; want idle and caught up to %d", caught, err, target)
	}
	if pos, err := consumers.ReconcilePosition(ctx); err != nil || !pos.Idle {
		t.Fatalf("ReconcilePosition after intake = %+v, %v; want confirmed idle", pos, err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "held-intake-position", caught, engine, admission); err != nil {
		t.Fatalf("apply the Dispatch position as the daemon's hold poll does: %v", err)
	}
	if admission.Held() {
		t.Fatal("admission still holds the root after the Dispatch consumers caught up")
	}

	// Lag with a nonzero ack floor must not fetch the newly pending message from the stream.
	failed := intake.GrantPublish(t, admin, issueSubject, intake.GrantEnvelopeWithID(t, issue, "past-retention"))
	intake.GrantAwaitWaiting(t, stream, dispatchRow.Name, 1)
	lags = consumers.Lag(ctx)
	index := slices.IndexFunc(lags, func(lag intake.ConsumerLag) bool { return lag.Name == dispatchRow.Name })
	if index < 0 {
		t.Fatalf("Lag after the ack floor moved did not report %s", dispatchRow.Name)
	}
	if lag := lags[index]; lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
		t.Fatalf("lag after the ack floor moved = %+v, want one waiting with a known ack-floor time", lag)
	}
	stopFailing := intake.GrantRun(t, consumers, intake.GrantHandler(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
		return intake.Result{}, &intake.RetryLater{After: 2 * time.Hour, Err: errors.New("the next retry falls past retention")}
	}))
	defer stopFailing()
	given := intake.GrantWaitGivenUp(t, pool, dispatchRow.Name, failed.Sequence)
	if given.GiveUpReason != record.GiveUpRetention || given.Deliveries != 1 {
		t.Fatalf("give-up record = %+v, want a retention give-up on the first delivery", given)
	}
	intake.GrantAssertAcknowledged(t, stream, dispatchRow.Name, failed)
	stopFailing()

	previousWake, err := stream.GetMsg(ctx, last[wake.Name].Sequence)
	if err != nil {
		t.Fatalf("read the last public wake as admin: %v", err)
	}
	if err := stream.DeleteConsumer(ctx, wake.Name); err != nil {
		t.Fatalf("delete %s as admin: %v", wake.Name, err)
	}
	missed := intake.GrantPublish(t, admin, intake.GrantWakeSubject, wakeEnvelope("wake-while-deleted"))
	remade := open()
	start := intake.GrantConsumerInfo(t, stream, wake.Name).Config
	// The durable's recorded position has PostgreSQL's microsecond precision.
	wantStart := previousWake.Time.Truncate(time.Microsecond)
	if start.DeliverPolicy != jetstream.DeliverByStartTimePolicy || start.OptStartTime == nil || !start.OptStartTime.Equal(wantStart) {
		t.Fatalf("remade %s starts at %v (%v), want the stored stream time %v", wake.Name, start.OptStartTime, start.DeliverPolicy, wantStart)
	}
	defer intake.GrantRun(t, remade, intake.GrantHandler(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.ListenerWake); !ok {
			return intake.Result{}, fmt.Errorf("unexpected fact after remake: %T", fact)
		}
		return intake.Result{}, nil
	}))()
	intake.GrantAssertAcknowledged(t, stream, wake.Name, missed)
	if got := intake.GrantAppliedEvents(t, pool); !slices.Contains(got, "wake-while-deleted") {
		t.Fatalf("applied events after remake = %q, want the wake stored while the consumer was missing", got)
	}
}

// heldConsumerFor selects the table row for a published fixture, not a hard-coded durable name.
func heldConsumerFor(t *testing.T, table []natsgrant.DaemonConsumer, subject string) natsgrant.DaemonConsumer {
	t.Helper()
	for _, row := range table {
		if row.Holds(subject) {
			return row
		}
	}
	t.Fatalf("no consumer holds %s", subject)
	return natsgrant.DaemonConsumer{}
}

// requireHeldConsumerTable reads the whole server listing as admin before any probes are created.
func requireHeldConsumerTable(t *testing.T, stream jetstream.Stream, table []natsgrant.DaemonConsumer) {
	t.Helper()
	listed := stream.ListConsumers(t.Context())
	got := make(map[string]string)
	for consumer := range listed.Info() {
		if len(consumer.Config.FilterSubjects) != 0 {
			t.Errorf("%s uses a filter list %q, want a single filter", consumer.Name, consumer.Config.FilterSubjects)
		}
		got[consumer.Name] = consumer.Config.FilterSubject
	}
	if err := listed.Err(); err != nil {
		t.Fatalf("list notification consumers: %v", err)
	}
	want := make(map[string]string, len(table))
	for _, row := range table {
		want[row.Name] = row.Filter
	}
	if !maps.Equal(got, want) {
		t.Fatalf("server consumers = %v, want %v", got, want)
	}
}
