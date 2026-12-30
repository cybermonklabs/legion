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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDispatchPositionCoversMessagesBeforeARecreatedConsumer(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	feed := capturedFeed(t)
	spec.ReadDispatchEvent = feed.read
	read := rowRead(t)
	requireNoConsumers(t, read, stream)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.comment.created", feed.published(t,
		`{"id":2,"issue_key":"CAPTURE-3","seq":9,"notify":true,"type":"comment.created","payload":{"body":"hi"}}`))

	opening, cancelOpening := read()
	defer cancelOpening()
	consumers, err := OpenConsumers(opening, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	targetRead, cancelTarget := read()
	defer cancelTarget()
	target, err := consumers.DispatchTarget(targetRead)
	if err != nil {
		t.Fatalf("DispatchTarget: %v", err)
	}
	if target < 2 {
		t.Fatalf("target = %d, want at least 2 (the two messages already published)", target)
	}
	consumerRead, cancelConsumer := read()
	defer cancelConsumer()
	consumer, err := stream.Consumer(consumerRead, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatalf("read the Dispatch consumer: %v", err)
	}
	infoRead, cancelInfo := read()
	defer cancelInfo()
	info, err := consumer.Info(infoRead)
	if err != nil {
		t.Fatalf("read the Dispatch consumer's info: %v", err)
	}
	if info.Config.DeliverPolicy != jetstream.DeliverNewPolicy {
		t.Fatalf("deliver policy = %v, want %v: this test is about a consumer that can never deliver what came before it",
			info.Config.DeliverPolicy, jetstream.DeliverNewPolicy)
	}
	if info.Delivered.Consumer != 0 || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("the consumer has delivered %d, with %d pending and %d awaiting an ack; want it to have delivered none of the two and to have none to deliver",
			info.Delivered.Consumer, info.NumPending, info.NumAckPending)
	}
	positionRead, cancelPosition := read()
	defer cancelPosition()
	position, err := consumers.DispatchPosition(positionRead, target)
	if err != nil {
		t.Fatalf("DispatchPosition: %v", err)
	}
	if !position.Reached(target) {
		t.Fatalf("position %+v does not reach %d, which predates the recreated consumer's deliveries", position, target)
	}
}

