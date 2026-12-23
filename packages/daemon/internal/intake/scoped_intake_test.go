package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The scoped boot must open the existing durables, not skip their backlog. A
// missing GitHub durable must then recover with the same restricted credential.
//
//nolint:paralleltest // The probe and GitHub catch-up checks have short wall-clock bounds.
func TestScopedDaemonIntakePreservesBacklogAndStreamInfo(t *testing.T) {
	for _, scope := range []string{"*", "-"} {
		t.Run("broker scope "+scope, func(t *testing.T) {
			scopedDaemonIntakePreservesBacklog(t, scope)
		})
	}
}

func scopedDaemonIntakePreservesBacklog(t *testing.T, scope string) {
	t.Helper()
	ctx := testwait.Context(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.AckWait = 3 * time.Second
	hub := testnatscallout.Start(t, "daemon/-/"+scope+"="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	admin := hub.Admin(t)
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatal(err)
	}
	pool := migratedPool(t)
	recordPullRequest(t, pool, "LEGION-208", 42)
	projectSubject, projectData := capturedProjectEnvelope(t)
	var projectEnvelope envoyEnvelope
	if err := json.Unmarshal(projectData, &projectEnvelope); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
		return json.RawMessage(projectEnvelope.Payload), project == "ACME" && id == 5, nil
	}
	legacy, err := OpenConsumers(ctx, adminJS, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	legacy.Close()
	publish(t, adminJS, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	projectSent := publish(t, adminJS, projectSubject, projectData)
	publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"))
	checkSent := publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42.checks", capturedGitHubEnvelope(t, "checks.json"))
	wakeSent := publish(t, adminJS, legionWakeSubject, envelopeJSON(t, "scope-wake", "envoy",
		fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli())))

	const infoSubject = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	tap, err := admin.SubscribeSync(infoSubject)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tap.Unsubscribe() }()
	if err := admin.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RequestWithContext(ctx, infoSubject, []byte(`{"subjects_filter":">"}`)); err != nil {
		t.Fatal(err)
	}
	infoHasFilter := func() bool {
		t.Helper()
		msg, err := tap.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(msg.Data) == 0 {
			return false
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(msg.Data, &fields); err != nil {
			t.Fatal(err)
		}
		_, set := fields["subjects_filter"]
		return set
	}
	if !infoHasFilter() {
		t.Fatal("the stream-info control did not capture the request body")
	}

	file := daemonGrantTokenFile(t)
	spec.Scoped = true
	connect := func() *Consumers {
		t.Helper()
		conn, err := natsauth.ConnectService([]string{hub.URL()}, file, natsauth.ServiceTokenFileKey, t.Name(),
			nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)), natsauth.LogEvents(spec.Logger))
		if err != nil {
			t.Fatalf("connect scoped daemon: %v\n%s", err, hub.ServiceLog())
		}
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		c, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
		if err != nil {
			t.Fatalf("open scoped intake: %v\n%s", err, logs.String())
		}
		if err := c.SetRankProjects(ctx, []string{"ACME"}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	consumers := connect()
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target != int64(wakeSent.Sequence) {
		t.Fatalf("target = %d, %v; want %d", target, err, wakeSent.Sequence)
	}
	if caught, err := consumers.GitHubCaughtUp(ctx, target); err != nil || caught.CaughtUp {
		t.Fatalf("GitHub backlog = %+v, %v, want behind without a read error", caught, err)
	}
	if position, err := consumers.ReconcilePosition(ctx); err != nil || position.Idle {
		t.Fatalf("Dispatch position = %+v, %v, want pending backlog", position, err)
	}
	if point, err := consumers.StreamPoint(ctx); err != nil || point.Seq != wakeSent.Sequence {
		t.Fatalf("stream point = %+v, %v", point, err)
	}
	applied := make(chan string, 16)
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		applied <- fmt.Sprintf("%T", fact)
		return Result{}, nil
	})
	stop := runConsumers(t, consumers, handler)
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), projectSent)
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), checkSent)
	assertAcknowledgedThrough(t, stream, WakeConsumerName(spec.Project), wakeSent)
	want := map[string]bool{"intake.DispatchIssue": true, "intake.ProjectUpdated": true, "intake.PullRequestOpened": true, "intake.PullRequestChecks": true, "intake.ListenerWake": true}
	for range len(want) {
		kind := testwait.Receive(t, "the scoped daemon to apply a retained fact", applied)
		if !want[kind] {
			t.Fatalf("unexpected or duplicate fact %s", kind)
		}
		delete(want, kind)
	}
	if caught, err := consumers.GitHubCaughtUp(ctx, target); err != nil || !caught.CaughtUp {
		t.Fatalf("GitHub after acknowledgement = %+v, %v", caught, err)
	}
	if pos, err := consumers.ReconcilePosition(ctx); err != nil || !pos.Idle {
		t.Fatalf("idle Dispatch read = %+v, %v", pos, err)
	}
	stop()
	consumers.Close()
	consumers.js.Conn().Close()

	if err := stream.DeleteConsumer(ctx, githubConsumerName(spec.Project)); err != nil {
		t.Fatal(err)
	}
	githubLater := publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42", envelopeWithID(t,
		capturedGitHubEnvelope(t, "pr-opened.json"), "scoped-github-recovery"))
	recovered := connect()
	stopRecovery := runConsumers(t, recovered, handler)
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), githubLater)
	stopRecovery()
	recovered.Close()
	if got := testwait.Receive(t, "the recovered GitHub durable to apply its missed event", applied); got != "intake.PullRequestOpened" {
		t.Fatalf("recovery applied %s, want PullRequestOpened", got)
	}
	for range 5 { // scoped boot, target, stream point, recovery boot, and the missing durable's position read.
		if infoHasFilter() {
			t.Fatal("the scoped daemon put subjects_filter in its stream-info request")
		}
	}
	if text := daemonGrantRefusals(logs, hub, spec.Project); strings.TrimSpace(text) != "" {
		t.Fatalf("scoped daemon received permission errors:\n%s", text)
	}
}

