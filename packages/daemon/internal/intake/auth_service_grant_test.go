package intake

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const daemonGrantAccount = "system:serviceaccount:legion-example:legion-daemon"

var daemonGrantCalls = []daemonGrantCall{
	{"publish", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "none: the intake asks for the info of no stream",
		"TestTheIntakeLosesNoWorkWhileNATSRefusesTheStreamsInfo"},
	{"publish", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "Lag (GetMsg by sequence)",
		"TestTheConsumersRunUnderTheAuthServicesDaemonGrant"},
	{"publish", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>", "reopen, Lag, DispatchTarget, and Dispatch position",
		"TestTheConsumersRunUnderTheAuthServicesDaemonGrant"},
	{"publish", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>", "CreateConsumer, UpdateConsumer, and direct leader probes for Dispatch target and coverage",
		"TestTheConsumersRunUnderTheAuthServicesDaemonGrant"},
	{"publish", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>", "Consume",
		"TestTheConsumersRunUnderTheAuthServicesDaemonGrant"},
	{"publish", "$JS.ACK.ENVOY_NOTIFICATIONS.>", "Ack, NakWithDelay, InProgress",
		"TestTheConsumersRunUnderTheAuthServicesDaemonGrant"},
	{"publish", "notifications.envoy.github_rate.>", "the github_rate pass's stored publish (internal/daemon's rateEvents, githubrateevents.JetStreamPublish)",
		"internal/daemon's TestTheDaemonPublishesItsRateEventsUnderItsOwnGrant"},
	{"subscribe", "notifications.github.repository_cache", "watchRepositoryCache",
		"internal/daemon's TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken"},
	{"subscribe", "_INBOX.>", "every JetStream API reply",
		"natsauth's TestAServiceTokenConnectionIsAdmittedByTheAuthServiceAsTheDaemon, and TestTheConsumersRunUnderTheAuthServicesDaemonGrant"},
}

type daemonGrantCall struct{ direction, subject, call, test string }

func readDaemonGrantToken(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false, time.Time{}, time.Time{}, errors.New("no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false, time.Time{}, time.Time{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", false, time.Time{}, time.Time{}, fmt.Errorf("claims: %w", err)
	}
	return claims.Sub, false, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), nil
}

func daemonGrantTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	next := path + ".next"
	if err := os.WriteFile(next, []byte(testnkeys.ServiceToken(daemonGrantAccount, time.Now().Add(time.Hour))+"\n"), 0o644); err != nil {
		t.Fatalf("write the token beside its file: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("rename the token into its file: %v", err)
	}
	return path
}

