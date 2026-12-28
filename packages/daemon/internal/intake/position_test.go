package intake

import (
	"context"
	"encoding/json"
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
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDispatchPositionIsIdleForARecreatedConsumerBehindPreExistingMessages(t *testing.T) {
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
	if !position.Reached(target) || position.Reached(target+1) {
		t.Fatalf("position for the recreated consumer = %+v, want coverage exactly through %d", position, target)
	}
}

func TestDispatchPositionBoundsStoredGetsOnASparseStream(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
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
		t.Fatalf("fetch the first Dispatch message: %v", err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatalf("acknowledge the first Dispatch message: %v", err)
	}
	assertAcknowledgedThrough(t, stream, name, first)

	const unrelated = 250_000
	const unrelatedSubject = "notifications.github.acme.widgets.pr.86"
	testnats.PublishRepeated(t, ctx, js, unrelatedSubject, nil, unrelated)
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(unrelatedSubject))
	if err != nil || info.State.LastSeq-first.Sequence != unrelated || info.State.Subjects[unrelatedSubject] != unrelated {
		t.Fatalf("stream after sequence %d = %+v, %v, want %d later messages on %s", first.Sequence, info, err, unrelated, unrelatedSubject)
	}
	target := int64(info.State.LastSeq)
	readGets := observePositionGets(t, js)
	readProbes := observePositionRequests(t, js, legacyPositionProbeSubject(name))
	if _, err := stream.GetMsg(ctx, first.Sequence); err != nil {
		t.Fatalf("send the control GET: %v", err)
	}
	if got := len(readGets()); got != 1 {
		t.Fatalf("saw %d %s requests for one control GET, want 1", got, positionGetSubject)
	}
	checkCursor := func(when string) {
		t.Helper()
		info, err := consumer.Info(ctx)
		if err != nil || info.Delivered.Stream >= uint64(target) || info.NumPending != 0 || info.NumAckPending != 0 {
			t.Fatalf("consumer info %s = %+v, %v, want delivered stream sequence below %d with nothing pending or unacknowledged", when, info, err, target)
		}
	}
	checkCursor("before the quiet pull")
	pullThroughQuietTail(t, consumer)
	checkCursor("after the quiet pull")
	if position, err := consumers.DispatchPosition(ctx, 0); err != nil || position.Reached(target) {
		t.Fatalf("diagnostic position = %+v, %v, want only consumer info short of %d", position, err, target)
	}
	if got := len(readGets()); got != 0 {
		t.Errorf("saw %d stored-message requests for a diagnostic position, want zero", got)
	}
	if got := len(readProbes()); got != 0 {
		t.Errorf("saw %d leader probe requests for a diagnostic position, want zero", got)
	}
	checkPosition := func(through int64, wantReached bool) {
		t.Helper()
		position, err := consumers.DispatchPosition(ctx, through)
		if err != nil || position.Reached(through) != wantReached || position.AckFloorStream != int64(first.Sequence) {
			t.Errorf("DispatchPosition = %+v, %v, want Reached(%d)=%t with ack floor %d", position, err, through, wantReached, first.Sequence)
		}
	}
	for range 3 {
		checkPosition(target, true)
		checkPosition(target+1, false)
	}
	quietGets := len(readGets())
	quietProbes := readProbes()
	t.Logf("quiet Dispatch consumer: %d STREAM.MSG.GET requests and %d leader probe requests with %d unrelated messages",
		quietGets, len(quietProbes), unrelated)
	if quietGets != 0 {
		t.Errorf("quiet Dispatch consumer made %d STREAM.MSG.GET requests over repeated position observations, want zero", quietGets)
	}
	if got := distinctLastProbes(t, quietProbes, consumer.CachedInfo().Config.FilterSubjects); got != 1 || len(quietProbes) != 1 {
		t.Errorf("quiet Dispatch consumer made %d distinct leader probes in %d create requests, want one probe and one request", got, len(quietProbes))
	}

	pending := publish(t, js, dispatchSubject, envelope)
	awaitWaiting(t, stream, name, 1)
	pendingInfo, err := consumer.Info(ctx)
	if err != nil || pendingInfo.NumPending != 1 || pendingInfo.NumAckPending != 0 {
		t.Fatalf("consumer info before pulling the new message = %+v, %v, want 1 pending and 0 unacknowledged", pendingInfo, err)
	}
	checkPosition(int64(pending.Sequence), false)
	if got := len(readGets()); got != 0 {
		t.Errorf("Dispatch consumer with a pending message made %d %s requests, want 0", got, positionGetSubject)
	}
	if got := len(readProbes()); got != 0 {
		t.Errorf("Dispatch consumer with a pending message made %d leader probe requests, want zero", got)
	}
	if _, err := consumer.Next(jetstream.FetchContext(ctx)); err != nil {
		t.Fatalf("fetch the pending Dispatch message: %v", err)
	}
	delivered, err := consumer.Info(ctx)
	if err != nil || delivered.Delivered.Stream != pending.Sequence || delivered.NumAckPending != 1 {
		t.Fatalf("consumer info after pulling sequence %d = %+v, %v, want that delivery awaiting acknowledgement", pending.Sequence, delivered, err)
	}
	checkPosition(int64(pending.Sequence), false)
	if got := len(readGets()); got != 0 {
		t.Errorf("Dispatch consumer with an unacknowledged message made %d %s requests, want 0", got, positionGetSubject)
	}
	if got := len(readProbes()); got != 0 {
		t.Errorf("Dispatch consumer with an unacknowledged message made %d leader probe requests, want zero", got)
	}
}

