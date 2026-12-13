package intake_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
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

const heldIntakeProject = "PRIV"
const heldRoleExceptions = "notifications.envoy.exceptions.notifications.role."
const heldIssueSubject = "notifications.dispatch.issue.PRIV.PRIV-3.issue.updated"

// heldHoldWaits is the words of the line a position reading logs for a Dispatch consumer that is
// not open and whose probe is unconfirmed.
const heldHoldWaits = "an admission hold waits for a confirmed reading"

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
	for _, name := range natsgrant.DaemonEarlierConsumers(heldIntakeProject) {
		calls[grantEntry{"publish", "$JS.API.CONSUMER.DELETE." + stream + "." + name}] = "deletePreviousConsumers"
	}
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
// Only the held grant allows the startup delete of the project's earlier consumer.
// Only the earlier token grant also refuses the subscription to the private exception lane.
// Each run also holds an admission hold over a private Dispatch filter the daemon cannot read
// (requireAHoldWaitsOnAnUnreadPrivateFilter), whose probe's unconfirmed readings are the only ones
// the run allows.
// Before Run starts, adding and removing RANK changes no JetStream request. While Run runs, only
// the update published between the add and remove applies. PRIV's own updates apply in both forms.
func TestTheIntakeRunsThroughTheAuthServiceUnderAHeldEntry(t *testing.T) {
	// Not parallel: Lag's production info requests have a two-second bound, a wall-clock bound the load of tests beside it can cross. Do not add competing rows.
	table, err := natsgrant.DaemonConsumers(heldIntakeProject)
	if err != nil {
		t.Fatal(err)
	}
	requireHeldGrantCalls(t, table)
	for _, row := range []struct {
		name, service                                         string
		static, tokenInbox, privateExceptions, refusedPrivate bool
		refusedDelete                                         bool
	}{
		{name: "held daemon", service: "daemon/-/-", tokenInbox: true, privateExceptions: true},
		{name: "unscoped daemon", service: "daemon/-/*", tokenInbox: true, privateExceptions: true, refusedDelete: true},
		{name: "earlier token grant", service: "daemon/-/*", static: true, tokenInbox: true, refusedPrivate: true, refusedDelete: true},
		{name: "seed grant", service: "daemon/-/*", static: true, refusedDelete: true},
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
			spec.Project = heldIntakeProject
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
			unread := heldConsumerFor(t, table, subjectforms.PrivateSubject(heldIntakeProject, heldIssueSubject))
			t.Cleanup(func() { requireHeldRefusals(t, logs, hub, row.refusedPrivate, row.refusedDelete, unread.Probe) })
			admin := hub.Admin(t)
			requireRoleExceptions(t, admin, conn, row.tokenInbox, row.privateExceptions)
			if row.refusedPrivate {
				testwait.Eventually(t, "the daemon logging the refused private subscription", func() bool {
					return strings.Contains(logs.String(), "NATS refused the daemon the private role-exception lane")
				})
			}
			exerciseHeldIntake(t, admin, conn, spec, table, logs, row.refusedDelete)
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

// requireHeldRefusals checks violations in both logs with exceptions only for the calls a row's
// grant refuses. The private subscription refusal must log one WARN naming the lane.
// Only the probe that requireAHoldWaitsOnAnUnreadPrivateFilter leaves unanswered may be unconfirmed.
func requireHeldRefusals(t *testing.T, logs *testlog.Buffer, hub *testnatscallout.Hub, refusedPrivate, refusedDelete bool, unanswered string) {
	t.Helper()
	var refusedDeletes []string
	if refusedDelete {
		refusedDeletes = natsgrant.DaemonEarlierConsumers(heldIntakeProject)
	}
	serverLog := hub.ServerLog()
	for _, name := range refusedDeletes {
		subject := "$JS.API.CONSUMER.DELETE." + intake.GrantStream + "." + name
		if !strings.Contains(serverLog, `Publish Violation - Subject "`+subject+`"`) {
			t.Errorf("the server logged no refused delete of %s", subject)
		}
	}
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "probe is unconfirmed") && !strings.Contains(line, "probe="+unanswered+" ") {
			t.Errorf("an intake probe was unconfirmed: %s", line)
		}
	}
	var warnings []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "NATS refused the daemon the private role-exception lane") {
			warnings = append(warnings, line)
		}
	}
	refusals := intake.GrantRefusals(logs, refusedDeletes, serverLog)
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

