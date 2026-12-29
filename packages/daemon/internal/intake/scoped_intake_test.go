<<<<<<< conflict 1 of 1
%%%%%%% diff from: munuwmuv 3503f5d0, rtrrnymk 517786ed
\\\\\\\        to: wxlkvwxt 75223ff3 "merge: main with #15350, which acts on each answer of the role service"
+package intake
+
+import (
+	"context"
+	"encoding/json"
+	"errors"
+	"fmt"
+	"slices"
+	"strings"
+	"sync/atomic"
+	"testing"
+	"time"
+
+	"github.com/jackc/pgx/v5"
+	"github.com/nats-io/nats.go"
+	"github.com/nats-io/nats.go/jetstream"
+
+	"github.com/sjawhar/envoy/consumernames"
+	"github.com/sjawhar/envoy/natsgrant"
+	"github.com/sjawhar/envoy/testnatscallout"
+	"github.com/sjawhar/legion/daemon/internal/natsauth"
+	"github.com/sjawhar/legion/daemon/internal/testnats"
+	"github.com/sjawhar/legion/daemon/internal/testpg"
+	"github.com/sjawhar/legion/daemon/internal/testwait"
+)
+
+// The scoped boot must open the existing durables, not skip their backlog. A
+// missing GitHub durable must then recover with the same restricted credential.
+//
+//nolint:paralleltest // The probe and GitHub catch-up checks have short wall-clock bounds.
+func TestScopedDaemonIntakePreservesBacklogAndStreamInfo(t *testing.T) {
+	for _, scope := range []string{"*", "-"} {
+		t.Run("broker scope "+scope, func(t *testing.T) {
+			scopedDaemonIntakePreservesBacklog(t, scope)
+		})
+	}
+}
+
+func scopedDaemonIntakePreservesBacklog(t *testing.T, scope string) {
+	t.Helper()
+	ctx := testwait.Context(t)
+	logs := &lockedBuffer{}
+	spec := consumerSpec(logs)
+	spec.AckWait = 3 * time.Second
+	hub := testnatscallout.Start(t, "daemon/-/"+scope+"="+daemonGrantAccount, readDaemonGrantToken,
+		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
+	admin := hub.Admin(t)
+	adminJS, err := jetstream.New(admin)
+	if err != nil {
+		t.Fatal(err)
+	}
+	stream, err := adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
+	if err != nil {
+		t.Fatal(err)
+	}
+	pool := migratedPool(t)
+	recordPullRequest(t, pool, "LEGION-208", 42)
+	projectSubject, projectData := capturedProjectEnvelope(t)
+	var projectEnvelope envoyEnvelope
+	if err := json.Unmarshal(projectData, &projectEnvelope); err != nil {
+		t.Fatal(err)
+	}
+	spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
+		return json.RawMessage(projectEnvelope.Payload), project == "ACME" && id == 5, nil
+	}
+	legacy, err := OpenConsumers(ctx, adminJS, testpg.ForProject(pool), spec)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if err := legacy.SetRankProjects(ctx, []string{"ACME"}); err != nil {
+		t.Fatal(err)
+	}
+	legacy.Close()
+	projectSent := publish(t, adminJS, projectSubject, projectData)
+	oldDispatch, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
+	if err != nil {
+		t.Fatal(err)
+	}
+	outstanding, err := oldDispatch.Next(jetstream.FetchContext(ctx))
+	if err != nil || outstanding.Subject() != projectSubject {
+		t.Fatalf("old Dispatch consumer did not receive rank: %v, %v", outstanding, err)
+	}
+	if err := outstanding.Nak(); err != nil {
+		t.Fatal(err)
+	}
+	stored, err := stream.GetMsg(ctx, projectSent.Sequence)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if _, err := pool.Exec(ctx, `insert into intake_failures
+		(project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at, deliveries, stream_created)
+		values ($1, $2, $3, $4, $5, $6, now(), now(), 1, $7)`,
+		spec.Project, dispatchConsumerName(spec.Project), []byte(projectSubject), int64(projectSent.Sequence),
+		stored.Time.Truncate(time.Microsecond), projectData, stream.CachedInfo().Created.Truncate(time.Microsecond)); err != nil {
+		t.Fatal(err)
+	}
+	publish(t, adminJS, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
+	issueSent := publish(t, adminJS, "notifications.dispatch.issue.ACME-5768.issue.updated",
+		readTestdata(t, "testdata/dispatch/issue-updated-link-own-repository.json"))
+	publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"))
+	checkSent := publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42.checks", capturedGitHubEnvelope(t, "checks.json"))
+	wakeSent := publish(t, adminJS, legionWakeSubject, envelopeJSON(t, "scope-wake", "envoy",
+		fmt.Sprintf(`{"kind":%q,"session":"ses_scope_wake","at":%d}`, ListenerWakeAgent, time.Now().UnixMilli())))
+	notice := expiredKeptNotice()
+	noticeSent := publishKeptNotice(t, adminJS, keptNoticeOn(t, notice, spec.Project), notice.id, []byte(notice.body))
+	publishKeptNotice(t, adminJS, notice.subject, "a-stored-notice-of-another-project", []byte(notice.body))
+	foreignSent := publish(t, adminJS, "private.ACME.notifications.dispatch.issue.ACME-5768.issue.updated",
+		readTestdata(t, "testdata/dispatch/issue-updated-link-own-repository.json"))
+
+	const infoSubject = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
+	tap, err := admin.SubscribeSync(infoSubject)
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer func() { _ = tap.Unsubscribe() }()
+	if err := admin.FlushWithContext(ctx); err != nil {
+		t.Fatal(err)
+	}
+	if _, err := admin.RequestWithContext(ctx, infoSubject, []byte(`{"subjects_filter":">"}`)); err != nil {
+		t.Fatal(err)
+	}
+	infoHasFilter := func() bool {
+		t.Helper()
+		msg, err := tap.NextMsgWithContext(ctx)
+		if err != nil {
+			t.Fatal(err)
+		}
+		if len(msg.Data) == 0 {
+			return false
+		}
+		var fields map[string]json.RawMessage
+		if err := json.Unmarshal(msg.Data, &fields); err != nil {
+			t.Fatal(err)
+		}
+		_, set := fields["subjects_filter"]
+		return set
+	}
+	if !infoHasFilter() {
+		t.Fatal("the stream-info control did not capture the request body")
+	}
+
+	file := daemonGrantTokenFile(t)
+	spec.Scoped = true
+	spec.RankWatch = func(key string, _ []string) bool { return key == "ACME-5768" }
+	connect := func() *Consumers {
+		t.Helper()
+		conn, err := natsauth.ConnectService([]string{hub.URL()}, file, natsauth.ServiceTokenFileKey, t.Name(),
+			nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)), natsauth.LogEvents(spec.Logger))
+		if err != nil {
+			t.Fatalf("connect scoped daemon: %v\n%s", err, hub.ServiceLog())
+		}
+		t.Cleanup(conn.Close)
+		js, err := jetstream.New(conn)
+		if err != nil {
+			t.Fatal(err)
+		}
+		c, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
+		if err != nil {
+			t.Fatalf("open scoped intake: %v\n%s", err, logs.String())
+		}
+		if err := c.SetRankProjects(ctx, []string{"ACME"}); err != nil {
+			t.Fatal(err)
+		}
+		return c
+	}
+	consumers := connect()
+	kept, err := stream.Consumer(ctx, keptConsumerName(spec.Project))
+	if err != nil {
+		t.Fatal(err)
+	}
+	if got := kept.CachedInfo().Config.FilterSubject; got != keptNoticeFilter(spec.Project) {
+		t.Fatalf("the scoped daemon's stored notices consumer filters %q, want its own project's %q", got, keptNoticeFilter(spec.Project))
+	}
+	const rankDurable = "legion-go-CAPTURE-project"
+	if _, found := intakeRecordOf(t, pool, rankDurable, projectSent.Sequence); !found {
+		t.Fatal("the saved failure did not move to the rank durable")
+	}
+	target, err := consumers.DispatchTarget(ctx)
+	if err != nil || target != int64(issueSent.Sequence) {
+		t.Fatalf("target = %d, %v; want %d, the last message on the Dispatch filters: the GitHub, wake and stored notice messages and the other project's private one after it (through %d) are on none of them",
+			target, err, issueSent.Sequence, foreignSent.Sequence)
+	}
+	point, err := consumers.StreamPoint(ctx)
+	if err != nil || point.Seq != foreignSent.Sequence {
+		t.Fatalf("stream point = %+v, %v; want sequence %d", point, err, foreignSent.Sequence)
+	}
+	if caught, err := consumers.GitHubCaughtUp(ctx, int64(point.Seq)); err != nil || caught.CaughtUp {
+		t.Fatalf("GitHub backlog = %+v, %v, want behind without a read error", caught, err)
+	}
+	if position, err := consumers.ReconcilePosition(ctx); err != nil || position.Idle {
+		t.Fatalf("Dispatch position = %+v, %v, want pending backlog", position, err)
+	}
+	waiting := 0
+	for _, lag := range consumers.Lag(ctx) {
+		if lag.Waiting == 0 {
+			continue
+		}
+		waiting++
+		if !lag.OldestAt.IsZero() || lag.Unavailable != OldestNotHeld {
+			t.Fatalf("lag before the first delivery = %+v, want no age and %q", lag, OldestNotHeld)
+		}
+	}
+	if waiting != 5 {
+		t.Fatalf("control: %d consumers have messages waiting, want the issue, rank, GitHub, wake and stored notice ones", waiting)
+	}
+	if strings.Contains(logs.String(), "$JS.API.STREAM.MSG.GET") {
+		t.Fatalf("the scoped daemon asked for a stored message, which its grant does not hold:\n%s", logs.String())
+	}
+	applied := make(chan string, 16)
+	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
+		applied <- fmt.Sprintf("%T", fact)
+		return Result{}, nil
+	})
+	stop := runConsumers(t, consumers, handler)
+	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), issueSent)
+	assertAcknowledgedThrough(t, stream, "legion-go-CAPTURE-project", projectSent)
+	if _, found := intakeRecordOf(t, pool, rankDurable, projectSent.Sequence); found {
+		t.Fatal("successful rank delivery did not clear its migrated failure")
+	}
+	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), checkSent)
+	assertAcknowledgedThrough(t, stream, WakeConsumerName(spec.Project), wakeSent)
+	assertAcknowledgedThrough(t, stream, keptConsumerName(spec.Project), noticeSent)
+	privateWake := publish(t, adminJS, "private.CAPTURE.notifications.legion.wake", envelopeJSON(t, "private-scope-wake", "envoy",
+		fmt.Sprintf(`{"kind":%q,"session":"ses_private_scope_wake","at":%d}`, ListenerWakeAgent, time.Now().UnixMilli())))
+	assertAcknowledgedThrough(t, stream, "legion-go-CAPTURE-private-wake", privateWake)
+	want := map[string]int{"intake.DispatchIssue": 1, "intake.ForeignIssue": 1, "intake.ProjectUpdated": 1, "intake.PullRequestOpened": 1, "intake.PullRequestChecks": 1, "intake.ListenerWake": 2, "intake.KeptNotice": 1}
+	for range 8 {
+		kind := testwait.Receive(t, "the scoped daemon to apply a retained fact", applied)
+		if want[kind] == 0 {
+			t.Fatalf("unexpected or duplicate fact %s", kind)
+		}
+		want[kind]--
+	}
+	if caught, err := consumers.GitHubCaughtUp(ctx, int64(point.Seq)); err != nil || !caught.CaughtUp {
+		t.Fatalf("GitHub after acknowledgement = %+v, %v", caught, err)
+	}
+	if pos, err := consumers.ReconcilePosition(ctx); err != nil || !pos.Idle {
+		t.Fatalf("idle Dispatch read = %+v, %v", pos, err)
+	}
+	stop()
+	select {
+	case repeated := <-applied:
+		t.Fatalf("intake applied an extra fact after migration: %s", repeated)
+	default:
+	}
+	consumers.Close()
+	consumers.js.Conn().Close()
+
+	if err := stream.DeleteConsumer(ctx, githubConsumerName(spec.Project)); err != nil {
+		t.Fatal(err)
+	}
+	githubLater := publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42", envelopeWithID(t,
+		capturedGitHubEnvelope(t, "pr-opened.json"), "scoped-github-recovery"))
+	recovered := connect()
+	stopRecovery := runConsumers(t, recovered, handler)
+	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), githubLater)
+	stopRecovery()
+	recovered.Close()
+	if got := testwait.Receive(t, "the recovered GitHub durable to apply its missed event", applied); got != "intake.PullRequestOpened" {
+		t.Fatalf("recovery applied %s, want PullRequestOpened", got)
+	}
+	for range 4 {
+		if infoHasFilter() {
+			t.Fatal("the scoped daemon put subjects_filter in its stream-info request")
+		}
+	}
+	if text := daemonGrantRefusals(logs, hub, spec.Project); strings.TrimSpace(text) != "" {
+		t.Fatalf("scoped daemon received permission errors:\n%s", text)
+	}
+}
+
+// Interest retention discards a stored event as soon as its last consumer
+// loses interest. Both controls exercise that same server behavior.
+func TestScopedDaemonRankHandoffSurvivesRestart(t *testing.T) {
+	t.Parallel()
+	for _, mode := range []string{"restart after rank creation", "convert first loses rank", "delete first loses rank"} {
+		t.Run(mode, func(t *testing.T) {
+			ctx := testwait.Context(t)
+			spec := consumerSpec(&lockedBuffer{})
+			hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
+				testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
+			admin, err := jetstream.New(hub.Admin(t))
+			if err != nil {
+				t.Fatal(err)
+			}
+			stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream,
+				Subjects: []string{"notifications.>", "private.*.notifications.>"}, Retention: jetstream.InterestPolicy})
+			if err != nil {
+				t.Fatal(err)
+			}
+			pool := testpg.ForProject(migratedPool(t))
+			const dispatch = "legion-go-CAPTURE-dispatch"
+			const rank = "legion-go-CAPTURE-project"
+			const rankSubject = "notifications.dispatch.project.ACME.project.updated"
+			const issueSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
+			oldConfig := dispatchConsumerConfig(spec, []string{"ACME"})
+			old, err := stream.CreateConsumer(ctx, oldConfig)
+			if err != nil {
+				t.Fatal(err)
+			}
+			ackOne := func(consumer jetstream.Consumer, seq uint64) {
+				t.Helper()
+				m, err := consumer.Next(jetstream.FetchContext(ctx))
+				if err != nil {
+					t.Fatal(err)
+				}
+				metadata, err := m.Metadata()
+				if err != nil || metadata.Sequence.Stream != seq {
+					t.Fatalf("received %v, %v; want stream sequence %d", metadata, err, seq)
+				}
+				if err := m.DoubleAck(ctx); err != nil {
+					t.Fatal(err)
+				}
+			}
+			before := publish(t, admin, rankSubject, []byte("already acknowledged rank"))
+			ackOne(old, before.Sequence)
+			pending := publish(t, admin, rankSubject, []byte("unacknowledged rank"))
+			issue := publish(t, admin, issueSubject, []byte("unacknowledged issue"))
+			if _, err := stream.GetMsg(ctx, pending.Sequence); err != nil {
+				t.Fatalf("rank event was not stored before the control: %v", err)
+			}
+			switch mode {
+			case "convert first loses rank":
+				oldConfig.FilterSubject, oldConfig.FilterSubjects = "notifications.dispatch.issue.>", nil
+				_, err = stream.UpdateConsumer(ctx, oldConfig)
+			case "delete first loses rank":
+				err = stream.DeleteConsumer(ctx, dispatch)
+			}
+			if err != nil {
+				t.Fatal(err)
+			}
+			if mode != "restart after rank creation" {
+				testwait.Eventually(t, "rank event lost before replacement opens", func() bool {
+					_, err := stream.GetMsg(ctx, pending.Sequence)
+					return errors.Is(err, jetstream.ErrMsgNotFound)
+				})
+				return
+			}
+			spec.Scoped = true
+			connect := func() jetstream.JetStream {
+				t.Helper()
+				conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t),
+					natsauth.ServiceTokenFileKey, t.Name(), nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
+				if err != nil {
+					t.Fatalf("connect scoped daemon: %v\n%s", err, hub.ServiceLog())
+				}
+				t.Cleanup(conn.Close)
+				js, err := jetstream.New(conn)
+				if err != nil {
+					t.Fatal(err)
+				}
+				return js
+			}
+			if mode == "restart after rank creation" {
+				first := connect()
+				_, err := OpenConsumers(ctx, cutMigration{JetStream: first, dispatch: dispatch}, pool, spec)
+				if !errors.Is(err, errMigrationInterrupted) {
+					t.Fatalf("first boot reached no interruption before narrowing Dispatch: %v", err)
+				}
+				first.Conn().Close()
+				if got := consumerInfo(t, stream, rank).Config.OptStartSeq; got != before.Sequence+1 {
+					t.Fatalf("rank starts at %d, want %d", got, before.Sequence+1)
+				}
+			}
+			resumed, err := OpenConsumers(ctx, connect(), pool, spec)
+			if err != nil {
+				t.Fatal(err)
+			}
+			defer resumed.Close()
+			rankConsumer, err := stream.Consumer(ctx, rank)
+			if err != nil {
+				t.Fatal(err)
+			}
+			ackOne(rankConsumer, pending.Sequence)
+			ackOne(old, issue.Sequence)
+			if got := consumerInfo(t, stream, rank); got.Delivered.Consumer != 1 || got.NumPending != 0 || got.NumAckPending != 0 {
+				t.Fatalf("rank durable repeated or left work behind: %+v", got)
+			}
+			if got := consumerInfo(t, stream, dispatch); got.Delivered.Consumer != 2 || got.NumPending != 0 || got.NumAckPending != 0 {
+				t.Fatalf("Dispatch durable repeated or left work behind: %+v", got)
+			}
+		})
+	}
+}
+
+var errMigrationInterrupted = errors.New("boot interrupted before updating Dispatch")
+
+type cutMigration struct {
+	jetstream.JetStream
+	dispatch string
+}
+
+func (cut cutMigration) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
+	stream, err := cut.JetStream.Stream(ctx, name)
+	if err != nil {
+		return nil, err
+	}
+	return cutMigrationStream{Stream: stream, dispatch: cut.dispatch}, nil
+}
+
+type cutMigrationStream struct {
+	jetstream.Stream
+	dispatch string
+}
+
+func (cut cutMigrationStream) UpdateConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
+	if config.Durable == cut.dispatch {
+		return nil, errMigrationInterrupted
+	}
+	return cut.Stream.UpdateConsumer(ctx, config)
+}
+
+type cutScopedNaming struct{ consumerNaming }
+
+func (cut cutScopedNaming) open(ctx context.Context, config jetstream.ConsumerConfig, checkExistingGap bool) (jetstream.Consumer, error) {
+	if config.Durable == "legion-go-CAPTURE-dispatch" {
+		return nil, errMigrationInterrupted
+	}
+	return cut.consumerNaming.open(ctx, config, checkExistingGap)
+}
+
+func TestScopedDaemonFreshRankStartsAtTheLiveDispatchFloor(t *testing.T) {
+	t.Parallel()
+	ctx := testwait.Context(t)
+	pool := migratedPool(t)
+	cutover(t, pool, consumernames.CutoverDone)
+	js, stream, _ := freshJetStream(t)
+	spec := freshSpec(t, &lockedBuffer{}, js)
+	old := openIntake(t, js, pool, spec)
+	if err := old.SetRankProjects(ctx, []string{"ACME"}); err != nil {
+		t.Fatal(err)
+	}
+	dispatchName := currentName(t, pool, "legion-go-CAPTURE-dispatch")
+	dispatch, err := stream.Consumer(ctx, dispatchName)
+	if err != nil {
+		t.Fatal(err)
+	}
+	const subject = "notifications.dispatch.project.ACME.project.updated"
+	through := publish(t, js, subject, []byte("already acknowledged"))
+	msg, err := dispatch.Next(jetstream.FetchContext(ctx))
+	if err != nil {
+		t.Fatal(err)
+	}
+	if err := msg.DoubleAck(ctx); err != nil {
+		t.Fatal(err)
+	}
+	old.Close()
+	pending := publish(t, js, subject, []byte("pending at migration"))
+	spec.Scoped = true
+	remade := &remadeFailures{}
+	scoped, names, err := openConsumerNaming(ctx, js, testpg.ForProject(pool), spec, remade, "legion-go-CAPTURE-dispatch")
+	if err != nil {
+		t.Fatal(err)
+	}
+	cut := &Consumers{spec: spec, pool: testpg.ForProject(pool), js: js, stream: scoped,
+		names: cutScopedNaming{names}, remade: remade, created: scoped.CachedInfo().Created}
+	err = cut.openScoped(ctx)
+	cut.Close()
+	if !errors.Is(err, errMigrationInterrupted) {
+		t.Fatalf("fresh split did not reach the interruption before narrowing Dispatch: %v", err)
+	}
+	const logical = "legion-go-CAPTURE-project"
+	rank := currentName(t, pool, logical)
+	next := openIntake(t, js, pool, spec)
+	defer next.Close()
+	if got := currentName(t, pool, logical); got != rank {
+		t.Fatalf("restarting the split replaced rank consumer %s with %s", rank, got)
+	}
+	info := consumerInfo(t, stream, rank)
+	saved := selectionOf(t, pool, logical).Start
+	if info.Config.OptStartSeq != through.Sequence+1 || saved != through.Sequence+1 {
+		t.Fatalf("rank must start at %d, got consumer start %d and record start %d", through.Sequence+1, info.Config.OptStartSeq, saved)
+	}
+	if got := currentName(t, pool, "legion-go-CAPTURE-dispatch"); got != dispatchName {
+		t.Fatalf("Dispatch generation changed from %s to %s during the split", dispatchName, got)
+	}
+	rankConsumer, err := stream.Consumer(ctx, rank)
+	if err != nil {
+		t.Fatal(err)
+	}
+	msg, err = rankConsumer.Next(jetstream.FetchContext(ctx))
+	if err != nil {
+		t.Fatal(err)
+	}
+	meta, err := msg.Metadata()
+	if err != nil || meta.Sequence.Stream != pending.Sequence {
+		t.Fatalf("rank got %v, %v; want first pending sequence %d", meta, err, pending.Sequence)
+	}
+	if err := msg.DoubleAck(ctx); err != nil {
+		t.Fatal(err)
+	}
+	next.Close()
+	if err := stream.DeleteConsumer(ctx, dispatchName); err != nil {
+		t.Fatal(err)
+	}
+	recovered := openIntake(t, js, pool, spec)
+	defer recovered.Close()
+	if got := currentName(t, pool, logical); got != rank {
+		t.Fatalf("the missing Dispatch generation moved the surviving rank generation: %s, want %s", got, rank)
+	}
+	if got := currentName(t, pool, "legion-go-CAPTURE-dispatch"); got == dispatchName {
+		t.Fatalf("the missing Dispatch generation %s was not replaced", got)
+	}
+}
+
+func TestScopedDaemonFreshConnectionOpensOnlyItsGeneration(t *testing.T) {
+	t.Parallel()
+	ctx := testwait.Context(t)
+	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
+		testnatscallout.DaemonProjects(daemonGrantAccount, "CAPTURE"))
+	admin, err := jetstream.New(hub.Admin(t))
+	if err != nil {
+		t.Fatal(err)
+	}
+	if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}}); err != nil {
+		t.Fatal(err)
+	}
+	const name = "legion-go-CAPTURE-github~0123456789abcdefghijkl"
+	const otherGeneration = "legion-go-CAPTURE-github~0123456789abcdefghijkm"
+	refusals := make(chan error, 4)
+	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t), natsauth.ServiceTokenFileKey,
+		natsauth.ConnectionName(GenerationConnection(name), "0123456789abcdef0123456789abcdef01234567"),
+		nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)),
+		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refusals <- err }))
+	if err != nil {
+		t.Fatalf("connect a fresh generation: %v\n%s", err, hub.ServiceLog())
+	}
+	t.Cleanup(conn.Close)
+	js, err := jetstream.New(conn)
+	if err != nil {
+		t.Fatal(err)
+	}
+	config := jetstream.ConsumerConfig{Durable: name, FilterSubject: "notifications.github.>", AckPolicy: jetstream.AckExplicitPolicy}
+	consumer, err := js.CreateConsumer(ctx, notificationStream, config)
+	if err != nil {
+		t.Fatal(err)
+	}
+	publish(t, admin, "notifications.github.sjawhar.legion.pr.42", []byte("own generation's message"))
+	msg, err := consumer.Next(jetstream.FetchContext(ctx))
+	if err != nil || string(msg.Data()) != "own generation's message" {
+		t.Fatalf("pull on the named fresh generation: %v, %v", msg, err)
+	}
+	if err := msg.DoubleAck(ctx); err != nil {
+		t.Fatal(err)
+	}
+	config.Durable = otherGeneration
+	if _, err := admin.CreateConsumer(ctx, notificationStream, config); err != nil {
+		t.Fatal(err)
+	}
+	subject := "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS." + otherGeneration
+	if err := conn.Publish(subject, nil); err != nil {
+		t.Fatal(err)
+	}
+	denied := testwait.Receive(t, "permission refusal for another physical generation", refusals)
+	if !strings.Contains(denied.Error(), subject) {
+		t.Fatalf("wanted a refusal naming %s, got %v", subject, denied)
+	}
+}
+
+func TestScopedDispatchDeliveryUsesTheLegacyInterests(t *testing.T) {
+	t.Parallel()
+	ctx := t.Context()
+	c := &Consumers{spec: ConsumerSpec{Project: "ACME", Scoped: true}}
+	for _, test := range []struct {
+		name     string
+		rank     []string
+		wantPeer bool
+	}{{"follow peer", []string{"PEER"}, true}, {"stop following peer", nil, false}} {
+		t.Run(test.name, func(t *testing.T) {
+			if err := c.SetRankProjects(ctx, test.rank); err != nil {
+				t.Fatal(err)
+			}
+			for _, event := range []struct {
+				subject string
+				want    bool
+			}{
+				{"notifications.dispatch.issue.ACME-1.issue.updated", true},
+				{"notifications.dispatch.project.ACME.project.updated", true},
+				{"notifications.dispatch.project.PEER.project.updated", test.wantPeer},
+				{"notifications.dispatch.project.PEER.project.access_changed", test.wantPeer},
+				{"private.ACME.notifications.dispatch.project.ACME.project.updated", true},
+				{"notifications.dispatch.project.ACME", false},
+				{"notifications.dispatch.project.ACME.project.invalid", false},
+				{"notifications.dispatch.project.PEER.project.updated.extra", false},
+			} {
+				if _, got := c.deliveryScope(event.subject); got != event.want {
+					t.Errorf("deliver %q = %t, want %t", event.subject, got, event.want)
+				}
+			}
+		})
+	}
+}
+
+func TestScopedDaemonPrivateLanesStartAfterTheirLegacyFloors(t *testing.T) {
+	t.Parallel()
+	ctx := testwait.Context(t)
+	spec := consumerSpec(&lockedBuffer{})
+	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
+		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
+	admin, err := jetstream.New(hub.Admin(t))
+	if err != nil {
+		t.Fatal(err)
+	}
+	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{
+		Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"},
+		Retention: jetstream.LimitsPolicy,
+	})
+	if err != nil {
+		t.Fatal(err)
+	}
+	old, err := stream.CreateConsumer(ctx, dispatchConsumerConfig(spec, []string{spec.Project}))
+	if err != nil {
+		t.Fatal(err)
+	}
+	oldWake, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
+		Durable: WakeConsumerName(spec.Project), FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy,
+	})
+	if err != nil {
+		t.Fatal(err)
+	}
+	rows := []struct{ name, subject string }{
+		{"legion-go-CAPTURE-private-dispatch", "private.CAPTURE.notifications.dispatch.issue.CAPTURE-3.issue.updated"},
+		{"legion-go-CAPTURE-private-project", "private.CAPTURE.notifications.dispatch.project.CAPTURE.project.updated"},
+		{"legion-go-CAPTURE-private-wake", "private.CAPTURE.notifications.legion.wake"},
+	}
+	for _, row := range rows {
+		publish(t, admin, row.subject, []byte("before the floor"))
+	}
+	ackFloor := func(consumer jetstream.Consumer, name string, seq uint64) {
+		t.Helper()
+		msg, err := consumer.Next(jetstream.FetchContext(ctx))
+		if err != nil {
+			t.Fatal(err)
+		}
+		if err := msg.DoubleAck(ctx); err != nil {
+			t.Fatal(err)
+		}
+		if info := consumerInfo(t, stream, name); info.AckFloor.Stream != seq {
+			t.Fatalf("%s floor = %d, want %d", name, info.AckFloor.Stream, seq)
+		}
+	}
+	wake := publish(t, admin, legionWakeSubject, []byte("prior shared wake"))
+	ackFloor(oldWake, WakeConsumerName(spec.Project), wake.Sequence)
+	privateWake := publish(t, admin, rows[2].subject, []byte("above wake floor but below Dispatch floor"))
+	public := publish(t, admin, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte("prior public issue"))
+	ackFloor(old, dispatchConsumerName(spec.Project), public.Sequence)
+	after := make([]uint64, len(rows))
+	after[2] = privateWake.Sequence
+	for i, row := range rows[:2] {
+		after[i] = publish(t, admin, row.subject, []byte("after the floor")).Sequence
+	}
+	spec.Scoped = true
+	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t),
+		natsauth.ServiceTokenFileKey, t.Name(), nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
+	if err != nil {
+		t.Fatal(err)
+	}
+	t.Cleanup(conn.Close)
+	scoped, err := jetstream.New(conn)
+	if err != nil {
+		t.Fatal(err)
+	}
+	opened, err := OpenConsumers(ctx, scoped, testpg.ForProject(migratedPool(t)), spec)
+	if err != nil {
+		t.Fatal(err)
+	}
+	t.Cleanup(opened.Close)
+	for i, row := range rows {
+		t.Run(row.name, func(t *testing.T) {
+			if _, err := stream.GetMsg(ctx, after[i]); err != nil {
+				t.Fatalf("the stream did not retain the fixture: %v", err)
+			}
+			lane, err := scoped.Consumer(ctx, notificationStream, row.name)
+			if err != nil {
+				t.Fatal(err)
+			}
+			msg, err := lane.Next(jetstream.FetchMaxWait(3 * time.Second))
+			if err != nil {
+				t.Fatalf("the lane skipped retained sequence %d above the old floor: %v", after[i], err)
+			}
+			meta, err := msg.Metadata()
+			if err != nil || msg.Subject() != row.subject || meta.Sequence.Stream != after[i] {
+				t.Fatalf("got %s, %v, %v; want %s at stream sequence %d", msg.Subject(), meta, err, row.subject, after[i])
+			}
+		})
+	}
+}
+
+//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
+func TestAScopedDispatchPositionIsHeldByTheFirstOpenMessageOfItsLanes(t *testing.T) {
+	ctx := testwait.Context(t)
+	spec := consumerSpec(&lockedBuffer{})
+	spec.Scoped = true
+	rankSubject, rankEvent := capturedProjectEnvelope(t)
+	var envelope envoyEnvelope
+	if err := json.Unmarshal(rankEvent, &envelope); err != nil {
+		t.Fatal(err)
+	}
+	spec.ReadDispatchProjectEvent = func(context.Context, string, int64) (json.RawMessage, bool, error) {
+		return json.RawMessage(envelope.Payload), true, nil
+	}
+	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, readDaemonGrantToken,
+		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
+	js, err := jetstream.New(hub.Admin(t))
+	if err != nil {
+		t.Fatal(err)
+	}
+	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
+	if err != nil {
+		t.Fatal(err)
+	}
+	consumers := openIntake(t, js, migratedPool(t), spec)
+	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
+		t.Fatal(err)
+	}
+	var fixed atomic.Bool
+	failed := make(chan struct{}, 1)
+	runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
+		if _, rank := fact.(ProjectUpdated); rank && !fixed.Load() {
+			select {
+			case failed <- struct{}{}:
+			default:
+			}
+			return Result{}, errors.New("the rank event keeps failing")
+		}
+		return Result{}, nil
+	}))
+	target := func(want *jetstream.PubAck) int64 {
+		t.Helper()
+		got, err := consumers.DispatchTarget(ctx)
+		if err != nil || got != int64(want.Sequence) {
+			t.Fatalf("the target = %d, %v; want %d", got, err, want.Sequence)
+		}
+		return got
+	}
+	reached := func(target int64) (bool, DispatchConsumerPosition) {
+		t.Helper()
+		position, err := consumers.DispatchPosition(ctx)
+		if err != nil {
+			t.Fatal(err)
+		}
+		return position.Reached(target), position
+	}
+
+	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
+	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), issue)
+	first := target(issue)
+	rank := publish(t, js, rankSubject, rankEvent)
+	testwait.Receive(t, "the rank event to fail", failed)
+	if done, position := reached(first); !done {
+		t.Errorf("the failing rank event %d holds the target %d before it: %+v", rank.Sequence, first, position)
+	}
+	if lag := lagNamed(t, consumers.Lag(ctx), "legion-go-CAPTURE-project"); lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
+		t.Errorf("the lag with the rank event held = %+v, want its age", lag)
+	}
+
+	later := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.created", capturedIssueCreatedEnvelope(t))
+	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), later)
+	second := target(later)
+	if done, position := reached(second); done {
+		t.Errorf("the target %d is reached while the rank event %d before it is open: %+v", second, rank.Sequence, position)
+	}
+	fixed.Store(true)
+	testwait.Eventually(t, "the target is reached once the rank event is handled", func() bool {
+		done, _ := reached(second)
+		return done
+	})
+}
+
+//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
+func TestAScopedDispatchPositionIsHeldByAnEventThatTheServerHasNotCounted(t *testing.T) {
+	ctx := testwait.Context(t)
+	served := testnats.JetStream(t)
+	stream := testnats.CreateStream(t, served, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
+	standIn := &lagStandIn{JetStream: served}
+	spec := consumerSpec(&lockedBuffer{})
+	spec.Scoped = true
+	consumers := openIntake(t, standIn, migratedPool(t), spec)
+	lane, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
+	if err != nil {
+		t.Fatal(err)
+	}
+	issue := publish(t, served, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
+	message, err := lane.Next(jetstream.FetchContext(ctx))
+	if err != nil {
+		t.Fatal(err)
+	}
+	if err := message.DoubleAck(ctx); err != nil {
+		t.Fatal(err)
+	}
+	publish(t, served, "notifications.dispatch.project.CAPTURE.project.updated", []byte(`{}`))
+	standIn.uncounted = true
+	for name, read := range map[string]func(context.Context) (DispatchConsumerPosition, error){
+		"DispatchPosition": consumers.DispatchPosition, "ReconcilePosition": consumers.ReconcilePosition,
+	} {
+		position, err := read(ctx)
+		if err != nil {
+			t.Fatalf("%s: %v", name, err)
+		}
+		if position.Idle || position.AckFloorStream != int64(issue.Sequence) {
+			t.Errorf("%s = %+v with an uncounted rank event after the issue event; want not idle at %d", name, position, issue.Sequence)
+		}
+	}
+}
+
+func TestTheRankLanesReadTheSubjectsThatIntakeDecodes(t *testing.T) {
+	t.Parallel()
+	rows, err := natsgrant.DaemonConsumers("CAPTURE")
+	if err != nil {
+		t.Fatal(err)
+	}
+	var filters, want []string
+	for _, row := range rows {
+		if row.MoveFailures {
+			filters = append(filters, row.Filter)
+		}
+	}
+	for _, eventType := range projectRankEventTypes {
+		want = append(want, projectEventSubject("*", eventType))
+	}
+	if !slices.Equal(filters, want) {
+		t.Errorf("the rank lanes read %q, and intake decodes %q", filters, want)
+	}
+}
+
+func TestAScopedDaemonClearsAMovedFailureBeforeItAcknowledgesAnUnwatchedProject(t *testing.T) {
+	t.Parallel()
+	ctx := testwait.Context(t)
+	pool := migratedPool(t)
+	js := testnats.JetStream(t)
+	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
+	subject, event := capturedProjectEnvelope(t)
+	var envelope envoyEnvelope
+	if err := json.Unmarshal(event, &envelope); err != nil {
+		t.Fatal(err)
+	}
+	logs := &lockedBuffer{}
+	spec := consumerSpec(logs)
+	spec.ReadDispatchProjectEvent = func(context.Context, string, int64) (json.RawMessage, bool, error) {
+		return json.RawMessage(envelope.Payload), true, nil
+	}
+	fails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails })
+	before := openIntake(t, js, pool, spec)
+	if err := before.SetRankProjects(ctx, []string{"ACME"}); err != nil {
+		t.Fatal(err)
+	}
+	stop := runConsumers(t, before, fails)
+	sent := publish(t, js, subject, event)
+	waitOpenFailures(t, pool, dispatchConsumerName(spec.Project), sent.Sequence)
+	stop()
+
+	for _, statement := range []string{
+		`create function refuse_clear() returns trigger language plpgsql as $$ begin raise exception 'the store refuses the delete'; end $$`,
+		`create trigger refuse_clear before delete on intake_failures for each row execute function refuse_clear()`,
+	} {
+		if _, err := pool.Exec(ctx, statement); err != nil {
+			t.Fatal(err)
+		}
+	}
+	spec.Scoped = true
+	runConsumers(t, openIntake(t, js, pool, spec), fails)
+	lane := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonProject)
+	testwait.Eventually(t, "a refused delete", func() bool { return strings.Contains(logs.String(), "the store refuses the delete") })
+	if info := consumerInfo(t, stream, lane); info.AckFloor.Stream >= sent.Sequence {
+		t.Fatalf("the consumer passed message %d while its open failure stands: %+v", sent.Sequence, info)
+	}
+	if _, err := pool.Exec(ctx, `drop trigger refuse_clear on intake_failures`); err != nil {
+		t.Fatal(err)
+	}
+	assertAcknowledgedThrough(t, stream, lane, sent)
+	if failure, found := intakeRecordOf(t, pool, lane, sent.Sequence); found {
+		t.Fatalf("the acknowledged message leaves %+v", failure)
+	}
+}
+++++++ osnrsokx d22ce682 "refactor(daemon): one loop opens every consumer, and each read of one asks again"
package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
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
	stream, err := adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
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
	projectSent := publish(t, adminJS, projectSubject, projectData)
	oldDispatch, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	outstanding, err := oldDispatch.Next(jetstream.FetchContext(ctx))
	if err != nil || outstanding.Subject() != projectSubject {
		t.Fatalf("old Dispatch consumer did not receive rank: %v, %v", outstanding, err)
	}
	if err := outstanding.Nak(); err != nil {
		t.Fatal(err)
	}
	stored, err := stream.GetMsg(ctx, projectSent.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into intake_failures
		(project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at, deliveries, stream_created)
		values ($1, $2, $3, $4, $5, $6, now(), now(), 1, $7)`,
		spec.Project, dispatchConsumerName(spec.Project), []byte(projectSubject), int64(projectSent.Sequence),
		stored.Time.Truncate(time.Microsecond), projectData, stream.CachedInfo().Created.Truncate(time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	publish(t, adminJS, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	issueSent := publish(t, adminJS, "notifications.dispatch.issue.ACME-5768.issue.updated",
		readTestdata(t, "testdata/dispatch/issue-updated-link-own-repository.json"))
	publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"))
	checkSent := publish(t, adminJS, "notifications.github.sjawhar.legion.pr.42.checks", capturedGitHubEnvelope(t, "checks.json"))
	wakeSent := publish(t, adminJS, legionWakeSubject, envelopeJSON(t, "scope-wake", "envoy",
		fmt.Sprintf(`{"kind":%q,"session":"ses_scope_wake","at":%d}`, ListenerWakeAgent, time.Now().UnixMilli())))
	notice := expiredKeptNotice()
	noticeSent := publishKeptNotice(t, adminJS, keptNoticeOn(t, notice, spec.Project), notice.id, []byte(notice.body))
	publishKeptNotice(t, adminJS, notice.subject, "a-stored-notice-of-another-project", []byte(notice.body))
	foreignSent := publish(t, adminJS, "private.ACME.notifications.dispatch.issue.ACME-5768.issue.updated",
		readTestdata(t, "testdata/dispatch/issue-updated-link-own-repository.json"))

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
	spec.RankWatch = func(key string, _ []string) bool { return key == "ACME-5768" }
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
	kept, err := stream.Consumer(ctx, keptConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	if got := kept.CachedInfo().Config.FilterSubject; got != keptNoticeFilter(spec.Project) {
		t.Fatalf("the scoped daemon's stored notices consumer filters %q, want its own project's %q", got, keptNoticeFilter(spec.Project))
	}
	const rankDurable = "legion-go-CAPTURE-project"
	if _, found := intakeRecordOf(t, pool, rankDurable, projectSent.Sequence); !found {
		t.Fatal("the saved failure did not move to the rank durable")
	}
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target != int64(issueSent.Sequence) {
		t.Fatalf("target = %d, %v; want %d, the last message on the Dispatch filters: the GitHub, wake and stored notice messages and the other project's private one after it (through %d) are on none of them",
			target, err, issueSent.Sequence, foreignSent.Sequence)
	}
	point, err := consumers.StreamPoint(ctx)
	if err != nil || point.Seq != foreignSent.Sequence {
		t.Fatalf("stream point = %+v, %v; want sequence %d", point, err, foreignSent.Sequence)
	}
	if caught, err := consumers.GitHubCaughtUp(ctx, int64(point.Seq)); err != nil || caught.CaughtUp {
		t.Fatalf("GitHub backlog = %+v, %v, want behind without a read error", caught, err)
	}
	if position, err := consumers.ReconcilePosition(ctx); err != nil || position.Idle {
		t.Fatalf("Dispatch position = %+v, %v, want pending backlog", position, err)
	}
	waiting := 0
	for _, lag := range consumers.Lag(ctx) {
		if lag.Waiting == 0 {
			continue
		}
		waiting++
		if !lag.OldestAt.IsZero() || lag.Unavailable != OldestNotHeld {
			t.Fatalf("lag before the first delivery = %+v, want no age and %q", lag, OldestNotHeld)
		}
	}
	if waiting != 5 {
		t.Fatalf("control: %d consumers have messages waiting, want the issue, rank, GitHub, wake and stored notice ones", waiting)
	}
	if strings.Contains(logs.String(), "$JS.API.STREAM.MSG.GET") {
		t.Fatalf("the scoped daemon asked for a stored message, which its grant does not hold:\n%s", logs.String())
	}
	applied := make(chan string, 16)
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		applied <- fmt.Sprintf("%T", fact)
		return Result{}, nil
	})
	stop := runConsumers(t, consumers, handler)
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), issueSent)
	assertAcknowledgedThrough(t, stream, "legion-go-CAPTURE-project", projectSent)
	if _, found := intakeRecordOf(t, pool, rankDurable, projectSent.Sequence); found {
		t.Fatal("successful rank delivery did not clear its migrated failure")
	}
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), checkSent)
	assertAcknowledgedThrough(t, stream, wakeConsumerName(spec.Project), wakeSent)
	assertAcknowledgedThrough(t, stream, keptConsumerName(spec.Project), noticeSent)
	privateWake := publish(t, adminJS, "private.CAPTURE.notifications.legion.wake", envelopeJSON(t, "private-scope-wake", "envoy",
		fmt.Sprintf(`{"kind":%q,"session":"ses_private_scope_wake","at":%d}`, ListenerWakeAgent, time.Now().UnixMilli())))
	assertAcknowledgedThrough(t, stream, "legion-go-CAPTURE-private-wake", privateWake)
	want := map[string]int{"intake.DispatchIssue": 1, "intake.ForeignIssue": 1, "intake.ProjectUpdated": 1, "intake.PullRequestOpened": 1, "intake.PullRequestChecks": 1, "intake.ListenerWake": 2, "intake.KeptNotice": 1}
	for range 8 {
		kind := testwait.Receive(t, "the scoped daemon to apply a retained fact", applied)
		if want[kind] == 0 {
			t.Fatalf("unexpected or duplicate fact %s", kind)
		}
		want[kind]--
	}
	if caught, err := consumers.GitHubCaughtUp(ctx, int64(point.Seq)); err != nil || !caught.CaughtUp {
		t.Fatalf("GitHub after acknowledgement = %+v, %v", caught, err)
	}
	if pos, err := consumers.ReconcilePosition(ctx); err != nil || !pos.Idle {
		t.Fatalf("idle Dispatch read = %+v, %v", pos, err)
	}
	stop()
	select {
	case repeated := <-applied:
		t.Fatalf("intake applied an extra fact after migration: %s", repeated)
	default:
	}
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
	for range 4 {
		if infoHasFilter() {
			t.Fatal("the scoped daemon put subjects_filter in its stream-info request")
		}
	}
	if text := daemonGrantRefusals(logs, hub, spec.Project); strings.TrimSpace(text) != "" {
		t.Fatalf("scoped daemon received permission errors:\n%s", text)
	}
}

// Interest retention discards a stored event as soon as its last consumer
// loses interest. Both controls exercise that same server behavior.
func TestScopedDaemonRankHandoffSurvivesRestart(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"restart after rank creation", "convert first loses rank", "delete first loses rank"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testwait.Context(t)
			spec := consumerSpec(&lockedBuffer{})
			hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
				testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
			admin, err := jetstream.New(hub.Admin(t))
			if err != nil {
				t.Fatal(err)
			}
			stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream,
				Subjects: []string{"notifications.>", "private.*.notifications.>"}, Retention: jetstream.InterestPolicy})
			if err != nil {
				t.Fatal(err)
			}
			pool := testpg.ForProject(migratedPool(t))
			const dispatch = "legion-go-CAPTURE-dispatch"
			const rank = "legion-go-CAPTURE-project"
			const rankSubject = "notifications.dispatch.project.ACME.project.updated"
			const issueSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
			oldConfig := dispatchConsumerConfig(spec, []string{"ACME"})
			old, err := stream.CreateConsumer(ctx, oldConfig)
			if err != nil {
				t.Fatal(err)
			}
			ackOne := func(consumer jetstream.Consumer, seq uint64) {
				t.Helper()
				m, err := consumer.Next(jetstream.FetchContext(ctx))
				if err != nil {
					t.Fatal(err)
				}
				metadata, err := m.Metadata()
				if err != nil || metadata.Sequence.Stream != seq {
					t.Fatalf("received %v, %v; want stream sequence %d", metadata, err, seq)
				}
				if err := m.DoubleAck(ctx); err != nil {
					t.Fatal(err)
				}
			}
			before := publish(t, admin, rankSubject, []byte("already acknowledged rank"))
			ackOne(old, before.Sequence)
			pending := publish(t, admin, rankSubject, []byte("unacknowledged rank"))
			issue := publish(t, admin, issueSubject, []byte("unacknowledged issue"))
			if _, err := stream.GetMsg(ctx, pending.Sequence); err != nil {
				t.Fatalf("rank event was not stored before the control: %v", err)
			}
			switch mode {
			case "convert first loses rank":
				oldConfig.FilterSubject, oldConfig.FilterSubjects = "notifications.dispatch.issue.>", nil
				_, err = stream.UpdateConsumer(ctx, oldConfig)
			case "delete first loses rank":
				err = stream.DeleteConsumer(ctx, dispatch)
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode != "restart after rank creation" {
				testwait.Eventually(t, "rank event lost before replacement opens", func() bool {
					_, err := stream.GetMsg(ctx, pending.Sequence)
					return errors.Is(err, jetstream.ErrMsgNotFound)
				})
				return
			}
			spec.Scoped = true
			connect := func() jetstream.JetStream {
				t.Helper()
				conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t),
					natsauth.ServiceTokenFileKey, t.Name(), nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
				if err != nil {
					t.Fatalf("connect scoped daemon: %v\n%s", err, hub.ServiceLog())
				}
				t.Cleanup(conn.Close)
				js, err := jetstream.New(conn)
				if err != nil {
					t.Fatal(err)
				}
				return js
			}
			if mode == "restart after rank creation" {
				first := connect()
				_, err := OpenConsumers(ctx, cutMigration{JetStream: first, dispatch: dispatch}, pool, spec)
				if !errors.Is(err, errMigrationInterrupted) {
					t.Fatalf("first boot reached no interruption before narrowing Dispatch: %v", err)
				}
				first.Conn().Close()
				if got := consumerInfo(t, stream, rank).Config.OptStartSeq; got != before.Sequence+1 {
					t.Fatalf("rank starts at %d, want %d", got, before.Sequence+1)
				}
			}
			resumed, err := OpenConsumers(ctx, connect(), pool, spec)
			if err != nil {
				t.Fatal(err)
			}
			defer resumed.Close()
			rankConsumer, err := stream.Consumer(ctx, rank)
			if err != nil {
				t.Fatal(err)
			}
			ackOne(rankConsumer, pending.Sequence)
			ackOne(old, issue.Sequence)
			if got := consumerInfo(t, stream, rank); got.Delivered.Consumer != 1 || got.NumPending != 0 || got.NumAckPending != 0 {
				t.Fatalf("rank durable repeated or left work behind: %+v", got)
			}
			if got := consumerInfo(t, stream, dispatch); got.Delivered.Consumer != 2 || got.NumPending != 0 || got.NumAckPending != 0 {
				t.Fatalf("Dispatch durable repeated or left work behind: %+v", got)
			}
		})
	}
}

var errMigrationInterrupted = errors.New("boot interrupted before updating Dispatch")

type cutMigration struct {
	jetstream.JetStream
	dispatch string
}

func (cut cutMigration) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := cut.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return cutMigrationStream{Stream: stream, dispatch: cut.dispatch}, nil
}

type cutMigrationStream struct {
	jetstream.Stream
	dispatch string
}

func (cut cutMigrationStream) UpdateConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if config.Durable == cut.dispatch {
		return nil, errMigrationInterrupted
	}
	return cut.Stream.UpdateConsumer(ctx, config)
}

type cutScopedNaming struct{ consumerNaming }

func (cut cutScopedNaming) open(ctx context.Context, config jetstream.ConsumerConfig, checkExistingGap bool) (jetstream.Consumer, error) {
	if config.Durable == "legion-go-CAPTURE-dispatch" {
		return nil, errMigrationInterrupted
	}
	return cut.consumerNaming.open(ctx, config, checkExistingGap)
}

func TestScopedDaemonFreshRankStartsAtTheLiveDispatchFloor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	old := openIntake(t, js, pool, spec)
	if err := old.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	dispatchName := currentName(t, pool, "legion-go-CAPTURE-dispatch")
	dispatch, err := stream.Consumer(ctx, dispatchName)
	if err != nil {
		t.Fatal(err)
	}
	const subject = "notifications.dispatch.project.ACME.project.updated"
	through := publish(t, js, subject, []byte("already acknowledged"))
	msg, err := dispatch.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := msg.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	old.Close()
	pending := publish(t, js, subject, []byte("pending at migration"))
	spec.Scoped = true
	remade := &remadeFailures{}
	scoped, names, err := openConsumerNaming(ctx, js, testpg.ForProject(pool), spec, remade, "legion-go-CAPTURE-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	cut := &Consumers{spec: spec, pool: testpg.ForProject(pool), js: js, stream: scoped,
		names: cutScopedNaming{names}, remade: remade, created: scoped.CachedInfo().Created}
	err = cut.openLanes(ctx, dispatchConsumerConfig(spec, nil), githubConsumerConfig(spec, spec.Repositories))
	cut.Close()
	if !errors.Is(err, errMigrationInterrupted) {
		t.Fatalf("fresh split did not reach the interruption before narrowing Dispatch: %v", err)
	}
	const logical = "legion-go-CAPTURE-project"
	rank := currentName(t, pool, logical)
	next := openIntake(t, js, pool, spec)
	defer next.Close()
	if got := currentName(t, pool, logical); got != rank {
		t.Fatalf("restarting the split replaced rank consumer %s with %s", rank, got)
	}
	info := consumerInfo(t, stream, rank)
	saved := selectionOf(t, pool, logical).Start
	if info.Config.OptStartSeq != through.Sequence+1 || saved != through.Sequence+1 {
		t.Fatalf("rank must start at %d, got consumer start %d and record start %d", through.Sequence+1, info.Config.OptStartSeq, saved)
	}
	if got := currentName(t, pool, "legion-go-CAPTURE-dispatch"); got != dispatchName {
		t.Fatalf("Dispatch generation changed from %s to %s during the split", dispatchName, got)
	}
	rankConsumer, err := stream.Consumer(ctx, rank)
	if err != nil {
		t.Fatal(err)
	}
	msg, err = rankConsumer.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := msg.Metadata()
	if err != nil || meta.Sequence.Stream != pending.Sequence {
		t.Fatalf("rank got %v, %v; want first pending sequence %d", meta, err, pending.Sequence)
	}
	if err := msg.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	next.Close()
	if err := stream.DeleteConsumer(ctx, dispatchName); err != nil {
		t.Fatal(err)
	}
	recovered := openIntake(t, js, pool, spec)
	defer recovered.Close()
	if got := currentName(t, pool, logical); got != rank {
		t.Fatalf("the missing Dispatch generation moved the surviving rank generation: %s, want %s", got, rank)
	}
	if got := currentName(t, pool, "legion-go-CAPTURE-dispatch"); got == dispatchName {
		t.Fatalf("the missing Dispatch generation %s was not replaced", got)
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

func TestScopedDispatchDeliveryUsesTheLegacyInterests(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := &Consumers{spec: ConsumerSpec{Project: "ACME", Scoped: true}}
	for _, test := range []struct {
		name     string
		rank     []string
		wantPeer bool
	}{{"follow peer", []string{"PEER"}, true}, {"stop following peer", nil, false}} {
		t.Run(test.name, func(t *testing.T) {
			if err := c.SetRankProjects(ctx, test.rank); err != nil {
				t.Fatal(err)
			}
			for _, event := range []struct {
				subject string
				want    bool
			}{
				{"notifications.dispatch.issue.ACME-1.issue.updated", true},
				{"notifications.dispatch.project.ACME.project.updated", true},
				{"notifications.dispatch.project.PEER.project.updated", test.wantPeer},
				{"notifications.dispatch.project.PEER.project.access_changed", test.wantPeer},
				{"private.ACME.notifications.dispatch.project.ACME.project.updated", true},
				{"notifications.dispatch.project.ACME", false},
				{"notifications.dispatch.project.ACME.project.invalid", false},
				{"notifications.dispatch.project.PEER.project.updated.extra", false},
			} {
				if _, got := c.deliveryScope(event.subject); got != event.want {
					t.Errorf("deliver %q = %t, want %t", event.subject, got, event.want)
				}
			}
		})
	}
}

func TestScopedDaemonPrivateLanesStartAfterTheirLegacyFloors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"},
		Retention: jetstream.LimitsPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	old, err := stream.CreateConsumer(ctx, dispatchConsumerConfig(spec, []string{spec.Project}))
	if err != nil {
		t.Fatal(err)
	}
	oldWake, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: wakeConsumerName(spec.Project), FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct{ name, subject string }{
		{"legion-go-CAPTURE-private-dispatch", "private.CAPTURE.notifications.dispatch.issue.CAPTURE-3.issue.updated"},
		{"legion-go-CAPTURE-private-project", "private.CAPTURE.notifications.dispatch.project.CAPTURE.project.updated"},
		{"legion-go-CAPTURE-private-wake", "private.CAPTURE.notifications.legion.wake"},
	}
	for _, row := range rows {
		publish(t, admin, row.subject, []byte("before the floor"))
	}
	ackFloor := func(consumer jetstream.Consumer, name string, seq uint64) {
		t.Helper()
		msg, err := consumer.Next(jetstream.FetchContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		if info := consumerInfo(t, stream, name); info.AckFloor.Stream != seq {
			t.Fatalf("%s floor = %d, want %d", name, info.AckFloor.Stream, seq)
		}
	}
	wake := publish(t, admin, legionWakeSubject, []byte("prior shared wake"))
	ackFloor(oldWake, wakeConsumerName(spec.Project), wake.Sequence)
	privateWake := publish(t, admin, rows[2].subject, []byte("above wake floor but below Dispatch floor"))
	public := publish(t, admin, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte("prior public issue"))
	ackFloor(old, dispatchConsumerName(spec.Project), public.Sequence)
	after := make([]uint64, len(rows))
	after[2] = privateWake.Sequence
	for i, row := range rows[:2] {
		after[i] = publish(t, admin, row.subject, []byte("after the floor")).Sequence
	}
	spec.Scoped = true
	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t),
		natsauth.ServiceTokenFileKey, t.Name(), nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	scoped, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := OpenConsumers(ctx, scoped, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if _, err := stream.GetMsg(ctx, after[i]); err != nil {
				t.Fatalf("the stream did not retain the fixture: %v", err)
			}
			lane, err := scoped.Consumer(ctx, notificationStream, row.name)
			if err != nil {
				t.Fatal(err)
			}
			msg, err := lane.Next(jetstream.FetchMaxWait(3 * time.Second))
			if err != nil {
				t.Fatalf("the lane skipped retained sequence %d above the old floor: %v", after[i], err)
			}
			meta, err := msg.Metadata()
			if err != nil || msg.Subject() != row.subject || meta.Sequence.Stream != after[i] {
				t.Fatalf("got %s, %v, %v; want %s at stream sequence %d", msg.Subject(), meta, err, row.subject, after[i])
			}
		})
	}
}

//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestAScopedDispatchPositionIsHeldByTheFirstOpenMessageOfItsLanes(t *testing.T) {
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	rankSubject, rankEvent := capturedProjectEnvelope(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(rankEvent, &envelope); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchProjectEvent = func(context.Context, string, int64) (json.RawMessage, bool, error) {
		return json.RawMessage(envelope.Payload), true, nil
	}
	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	js, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	if err != nil {
		t.Fatal(err)
	}
	consumers := openIntake(t, js, migratedPool(t), spec)
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	var fixed atomic.Bool
	failed := make(chan struct{}, 1)
	runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if _, rank := fact.(ProjectUpdated); rank && !fixed.Load() {
			select {
			case failed <- struct{}{}:
			default:
			}
			return Result{}, errors.New("the rank event keeps failing")
		}
		return Result{}, nil
	}))
	target := func(want *jetstream.PubAck) int64 {
		t.Helper()
		got, err := consumers.DispatchTarget(ctx)
		if err != nil || got != int64(want.Sequence) {
			t.Fatalf("the target = %d, %v; want %d", got, err, want.Sequence)
		}
		return got
	}
	reached := func(target int64) (bool, DispatchConsumerPosition) {
		t.Helper()
		position, err := consumers.DispatchPosition(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return position.Reached(target), position
	}

	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), issue)
	first := target(issue)
	rank := publish(t, js, rankSubject, rankEvent)
	testwait.Receive(t, "the rank event to fail", failed)
	if done, position := reached(first); !done {
		t.Errorf("the failing rank event %d holds the target %d before it: %+v", rank.Sequence, first, position)
	}
	if lag := lagNamed(t, consumers.Lag(ctx), "legion-go-CAPTURE-project"); lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
		t.Errorf("the lag with the rank event held = %+v, want its age", lag)
	}

	later := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.created", capturedIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), later)
	second := target(later)
	if done, position := reached(second); done {
		t.Errorf("the target %d is reached while the rank event %d before it is open: %+v", second, rank.Sequence, position)
	}
	fixed.Store(true)
	testwait.Eventually(t, "the target is reached once the rank event is handled", func() bool {
		done, _ := reached(second)
		return done
	})
}

//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestAScopedDispatchPositionIsHeldByAnEventThatTheServerHasNotCounted(t *testing.T) {
	ctx := testwait.Context(t)
	served := testnats.JetStream(t)
	stream := testnats.CreateStream(t, served, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	standIn := &lagStandIn{JetStream: served}
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	consumers := openIntake(t, standIn, migratedPool(t), spec)
	lane, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	issue := publish(t, served, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	message, err := lane.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	publish(t, served, "notifications.dispatch.project.CAPTURE.project.updated", []byte(`{}`))
	standIn.uncounted = true
	for name, read := range map[string]func(context.Context) (DispatchConsumerPosition, error){
		"DispatchPosition": consumers.DispatchPosition, "ReconcilePosition": consumers.ReconcilePosition,
	} {
		position, err := read(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if position.Idle || position.AckFloorStream != int64(issue.Sequence) {
			t.Errorf("%s = %+v with an uncounted rank event after the issue event; want not idle at %d", name, position, issue.Sequence)
		}
	}
}

func TestTheRankLanesReadTheSubjectsThatIntakeDecodes(t *testing.T) {
	t.Parallel()
	rows, err := natsgrant.DaemonConsumers("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	var filters, want []string
	for _, row := range rows {
		if row.MoveFailures {
			filters = append(filters, row.Filter)
		}
	}
	for _, eventType := range projectRankEventTypes {
		want = append(want, projectEventSubject("*", eventType))
	}
	if !slices.Equal(filters, want) {
		t.Errorf("the rank lanes read %q, and intake decodes %q", filters, want)
	}
}

func TestAScopedDaemonClearsAMovedFailureBeforeItAcknowledgesAnUnwatchedProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	subject, event := capturedProjectEnvelope(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(event, &envelope); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.ReadDispatchProjectEvent = func(context.Context, string, int64) (json.RawMessage, bool, error) {
		return json.RawMessage(envelope.Payload), true, nil
	}
	fails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails })
	before := openIntake(t, js, pool, spec)
	if err := before.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	stop := runConsumers(t, before, fails)
	sent := publish(t, js, subject, event)
	waitOpenFailures(t, pool, dispatchConsumerName(spec.Project), sent.Sequence)
	stop()

	for _, statement := range []string{
		`create function refuse_clear() returns trigger language plpgsql as $$ begin raise exception 'the store refuses the delete'; end $$`,
		`create trigger refuse_clear before delete on intake_failures for each row execute function refuse_clear()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	spec.Scoped = true
	runConsumers(t, openIntake(t, js, pool, spec), fails)
	lane := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonProject)
	testwait.Eventually(t, "a refused delete", func() bool { return strings.Contains(logs.String(), "the store refuses the delete") })
	if info := consumerInfo(t, stream, lane); info.AckFloor.Stream >= sent.Sequence {
		t.Fatalf("the consumer passed message %d while its open failure stands: %+v", sent.Sequence, info)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse_clear on intake_failures`); err != nil {
		t.Fatal(err)
	}
	assertAcknowledgedThrough(t, stream, lane, sent)
	if failure, found := intakeRecordOf(t, pool, lane, sent.Sequence); found {
		t.Fatalf("the acknowledged message leaves %+v", failure)
	}
}
>>>>>>> conflict 1 of 1 ends
