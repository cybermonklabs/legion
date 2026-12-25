package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	position, err := consumers.DispatchPosition(positionRead)
	if err != nil {
		t.Fatalf("DispatchPosition: %v", err)
	}
	if !position.Idle {
		t.Fatalf("idle = false for a freshly (re)created consumer with nothing it can ever deliver from before it existed, want true: ack floor %d, target %d",
			position.AckFloorStream, target)
	}
}

func TestTheHoldReadFindsPendingIssueEventsInBothSubjectForms(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	feed := newDispatchFeed()
	pool := testpg.ForProject(migratedPool(t))
	consumers := &Consumers{pool: pool, js: js, stream: stream, spec: ConsumerSpec{
		Project: "CAPTURE", Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()), ReadDispatchEvent: feed.read,
	}}
	send := func(subject, event string) uint64 {
		t.Helper()
		return publish(t, js, "notifications.dispatch.issue."+subject, feed.published(t, event)).Sequence
	}
	floor := send("CAPTURE-11.issue.updated", `{"id":101,"issue_key":"CAPTURE-11","seq":2,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-11","status":"todo","labels":["legion"]}}`)
	send("CAPTURE.CAPTURE-11.check.state_changed", `{"id":102,"issue_key":"CAPTURE-11","seq":3,"notify":true,"type":"check.state_changed","payload":{"issue":"CAPTURE-11","repo":"acme/widgets","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","check":"smoke","state":"yes"}}`)
	send("CAPTURE-12.issue.updated", `{"id":103,"issue_key":"CAPTURE-12","seq":3,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-12","status":"todo","labels":[]}}`)
	send("CAPTURE.CAPTURE-13.issue.closed", `{"id":104,"issue_key":"CAPTURE-13","seq":3,"notify":true,"type":"issue.closed","payload":{"key":"CAPTURE-13","status":"done"}}`)
	send("CAPTURE.CAPTURE-14.comment.answered", `{"id":105,"issue_key":"CAPTURE-14","seq":3,"notify":true,"type":"comment.answered","payload":{"id":"reply","ask_id":"ask","ask_state":"answered"}}`)
	target := send("CAPTURE.CAPTURE-15.check.state_changed", `{"id":106,"issue_key":"CAPTURE-15","seq":3,"notify":true,"type":"check.state_changed","payload":{"issue":"CAPTURE-15","repo":"acme/widgets","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","check":"smoke","state":"yes"}}`)
	feed.store("CAPTURE-15", 106, []byte(`{"id":106,"issue_key":"CAPTURE-15","seq":3,"notify":true,"type":"issue.claimed","payload":{"claim":{"actor":{"kind":"user","id":"operator"}}}}`))
	pending := send("CAPTURE.CAPTURE-11.issue.updated", `{"id":107,"issue_key":"CAPTURE-11","seq":4,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-11","status":"backlog","changed":["status"]}}`)
	send("CAPTURE.CAPTURE-16.check.state_changed", `{"id":108,"issue_key":"CAPTURE-16","seq":3,"notify":true,"type":"check.state_changed","payload":{"issue":"CAPTURE-16","repo":"acme/widgets","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","check":"smoke","state":"yes"}}`)
	if !(floor < target && target < pending) {
		t.Fatalf("want the consumer floor below the saved target and the queued mutation past it, got floor %d, target %d, mutation %d", floor, target, pending)
	}
	candidates := map[string]DispatchHold{}
	for _, key := range []string{"CAPTURE-11", "CAPTURE-12", "CAPTURE-13", "CAPTURE-14", "CAPTURE-15", "CAPTURE-16"} {
		candidates[key] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 2}
	}
	page := func(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
		if key != "CAPTURE-16" || after != 2 {
			return dispatch.EventPage{}, fmt.Errorf("unexpected history read for %s after %d", key, after)
		}
		raw, found, err := feed.read(ctx, key, 108)
		if err != nil || !found {
			return dispatch.EventPage{}, fmt.Errorf("read the passive check: found %t, error %v", found, err)
		}
		return dispatch.EventPage{Last: 3, Events: []json.RawMessage{raw}}, nil
	}
	issueRow := func(_ context.Context, key string) (dispatch.Issue, error) {
		return dispatch.Issue{Key: key, LastSeq: 3}, nil
	}
	confirmed, err := consumers.CheckDispatchHolds(testwait.Context(t), int64(floor), int64(target), candidates, page, issueRow, checkFixtureAdmission)
	if err != nil {
		t.Fatalf("CheckDispatchHolds: %v", err)
	}
	if got := slices.Sorted(maps.Keys(confirmed.Keys)); !slices.Equal(got, []string{"CAPTURE-16"}) {
		t.Fatalf("confirmed holds = %v, want only CAPTURE-16, whose post-target event is a passive check", got)
	}
	if through := confirmed.Keys["CAPTURE-16"].CheckedSeq; through != 3 {
		t.Fatalf("the proof for CAPTURE-16 checked sequence %d, want 3", through)
	}
}