func exerciseHeldIntake(t *testing.T, adminConn, conn *nats.Conn, spec intake.ConsumerSpec, table []natsgrant.DaemonConsumer, logs *testlog.Buffer, refusedDelete bool) {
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
	var earlier []string
	if !refusedDelete {
		earlier = natsgrant.DaemonEarlierConsumers(spec.Project)
		for _, name := range earlier {
			if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
				Durable: name, FilterSubject: "notifications.dispatch.server.started",
			}); err != nil {
				t.Fatalf("create the earlier consumer %s: %v", name, err)
			}
		}
	}
	var requestMu sync.Mutex
	var requests []string
	js, err := jetstream.New(conn, jetstream.WithClientTrace(&jetstream.ClientTrace{
		RequestSent: func(subject string, _ []byte) {
			requestMu.Lock()
			requests = append(requests, subject)
			requestMu.Unlock()
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	pool := intake.GrantPool(t)
	feed := new(dispatchtest.Feed)
	spec.ReadDispatchEvent, spec.ReadDispatchProjectEvent = feed.Read, feed.Read
	open := func() *intake.Consumers {
		t.Helper()
		consumers, err := intake.OpenConsumers(ctx, js, pool, spec)
		if err != nil {
			t.Fatalf("OpenConsumers: %v", err)
		}
		return consumers
	}
	open()
	for _, name := range earlier {
		if _, err := stream.Consumer(ctx, name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Errorf("the held daemon did not delete %s: admin's consumer info returned %v", name, err)
		}
	}
	requireHeldConsumerTable(t, stream, table)

	wake := heldConsumerFor(t, table, intake.GrantWakeSubject)
	drift := intake.GrantConsumerInfo(t, stream, wake.Name).Config
	drift.FilterSubject = "notifications.legion.other"
	if _, err := stream.UpdateConsumer(ctx, drift); err != nil {
		t.Fatalf("change the wake consumer's filter as admin: %v", err)
	}
	consumers := open()
	requireHeldConsumerTable(t, stream, table)
	// The trace records the real connection's API requests, including the boot's own. Neither
	// update before Run may hide a consumer call that Run would otherwise race with.
	for _, projects := range [][]string{{"RANK"}, nil} {
		requestMu.Lock()
		before := len(requests)
		requestMu.Unlock()
		if before == 0 {
			t.Fatal("the JetStream trace recorded no boot request")
		}
		if err := consumers.SetRankProjects(projects); err != nil {
			t.Fatalf("SetRankProjects before Run: %v", err)
		}
		requestMu.Lock()
		sent := slices.Clone(requests[before:])
		requestMu.Unlock()
		if len(sent) != 0 {
			t.Fatalf("SetRankProjects(%v) before Run sent JetStream requests %q, want none", projects, sent)
		}
	}

	issue := heldIssueEnvelope(t)
	dispatchRow := heldConsumerFor(t, table, heldIssueSubject)
	wakeEnvelope := func(id string) []byte {
		return intake.GrantEnvelope(t, id, "envoy", fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))
	}
	last := map[string]*jetstream.PubAck{}
	var applied []string
	var nextDispatchID int64 = 100
	publish := func(subject, id string, data []byte) *jetstream.PubAck {
		t.Helper()
		consumer := heldConsumerFor(t, table, subject)
		if consumer.Dispatch {
			nextDispatchID++
			id = fmt.Sprintf("dispatch-%d", nextDispatchID)
			key := spec.Project
			if strings.Contains(subject, ".issue.") {
				key += "-3"
			}
			data = storedGrantEnvelope(t, feed, key, id, data)
		} else {
			data = intake.GrantEnvelopeWithID(t, data, id)
		}
		ack := intake.GrantPublish(t, admin, subject, data)
		last[consumer.Name] = ack
		if strings.Contains(subject, ".project.updated") {
			id = "rank:" + spec.Project + ":" + id
		}
		applied = append(applied, id)
		return ack
	}
	publishBoth := func(subject, id string, data []byte) *jetstream.PubAck {
		publish(subject, "public-"+id, data)
		return publish(subjectforms.PrivateSubject(spec.Project, subject), "private-"+id, data)
	}
	publishBoth(heldIssueSubject, "issue", issue)
	projectSubject := "notifications.dispatch.project." + spec.Project + ".project.updated"
	projectEnvelope := func(project, id string) []byte {
		return intake.GrantEnvelope(t, id, "dispatch", fmt.Sprintf(`{"project":%q,"seq":6,"type":"project.updated","payload":{"key":%q}}`, project, project))
	}
	lastDispatch := publishBoth(projectSubject, "project", projectEnvelope(spec.Project, "project"))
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
			t.Fatalf("Lag = %+v, want %s with one waiting and no last acknowledgement time", lag, table[i].Name)
		}
	}
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target != int64(lastDispatch.Sequence) {
		t.Fatalf("DispatchTarget = %d, %v; want the last Dispatch event at %d, not the later wakes", target, err, lastDispatch.Sequence)
	}
	behind, err := consumers.ReconcilePosition(ctx)
	if err != nil || behind.Reached(target) {
		t.Fatalf("ReconcilePosition = %+v, %v; want behind target %d", behind, err, target)
	}
	if pos, err := consumers.DispatchPosition(ctx); err != nil || pos.Reached(target) {
		t.Fatalf("DispatchPosition before Run = %+v, %v; want behind target %d", pos, err, target)
	}

	engine, admission := holdBehind(t, pool, spec, "PRIV-900", target, behind)

	var githubFailed bool // Only the one GitHub consumer calls this branch, once at a time.
	stop := intake.GrantRun(t, consumers, intake.GrantHandler(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		switch fact.(type) {
		case intake.DispatchIssue, intake.ProjectUpdated, intake.ListenerWake:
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
	// Wait for each acknowledgement before changing the decoder's set: each update is judged
	// under the set it was published for, not a later set that won a delivery race.
	rankSubject := "notifications.dispatch.project.RANK.project.updated"
	rankRow := heldConsumerFor(t, table, rankSubject)
	for i, projects := range [][]string{nil, {"RANK"}, nil} {
		if i != 0 {
			if err := consumers.SetRankProjects(projects); err != nil {
				t.Fatalf("SetRankProjects while Run runs: %v", err)
			}
		}
		id := fmt.Sprintf("dispatch-%d", 200+i)
		ack := intake.GrantPublish(t, admin, rankSubject, storedGrantEnvelope(t, feed, "RANK", id, projectEnvelope("RANK", id)))
		intake.GrantAssertAcknowledged(t, stream, rankRow.Name, ack)
		if i == 1 {
			applied = append(applied, "rank:"+spec.Project+":"+id)
		}
		got := intake.GrantAppliedEvents(t, pool)
		if slices.Contains(got, "rank:"+spec.Project+":"+id) != (i == 1) {
			t.Fatalf("RANK update %d: applied events %q; want only the update between addition and removal applied", i, got)
		}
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

	// Lag reads the last acknowledgement time without fetching the pending message from the stream.
	failed := intake.GrantPublish(t, admin, heldIssueSubject, storedGrantEnvelope(t, feed, spec.Project+"-3", "dispatch-300", issue))
	intake.GrantAwaitWaiting(t, stream, dispatchRow.Name, 1)
	lags = consumers.Lag(ctx)
	index := slices.IndexFunc(lags, func(lag intake.ConsumerLag) bool { return lag.Name == dispatchRow.Name })
	if index < 0 {
		t.Fatalf("Lag after acknowledgements did not report %s", dispatchRow.Name)
	}
	if lag := lags[index]; lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
		t.Fatalf("lag after acknowledgements = %+v, want one waiting with a known last acknowledgement time", lag)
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
	stopRemade := intake.GrantRun(t, remade, intake.GrantHandler(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.ListenerWake); !ok {
			return intake.Result{}, fmt.Errorf("unexpected fact after remake: %T", fact)
		}
		return intake.Result{}, nil
	}))
	defer stopRemade()
	intake.GrantAssertAcknowledged(t, stream, wake.Name, missed)
	if got := intake.GrantAppliedEvents(t, pool); !slices.Contains(got, "wake-while-deleted") {
		t.Fatalf("applied events after remake = %q, want the wake stored while the consumer was missing", got)
	}
	stopRemade()

	requireAHoldWaitsOnAnUnreadPrivateFilter(t, admin, stream, js, conn, pool, spec, table, logs)
}

// holdBehind records root at Dispatch sequence 1 and runs admission's reconcile over a listing of
// it at sequence 2, at target over position, so the admission it answers, beside its engine, holds
// root behind its log at target.
func holdBehind(t *testing.T, pool *pgxpool.Pool, spec intake.ConsumerSpec, root string, target int64, position intake.DispatchConsumerPosition) (*workflow.Engine, *admit.Admission) {
	t.Helper()
	ctx := t.Context()
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: spec.Project, Steps: config.DesignGateRootIssues.Steps()}, spec.Logger)
	admission := admit.New(records, engine, 1, spec.Project, spec.Logger)
	repo := spec.Repositories[0].String()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutIssue(ctx, tx, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
			Project: spec.Project, Title: "held root", Tree: root, Phase: phase.Admitted, Generation: 1,
			Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	}); err != nil {
		t.Fatalf("seed %s behind the listing: %v", root, err)
	}
	listed := intake.ListedIssue(dispatch.IssueSummary{Key: root, ResolvedRepo: repo, Title: "held root", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{listed}, target, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile %s against the pending Dispatch events: %v", root, err)
	}
	if !admission.Held() || admission.Target() != target {
		t.Fatalf("admission held = %t at %d, want a hold at %d", admission.Held(), admission.Target(), target)
	}
	return engine, admission
}

