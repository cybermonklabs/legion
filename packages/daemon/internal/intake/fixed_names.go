package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/natsgrant"

	"github.com/sjawhar/legion/daemon/internal/store"
)

type fixedNaming struct {
	js     jetstream.JetStream
	pool   store.TxPool
	spec   ConsumerSpec
	remade *remadeFailures
	always []string
}

func newFixedNaming(js jetstream.JetStream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, rows []natsgrant.DaemonConsumer) *fixedNaming {
	f := &fixedNaming{js: js, pool: pool, spec: spec, remade: remade}
	for _, row := range rows {
		if row.FixedName {
			f.always = append(f.always, row.Name)
		}
	}
	return f
}

func (f *fixedNaming) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return openConsumer(ctx, f.js, f.pool, f.spec, f.remade, config, slices.Contains(f.always, config.Durable))
}

func (f *fixedNaming) again(ctx context.Context, physical string) (jetstream.Consumer, error) {
	consumer, err := f.js.Consumer(ctx, notificationStream, physical)
	eventline.APIError("fixedNaming.again", "CONSUMER.INFO", err)
	return consumer, err
}

func (f *fixedNaming) info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	consumer, err := readEachTry(ctx, f.spec.Clock, func(ctx context.Context) (jetstream.Consumer, error) {
		return f.js.Consumer(ctx, notificationStream, name)
	})
	eventline.APIError("fixedNaming.info", "CONSUMER.INFO", err)
	if err != nil {
		return nil, err
	}
	return consumer.CachedInfo(), nil
}

func (f *fixedNaming) connection(string) *nats.Conn { return f.js.Conn() }

func (f *fixedNaming) watch(context.Context) error { return nil }

func (f *fixedNaming) close() {}

type unconvertedNaming struct {
	*fixedNaming

	marker struct {
		sync.Mutex
		reconnects uint64
		converted  error
	}
}

func newUnconvertedNaming(fixed *fixedNaming) *unconvertedNaming {
	f := &unconvertedNaming{fixedNaming: fixed}
	f.marker.reconnects = fixed.js.Conn().Stats().Reconnects
	return f
}

func (f *unconvertedNaming) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if err := f.rereadMarker(ctx); err != nil {
		return nil, err
	}
	return f.fixedNaming.open(ctx, config)
}

func (f *unconvertedNaming) watch(ctx context.Context) error {
	ticker := time.NewTicker(markerCheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		read, cancel := context.WithTimeout(ctx, markerReadBound)
		err := f.rereadMarker(read)
		cancel()
		if errors.Is(err, errStoreConverted) {
			return err
		}
	}
}

const (
	markerCheckEvery = 250 * time.Millisecond
	markerReadBound  = 30 * time.Second
)

func (f *unconvertedNaming) rereadMarker(ctx context.Context) error {
	f.marker.Lock()
	converted, seen := f.marker.converted, f.marker.reconnects
	f.marker.Unlock()
	if converted != nil {
		return converted
	}
	reconnects := f.js.Conn().Stats().Reconnects
	if reconnects == seen {
		return nil
	}
	err := refuseConvertedStore(ctx, f.pool, f.spec.Project)
	f.marker.Lock()
	defer f.marker.Unlock()
	switch {
	case errors.Is(err, errStoreConverted):
		f.marker.converted = err
	case err == nil:
		f.marker.reconnects = max(f.marker.reconnects, reconnects)
	}
	return err
}

var errStoreConverted = errors.New("intake_consumers says this database's durable consumers were converted to fresh names (cutover done), and legion.yaml's consumer_names is fixed: set consumer_names: fresh, since a converted store must not run the fixed names")

func refuseConvertedStore(ctx context.Context, pool store.TxPool, project string) error {
	family, err := consumernames.DaemonFamily(project)
	if err != nil {
		return fmt.Errorf("intake: the selection store of project %q: %w", project, err)
	}
	wait := markerReadWait
	for {
		state, err := store.ReadOnly(ctx, pool, "read the cutover marker of intake_consumers", func(ctx context.Context, tx pgx.Tx) (consumernames.StoreState, error) {
			marker, err := pgstore.New(family, tx)
			if err != nil {
				return consumernames.StoreState{}, err
			}
			return marker.State(ctx)
		})
		switch {
		case err == nil && state.Cutover == consumernames.CutoverDone:
			return errStoreConverted
		case err == nil, errors.Is(err, consumernames.ErrNoStore), errors.Is(err, consumernames.ErrNoSentinel):
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("read the cutover marker of intake_consumers, which the fixed names never start without: %w", err)
		case <-time.After(wait):
		}
		wait = min(2*wait, markerReadWaitMost)
	}
}

const (
	markerReadWait     = 250 * time.Millisecond
	markerReadWaitMost = 5 * time.Second
)