func TestSharedDispatchReadsDoNotSearchStoredMessages(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = false
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)

	const dispatchSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	envelope := capturedIssueUpdatedEnvelope(t)
	first := publish(t, js, dispatchSubject, envelope)
	name := dispatchConsumerName(spec.Project)
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	message, err := consumer.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("pull the Dispatch message: %v", err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatalf("acknowledge the Dispatch message: %v", err)
	}
	assertAcknowledgedThrough(t, stream, name, first)

	const unrelated = 250_000
	const unrelatedSubject = "notifications.github.acme.widgets.pr.86"
	testnats.PublishRepeated(t, ctx, js, unrelatedSubject, nil, unrelated)

	watcher := testnats.Connect(t, js.Conn().ConnectedUrl())
	gets, err := watcher.SubscribeSync("$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	probes, err := watcher.SubscribeSync(sharedLeaderProbeSubject(name))
	if err != nil {
		t.Fatal(err)
	}
	streamInfos, err := watcher.SubscribeSync("$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.GetMsg(ctx, first.Sequence); err != nil {
		t.Fatalf("send the control GET: %v", err)
	}
	if _, err := gets.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("the wire control must observe the ordinary GET: %v", err)
	}
	drainRequests := func(sub *nats.Subscription) []*nats.Msg {
		t.Helper()
		if err := watcher.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
		count, _, err := sub.Pending()
		if err != nil {
			t.Fatal(err)
		}
		requests := make([]*nats.Msg, 0, count)
		for range count {
			msg, err := sub.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			requests = append(requests, msg)
		}
		return requests
	}
	countRequests := func(sub *nats.Subscription) int {
		t.Helper()
		return len(drainRequests(sub))
	}
	countStreamInfo := func(where string) (int, int) {
		t.Helper()
		requests := drainRequests(streamInfos)
		filtered := 0
		for _, msg := range requests {
			var request struct {
				SubjectsFilter string `json:"subjects_filter"`
			}
			if len(msg.Data) > 0 {
				if err := json.Unmarshal(msg.Data, &request); err != nil {
					t.Fatalf("%s sent an invalid STREAM.INFO request %q: %v", where, msg.Data, err)
				}
			}
			if request.SubjectsFilter != "" {
				filtered++
			}
		}
		t.Logf("%s made %d STREAM.INFO requests, %d with subjects_filter", where, len(requests), filtered)
		return len(requests), filtered
	}
	checkNoFilteredReads := func(where string) {
		t.Helper()
		if _, filtered := countStreamInfo(where); filtered != 0 {
			t.Errorf("%s made %d filtered STREAM.INFO requests, want zero", where, filtered)
		}
	}
	countGets := func(where string) int {
		t.Helper()
		count := countRequests(gets)
		t.Logf("%s made %d ordinary stored-message GETs with %d unrelated messages", where, count, unrelated)
		return count
	}

	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(unrelatedSubject))
	if err != nil || info.State.LastSeq-first.Sequence != unrelated || info.State.Subjects[unrelatedSubject] != unrelated {
		t.Fatalf("stream after %d = %+v, %v, want %d messages on %s", first.Sequence, info, err, unrelated, unrelatedSubject)
	}
	tail := info.State.LastSeq
	if total, filtered := countStreamInfo("filtered control"); total != 1 || filtered != 1 {
		t.Fatalf("wire observer saw %d of %d STREAM.INFO requests as filtered, want one of one", filtered, total)
	}
	ordinary, err := stream.Info(ctx)
	if err != nil || ordinary.State.LastSeq != tail {
		t.Fatalf("ordinary stream info = %+v, %v, want the stream tail at %d", ordinary, err, tail)
	}
	if total, filtered := countStreamInfo("ordinary control"); total != 1 || filtered != 0 {
		t.Fatalf("wire observer saw %d of %d ordinary STREAM.INFO requests as filtered, want zero of one", filtered, total)
	}
	quiet, err := consumer.Info(ctx)
	if err != nil || quiet.Delivered.Stream >= tail || quiet.NumPending != 0 || quiet.NumAckPending != 0 {
		t.Fatalf("quiet consumer = %+v, %v, want its delivered sequence below %d and no work open", quiet, err, tail)
	}

	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target != int64(first.Sequence) {
		t.Fatalf("DispatchTarget = %d, %v, want the Dispatch message at %d", target, err, first.Sequence)
	}
	checkNoFilteredReads("target selection")
	if count := countGets("target selection"); count != 0 {
		t.Errorf("target selection made %d ordinary stored-message GETs, want zero", count)
	}
	if count := countRequests(probes); count != 1 {
		t.Fatalf("target selection made %d leader probe requests, want one", count)
	}
	cut := int64(tail)
	checkQuiet := func() {
		t.Helper()
		position, err := consumers.DispatchPosition(ctx, cut)
		if err != nil || !position.Reached(cut) || position.Reached(cut+1) {
			t.Fatalf("DispatchPosition = %+v, %v, want coverage exactly through the quiet stream tail at %d", position, err, cut)
		}
	}
	checkQuiet()
	checkNoFilteredReads("first quiet position check")
	if count := countRequests(probes); count == 0 {
		t.Fatal("the first quiet coverage check sent no leader probe request")
	}
	nextCut := int64(publish(t, js, unrelatedSubject, nil).Sequence)
	for range 2 {
		checkQuiet()
	}
	checkNoFilteredReads("repeated quiet position checks")
	if count := countRequests(probes); count != 0 {
		t.Errorf("checks through the same cut made %d more leader probe requests after unrelated traffic, want zero", count)
	}
	if count := countGets("repeated quiet position checks"); count != 0 {
		t.Errorf("repeated quiet position checks made %d ordinary stored-message GETs, want zero", count)
	}
	reconciled, err := consumers.ReconcilePosition(ctx, nextCut)
	if err != nil || !reconciled.Reached(nextCut) || reconciled.Reached(nextCut+1) {
		t.Fatalf("ReconcilePosition = %+v, %v, want fresh coverage through %d", reconciled, err, nextCut)
	}
	checkNoFilteredReads("quiet reconciliation at a newer cut")
	if count := countRequests(probes); count == 0 {
		t.Fatal("reconciliation of a newer cut sent no leader probe request")
	}
	if count := countGets("quiet reconciliation at a newer cut"); count != 0 {
		t.Errorf("quiet reconciliation made %d ordinary stored-message GETs, want zero", count)
	}

	pending := publish(t, js, dispatchSubject, envelope)
	awaitWaiting(t, stream, name, 1)
	position, err := consumers.DispatchPosition(ctx, int64(pending.Sequence))
	if err != nil || position.Reached(int64(pending.Sequence)) {
		t.Errorf("DispatchPosition = %+v, %v, want sequence %d held while pending", position, err, pending.Sequence)
	}
	checkNoFilteredReads("pending position")
	if count := countRequests(probes); count != 0 {
		t.Errorf("pending position made %d leader probe requests, want zero", count)
	}
	if _, err := consumer.Next(jetstream.FetchContext(ctx)); err != nil {
		t.Fatalf("pull the next Dispatch message: %v", err)
	}
	delivered, err := consumer.Info(ctx)
	if err != nil || delivered.Delivered.Stream != pending.Sequence || delivered.NumAckPending != 1 {
		t.Fatalf("consumer info = %+v, %v, want sequence %d awaiting acknowledgement", delivered, err, pending.Sequence)
	}
	position, err = consumers.DispatchPosition(ctx, int64(pending.Sequence))
	if err != nil || position.Reached(int64(pending.Sequence)) {
		t.Errorf("DispatchPosition = %+v, %v, want sequence %d held while unacknowledged", position, err, pending.Sequence)
	}
	checkNoFilteredReads("unacknowledged position")
	if count := countRequests(probes); count != 0 {
		t.Errorf("unacknowledged position made %d leader probe requests, want zero", count)
	}
	if count := countGets("busy position checks"); count != 0 {
		t.Errorf("busy position checks made %d ordinary stored-message GETs, want zero", count)
	}
}