func TestDispatchPositionIsNotIdleWhileTheStoreHoldsAMessageTheConsumerHasNotCounted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served, stream := testJetStream(t)
	masked := &lagStandIn{JetStream: served}
	spec := consumerSpec(&lockedBuffer{})
	consumers, err := OpenConsumers(ctx, masked, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	name := dispatchConsumerName(spec.Project)
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	masked.uncounted = true
	other := publish(t, served, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	pullThroughQuietTail(t, consumer)
	firstCut := int64(other.Sequence)
	first, err := consumers.DispatchPosition(ctx, firstCut)
	if err != nil || !first.Reached(firstCut) || first.Reached(firstCut+1) {
		t.Fatalf("position on the first quiet cut = %+v, %v, want coverage exactly through %d", first, err, firstCut)
	}
	event := publish(t, served, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	awaitWaiting(t, stream, name, 1)
	position, err := consumers.DispatchPosition(ctx, int64(event.Sequence))
	if masked.maskedPending.Load() != 1 || err != nil || position.Reached(int64(event.Sequence)) {
		t.Fatalf("position for the stored matching event = %+v, %v, masked %d pending, want it short of %d with one masked pending",
			position, err, masked.maskedPending.Load(), event.Sequence)
	}
	awaitWaiting(t, stream, name, 1)
}

func TestDispatchPositionReusesFilterLookupsForAQuietCut(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served, stream := testJetStream(t)
	masked := &lagStandIn{JetStream: served}
	spec := consumerSpec(&lockedBuffer{})
	consumers, err := OpenConsumers(ctx, masked, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	masked.uncounted = true
	name := dispatchConsumerName(spec.Project)
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	readGets := observePositionGets(t, served)
	readProbes := observePositionRequests(t, served, legacyPositionProbeSubject(name))
	wantFilters := consumer.CachedInfo().Config.FilterSubjects
	checkProbe := func() {
		t.Helper()
		if got := distinctLastProbes(t, readProbes(), wantFilters); got != 1 {
			t.Fatalf("found %d distinct leader probes for one cut, want 1", got)
		}
		if got := len(readGets()); got != 0 {
			t.Fatalf("found %d STREAM.MSG.GET requests for one cut, want zero", got)
		}
	}
	const outside = "notifications.dispatch.project.OTHER.project.updated"
	const inside = "notifications.dispatch.project.CAPTURE.project.updated"
	first := int64(publish(t, served, outside, nil).Sequence)
	for range 3 {
		position, err := consumers.DispatchPosition(ctx, first)
		if err != nil || !position.Reached(first) || position.Reached(first+1) {
			t.Fatalf("with only an outside-project event: position = %+v, %v, want coverage exactly through %d", position, err, first)
		}
	}
	checkProbe()

	matching := publish(t, served, inside, nil)
	second := int64(publish(t, served, outside, nil).Sequence)
	awaitWaiting(t, stream, name, 1)
	for range 3 {
		position, err := consumers.DispatchPosition(ctx, second)
		count := masked.maskedPending.Swap(0)
		if count != 1 || err != nil || position.Reached(int64(matching.Sequence)) {
			t.Fatalf("with a matching event before the outside-project tail: position = %+v, %v, masked %d, want it short of %d with one masked pending",
				position, err, count, matching.Sequence)
		}
	}
	checkProbe()
	message, err := consumer.Next(jetstream.FetchContext(ctx))
	if err != nil || message.Subject() != inside {
		t.Fatalf("pull delivered %v, %v, want matching rank event", message, err)
	}
	if position, err := consumers.DispatchPosition(ctx, second); err != nil || position.Reached(int64(matching.Sequence)) {
		t.Fatalf("position before acknowledgement = %+v, %v, want it short of %d", position, err, matching.Sequence)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	assertAcknowledgedThrough(t, stream, name, matching)
	for range 3 {
		position, err := consumers.DispatchPosition(ctx, second)
		if err != nil || !position.Reached(second) || position.Reached(second+1) || position.AckFloorStream != int64(matching.Sequence) {
			t.Fatalf("position after acknowledgement = %+v, %v, want coverage exactly through %d with ack floor %d", position, err, second, matching.Sequence)
		}
	}
	if got := len(readGets()); got != 0 {
		t.Fatalf("made %d more stored-message requests across delivery and acknowledgement, want to reuse the quiet cut", got)
	}
	if got := len(readProbes()); got != 0 {
		t.Fatalf("made %d more leader probe requests across delivery and acknowledgement, want to reuse the quiet cut", got)
	}
}

func TestDispatchPositionStaysShortWhenTheLeaderReadIsRefused(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	_, uri := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: daemonPublic, Permissions: `{ publish: { deny: ["` + legacyPositionProbeSubject("legion-go-CAPTURE-dispatch") + `"] } }`},
		testnats.NkeyUser{Public: adminPublic})
	admin := jetStreamAs(t, uri, adminSeed, "admin")
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	daemon := jetStreamAs(t, uri, daemonSeed, "daemon")
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	consumers, err := OpenConsumers(ctx, daemon, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	event := publish(t, admin, "notifications.github.acme.widgets.pr.86", nil)
	raw, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatalf("read the fixture's Dispatch consumer as admin: %v", err)
	}
	if last, err := new(scopedReads).lastStored(ctx, admin, raw.CachedInfo()); err != nil || last != 0 {
		t.Fatalf("the admin's leader probe = %d, %v, want no matching stored event", last, err)
	}
	target := int64(event.Sequence)
	for range 3 {
		position, err := consumers.DispatchPosition(ctx, target)
		if err != nil || position.Reached(target) {
			t.Fatalf("position with the leader lookup refused = %+v, %v, want it short of %d", position, err, target)
		}
	}
	var warnings int
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var entry struct {
			Level    string          `json:"level"`
			Consumer string          `json:"consumer"`
			Target   int64           `json:"target"`
			Error    json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		if entry.Level == slog.LevelWarn.String() && entry.Consumer == dispatchConsumerName(spec.Project) &&
			entry.Target == target && entry.Error != nil {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("after three reads with the leader probe refused, saw %d coverage warnings, want one failed attempt:\n%s", warnings, logs.String())
	}
}

const positionGetSubject = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"

func legacyPositionProbeSubject(name string) string {
	return "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + name + "-probe-leader"
}

func observePositionGets(t *testing.T, js jetstream.JetStream) func() []*nats.Msg {
	t.Helper()
	return observePositionRequests(t, js, positionGetSubject)
}

func observePositionRequests(t *testing.T, js jetstream.JetStream, subject string) func() []*nats.Msg {
	t.Helper()
	ctx := testwait.Context(t)
	watcher := testnats.Connect(t, js.Conn().ConnectedUrl())
	requests, err := watcher.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	return func() []*nats.Msg {
		t.Helper()
		for _, conn := range []*nats.Conn{js.Conn(), watcher} {
			if err := conn.FlushWithContext(ctx); err != nil {
				t.Fatalf("flush before counting %s requests: %v", subject, err)
			}
		}
		return queued(t, requests)
	}
}

func distinctLastProbes(t *testing.T, requests []*nats.Msg, wantFilters []string) int {
	t.Helper()
	descriptions := make(map[string]struct{})
	for _, request := range requests {
		var create struct {
			Config struct {
				jetstream.ConsumerConfig
				Direct bool `json:"direct"`
			} `json:"config"`
		}
		if err := json.Unmarshal(request.Data, &create); err != nil {
			t.Fatalf("decode leader probe request %s: %v", request.Data, err)
		}
		config := create.Config
		if !config.Direct || config.DeliverPolicy != jetstream.DeliverLastPolicy || config.Description == "" ||
			config.FilterSubject != "" || !slices.Equal(config.FilterSubjects, wantFilters) {
			t.Fatalf("leader probe request = %s, want a direct last-message probe with the consumer's filters %q", request.Data, wantFilters)
		}
		descriptions[config.Description] = struct{}{}
	}
	return len(descriptions)
}

func pullThroughQuietTail(t *testing.T, consumer jetstream.Consumer) {
	t.Helper()
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(time.Second))
	if err != nil {
		t.Fatalf("pull through the quiet tail: %v", err)
	}
	for message := range batch.Messages() {
		t.Fatalf("the quiet tail delivered %s", message.Subject())
	}
	if err := batch.Error(); err != nil {
		t.Fatalf("finish the pull through the quiet tail: %v", err)
	}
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

func TestAMissingGitHubConsumerStartsAtItsLastAppliedPosition(t *testing.T) {
	t.Parallel()
	for _, reopen := range []struct {
		name string
		open func(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, spec ConsumerSpec, missing func()) func()
	}{
		{"OpenConsumers", func(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, spec ConsumerSpec, missing func()) func() {
			missing()
			return startConsume(t, js, spec, pool, factMarks())
		}},
		{"SetRepositories", func(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, spec ConsumerSpec, missing func()) func() {
			consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			missing()
			if err := consumers.SetRepositories(testwait.Context(t), capturedRepositories); err != nil {
				t.Fatalf("SetRepositories: %v", err)
			}
			return runConsumers(t, consumers, factMarks())
		}},
	} {
		t.Run(reopen.name, func(t *testing.T) {
			pool := migratedPool(t)
			createWrites(t, pool)
			js, stream := testJetStream(t)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			github := githubConsumerName(spec.Project)

			stop := startConsume(t, js, spec, pool, factMarks())
			publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
			waitDelivered(t, stream, github)
			testwait.Eventually(t, "the first event applied", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"pr-1"}) })
			stop()

			defer reopen.open(t, js, pool, spec, func() {
				if err := stream.DeleteConsumer(testwait.Context(t), github); err != nil {
					t.Fatalf("delete the GitHub consumer: %v", err)
				}
				for number := 2; number <= 4; number++ {
					publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number))
				}
			})()
			waitDelivered(t, stream, github)
			want := []string{"pr-1", "pr-2", "pr-3", "pr-4"}
			testwait.Eventually(t, "the events published while the consumer was missing applied", func() bool {
				return len(writeHandlers(t, pool)) >= len(want)
			})
			if got := writeHandlers(t, pool); !slices.Equal(got, want) {
				t.Fatalf("applied %q, want each event applied once, %q", got, want)
			}
			if line := logLine(logs.String(), "level=INFO", "created at the last message it applied", "consumer="+github); line == "" {
				t.Errorf("no INFO line names the consumer created at its position; logs:\n%s", logs)
			}
			if line := logLine(logs.String(), "level=ERROR", "consumer="+github); line != "" {
				t.Errorf("a consumer whose position the stream still holds logged an error: %s", line)
			}
			info, err := stream.Info(testwait.Context(t))
			if err != nil {
				t.Fatalf("stream info: %v", err)
			}
			if seq := storedStreamSeq(t, pool, github); seq != int64(info.State.LastSeq) {
				t.Errorf("stored stream_seq = %d, want the last applied message's, %d", seq, info.State.LastSeq)
			}
		})
	}
}

