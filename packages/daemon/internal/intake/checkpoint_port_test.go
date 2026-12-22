package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAMigratedEpochAdoptsSurvivingConsumers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	cases := []struct {
		config   jetstream.ConsumerConfig
		kind     durableKind
		subject  string
		envelope []byte
	}{
		{dispatchConsumerConfig(spec, nil), dispatchDurable, issueSubject("CAPTURE-3"), capturedIssueUpdatedEnvelope(t)},
		{githubConsumerConfig(spec, spec.Repositories), githubDurable, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1)},
	}
	deliver := func(config jetstream.ConsumerConfig, subject string, envelope []byte) uint64 {
		t.Helper()
		sent := publish(t, js, subject, envelope)
		if got := fetchSeqs(t, stream, config.Durable); !slices.Equal(got, []uint64{sent.Sequence}) {
			t.Fatalf("%s delivered %v, want [%d]", config.Durable, got, sent.Sequence)
		}
		return sent.Sequence
	}
	for _, tc := range cases {
		if _, err := stream.CreateConsumer(ctx, tc.config); err != nil {
			t.Fatal(err)
		}
		seq := deliver(tc.config, tc.subject, tc.envelope)
		// Seed the same columns as the migration; no physical name, stream identity, or filters.
		if _, err := pool.Exec(ctx, `insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at)
			values ($1, 1, 0, $2, now(), now())`, tc.config.Durable, int64(seq)); err != nil {
			t.Fatal(err)
		}
	}
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	reconciled, reconcileErr := consumers.ReconcilePosition(ctx)
	position, positionErr := consumers.DispatchPosition(ctx)
	if reconcileErr != nil || positionErr != nil || !reconciled.Idle || !position.Idle {
		t.Errorf("surviving Dispatch consumer after upgrade: reconcile = %+v, %v; dispatch = %+v, %v; want both idle",
			reconciled, reconcileErr, position, positionErr)
	}
	target, err := consumers.GitHubTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := consumers.GitHubCaughtUp(ctx, target); err != nil || !status.CaughtUp {
		t.Errorf("surviving GitHub consumer after upgrade: catch-up = %+v, %v; want caught up", status, err)
	}
	for _, tc := range cases {
		next := deliver(tc.config, tc.subject, tc.envelope)
		if err := consumers.checkpointConsumer(ctx, consumers.durables[tc.kind]); err != nil {
			t.Fatal(err)
		}
		epoch, found, err := consumers.latestEpoch(ctx, tc.config.Durable)
		if err != nil || !found || epoch.Epoch != 1 || epoch.FilterGeneration != 1 || epoch.CheckpointSeq != next {
			t.Errorf("%s migrated epoch after the first checkpoint: %+v (found %t, %v); want epoch 1, generation 1, checkpoint %d",
				tc.config.Durable, epoch, found, err, next)
		}
	}
}

