package intake

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
		var err error
		old, err = record.AdoptIntakeEpoch(ctx, tx, record.IntakeEpoch{Consumer: logical, Physical: logical,
			StreamCreated: now, Filters: []string{"notifications.github.old.>"},
			StartSeq: 1, CheckpointSeq: 2, CheckpointTime: now})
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