func TestTheHoldHistoryNeedsItsOwnAdmissionEventsThroughTheListing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	consumers := &Consumers{pool: pool, js: js, stream: stream, spec: ConsumerSpec{
		Project: "CAPTURE", Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	}}
	const claimed = "CAPTURE-24"
	const changedDuringProof = "CAPTURE-26"
	const changedAfterPage = "CAPTURE-27"
	var revisionMoved atomic.Bool
	if _, err := ApplyFact(ctx, pool, "dispatch", "dispatch-204", DispatchClaim{Key: claimed, Seq: 3, ClaimedBy: "user:operator"}); err != nil {
		t.Fatal(err)
	}
	target := publish(t, js, "notifications.dispatch.issue.CAPTURE-99.comment.created", []byte("{}")).Sequence
	history := map[string]dispatch.EventPage{
		"CAPTURE-21": {Last: 3, Events: []json.RawMessage{
			json.RawMessage(`{"id":201,"issue_key":"CAPTURE-21","seq":3,"notify":true,"type":"comment.created","payload":{"id":"note"}}`),
		}},
		"CAPTURE-22": {Last: 3, Events: []json.RawMessage{
			json.RawMessage(`{"id":202,"issue_key":"CAPTURE-22","seq":3,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-22","status":"backlog"}}`),
		}},
		"CAPTURE-23": {Last: 4, Events: []json.RawMessage{
			json.RawMessage(`{"id":203,"issue_key":"CAPTURE-23","seq":4,"notify":true,"type":"comment.created","payload":{"id":"note"}}`),
		}},
		claimed: {Last: 3, Events: []json.RawMessage{
			json.RawMessage(`{"id":204,"issue_key":"CAPTURE-24","seq":3,"notify":true,"type":"issue.claimed","payload":{"claim":{"actor":{"kind":"user","id":"operator"}}}}`),
		}},
		"CAPTURE-25": {Last: 3, Events: []json.RawMessage{
			json.RawMessage(`{"id":205,"issue_key":"CAPTURE-25","seq":3,"notify":true,"type":"issue.claimed","payload":{"claim":{"actor":{"kind":"user","id":"operator"}}}}`),
		}},
		changedDuringProof: {Last: 4, Events: []json.RawMessage{
			json.RawMessage(`{"id":206,"issue_key":"CAPTURE-26","seq":3,"notify":true,"type":"comment.created","payload":{"id":"note"}}`),
			json.RawMessage(`{"id":207,"issue_key":"CAPTURE-26","seq":4,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-26","status":"backlog","changed":["status"]}}`),
		}},
		changedAfterPage: {Last: 3, Events: []json.RawMessage{
			json.RawMessage(`{"id":208,"issue_key":"CAPTURE-27","seq":3,"notify":true,"type":"comment.created","payload":{"id":"note"}}`),
		}},
	}
	page := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if events, ok := history[key]; ok {
			if after == 2 {
				if key == changedAfterPage {
					revisionMoved.Store(true)
				}
				return events, nil
			}
			if key == changedDuringProof && after == 3 {
				return dispatch.EventPage{Last: 4, Events: events.Events[1:]}, nil
			}
		}
		return dispatch.EventPage{Last: after}, nil
	}
	issueRow := func(_ context.Context, key string) (dispatch.Issue, error) {
		seq := history[key].Last
		if key == changedAfterPage && revisionMoved.Load() {
			seq++
		}
		return dispatch.Issue{Key: key, LastSeq: seq}, nil
	}
	candidates := map[string]DispatchHold{}
	for key := range history {
		candidates[key] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 3}
	}
	confirmed, err := consumers.CheckDispatchHolds(ctx, 0, int64(target), candidates, page, issueRow, checkFixtureAdmission)
	if err != nil {
		t.Fatalf("CheckDispatchHolds: %v", err)
	}
	if got := slices.Sorted(maps.Keys(confirmed.Keys)); !slices.Equal(got, []string{"CAPTURE-21", claimed}) {
		t.Fatalf("confirmed holds = %v, want only the passive comment (CAPTURE-21) and recorded claim (%s)", got, claimed)
	}
	if !revisionMoved.Load() {
		t.Fatal("the issue that advances after its history page was never read")
	}
}