func TestDispatchPositionStaysShortWhileAStoredMessageIsNotCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read func(*Consumers, context.Context, int64) (DispatchConsumerPosition, error)
	}{
		{"DispatchPosition", (*Consumers).DispatchPosition},
		{"ReconcilePosition", (*Consumers).ReconcilePosition},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			served, stream := testJetStream(t)
			masked := &lagStandIn{JetStream: served}
			spec := consumerSpec(&lockedBuffer{})
			clock := clocktest.New(time.Now())
			spec.Clock = clock
			consumers := openLagConsumers(t, masked, migratedPool(t), spec)
			t.Cleanup(consumers.Close)
			if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
				t.Fatal(err)
			}
			masked.uncounted = true
			name := dispatchConsumerName(spec.Project)
			other := publish(t, served, "notifications.github.sjawhar.legion.pr.1", nil)
			firstCut := int64(other.Sequence)
			if first, err := tc.read(consumers, ctx, firstCut); err != nil || !first.Reached(firstCut) || first.Reached(firstCut+1) {
				t.Fatalf("position on the first quiet cut = %+v, %v, want coverage exactly through %d", first, err, firstCut)
			}
			subject, data := capturedProjectEnvelope(t)
			event := publish(t, served, subject, data)
			awaitWaiting(t, stream, name, 1)
			info, err := consumers.consumerInfo(ctx, name)
			if err != nil || info.NumPending != 0 || info.NumAckPending != 0 {
				t.Fatalf("the stand-in reported %+v, %v, want its pending delivery masked", info, err)
			}
			target := int64(event.Sequence)
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the quiet read to record the stored matching event at the new cut", func() bool {
				if position, err := tc.read(consumers, ctx, target); err != nil || position.Reached(target) {
					t.Fatalf("position for the stored matching event = %+v, %v, want it short of %d", position, err, target)
				}
				if consumers.coverage.cut >= target && consumers.coverage.latest == event.Sequence {
					return true
				}
				clock.Set(clock.Now().Add(dispatchCoverageRetry))
				return false
			})
		})
	}
}