// unreadPrivate is the daemon's JetStream and its probes' connection (intake.ConsumerSpec.ProbeConn),
// both the daemon's own under its grant but for one private Dispatch consumer, row, for which it
// stands in a server too slow to answer: while createsRefused is set, each create or update of
// row's consumer fails at once, and while probeUnanswered is set, a create of row's probe gets no
// answer before its context ends. probes counts the creates of row's probe it was sent.
type unreadPrivate struct {
	jetstream.JetStream
	conn            *nats.Conn
	row             natsgrant.DaemonConsumer
	createsRefused  atomic.Bool
	probeUnanswered atomic.Bool
	probes          atomic.Int32
}

func (u *unreadPrivate) CreateConsumer(ctx context.Context, stream string, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if config.Durable == u.row.Name && u.createsRefused.Load() {
		return nil, fmt.Errorf("the create of %s got no answer: %w", u.row.Name, context.DeadlineExceeded)
	}
	return u.JetStream.CreateConsumer(ctx, stream, config)
}

func (u *unreadPrivate) CreateOrUpdateConsumer(ctx context.Context, stream string, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if config.Durable == u.row.Name && u.createsRefused.Load() {
		return nil, fmt.Errorf("the update of %s got no answer: %w", u.row.Name, context.DeadlineExceeded)
	}
	return u.JetStream.CreateOrUpdateConsumer(ctx, stream, config)
}