func TestAReplacementEpochFinishesBindingAfterAFailedOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	first := openIntake(t, js, pool, spec)
	t.Cleanup(first.Close)
	name := dispatchConsumerName(spec.Project)
	original, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	// Replace the durable directly in JetStream; the daemon has not prepared its epoch.
	if _, err := stream.CreateConsumer(ctx, original.CachedInfo().Config); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `create function refuse_epoch_open() returns trigger language plpgsql as $$
		begin raise exception 'planted epoch open failure'; end $$;
		create trigger refuse_epoch_open before update on intake_epochs for each row
		when (old.opened_at is null and new.opened_at is not null) execute function refuse_epoch_open()`); err != nil {
		t.Fatal(err)
	}
	rejected, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if rejected != nil {
		rejected.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "planted epoch open failure") {
		t.Fatalf("open after out-of-band replacement = %v; want the planted epoch-open failure", err)
	}
	partial, found, err := first.latestEpoch(ctx, name)
	if err != nil || !found || partial.Epoch != 2 || partial.ConsumerCreated.IsZero() || !partial.OpenedAt.IsZero() {
		t.Fatalf("epoch after the refused open = %+v, found %v, %v; want epoch 2 bound to the replacement but unopened", partial, found, err)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse_epoch_open on intake_epochs`); err != nil {
		t.Fatal(err)
	}
	reopened := openIntake(t, js, pool, spec)
	t.Cleanup(reopened.Close)
	event := publish(t, js, issueSubject("CAPTURE-3"), capturedIssueUpdatedEnvelope(t))
	if got := fetchSeqs(t, stream, name); !slices.Equal(got, []uint64{event.Sequence}) {
		t.Fatalf("replacement delivered %v, want [%d]", got, event.Sequence)
	}
	if err := reopened.checkpointConsumer(ctx, reopened.durables[dispatchDurable]); err != nil {
		t.Fatal(err)
	}
	epoch, found, err := reopened.latestEpoch(ctx, name)
	if err != nil || !found || epoch.Epoch != 2 || epoch.FilterGeneration != 1 ||
		epoch.OpenedAt.IsZero() || epoch.CheckpointSeq != event.Sequence {
		t.Fatalf("epoch on retry = %+v, found %v, %v; want epoch 2 opened with its filter generation unchanged and checkpoint %d",
			epoch, found, err, event.Sequence)
	}
}

func TestAFreshConsumerMeasuresRetentionAgainBeforeCreatingItsReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	name := WakeConsumerName(spec.Project)
	checkpoint := publishWakes(t, js, 1)[0]
	old := selectionOf(t, pool, name).Current
	if got := fetchSeqs(t, stream, old); !slices.Equal(got, []uint64{checkpoint}) {
		t.Fatalf("old consumer delivered %v, want [%d]", got, checkpoint)
	}
	d := consumers.durables[wakeDurable]
	if err := consumers.checkpointConsumer(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteConsumer(ctx, old); err != nil {
		t.Fatal(err)
	}
	messages := publishWakes(t, js, 3)
	purged := false
	consumers.js = afterEpochStreamRead{JetStream: js, after: func() {
		if !purged {
			purged = true
			if err := stream.Purge(ctx, jetstream.WithPurgeSequence(messages[2])); err != nil {
				t.Fatal(err)
			}
		}
	}}
	if err := consumers.remakeConsumer(ctx, d); err != nil {
		t.Fatal(err)
	}
	epoch, found, err := consumers.latestEpoch(ctx, name)
	if !purged || err != nil || !found || epoch.Gap == nil || epoch.Gap.Reason != record.IntakeGapRetention ||
		epoch.Gap.From != messages[0] || epoch.Gap.To != messages[1] {
		t.Fatalf("epoch after retention during reservation = %+v, found %v, %v; want a retention gap from %d through %d",
			epoch, found, err, messages[0], messages[1])
	}
}

type afterEpochStreamRead struct {
	jetstream.JetStream
	after func()
}

func (s afterEpochStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err == nil {
		s.after()
	}
	return stream, err
}

func TestAFreshBootAppliesFromTheEarlierRecoveryPosition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		floor, migrated int
	}{
		{"acknowledgement floor is earlier", 1, 3},
		{"migrated position is earlier", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			createWrites(t, pool)
			cutover(t, pool, consumernames.CutoverDone)
			js, stream, _ := freshJetStream(t)
			spec := freshSpec(t, &lockedBuffer{}, js)
			logical := githubConsumerName(spec.Project)
			var events [4]*jetstream.PubAck
			for i := range events {
				number := i + 1
				events[i] = publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number),
					pullRequestOpenedEnvelope(t, number))
			}
			gone := consumernames.FreshName(logical)
			putRecord(t, pool, logical, consumernames.Record{Current: gone, Start: events[0].Sequence,
				LastFloor: &consumernames.Floor{Floor: events[tc.floor-1].Sequence, Name: gone, StreamID: sentinelStreamID}})
			// pr-1 and pr-3 were applied. Starting at either larger bound would omit pr-2.
			if _, err := pool.Exec(ctx, `insert into processed_events (source, event_id) values ('github', 'pr-opened-1'), ('github', 'pr-opened-3')`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at)
				values ($1, 1, 0, $2, now(), now())`, logical, int64(events[tc.migrated-1].Sequence)); err != nil {
				t.Fatal(err)
			}
			consumers := openIntake(t, js, pool, spec)
			defer consumers.Close()
			handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
				opened := fact.(PullRequestOpened)
				_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprintf("pr-%d", opened.Number))
				return Result{}, err
			})
			defer runConsumers(t, consumers, handler)()
			selected := selectionOf(t, pool, logical)
			assertAcknowledgedThrough(t, stream, selected.Current, events[3])
			if applied := writeHandlers(t, pool); !slices.Equal(applied, []string{"pr-2", "pr-4"}) {
				t.Errorf("recovered durable applied %v, want [pr-2 pr-4]", applied)
			}
			if selected.Start != events[1].Sequence {
				t.Errorf("recovered durable reserved stream sequence %d, want %d", selected.Start, events[1].Sequence)
			}
		})
	}
}