func TestDispatchPositionRetriesWhenAnUncountedMatchIsDeleted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	masked := &lagStandIn{JetStream: js}
	spec := consumerSpec(&lockedBuffer{})
	clock := clocktest.New(time.Now())
	spec.Clock = clock
	consumers := openLagConsumers(t, masked, migratedPool(t), spec)
	masked.uncounted = true
	sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", nil)
	name := dispatchConsumerName(spec.Project)
	awaitWaiting(t, stream, name, 1)
	target := int64(sent.Sequence)
	if position, err := consumers.DispatchPosition(ctx, target); err != nil || position.Reached(target) {
		t.Fatalf("position with an uncounted match = %+v, %v, want it short of %d", position, err, target)
	}
	if err := stream.DeleteMsg(ctx, sent.Sequence); err != nil {
		t.Fatal(err)
	}
	quiet := consumerInfo(t, stream, name)
	if quiet.NumPending != 0 || quiet.NumAckPending != 0 || int64(quiet.Delivered.Stream) >= target {
		t.Fatalf("control: after deletion consumer = %+v, want a quiet delivery cursor short of %d", quiet, target)
	}
	clock.Set(clock.Now().Add(dispatchCoverageRetry))
	position, err := consumers.DispatchPosition(ctx, target)
	if err != nil || !position.Reached(target) || position.Reached(target+1) {
		t.Fatalf("position after retrying the same cut = %+v, %v, want coverage exactly through %d", position, err, target)
	}
}

func TestDispatchPositionRejectsADurableRecreatedDuringCoverage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	subject := "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	earlier := publish(t, js, subject, nil)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	name := dispatchConsumerName(spec.Project)
	first := consumerInfo(t, stream, name)
	if first.NumPending != 0 || first.Delivered.Stream != earlier.Sequence {
		t.Fatalf("control: original DeliverNew consumer = %+v, want it past the earlier event", first)
	}
	target := int64(publish(t, js, anotherRepositorysSubject, nil).Sequence)
	consumers.js = &afterStreamSample{JetStream: js, after: func() {
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			t.Fatal(err)
		}
		config := dispatchConsumerConfig(spec, nil)
		config.DeliverPolicy = jetstream.DeliverAllPolicy
		if _, err := stream.CreateConsumer(ctx, config); err != nil {
			t.Fatal(err)
		}
		awaitWaiting(t, stream, name, 1)
	}}
	if position, err := consumers.DispatchPosition(ctx, target); err != nil || position.Reached(target) {
		t.Fatalf("position during durable replacement = %+v, %v, want it short of %d", position, err, target)
	}
	if current := consumerInfo(t, stream, name); current.Created.Equal(first.Created) || current.NumPending != 1 {
		t.Fatalf("control: replacement consumer = %+v, want new identity and the earlier event pending", current)
	}
}

func TestDispatchPositionRejectsRankFiltersChangedDuringCoverage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	subject, payload := capturedProjectEnvelope(t)
	rank := publish(t, js, subject, payload)
	target := int64(publish(t, js, anotherRepositorysSubject, nil).Sequence)
	name := dispatchConsumerName(spec.Project)
	if old := consumerInfo(t, stream, name); old.NumPending != 0 {
		t.Fatalf("control: the original filters counted a delivery: %+v", old)
	}
	consumers.js = &afterStreamSample{JetStream: js, after: func() {
		if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
			t.Fatal(err)
		}
		awaitWaiting(t, stream, name, 1)
	}}
	position, err := consumers.ReconcilePosition(ctx, target)
	if !errors.Is(err, errDispatchFiltersChanged) || position.Reached(int64(rank.Sequence)) {
		t.Fatalf("position while filters change = %+v, %v, want no coverage for the newly counted rank event %d", position, err, rank.Sequence)
	}
}

type afterStreamSample struct {
	jetstream.JetStream
	after func()
}

func (j *afterStreamSample) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := j.JetStream.Stream(ctx, name)
	if err == nil && j.after != nil {
		after := j.after
		j.after = nil
		after()
	}
	return stream, err
}