func daemonGrantRefusals(logs *lockedBuffer, hub *testnatscallout.Hub, project string) string {
	earlierDelete := func(line string) bool {
		return slices.ContainsFunc(previousConsumerNames(project), func(name string) bool {
			return strings.Contains(line, consumerDeleteSubject(name))
		})
	}
	var lines []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "NATS refused the daemon a permission") && !earlierDelete(line) {
			lines = append(lines, line)
		}
	}
	for line := range strings.SplitSeq(hub.ServerLog(), "\n") {
		if (strings.Contains(line, "Publish Violation") || strings.Contains(line, "Subscription Violation")) && !earlierDelete(line) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func TestTheConsumersRunUnderTheAuthServicesDaemonGrant(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Daemon()
	for _, entry := range []struct {
		direction string
		subjects  []string
	}{{"publish", grant.Publish}, {"subscribe", grant.Subscribe}} {
		for _, subject := range entry.subjects {
			if !slices.ContainsFunc(daemonGrantCalls, func(row daemonGrantCall) bool {
				return row.direction == entry.direction && row.subject == subject
			}) {
				t.Errorf("natsgrant.Daemon() grants the %s of %s, which daemonGrantCalls does not map: name the call that needs it and the test that makes that call through the auth service",
					entry.direction, subject)
			}
		}
	}
	for _, denied := range slices.Concat(grant.PublishDeny, grant.SubscribeDeny) {
		t.Errorf("natsgrant.Daemon() denies %s, which daemonGrantCalls does not map: a deny is a call the daemon must not make, which no test here holds", denied)
	}
	for _, row := range daemonGrantCalls {
		t.Logf("the grant's %s of %s: %s, made through the auth service by %s", row.direction, row.subject, row.call, row.test)
	}

	ctx := context.Background()
	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, readDaemonGrantToken)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	file := daemonGrantTokenFile(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clocktest.New(time.Now())
	pool := migratedPool(t)
	refusals := func() string { return daemonGrantRefusals(logs, hub, spec.Project) }
	connect := func(which string) jetstream.JetStream {
		t.Helper()
		conn, err := natsauth.ConnectService([]string{hub.URL()}, file, natsauth.ServiceTokenFileKey, t.Name()+" "+which,
			nats.Timeout(10*time.Second), natsauth.LogEvents(spec.Logger), natsauth.ReconnectForever())
		if err != nil {
			t.Fatalf("connect the %s daemon through the auth service: %v\nthe auth service's log:\n%s", which, err, hub.ServiceLog())
		}
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatalf("open JetStream on the %s daemon's connection: %v", which, err)
		}
		return js
	}
	names := fixedNames(spec.Project)

	first := connect("first")
	if _, err := OpenConsumers(ctx, first, testpg.ForProject(pool), spec); err != nil {
		t.Fatalf("OpenConsumers under the auth service's daemon grant: %v\n%s", err, refusals())
	}
	for _, name := range names {
		if _, err := stream.Consumer(ctx, name); err != nil {
			t.Fatalf("the first OpenConsumers created no %s: %v\n%s", name, err, refusals())
		}
	}
	first.Conn().Close()

	consumers, err := OpenConsumers(ctx, connect("restarted"), testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers on a new connection, over the consumers the first made: %v\n%s", err, refusals())
	}

	dispatchSent := publish(t, admin, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	notice := expiredKeptNotice()
	keptSent := publishKeptNotice(t, admin, keptNoticeOn(t, notice, spec.Project), notice.id, []byte(notice.body))
	reportSent := publish(t, admin, "notifications.legion.CAPTURE.reports", []byte(`{"event_id":"a-take-receipt","source":"envoy","source_event_id":"a-take-receipt",`+
		`"source_dedupe_key":"legion-outbox:1:1798800000000000","topic":"notifications.legion.CAPTURE.reports","dedupe_key":"envoy.receipt.legion-capture-capture-3-implementer.m1",`+
		`"issued_at":1798800000000,"payload_summary":"Session s took a message that you published to the role.","payload":"text","trace_id":"t"}`))
	wake := func(subject string) *jetstream.PubAck {
		return publish(t, admin, subject, envelopeJSON(t, "wake-on-"+subject, "envoy",
			fmt.Sprintf(`{"kind":%q,"session":"session-grant","at":%d}`, ListenerWakeAgent, time.Now().UnixMilli())))
	}
	wakeSent, privateSent, ownSent := wake(legionWakeSubject), wake("private.CAPTURE.notifications.legion.wake"), wake("notifications.legion.capture.wake")
	for _, name := range names {
		awaitWaiting(t, stream, name, 1)
	}
	lags := consumers.Lag(ctx)
	if got := lagNames(lags); !slices.Equal(got, names) {
		t.Fatalf("Lag read %v, want %v", got, names)
	}
	for _, lag := range lags {
		first, unavailable := lag.Name == names[0], OldestNotHeld
		if first {
			unavailable = ""
		}
		if lag.Waiting != 1 || lag.OldestAt.IsZero() == first || lag.Unavailable != unavailable {
			t.Errorf("the lag of %s under the auth service's daemon grant = %+v, want its one event waiting, with its time for %s, whose event is the stream's first, and %q for the others\n%s",
				lag.Name, lag, names[0], OldestNotHeld, refusals())
		}
	}
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target.sequence != int64(dispatchSent.Sequence) {
		t.Fatalf("DispatchTarget = %s, %v; want the Dispatch event's sequence, %d\n%s", target, err, dispatchSent.Sequence, refusals())
	}
	if behind, err := consumers.DispatchPosition(ctx, target); err != nil || behind.Reached(target) {
		t.Fatalf("DispatchPosition with the Dispatch event waiting = %+v, %v; want it short of %s\n%s", behind, err, target, refusals())
	}
	if behind, err := consumers.ReconcilePosition(ctx, target); err != nil || behind.Reached(target) {
		t.Fatalf("ReconcilePosition with the Dispatch event waiting = %+v, %v; want it short of %s\n%s", behind, err, target, refusals())
	}

	var calls atomic.Int32
	stop := runConsumers(t, consumers, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		if calls.Add(1) == 1 {
			return Result{}, errors.New("fail the first fact, so its consumer naks it")
		}
		return Result{}, nil
	}))
	defer stop()
	testwait.Eventually(t, "the consumers naking the first fact and applying every fact", func() bool { return calls.Load() >= 7 })
	for i, sent := range []*jetstream.PubAck{dispatchSent, wakeSent, keptSent, reportSent, privateSent, ownSent} {
		assertAcknowledgedThrough(t, stream, names[i], sent)
	}

	quietTarget := BarrierAt(target.source, int64(ownSent.Sequence))
	caught, err := consumers.DispatchPosition(ctx, quietTarget)
	if err != nil || caught.AckFloorStream != int64(dispatchSent.Sequence) || !caught.Reached(quietTarget) || caught.Reached(after(quietTarget, 1)) {
		t.Errorf("DispatchPosition after acknowledgement = %+v, %v; want coverage through %s with ack floor %d\n%s",
			caught, err, quietTarget, dispatchSent.Sequence, refusals())
	}
	if reconciled, err := consumers.ReconcilePosition(ctx, quietTarget); err != nil || !reconciled.Reached(quietTarget) {
		t.Errorf("ReconcilePosition after acknowledgement = %+v, %v; want coverage through %s\n%s", reconciled, err, quietTarget, refusals())
	}
	if lines := refusals(); lines != "" {
		t.Fatalf("the daemon's connection was refused a permission under the auth service's daemon grant:\n%s", lines)
	}
	if strings.Contains(logs.String(), "could not be read") {
		t.Fatalf("a read of the stream's store went unanswered under the auth service's daemon grant:\n%s", logs.String())
	}
}