func (u *unreadPrivate) NewInbox() string { return u.conn.NewInbox() }

func (u *unreadPrivate) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	if msg.Subject == u.row.ProbeCreateSubject() {
		u.probes.Add(1)
		if u.probeUnanswered.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	return u.conn.RequestMsgWithContext(ctx, msg)
}

// requireAHoldWaitsOnAnUnreadPrivateFilter runs the hold with a public event and a private
// backlog. The target includes only the public event because the private probe does not answer.
// Once the probe confirms, the hold waits for the private consumer to open and acknowledge
// through that reading. An event published after the probe's reading does not extend the hold.
func requireAHoldWaitsOnAnUnreadPrivateFilter(t *testing.T, admin jetstream.JetStream, stream jetstream.Stream, js jetstream.JetStream, conn *nats.Conn,
	pool *pgxpool.Pool, spec intake.ConsumerSpec, table []natsgrant.DaemonConsumer, logs *testlog.Buffer) {
	t.Helper()
	ctx := t.Context()
	privateSubject := subjectforms.PrivateSubject(spec.Project, heldIssueSubject)
	row := heldConsumerFor(t, table, privateSubject)
	gate := &unreadPrivate{JetStream: js, conn: conn, row: row}
	gate.createsRefused.Store(true)
	gated := spec
	gated.ProbeConn, gated.PrivateRetry = gate, 100*time.Millisecond
	feed := new(dispatchtest.Feed)
	gated.ReadDispatchEvent = feed.Read
	// Pause before the fact transaction so the position fact can apply while intake waits.
	beforeLast, beforeLater := make(chan struct{}), make(chan struct{})
	applyLast, applyLater := make(chan struct{}), make(chan struct{})
	var prepared atomic.Int32
	gated.AckWait = testwait.Remaining(t)
	gated.PrepareRepository = func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
		var proceed <-chan struct{}
		switch prepared.Add(1) {
		case 3: // The public event and the first private event can apply without waiting.
			close(beforeLast)
			proceed = applyLast
		case 4:
			close(beforeLater)
			proceed = applyLater
		default:
			return issue, nil
		}
		select {
		case <-proceed:
			return issue, nil
		case <-ctx.Done():
			return issue, ctx.Err()
		}
	}
	consumers, err := intake.OpenConsumers(ctx, gate, pool, gated)
	if err != nil {
		t.Fatalf("OpenConsumers with %s's creates refused: %v", row.Name, err)
	}
	issue := heldIssueEnvelope(t)
	public := intake.GrantPublish(t, admin, heldIssueSubject, storedGrantEnvelope(t, feed, spec.Project+"-3", "dispatch-401", issue))
	first := intake.GrantPublish(t, admin, privateSubject, storedGrantEnvelope(t, feed, spec.Project+"-3", "dispatch-402", issue))
	last := intake.GrantPublish(t, admin, privateSubject, storedGrantEnvelope(t, feed, spec.Project+"-3", "dispatch-403", issue))
	gate.probeUnanswered.Store(true)
	read, cancel := context.WithTimeout(ctx, 4*time.Second)
	target, err := consumers.DispatchTarget(read)
	cancel()
	if tries := gate.probes.Load(); err != nil || target != int64(public.Sequence) || tries != 1 {
		t.Fatalf("DispatchTarget with %s unread = %d, %v after %d creates of the probe; want the public event's %d and one try",
			row.Name, target, err, tries, public.Sequence)
	}
	if got := intake.GrantLogLines(logs.String(), "level=WARN", "the reconcile target omits its filter", "consumer="+row.Name, "probe="+row.Probe, "project="+spec.Project); got != 1 {
		t.Fatalf("got %d warnings naming the filter omitted from the target, want one\n%s", got, logs)
	}
	behind, err := consumers.ReconcilePosition(ctx)
	if err != nil || !behind.Unread || behind.Reached(target) {
		t.Fatalf("ReconcilePosition = %+v, %v; want unread and behind target %d", behind, err, target)
	}
	engine, admission := holdBehind(t, pool, spec, "PRIV-901", target, behind)
	apply := func(id string, position intake.DispatchConsumerPosition) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", id, position, engine, admission); err != nil {
			t.Fatalf("apply the Dispatch position %+v as the daemon's hold poll does: %v", position, err)
		}
	}
	stop := intake.GrantRun(t, consumers, intake.GrantHandler(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.DispatchIssue); !ok {
			return intake.Result{}, fmt.Errorf("unexpected intake fact %T", fact)
		}
		return intake.Result{}, nil
	}))
	defer stop()
	intake.GrantAssertAcknowledged(t, stream, heldConsumerFor(t, table, heldIssueSubject).Name, public)
	if !slices.Contains(intake.GrantAppliedEvents(t, pool), "dispatch-401") {
		t.Fatal("the public event was acknowledged but not applied while the private filter was unread")
	}
	unreadPosition, err := consumers.DispatchPosition(ctx)
	if err != nil || !unreadPosition.Unread || unreadPosition.Reached(target) {
		t.Fatalf("DispatchPosition with %s unread and the public event applied = %+v, %v; want unread and not reached at %d",
			row.Name, unreadPosition, err, target)
	}
	apply("unread-held", unreadPosition)
	if !admission.Held() {
		t.Fatalf("the hold at %d released while %s is not open and its probe unanswered", target, row.Name)
	}
	if got := intake.GrantLogLines(logs.String(), "level=WARN", heldHoldWaits, "consumer="+row.Name, "probe="+row.Probe, "project="+spec.Project); got != 2 {
		t.Fatalf("%d warnings say the hold waits on %s and its probe %s, want one for each reading, the reconcile's and the poller's\n%s", got, row.Name, row.Probe, logs)
	}

	gate.probeUnanswered.Store(false)
	probed, err := consumers.DispatchPosition(ctx)
	if err != nil || probed.Unread || !probed.CatchUpPending || probed.Reached(target) {
		t.Fatalf("DispatchPosition with %s not open and its probe confirmed = %+v, %v; want catch-up pending at target %d",
			row.Name, probed, err, target)
	}
	apply("unread-probed", probed)
	if !admission.Held() || slices.Contains(intake.GrantAppliedEvents(t, pool), "dispatch-402") {
		t.Fatalf("held = %t with %s not open and its probe confirmed, applied %q; want the hold standing and the private event not applied",
			admission.Held(), row.Name, intake.GrantAppliedEvents(t, pool))
	}

	awaitFloor := func(sequence uint64) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("%s has acknowledged through %d", row.Name, sequence), func() bool {
			return intake.GrantConsumerInfo(t, stream, row.Name).AckFloor.Stream == sequence
		})
	}
	intake.GrantPublish(t, admin, privateSubject, storedGrantEnvelope(t, feed, spec.Project+"-3", "dispatch-404", issue))
	gate.createsRefused.Store(false)
	testwait.Receive(t, "the private event at the first confirmed sequence to reach preparation", beforeLast)
	awaitFloor(first.Sequence)
	catchingUp, err := consumers.DispatchPosition(ctx)
	if err != nil || catchingUp.AckFloorStream != int64(first.Sequence) || catchingUp.Reached(target) {
		t.Fatalf("DispatchPosition with %s open at %d, before the first confirmed sequence %d = %+v, %v; want not reached even past the public target %d",
			row.Name, first.Sequence, last.Sequence, catchingUp, err, target)
	}
	apply("unread-catching-up", catchingUp)
	if !admission.Held() {
		t.Fatalf("the hold released before %s acknowledged sequence %d", row.Name, last.Sequence)
	}

	close(applyLast)
	testwait.Receive(t, "the later private event to reach preparation", beforeLater)
	awaitFloor(last.Sequence)
	if got := intake.GrantAppliedEvents(t, pool); !slices.Contains(got, "dispatch-403") || slices.Contains(got, "dispatch-404") {
		t.Fatalf("applied events = %q; want the private event at the first confirmed sequence, but not the later event", got)
	}
	opened, err := consumers.DispatchPosition(ctx)
	if err != nil || !opened.Reached(target) {
		t.Fatalf("DispatchPosition at the first confirmed sequence %d = %+v, %v; want it to reach target %d with a later event still waiting", last.Sequence, opened, err, target)
	}
	apply("unread-opened", opened)
	if admission.Held() {
		t.Fatalf("admission still holds at %d once %s opened and applied the private event", target, row.Name)
	}
	close(applyLater)
	stop()
}

// heldIssueEnvelope is the existing issue fixture renamed to this test's private project.
func heldIssueEnvelope(t *testing.T) []byte {
	t.Helper()
	return []byte(strings.ReplaceAll(string(intake.GrantIssueEnvelope(t)), "CAPTURE", heldIntakeProject))
}

// The intake reads Dispatch facts back by their raw numeric event id, so a
// distinct fixture event needs both its stored row and its envelope identity.
func storedGrantEnvelope(t *testing.T, feed *dispatchtest.Feed, key, id string, data []byte) []byte {
	t.Helper()
	number, err := strconv.ParseInt(strings.TrimPrefix(id, "dispatch-"), 10, 64)
	if err != nil || number <= 0 || id != fmt.Sprintf("dispatch-%d", number) {
		t.Fatalf("fixture event id %q is not a Dispatch event id", id)
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatal(err)
	}
	event["id"] = json.RawMessage(strconv.FormatInt(number, 10))
	stored, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	feed.Store(key, number, stored)
	return intake.GrantEnvelope(t, id, "dispatch", string(stored))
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