func TestDispatchPositionStaysShortWhenTheLeaderReadIsRefused(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	spec := consumerSpec(&lockedBuffer{})
	clock := clocktest.New(time.Now())
	spec.Clock = clock
	name := dispatchConsumerName(spec.Project)
	subject := sharedLeaderProbeSubject(name)
	const barrierSubject = "intake.test.permission-barrier"
	_, uri := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: daemonPublic, Permissions: fmt.Sprintf(`{ publish: { deny: [%q, %q] } }`, subject, barrierSubject)},
		testnats.NkeyUser{Public: adminPublic})
	admin := jetStreamAs(t, uri, adminSeed, "admin")
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	daemon := jetStreamAs(t, uri, daemonSeed, "daemon")
	refused := make(chan error, 4)
	conn := daemon.Conn()
	conn.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		select {
		case refused <- err:
		case <-ctx.Done():
		}
	})
	consumers := openLagConsumers(t, daemon, migratedPool(t), spec)
	event := publish(t, admin, "notifications.github.acme.widgets.pr.86", nil)
	info := consumerInfo(t, stream, name)
	if last, err := new(scopedReads).lastStoredOnFilters(ctx, admin, info, true); err != nil || last != 0 {
		t.Fatalf("control: the admin's leader probe = %d, %v, want no matching event", last, err)
	}
	target := int64(event.Sequence)
	checkShort := func(where string, read func(context.Context, int64) (DispatchConsumerPosition, error)) {
		t.Helper()
		if position, err := read(ctx, target); err != nil || position.Reached(target) {
			t.Fatalf("%s position = %+v, %v, want it short of %d", where, position, err, target)
		}
	}
	checkRefusals := func(where string, want int) {
		t.Helper()
		if err := conn.Publish(barrierSubject, nil); err != nil {
			t.Fatalf("%s: send the permission callback barrier: %v", where, err)
		}
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatalf("%s: flush the permission callback barrier: %v", where, err)
		}
		count := 0
		for {
			err := testwait.Receive(t, where+" permission callbacks through the barrier", refused)
			if !errors.Is(err, nats.ErrPermissionViolation) {
				t.Fatalf("%s: got %v, want a publish permission violation", where, err)
			}
			switch {
			case strings.Contains(err.Error(), `"`+barrierSubject+`"`):
				t.Logf("%s: NATS refused %d publishes to %s", where, count, subject)
				if count != want {
					t.Fatalf("%s: NATS refused %d publishes to %s, want %d", where, count, subject, want)
				}
				return
			case strings.Contains(err.Error(), `"`+subject+`"`):
				count++
			default:
				t.Fatalf("%s: got %v, want refusal of %s or the barrier", where, err, subject)
			}
		}
	}

	checkShort("DispatchPosition before backoff", consumers.DispatchPosition)
	checkRefusals("before backoff", 1)
	eligibleAt := clock.Now().Add(dispatchCoverageRetry)
	clock.Set(eligibleAt.Add(-time.Nanosecond))
	checkShort("ReconcilePosition during backoff", consumers.ReconcilePosition)
	checkRefusals("during backoff", 0)
	clock.Set(eligibleAt)
	checkShort("ReconcilePosition at retry eligibility", consumers.ReconcilePosition)
	checkRefusals("at retry eligibility", 1)
}

func sharedLeaderProbeSubject(name string) string {
	return "$JS.API.CONSUMER.CREATE." + notificationStream + "." + name + "-probe-leader"
}

func rowRead(t *testing.T) func() (context.Context, context.CancelFunc) {
	return func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
	}
}

func requireNoConsumers(t *testing.T, read func() (context.Context, context.CancelFunc), stream jetstream.Stream) {
	t.Helper()
	ctx, cancel := read()
	defer cancel()
	deadline, _ := ctx.Deadline()
	bound := time.Until(deadline).Round(time.Second)
	var held []string
	listed := stream.ListConsumers(ctx)
	for info := range listed.Info() {
		config, err := json.Marshal(info.Config)
		if err != nil {
			config = []byte(fmt.Sprintf("%+v", info.Config))
		}
		held = append(held, fmt.Sprintf("consumer %s, created %s, delivered %d (stream sequence %d), %d pending, config %s",
			info.Name, info.Created.Format(time.RFC3339Nano), info.Delivered.Consumer, info.Delivered.Stream, info.NumPending, config))
	}
	if err := listed.Err(); err != nil {
		t.Fatalf("list the stream's consumers before the row's publishes, within %s: %v", bound, err)
	}
	if len(held) != 0 {
		t.Fatalf("the stream holds %d consumers before the row's publishes, want none: %s", len(held), strings.Join(held, "; "))
	}
}