func TestAFreshBootRecordsLossWhileAConsumerOfAMigratedEpochIsMissing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	logical := dispatchConsumerName(spec.Project)
	first := publish(t, js, issueSubject("CAPTURE-3"), capturedIssueUpdatedEnvelope(t))
	lost := publish(t, js, issueSubject("CAPTURE-3"), capturedIssueUpdatedEnvelope(t))
	keep := publish(t, js, issueSubject("CAPTURE-3"), capturedIssueUpdatedEnvelope(t))
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(keep.Sequence)); err != nil {
		t.Fatal(err)
	}
	gone := consumernames.FreshName(logical)
	putRecord(t, pool, logical, consumernames.Record{Current: gone, Start: first.Sequence,
		LastFloor: &consumernames.Floor{Floor: first.Sequence, Name: gone, StreamID: sentinelStreamID}})
	if _, err := pool.Exec(ctx, `insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at)
		values ($1, 1, 0, $2, now(), now())`, logical, int64(keep.Sequence)); err != nil {
		t.Fatal(err)
	}
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	epoch, found, err := consumers.latestEpoch(ctx, logical)
	selected := selectionOf(t, pool, logical)
	info := heldInfo(t, stream, selected.Current)
	// JetStream can deliver only retained messages even if the proven start is earlier.
	if info == nil || selected.Start != lost.Sequence || info.Config.OptStartSeq != selected.Start {
		t.Errorf("selected start %d, consumer %+v; want both to reserve sequence %d", selected.Start, info, lost.Sequence)
	}
	if err != nil || !found || epoch.Gap == nil || epoch.Gap.Reason != record.IntakeGapRetention ||
		epoch.Gap.From != lost.Sequence || epoch.Gap.To != lost.Sequence || epoch.StartSeq != lost.Sequence ||
		epoch.CheckpointDispatchID != 0 {
		t.Fatalf("epoch after replacing a migrated consumer = %+v, found %v, %v; want the gap at %d, start %d and no cursor",
			epoch, found, err, lost.Sequence, lost.Sequence)
	}
}