func TestChangingRepositoriesDoesNotRecheckAnExistingConsumerForAStartupGap(t *testing.T) {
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
			spec.GitHubGap = func(context.Context) error {
				recoveries.Add(1)
				return nil
			}
			consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(consumers.Close)
			before := laneNamed(t, consumers, githubConsumerName(spec.Project)).consumer.CachedInfo().Created
			stop := runConsumers(t, consumers, factMarks())
			defer stop()

			publish(t, js, "notifications.test.retained", []byte("retained"))
			info, err := stream.Info(ctx)
			if err != nil || info.State.FirstTime.IsZero() {
				t.Fatalf("the fixture must retain a message: %v", err)
			}
			logical := githubConsumerName(spec.Project)
			old := info.State.FirstTime.Add(-100 * time.Hour)
			if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 1, $2)`, logical, old); err != nil {
				t.Fatal(err)
			}

			initial := recoveries.Load()
			repositories := append(slices.Clone(spec.Repositories), ghrepo.MustParse("acme/new-repo"))
			if err := consumers.SetRepositories(ctx, repositories); err != nil {
				t.Fatal(err)
			}
			if got := laneNamed(t, consumers, githubConsumerName(spec.Project)).consumer.CachedInfo().Created; !got.Equal(before) {
				t.Fatal("SetRepositories replaced the durable; this test must update it in place")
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

func TestEachReadOfTheStreamsInfoBesideALagReadGoesThroughAHandleOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clocktest.New(time.Now())
	github, dispatch := githubConsumerName(spec.Project), dispatchConsumerName(spec.Project)
	pushed := publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, $2, $3)`,
		github, int64(pushed.Sequence), time.Now()); err != nil {
		t.Fatalf("store the GitHub consumer's position: %v", err)
	}
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	waiting, err := stream.GetMsg(ctx, last.Sequence)
	if err != nil {
		t.Fatalf("read the waiting Dispatch event back: %v", err)
	}
	awaitWaiting(t, stream, dispatch, 1)

	const reads, creations = 50, 10
	recreated := make(chan struct{})
	lags := 0
	var group errgroup.Group
	for range 2 {
		group.Go(func() error {
			for range reads {
				target, err := consumers.DispatchTarget(ctx)
				if err != nil {
					return fmt.Errorf("DispatchTarget: %w", err)
				}
				if target != int64(last.Sequence) {
					return fmt.Errorf("DispatchTarget = %d, want the stream's last sequence, %d", target, last.Sequence)
				}
			}
			return nil
		})
	}
	group.Go(func() error {
		defer close(recreated)
		for range creations {
			if err := stream.DeleteConsumer(ctx, github); err != nil {
				return fmt.Errorf("delete the GitHub consumer: %w", err)
			}
			if err := consumers.SetRepositories(ctx, capturedRepositories); err != nil {
				return fmt.Errorf("SetRepositories: %w", err)
			}
		}
		return nil
	})
	group.Go(func() error {
		for {
			if got := consumers.Lag(ctx)[0]; got.Name != dispatch || got.Waiting != 1 || !got.OldestAt.Equal(waiting.Time) || got.Unavailable != "" {
				return fmt.Errorf("Lag's first consumer = %+v, want %s with the one event waiting, the oldest stored at %s, and nothing unavailable",
					got, dispatch, waiting.Time)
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
		t.Fatalf("the GitHub consumer was created at its stored position %d times, want %d: once by OpenConsumers and once by each SetRepositories; logs:\n%s",
			created, creations+1, logs)
	}
	t.Logf("Lag read the waiting event's time %d times while the GitHub consumer was created %d times", lags, creations)
}

func TestAMissingConsumerWithNoStoredPositionStartsAtTheNextMessage(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	github := githubConsumerName(spec.Project)

	stop := startConsume(t, js, spec, pool, factMarks())
	tag := strings.ReplaceAll(string(capturedGitHubEnvelope(t, "push.json")), "refs/heads/legion/LEGION-208", "refs/tags/v1.0.0")
	publish(t, js, "notifications.github.sjawhar.legion.push.tag.v1.0.0", []byte(tag))
	waitDelivered(t, stream, github)
	stop()
	var positions int
	if err := pool.QueryRow(context.Background(), `select count(*) from consumer_positions`).Scan(&positions); err != nil {
		t.Fatalf("count consumer positions: %v", err)
	}
	if positions != 0 {
		t.Fatalf("%d positions stored for a message acknowledged without a transaction, want none", positions)
	}

	if err := stream.DeleteConsumer(testwait.Context(t), github); err != nil {
		t.Fatalf("delete the GitHub consumer: %v", err)
	}
	publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	defer startConsume(t, js, spec, pool, factMarks())()
	if pending := consumerInfo(t, stream, github).NumPending; pending != 0 {
		t.Fatalf("the recreated consumer has %d messages pending, want none of what was published before it", pending)
	}
	publish(t, js, "notifications.github.sjawhar.legion.pr.2", pullRequestOpenedEnvelope(t, 2))
	testwait.Eventually(t, "the next event applied", func() bool { return len(writeHandlers(t, pool)) >= 1 })
	waitDelivered(t, stream, github)
	if got := writeHandlers(t, pool); !slices.Equal(got, []string{"pr-2"}) {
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
	github := githubConsumerName(spec.Project)
	if _, err := pool.Exec(context.Background(), `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 9000, $2)`,
		github, time.Now().Add(-100*time.Hour)); err != nil {
		t.Fatalf("store the old position: %v", err)
	}
	publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))

	defer startConsume(t, js, spec, pool, factMarks())()
	waitDelivered(t, stream, github)
	testwait.Eventually(t, "the stream's first event applied", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"pr-1"}) })
	if line := logLine(logs.String(), "level=WARN", "consumer="+github, "older than the stream's first message", "may have been missed"); line == "" {
		t.Fatalf("no WARN line names the events that may have been missed before the stream's first message; logs:\n%s", logs)
	}
}

func factMarks() Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		var mark string
		switch fact := fact.(type) {
		case PullRequestOpened:
			mark = fmt.Sprintf("pr-%d", fact.Number)
		default:
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, mark)
		return Result{}, err
	})
}

func pullRequestOpenedEnvelope(t *testing.T, number int) []byte {
	t.Helper()
	return envelopeJSON(t, fmt.Sprintf("pr-opened-%d", number), "github", fmt.Sprintf(`{"action":"opened","author":"author","base_ref":"main",`+
		`"body":"Dispatch: LEGION-208","head_ref":"legion/LEGION-208","head_repo":"sjawhar/legion","head_sha":"head-%d","kind":"pr","merged":"false","number":"%d",`+
		`"repo":"sjawhar/legion","title":"a pull request","updated_at":"2026-09-23T00:00:00Z","url":"https://github.com/sjawhar/legion/pull/%d"}`,
		number, number, number))
}

func waitDelivered(t *testing.T, stream jetstream.Stream, consumer string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, consumer+" has every message delivered and acknowledged", func() bool {
		item, err := stream.Consumer(ctx, consumer)
		if err != nil {
			return false
		}
		info, err := item.Info(ctx)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0
	})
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