func TestAMissingWakeConsumerStartsAtItsLastAppliedPosition(t *testing.T) {
	t.Parallel()
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped=%t", scoped), func(t *testing.T) {
			pool := migratedPool(t)
			createWrites(t, pool)
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{
				Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"},
			})
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.Scoped = scoped
			wake := wakeConsumerName(spec.Project)

			stop := startConsume(t, js, spec, pool, factMarks())
			first := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-1"))
			assertAcknowledgedThrough(t, stream, wake, first)
			testwait.Eventually(t, "the first event applied", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"wake-1"}) })
			stop()

			if err := stream.DeleteConsumer(testwait.Context(t), wake); err != nil {
				t.Fatalf("delete the wake consumer: %v", err)
			}
			var last *jetstream.PubAck
			for number := 2; number <= 4; number++ {
				last = publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, fmt.Sprintf("wake-%d", number)))
			}
			defer startConsume(t, js, spec, pool, factMarks())()
			assertAcknowledgedThrough(t, stream, wake, last)
			want := []string{"wake-1", "wake-2", "wake-3", "wake-4"}
			testwait.Eventually(t, "the events published while the consumer was missing applied", func() bool {
				return len(writeHandlers(t, pool)) >= len(want)
			})
			if got := writeHandlers(t, pool); !slices.Equal(got, want) {
				t.Fatalf("applied %q, want each event applied once, %q", got, want)
			}
			if line := logLine(logs.String(), "level=INFO", "created at the last message it applied", "consumer="+wake); line == "" {
				t.Errorf("no INFO line names the consumer created at its position; logs:\n%s", logs)
			}
			if line := logLine(logs.String(), "level=ERROR", "consumer="+wake); line != "" {
				t.Errorf("a consumer whose position the stream still holds logged an error: %s", line)
			}
			info, err := stream.Info(testwait.Context(t))
			if err != nil {
				t.Fatalf("stream info: %v", err)
			}
			if seq := storedStreamSeq(t, pool, wake); seq != int64(info.State.LastSeq) {
				t.Errorf("stored stream_seq = %d, want the last applied message's, %d", seq, info.State.LastSeq)
			}
		})
	}
}