func TestHoldProofUsesOnlyItsOwnRecordedGiveUpAtTheFloor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	consumers := &Consumers{pool: pool, stream: stream, spec: ConsumerSpec{Project: "CAPTURE", Clock: clock.Real()}}
	records := record.NewStore()
	history := map[string]json.RawMessage{}
	candidates := map[string]DispatchHold{}
	feed := newDispatchFeed()
	for _, item := range []struct {
		key      string
		event    int64
		failedID int64
		gaveUp   bool
	}{
		{"CAPTURE-41", 401, 401, true},
		{"CAPTURE-42", 402, 402, false},
		{"CAPTURE-43", 403, 404, true},
	} {
		history[item.key] = json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":3,"notify":true,"type":"issue.updated","payload":{"key":%q,"status":"todo","labels":["legion"]}}`, item.event, item.key, item.key))
		candidates[item.key] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 3}
		subject := "notifications.dispatch.issue.CAPTURE." + item.key + ".issue.updated"
		failed := history[item.key]
		if item.failedID != item.event {
			failed = json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":1,"notify":true,"type":"issue.updated","payload":{"key":%q,"status":"todo","labels":["legion"]}}`, item.failedID, item.key, item.key))
		}
		payload := feed.published(t, string(failed))
		ack := publish(t, js, subject, payload)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			at := time.Now()
			failure, err := records.NoteFailure(ctx, tx, record.IntakeMessage{
				Project: "CAPTURE", Consumer: "legion-go-CAPTURE-dispatch", Subject: subject,
				StreamSeq: ack.Sequence, StoredAt: at, Payload: payload, EventSource: "dispatch", EventID: fmt.Sprintf("dispatch-%d", item.failedID),
			}, 3, "the issue update failed", at)
			if err != nil || !item.gaveUp {
				return err
			}
			_, gaveUp, err := records.GiveUpIntakeMessage(ctx, tx, "CAPTURE", failure.ID, record.GiveUpBound, "the issue update failed", at)
			if err != nil || !gaveUp {
				return fmt.Errorf("record give-up for %s: updated %t, error %v", item.key, gaveUp, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	target := int64(publish(t, js, "notifications.dispatch.issue.CAPTURE-99.comment.created", []byte("{}")).Sequence)
	page := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if after != 2 || history[key] == nil {
			return dispatch.EventPage{}, fmt.Errorf("unexpected history request for %s after %d", key, after)
		}
		return dispatch.EventPage{Last: 3, Events: []json.RawMessage{history[key]}}, nil
	}
	row := func(_ context.Context, key string) (dispatch.Issue, error) {
		return dispatch.Issue{Key: key, LastSeq: 3}, nil
	}
	before, err := consumers.CheckDispatchHolds(ctx, target-1, target, candidates, page, row, checkFixtureAdmission)
	if err != nil || len(before.Keys) != 0 {
		t.Fatalf("confirmed below the floor = %v, error %v, want no proofs", before.Keys, err)
	}
	atFloor, err := consumers.CheckDispatchHolds(ctx, target, target, candidates, page, row, checkFixtureAdmission)
	if keys := slices.Sorted(maps.Keys(atFloor.Keys)); err != nil || !slices.Equal(keys, []string{"CAPTURE-41"}) {
		t.Fatalf("confirmed at the floor = %v, error %v, want only the key with its own recorded give-up", keys, err)
	}
}