func TestTwoLostDurablesRemakeUnderIndependentPoolMarks(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	consumers.sweepEvery = time.Hour
	names := map[string]time.Time{}
	stopped := make(chan struct{})
	ready := make(chan struct{}, 2)
	defer func() {
		select {
		case <-stopped:
		default:
			close(stopped)
		}
	}()
	for _, kind := range []durableKind{githubDurable, wakeDurable} {
		d := consumers.durables[kind]
		names[d.name] = d.consumer.CachedInfo().Created
		d.consumer = stopFetchOnSignal{Consumer: d.consumer, started: ready, stopped: stopped}
	}
	run, cancel := context.WithCancel(pg.Worker(ctx, pg.ClassFacts))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run) }()
	for range 2 {
		select {
		case <-ready:
		case err := <-done:
			t.Fatalf("intake stopped before starting both consumers: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// Hold the reconnect watch's read transaction while the other workers remake consumers.
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	var pid int32
	if _, err := lock.Exec(ctx, `lock intake_consumers in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	if err := lock.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := js.Conn().ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	blockedReads := func() int {
		t.Helper()
		var waiting int
		if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and query like 'select record, revision from %' and $1 = any(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}
	testwait.Eventually(t, "the reconnect watch holds a connection while waiting for the selection table", func() bool { return blockedReads() == 1 })
	for physical := range names {
		if err := stream.DeleteConsumer(ctx, physical); err != nil {
			t.Fatal(err)
		}
	}
	close(stopped)
	testwait.Eventually(t, "the reconnect watch and a remake separately hold connections while waiting for the selection table", func() bool {
		select {
		case err := <-done:
			t.Fatalf("intake stopped while the two durables were lost: %v", err)
		default:
		}
		return blockedReads() == 2
	})
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "both replacement consumers are open and fetching", func() bool {
		select {
		case err := <-done:
			t.Fatalf("intake stopped before remaking both durables: %v", err)
		default:
		}
		// JetStream can report a new durable before its epoch is bound. Wait for the daemon
		// to register the replacement fetch before canceling its database context.
		consumers.mu.Lock()
		defer consumers.mu.Unlock()
		for _, kind := range []durableKind{githubDurable, wakeDurable} {
			d := consumers.durables[kind]
			info := d.consumer.CachedInfo()
			if !info.Created.After(names[d.name]) || d.gate.stop == nil {
				return false
			}
		}
		return true
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("stop intake after both remakes: %v", err)
	}
}

// The first fetches both see a closed delivery channel after the test deletes their real
// JetStream consumers. Subsequent opens use JetStream normally.
type stopFetchOnSignal struct {
	jetstream.Consumer
	started chan<- struct{}
	stopped <-chan struct{}
}

func (c stopFetchOnSignal) Consume(jetstream.MessageHandler, ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	c.started <- struct{}{}
	return signaledFetchStop{c.stopped}, nil
}

type signaledFetchStop struct{ stopped <-chan struct{} }

func (c signaledFetchStop) Stop()                   {}
func (c signaledFetchStop) Drain()                  {}
func (c signaledFetchStop) Closed() <-chan struct{} { return c.stopped }

func TestAFreshBootAdoptsTheEpochOfACandidateThatReachedJetStream(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	logical := WakeConsumerName(spec.Project)
	seqs := publishWakes(t, js, 3)
	candidate := consumernames.FreshName(logical)
	putRecord(t, pool, logical, consumernames.Record{Start: seqs[1], Op: &consumernames.Op{
		Kind: consumernames.OpCreate, Candidate: candidate, Owner: "a daemon stopped after its create", ReservedAt: time.Now(),
	}})
	tracked := testpg.ForProject(pool)
	if err := writeTyped(ctx, tracked, func(ctx context.Context, tx pg.Tx) error {
		_, err := record.StartIntakeEpoch(ctx, tx, record.IntakeEpoch{Consumer: logical, Physical: candidate,
			StreamCreated: stream.CachedInfo().Created, Filters: []string{legionWakeSubject},
			StartSeq: seqs[1], CheckpointSeq: seqs[0], CheckpointTime: time.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: candidate, FilterSubject: legionWakeSubject,
		AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: seqs[1],
		Metadata: map[string]string{consumernames.LogicalMetadataKey: logical}}); err != nil {
		t.Fatal(err)
	}
	calls := watchConsumerCalls(t, js.Conn())
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	epoch, found, err := consumers.latestEpoch(ctx, logical)
	if err != nil || !found || epoch.Epoch != 1 || epoch.Physical != candidate || epoch.OpenedAt.IsZero() || epoch.StartSeq != seqs[1] {
		t.Fatalf("candidate %s did not open its prepared epoch: %+v (found %t, %v)", candidate, epoch, found, err)
	}
	selected := selectionOf(t, pool, logical)
	if selected.Current != candidate || selected.Op != nil || selected.Start != epoch.StartSeq {
		t.Fatalf("selection %+v does not name the same candidate and start as epoch %+v", selected, epoch)
	}
	for _, name := range calls.created(t) {
		if consumernames.LogicalOf(name) == logical {
			t.Fatalf("boot created another durable %s despite the surviving candidate %s", name, candidate)
		}
	}
}

func TestADelayedCheckpointCannotAdvanceTheNextFilterGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testpg.ForProject(migratedPool(t))
	const logical = "legion-go-CAPTURE-github"
	now := time.Now()
	var old record.IntakeEpoch
	if err := writeTyped(ctx, pool, func(ctx context.Context, tx pg.Tx) error {
		if err := record.AdoptIntakeEpoch(ctx, tx, record.IntakeEpoch{Consumer: logical, Physical: logical,
			StreamCreated: now, Filters: []string{"notifications.github.old.>"},
			StartSeq: 1, CheckpointSeq: 2, CheckpointTime: now}); err != nil {
			return err
		}
		var found bool
		var err error
		old, found, err = record.LatestIntakeEpoch(ctx, tx, logical)
		if err == nil && !found {
			return errors.New("the adopted epoch was not recorded")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeTyped(ctx, pool, func(ctx context.Context, tx pg.Tx) error {
		generation, err := record.AdoptIntakeStream(ctx, tx, logical, old.Epoch, now, []string{"notifications.github.new.>"})
		if err == nil && generation == old.FilterGeneration {
			return errors.New("filter generation did not advance")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeTyped(ctx, pool, func(ctx context.Context, tx pg.Tx) error {
		return record.PutIntakeCheckpoint(ctx, tx, logical, old.Epoch, old.FilterGeneration, 10, now, 0)
	}); err != nil {
		t.Fatal(err)
	}
	if err := readTyped(ctx, pool, func(ctx context.Context, tx pg.Tx) error {
		epoch, found, err := record.LatestIntakeEpoch(ctx, tx, logical)
		if err != nil {
			return err
		}
		if !found || epoch.CheckpointSeq != 2 {
			t.Fatalf("a delayed sample for generation %d advanced the new generation: %+v", old.FilterGeneration, epoch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAFreshCheckpointSetsTheStartOfTheNextPhysicalReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	first := openIntake(t, js, pool, spec)
	defer first.Close()
	logical := WakeConsumerName(spec.Project)
	old := selectionOf(t, pool, logical)
	prefix := publishWakes(t, js, 3)
	if got := fetchSeqs(t, stream, old.Current); !slices.Equal(got, prefix) {
		t.Fatalf("first physical durable delivered %v, want %v", got, prefix)
	}
	if err := first.checkpointConsumer(ctx, first.durables[wakeDurable]); err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteConsumer(ctx, old.Current); err != nil {
		t.Fatal(err)
	}
	tail := publishWakes(t, js, 2)
	second := openIntake(t, js, pool, spec)
	defer second.Close()
	selected := selectionOf(t, pool, logical)
	info := heldInfo(t, stream, selected.Current)
	if selected.Current == old.Current || selected.Start != tail[0] || info == nil || info.Config.OptStartSeq != selected.Start {
		t.Fatalf("selection %+v and consumer %+v must both start at the next sequence %d on a new physical name", selected, info, tail[0])
	}
	if got := fetchSeqs(t, stream, selected.Current); !slices.Equal(got, tail) {
		t.Fatalf("new physical durable delivered %v, want %v", got, tail)
	}
}