func TestChangingRankProjectsDoesNotRecheckAnExistingConsumerForAStartupGap(t *testing.T) {
	for _, name := range []string{"fixed", "generated"} {
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			js, stream, _ := freshJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			if name == "generated" {
				cutover(t, pool, consumernames.CutoverDone)
				spec = freshSpec(t, &lockedBuffer{}, js)
			}
			ctx := testwait.Context(t)
			var recoveries atomic.Int64
			spec.DispatchGap = func() {
				recoveries.Add(1)
			}
			consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(consumers.Close)
			before := laneNamed(t, consumers, dispatchConsumerName(spec.Project)).consumer.CachedInfo().Created
			stop := runConsumers(t, consumers, factMarks())
			defer stop()

			publish(t, js, "notifications.test.retained", []byte("retained"))
			info, err := stream.Info(ctx)
			if err != nil || info.State.FirstTime.IsZero() {
				t.Fatalf("the fixture must retain a message: %v", err)
			}
			logical := dispatchConsumerName(spec.Project)
			old := info.State.FirstTime.Add(-100 * time.Hour)
			if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 1, $2)`, logical, old); err != nil {
				t.Fatal(err)
			}

			initial := recoveries.Load()
			if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
				t.Fatal(err)
			}
			if got := laneNamed(t, consumers, dispatchConsumerName(spec.Project)).consumer.CachedInfo().Created; !got.Equal(before) {
				t.Fatal("SetRankProjects replaced the durable; this test must update it in place")
			}
			if got := recoveries.Load() - initial; got != 0 {
				t.Fatalf("updating a live durable marked startup reads %d times, want 0", got)
			}
		})
	}
}

func laneNamed(t *testing.T, consumers *Consumers, name string) intakeLane {
	t.Helper()
	consumers.mu.Lock()
	defer consumers.mu.Unlock()
	for _, lane := range consumers.lanes {
		if lane.progress.name == name {
			return lane
		}
	}
	t.Fatalf("no intake lane named %s", name)
	return intakeLane{}
}

// The two calls share one NATS connection, whose locks order most of their passes, so the race
// detector sees a race between them only in some of many passes.
func TestACheckOfTheDispatchPositionMayRunBesideAChangeOfTheRankProjects(t *testing.T) {
	t.Parallel()
	const changes = 200
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.HandoffIssue = func(_ context.Context, _ IssueHint, done func(error)) bool {
		done(nil)
		return true
	}
	var checks atomic.Int64
	spec.DispatchGap = func() { checks.Add(1) }
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	var changed atomic.Bool
	var group errgroup.Group
	group.Go(func() error {
		defer changed.Store(true)
		for i := range changes {
			if err := consumers.SetRankProjects(ctx, [][]string{{"ACME"}, nil}[i%2]); err != nil {
				return err
			}
		}
		return nil
	})
	for !changed.Load() {
		consumers.checkTaskDispatchPosition(ctx)
	}
	if err := group.Wait(); err != nil {
		t.Fatalf("SetRankProjects beside the check: %v", err)
	}
	if checks.Load() == 0 {
		t.Fatalf("no check ran beside %d changes of the rank projects", changes)
	}
}

func TestAReadOfTheStreamsInfoBesideALagReadLeavesBothAnswersRight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clocktest.New(time.Now())
	dispatch, wake := dispatchConsumerName(spec.Project), wakeConsumerName(spec.Project)
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: wake, FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	pushed := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-concurrent"))
	if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, $2, $3)`,
		dispatch, int64(pushed.Sequence), time.Now()); err != nil {
		t.Fatalf("store the Dispatch consumer's position: %v", err)
	}
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	last := publish(t, js, "notifications.test.tail", []byte("stream tail"))
	waiting, err := stream.GetMsg(ctx, pushed.Sequence)
	if err != nil {
		t.Fatalf("read the waiting listener wake back: %v", err)
	}
	awaitWaiting(t, stream, wake, 1)

	const reads, creations = 50, 10
	recreated := make(chan struct{})
	lags := 0
	var group errgroup.Group
	for range 2 {
		group.Go(func() error {
			for range reads {
				fresh, err := readNotificationStream(ctx, js)
				if err != nil {
					return fmt.Errorf("read notification stream: %w", err)
				}
				if seq := fresh.CachedInfo().State.LastSeq; seq != last.Sequence {
					return fmt.Errorf("the stream's last sequence = %d, want %d", seq, last.Sequence)
				}
			}
			return nil
		})
	}
	group.Go(func() error {
		defer close(recreated)
		for range creations {
			if err := stream.DeleteConsumer(ctx, dispatch); err != nil {
				return fmt.Errorf("delete the Dispatch consumer: %w", err)
			}
			if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
				return fmt.Errorf("SetRankProjects: %w", err)
			}
		}
		return nil
	})
	group.Go(func() error {
		for {
			if got := consumers.Lag(ctx)[1]; got.Name != wake || got.Waiting != 1 || !got.OldestAt.Equal(waiting.Time) || got.Unavailable != "" {
				return fmt.Errorf("Lag's second consumer = %+v, want %s with the one event waiting, the oldest stored at %s, and nothing unavailable",
					got, wake, waiting.Time)
			}
			lags++
			select {
			case <-recreated:
				return nil
			default:
			}
		}
	})
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	if created := strings.Count(logs.String(), "created at the last message it applied"); created != creations+1 {
		t.Fatalf("the Dispatch consumer was created at its stored position %d times, want %d: once by OpenConsumers and once by each SetRankProjects; logs:\n%s",
			created, creations+1, logs)
	}
	t.Logf("Lag read the waiting event's time %d times while the Dispatch consumer was created %d times", lags, creations)
}