func TestScopedDaemonFreshConnectionOpensOnlyItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, "CAPTURE"))
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatal(err)
	}
	const name = "legion-go-CAPTURE-github~0123456789abcdefghijkl"
	const otherGeneration = "legion-go-CAPTURE-github~0123456789abcdefghijkm"
	refusals := make(chan error, 4)
	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t), natsauth.ServiceTokenFileKey,
		natsauth.ConnectionName(GenerationConnection(name), "0123456789abcdef0123456789abcdef01234567"),
		nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refusals <- err }))
	if err != nil {
		t.Fatalf("connect a fresh generation: %v\n%s", err, hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	config := jetstream.ConsumerConfig{Durable: name, FilterSubject: "notifications.github.>", AckPolicy: jetstream.AckExplicitPolicy}
	consumer, err := js.CreateConsumer(ctx, notificationStream, config)
	if err != nil {
		t.Fatal(err)
	}
	publish(t, admin, "notifications.github.sjawhar.legion.pr.42", []byte("own generation's message"))
	msg, err := consumer.Next(jetstream.FetchContext(ctx))
	if err != nil || string(msg.Data()) != "own generation's message" {
		t.Fatalf("pull on the named fresh generation: %v, %v", msg, err)
	}
	if err := msg.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	config.Durable = otherGeneration
	if _, err := admin.CreateConsumer(ctx, notificationStream, config); err != nil {
		t.Fatal(err)
	}
	subject := "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS." + otherGeneration
	if err := conn.Publish(subject, nil); err != nil {
		t.Fatal(err)
	}
	denied := testwait.Receive(t, "permission refusal for another physical generation", refusals)
	if !strings.Contains(denied.Error(), subject) {
		t.Fatalf("wanted a refusal naming %s, got %v", subject, denied)
	}
}