func TestHoldReceiptReadersCanOverlapOnTheSupervisionPool(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	js, stream := testJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	overlap := &overlappingHoldReads{BeginPool: pool, firstHeld: make(chan struct{}), secondTried: make(chan struct{})}
	consumers := &Consumers{pool: overlap, stream: stream, spec: ConsumerSpec{Project: "CAPTURE", Clock: clock.Real()}}
	feed := newDispatchFeed()
	candidates := map[string]DispatchHold{}
	history := make(map[string]json.RawMessage)
	var target uint64
	for n, key := range []string{"CAPTURE-31", "CAPTURE-32"} {
		id := int64(n + 301)
		event := fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":3,"notify":true,"type":"issue.claimed","payload":{"claim":{"actor":{"kind":"user","id":"operator"}}}}`, id, key)
		if _, err := ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("dispatch-%d", id), DispatchClaim{Key: key, Seq: 3, ClaimedBy: "user:operator"}); err != nil {
			t.Fatal(err)
		}
		published := feed.published(t, event)
		history[key] = json.RawMessage(event)
		target = publish(t, js, "notifications.dispatch.issue.CAPTURE."+key+".issue.claimed", published).Sequence
		candidates[key] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 2}
	}
	page := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if after != 2 || history[key] == nil {
			return dispatch.EventPage{}, fmt.Errorf("unexpected history read for %s after %d", key, after)
		}
		return dispatch.EventPage{Last: 3, Events: []json.RawMessage{history[key]}}, nil
	}
	issueRow := func(_ context.Context, key string) (dispatch.Issue, error) {
		return dispatch.Issue{Key: key, LastSeq: 3}, nil
	}
	confirmed, err := consumers.CheckDispatchHolds(pg.Track(ctx, pg.ClassSupervise), 0, int64(target), candidates, page, issueRow, checkFixtureAdmission)
	if got, want := slices.Sorted(maps.Keys(confirmed.Keys)), []string{"CAPTURE-31", "CAPTURE-32"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("confirmed holds = %v, error %v, want both issues whose claims already applied", got, err)
	}
	if reads := overlap.calls.Load(); reads < 2 {
		t.Fatalf("receipt transactions = %d, want at least one from each overlapping worker", reads)
	}
}

func checkFixtureAdmission(_ context.Context, key string, seq int64) (bool, error) {
	if seq != 3 {
		return false, fmt.Errorf("admission check of %s at sequence %d, want 3", key, seq)
	}
	return true, nil
}

type overlappingHoldReads struct {
	pg.BeginPool
	calls       atomic.Int32
	firstHeld   chan struct{}
	secondTried chan struct{}
}

func (p *overlappingHoldReads) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	switch p.calls.Add(1) {
	case 1:
		tx, err := p.BeginPool.BeginTx(ctx, options)
		close(p.firstHeld)
		if err != nil {
			return nil, err
		}
		select {
		case <-p.secondTried:
			return tx, nil
		case <-ctx.Done():
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, ctx.Err()
		}
	case 2:
		select {
		case <-p.firstHeld:
			tx, err := p.BeginPool.BeginTx(ctx, options)
			close(p.secondTried)
			return tx, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	default:
		return p.BeginPool.BeginTx(ctx, options)
	}
}