func TestAMissingConsumerWithNoStoredPositionStartsAtTheNextMessage(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	wake := wakeConsumerName(spec.Project)

	stop := startConsume(t, js, spec, pool, factMarks())
	ignored := publish(t, js, legionWakeSubject, envelopeJSON(t, "ignored-wake", "envoy", `{"kind":"unrecognized-wake","at":1}`))
	assertAcknowledgedThrough(t, stream, wake, ignored)
	stop()
	var positions int
	if err := pool.QueryRow(context.Background(), `select count(*) from consumer_positions`).Scan(&positions); err != nil {
		t.Fatalf("count consumer positions: %v", err)
	}
	if positions != 0 {
		t.Fatalf("%d positions stored for a message acknowledged without a transaction, want none", positions)
	}

	if err := stream.DeleteConsumer(testwait.Context(t), wake); err != nil {
		t.Fatalf("delete the wake consumer: %v", err)
	}
	publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-1"))
	defer startConsume(t, js, spec, pool, factMarks())()
	if pending := consumerInfo(t, stream, wake).NumPending; pending != 0 {
		t.Fatalf("the recreated consumer has %d messages pending, want none of what was published before it", pending)
	}
	second := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-2"))
	testwait.Eventually(t, "the next event applied", func() bool { return len(writeHandlers(t, pool)) >= 1 })
	assertAcknowledgedThrough(t, stream, wake, second)
	if got := writeHandlers(t, pool); !slices.Equal(got, []string{"wake-2"}) {
		t.Fatalf("applied %q, want only the event published after the consumer was created", got)
	}
	if line := logLine(logs.String(), "created at the last message it applied"); line != "" {
		t.Errorf("a consumer with no position logged a start at one: %s", line)
	}
}

func TestAStoredPositionOlderThanTheStreamWarnsOfEventsThatMayHaveBeenMissed(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	wake := wakeConsumerName(spec.Project)
	if _, err := pool.Exec(context.Background(), `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 9000, $2)`,
		wake, time.Now().Add(-100*time.Hour)); err != nil {
		t.Fatalf("store the old position: %v", err)
	}
	first := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-1"))

	defer startConsume(t, js, spec, pool, factMarks())()
	assertAcknowledgedThrough(t, stream, wake, first)
	testwait.Eventually(t, "the stream's first event applied", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"wake-1"}) })
	if line := logLine(logs.String(), "level=WARN", "consumer="+wake, "older than the stream's first message", "may have been missed"); line == "" {
		t.Fatalf("no WARN line names the events that may have been missed before the stream's first message; logs:\n%s", logs)
	}
}

func factMarks() Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		wake, ok := fact.(ListenerWake)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, wake.Session)
		return Result{}, err
	})
}

func nativeWakeEnvelope(t *testing.T, id string) []byte {
	t.Helper()
	return envelopeJSON(t, id, "envoy", fmt.Sprintf(`{"kind":%q,"session":%q,"at":%d}`, ListenerWakeAgent, id, time.Now().UnixMilli()))
}

func pullRequestOpenedEnvelope(t *testing.T, number int) []byte {
	t.Helper()
	return envelopeJSON(t, fmt.Sprintf("pr-opened-%d", number), "github", fmt.Sprintf(`{"action":"opened","author":"author","base_ref":"main",`+
		`"body":"Dispatch: LEGION-208","head_ref":"legion/LEGION-208","head_repo":"sjawhar/legion","head_sha":"head-%d","kind":"pr","merged":"false","number":"%d",`+
		`"repo":"sjawhar/legion","title":"a pull request","updated_at":"2026-09-23T00:00:00Z","url":"https://github.com/sjawhar/legion/pull/%d"}`,
		number, number, number))
}

func storedStreamSeq(t *testing.T, pool *pgxpool.Pool, consumer string) int64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(context.Background(), `select stream_seq from consumer_positions where consumer = $1`, consumer).Scan(&seq); err != nil {
		t.Fatalf("read the stored position of %s: %v", consumer, err)
	}
	return seq
}

func logLine(logs string, parts ...string) string {
	for line := range strings.SplitSeq(logs, "\n") {
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) }) {
			return line
		}
	}
	return ""
}