func TestDispatchPositionIsNotIdleWhileTheStoreHoldsAMessageTheConsumerHasNotCounted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served, _ := testJetStream(t)
	standIn := &lagStandIn{JetStream: served}
	logs := &lockedBuffer{}
	clock := clocktest.New(time.Now())
	spec := consumerSpec(logs)
	spec.Clock = clock
	consumers, err := OpenConsumers(ctx, standIn, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	standIn.uncounted = true
	reading := func(read func(context.Context) (DispatchConsumerPosition, error)) DispatchConsumerPosition {
		t.Helper()
		bounded, cancel := rowRead(t)()
		defer cancel()
		position, err := read(bounded)
		if err != nil {
			t.Fatalf("reading the Dispatch consumer's position: %v", err)
		}
		return position
	}
	position := func() DispatchConsumerPosition { return reading(consumers.DispatchPosition) }
	readingCut := func(read func(context.Context) (DispatchConsumerPosition, error)) DispatchConsumerPosition {
		t.Helper()
		bounded, cancel := rowRead(t)()
		defer cancel()
		type answer struct {
			Position DispatchConsumerPosition
			Err      error
		}
		got := answerOnceArmed(t, clock, "the reading", fmt.Sprintf("the stored-message get armed at its %s bound", consumerOldestBound),
			[]time.Time{clock.Now().Add(consumerOldestBound)}, func() answer {
				position, err := read(bounded)
				return answer{position, err}
			})
		if got.Err != nil {
			t.Fatalf("reading the Dispatch consumer's position: %v", got.Err)
		}
		return got.Position
	}

	publish(t, served, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	if got := position(); !got.Idle {
		t.Fatalf("position with only a GitHub message stored = %+v, want idle: the Dispatch consumer's filter never matches it", got)
	}

	publish(t, served, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	if got := position(); got.Idle {
		t.Fatalf("position with a Dispatch message stored and not yet counted = %+v, want not idle", got)
	}

	never := func(ctx context.Context) (*jetstream.RawStreamMsg, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for _, failing := range []struct {
		name   string
		getMsg func(context.Context) (*jetstream.RawStreamMsg, error)
		err    string
		read   func(func(context.Context) (DispatchConsumerPosition, error)) DispatchConsumerPosition
	}{
		{"refused", func(context.Context) (*jetstream.RawStreamMsg, error) {
			return nil, errors.New("nats: permissions violation")
		}, "nats: permissions violation", reading},
		{"never answered", never, context.DeadlineExceeded.Error(), readingCut},
	} {
		standIn.getMsg = failing.getMsg
		for _, method := range []struct {
			name string
			read func(context.Context) (DispatchConsumerPosition, error)
		}{
			{"DispatchPosition", consumers.DispatchPosition},
			{"ReconcilePosition", consumers.ReconcilePosition},
		} {
			logs.Reset()
			if got := failing.read(method.read); got.Idle {
				t.Errorf("%s with the stored-message get %s = %+v, want busy", method.name, failing.name, got)
			}
			if line := logLine(logs.String(), "level=WARN", "loaded NATS server", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", failing.err); line == "" {
				t.Errorf("%s logs with the stored-message get %s = %q, want a WARN line naming both causes and the error", method.name, failing.name, logs.String())
			}
		}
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
			before := consumers.github.CachedInfo().Created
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
			if got := consumers.github.CachedInfo().Created; !got.Equal(before) {
				t.Fatal("SetRepositories replaced the durable; this test must update it in place")
			}
			if got := recoveries.Load() - initial; got != 0 {
				t.Fatalf("updating a live durable marked startup reads %d times, want 0", got)
			}
		})
	}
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
