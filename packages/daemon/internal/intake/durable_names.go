package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
	"github.com/sjawhar/envoy/eventline"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const nameNotSettledLine = "intake: a durable consumer's physical name could not be settled"

const (
	operationUpdate  consumernames.Operation = "update"
	operationConnect consumernames.Operation = "connect"
	operationInfo    consumernames.Operation = "info"
)

type readFailure struct {
	op       consumernames.Operation
	physical string
	err      error
}

func (r *readFailure) Error() string { return r.err.Error() }
func (r *readFailure) Unwrap() error { return r.err }

var errCheckpointWithoutRecord = errors.New("intake: a durable consumer has a checkpoint and no selection record")

func daemonStore(pool Pool, project string) (*pgstore.Store, error) {
	family, err := consumernames.DaemonFamily(project)
	if err != nil {
		return nil, fmt.Errorf("intake: the selection store of project %q: %w", project, err)
	}
	return pgstore.New(family, pool)
}

type durableNames struct {
	names     *consumernames.Names
	naming    consumernames.Naming
	store     *pgstore.Store
	pool      Pool
	project   string
	logger    *slog.Logger
	connect   func(ctx context.Context, name string) (*nats.Conn, error)
	remade    *remadeFailures
	own       jetstream.JetStream
	toldOfGap func(durable string)

	mu          sync.Mutex
	generations map[string]jetstream.JetStream
	opening     map[string]int
}

func GenerationConnection(physical string) string {
	logical := consumernames.LogicalOf(physical)
	return logical + "/" + strings.TrimPrefix(physical, logical+"~")
}

func daemonNaming(project string) (consumernames.Naming, error) {
	family, err := consumernames.DaemonFamily(project)
	if err != nil {
		return consumernames.Naming{}, fmt.Errorf("intake: the naming of project %q: %w", project, err)
	}
	return consumernames.FamilyNaming(family, dispatchConsumerName(project))
}

func newDurableNames(own jetstream.JetStream, pool Pool, spec ConsumerSpec, remade *remadeFailures) (*durableNames, error) {
	store, err := daemonStore(pool, spec.Project)
	if err != nil {
		return nil, err
	}
	naming, err := daemonNaming(spec.Project)
	if err != nil {
		return nil, err
	}
	d := &durableNames{naming: naming, store: store, pool: pool, project: spec.Project, logger: spec.Logger, connect: spec.Connect, remade: remade,
		own: own, toldOfGap: spec.toldOfGap, generations: map[string]jetstream.JetStream{}, opening: map[string]int{}}
	d.names = consumernames.New(consumernames.Config{
		Store:             store,
		Server:            durableServer{d},
		Prefix:            naming.Prefix,
		Fixed:             naming.Fixed,
		Metadata:          naming.Metadata,
		CheckKey:          naming.CheckKey,
		Floor:             func(info *jetstream.ConsumerInfo) uint64 { return info.AckFloor.Stream },
		StreamID:          d.streamID,
		MissingRecord:     d.missingRecord,
		NativeFirstCreate: true,
		NoDelete:          true,
		Owner:             fmt.Sprintf("legion daemon %s, pid %d", spec.Project, os.Getpid()),
		Now:               spec.Clock.Now,
		CreateBound:       createBound,
		Reserved: func(ctx context.Context, _ string, op consumernames.Op) error {
			_, err := d.on(ctx, op.Candidate)
			return err
		},
	})
	return d, nil
}

const createBound = 30 * time.Second

func (d *durableNames) on(ctx context.Context, physical string) (jetstream.JetStream, error) {
	d.mu.Lock()
	open, ok := d.generations[physical]
	d.mu.Unlock()
	if ok {
		return open, nil
	}
	if consumernames.LogicalOf(physical) == physical {
		return nil, fmt.Errorf("consumer %s is no fresh name, which no generation's connection is granted", physical)
	}
	name := GenerationConnection(physical)
	conn, err := d.dial(ctx, name)
	if err != nil {
		return nil, &readFailure{op: operationConnect, physical: physical, err: fmt.Errorf("connect %s: %w", name, err)}
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, &readFailure{op: operationConnect, physical: physical, err: fmt.Errorf("open JetStream on %s: %w", name, err)}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if open, ok := d.generations[physical]; ok {
		conn.Close()
		return open, nil
	}
	d.generations[physical] = js
	return js, nil
}

func (d *durableNames) dial(ctx context.Context, name string) (*nats.Conn, error) {
	type dialled struct {
		conn *nats.Conn
		err  error
	}
	done := make(chan dialled)
	go func() {
		conn, err := d.connect(ctx, name)
		select {
		case done <- dialled{conn, err}:
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}()
	select {
	case got := <-done:
		return got.conn, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *durableNames) keep(logical, current string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for physical, open := range d.generations {
		if physical != current && consumernames.LogicalOf(physical) == logical {
			open.Conn().Close()
			delete(d.generations, physical)
		}
	}
}

func (d *durableNames) drop(record consumernames.Record) {
	names := slices.Clone(record.Retired)
	if record.Op != nil {
		names = append(names, record.Op.Candidate)
	}
	d.closeNames(record.Current, names)
}

func (d *durableNames) closeNames(current string, names []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closeNamesLocked(current, names)
}

func (d *durableNames) closeNamesLocked(current string, names []string) {
	for _, physical := range names {
		if open, ok := d.generations[physical]; ok && physical != current {
			open.Conn().Close()
			delete(d.generations, physical)
		}
	}
}

func (d *durableNames) closeRetired(logical, current string, retired []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.opening[logical] > 0 {
		return
	}
	d.closeNamesLocked(current, retired)
}

func (d *durableNames) opened(logical string) (done func()) {
	d.mu.Lock()
	d.opening[logical]++
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.opening[logical]--; d.opening[logical] == 0 {
			delete(d.opening, logical)
		}
	}
}

func (d *durableNames) connection(physical string) *nats.Conn {
	d.mu.Lock()
	defer d.mu.Unlock()
	open, ok := d.generations[physical]
	if !ok {
		return nil
	}
	return open.Conn()
}

func (d *durableNames) watch(context.Context) error { return nil }

func (d *durableNames) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for physical, open := range d.generations {
		open.Conn().Close()
		delete(d.generations, physical)
	}
}

func (d *durableNames) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	logical := config.Durable
	defer d.opened(logical)()
	first := func(context.Context) (consumernames.Start, error) {
		if config.OptStartSeq != 0 {
			return consumernames.Start{Seq: config.OptStartSeq}, nil
		}
		return consumernames.Start{Native: consumernames.NativeNew}, nil
	}
	sel, created, err := d.names.Ensure(ctx, logical, consumernames.CreateRequest{
		Create: d.create(config), First: first, ExactFirst: config.OptStartSeq != 0,
	})
	if err != nil {
		d.drop(sel.Record)
		return nil, d.failed(logical, sel, consumernames.OperationCreate, err)
	}
	defer d.keep(logical, sel.Record.Current)
	current := sel.Record.Current
	info := sel.Info
	if info == nil {
		if info, err = (durableServer{d}).Info(ctx, current); err != nil {
			return nil, d.failed(logical, sel, consumernames.OperationSelect, err)
		}
	}
	if created {
		d.toldOfGap(logical)
	}
	js, err := d.on(ctx, current)
	if err != nil {
		return nil, d.failed(logical, sel, operationUpdate, err)
	}
	selected := d.physicalConfig(config, current)
	selected.DeliverPolicy, selected.OptStartSeq, selected.OptStartTime = info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime
	consumer, err := js.UpdateConsumer(ctx, notificationStream, selected)
	eventline.APIError("durableNames.open", "CONSUMER.CREATE", err)
	if err != nil {
		return nil, d.failed(logical, sel, operationUpdate, fmt.Errorf("update %s: %w", current, err))
	}
	if err := d.recordLastFloor(ctx, logical, current, consumer.CachedInfo()); err != nil {
		d.failed(logical, sel, consumernames.OperationLastFloor, err)
	}
	return consumer, nil
}

func (d *durableNames) recordLastFloor(ctx context.Context, logical, current string, info *jetstream.ConsumerInfo) error {
	id, err := d.streamID(ctx)
	if err != nil {
		return err
	}
	return d.names.RecordLastFloor(ctx, logical, current, info.AckFloor.Stream, id)
}

func (d *durableNames) info(ctx context.Context, logical string) (*jetstream.ConsumerInfo, error) {
	sel, err := d.names.Select(ctx, logical)
	d.closeRetired(logical, sel.Record.Current, sel.Record.Retired)
	switch {
	case err != nil:
		return nil, d.failed(logical, sel, consumernames.OperationSelect, err)
	case sel.Record.Current == "":
		return nil, fmt.Errorf("%w: %s", errNoConsumerSelection, logical)
	case sel.Missing:
		return nil, d.failed(logical, sel, consumernames.OperationSelect, fmt.Errorf("%w: %s selects %s", errSelectedConsumerMissing, logical, sel.Record.Current))
	}
	return sel.Info, nil
}

func (d *durableNames) failed(logical string, sel consumernames.Selection, call consumernames.Operation, err error) error {
	operation, physical := call, sel.Record.Current
	if physical == "" && sel.Record.Op != nil {
		physical = sel.Record.Op.Candidate
	}
	var read *readFailure
	var step *consumernames.StepError
	switch {
	case errors.As(err, &read):
		operation, physical = read.op, read.physical
	case errors.As(err, &step):
		operation, physical = step.Operation, step.Physical
	case errors.Is(err, consumernames.ErrNoSafeStart):
		operation = consumernames.OperationMissingCurrent
	case errors.Is(err, consumernames.ErrCutoverNotRun), consumernames.IsSelectionStateLost(err), errors.Is(err, errCheckpointWithoutRecord):
		operation = consumernames.OperationSelect
	}
	d.logger.Error(nameNotSettledLine, "consumer", logical, "physical", physical, "op", string(operation), "error", err.Error())
	return err
}

var (
	errNoConsumerSelection     = errors.New("intake: no consumer selected")
	errSelectedConsumerMissing = errors.New("intake: the selected consumer is missing from the stream")
)

var errNoStreamID = errors.New("intake_consumers' sentinel records no stream identity (stream_id): the cutover writes it, with the identity of ENVOY_NOTIFICATIONS, and no release has a command that runs the cutover yet")

func (d *durableNames) requireStreamID(ctx context.Context, logical string) error {
	state, err := d.store.State(ctx)
	if err != nil || state.Cutover != consumernames.CutoverDone || state.StreamID != "" {
		return nil
	}
	return d.failed(logical, consumernames.Selection{Logical: logical}, consumernames.OperationSelect, errNoStreamID)
}

func (d *durableNames) missingRecord(ctx context.Context, logical string) error {
	what := "read the checkpoint of durable consumer " + logical
	seq, err := store.ReadOnly(ctx, d.pool, what, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		seq, err := record.StoredStreamSeq(ctx, tx, logical)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
		return seq, nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: %s applied through stream sequence %d, and intake_consumers holds no row for it; restore the row from a backup of the daemon's database: no release has a command that gives the consumer a start yet",
		errCheckpointWithoutRecord, logical, seq)
}

func (d *durableNames) streamID(ctx context.Context) (string, error) {
	state, err := d.store.State(ctx)
	if err != nil {
		return "", fmt.Errorf("read the stream identity intake_consumers' sentinel records: %w", err)
	}
	if state.StreamID == "" {
		return "", errNoStreamID
	}
	return state.StreamID, nil
}

func (d *durableNames) create(config jetstream.ConsumerConfig) consumernames.CreateFunc {
	return func(ctx context.Context, name string, start consumernames.Start) (*jetstream.ConsumerInfo, error) {
		js, err := d.on(ctx, name)
		if err != nil {
			return nil, err
		}
		physical := d.physicalConfig(config, name)
		physical.OptStartSeq = 0
		switch start.Native {
		case consumernames.NativeNew:
			physical.DeliverPolicy = jetstream.DeliverNewPolicy
		case consumernames.NativeAll:
			physical.DeliverPolicy = jetstream.DeliverAllPolicy
		default:
			physical.DeliverPolicy, physical.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start.Seq
		}
		if start.Native != consumernames.NativeNew {
			if err := readRemadeFailures(ctx, d.pool, d.project, config.Durable, d.remade); err != nil {
				return nil, err
			}
		}
		consumer, err := js.CreateConsumer(ctx, notificationStream, physical)
		eventline.APIError("durableNames.create", "CONSUMER.CREATE", err)
		if err != nil {
			if fault.NATS(fault.NATSConsumerCreate, err).Class == fault.Permanent {
				return nil, fmt.Errorf("%w: %w", consumernames.ErrConsumerLimit, err)
			}
			return nil, err
		}
		return consumer.CachedInfo(), nil
	}
}

func (d *durableNames) physicalConfig(config jetstream.ConsumerConfig, name string) jetstream.ConsumerConfig {
	logical := config.Durable
	config.Durable = name
	config.Metadata = maps.Clone(config.Metadata)
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	maps.Copy(config.Metadata, d.naming.Metadata(logical))
	return config
}

func (d *durableNames) again(ctx context.Context, physical string) (jetstream.Consumer, error) {
	d.mu.Lock()
	js, open := d.generations[physical]
	d.mu.Unlock()
	if !open {
		return nil, fmt.Errorf("read consumer %s on: %w", physical, nats.ErrConnectionClosed)
	}
	consumer, err := js.Consumer(ctx, notificationStream, physical)
	eventline.APIError("durableNames.again", "CONSUMER.INFO", err)
	return consumer, err
}

type durableServer struct{ d *durableNames }

func (s durableServer) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	js := s.d.own
	if consumernames.LogicalOf(name) != name {
		var err error
		if js, err = s.d.on(ctx, name); err != nil {
			return nil, err
		}
	}
	consumer, err := js.Consumer(ctx, notificationStream, name)
	eventline.APIError("durableServer.Info", "CONSUMER.INFO", err)
	if fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone {
		return nil, fmt.Errorf("%w: %s", consumernames.ErrNotFound, name)
	}
	if err != nil {
		return nil, &readFailure{op: operationInfo, physical: name, err: err}
	}
	return consumer.CachedInfo(), nil
}

func (s durableServer) Delete(_ context.Context, name string) (bool, error) {
	return false, fmt.Errorf("delete consumer %s: the daemon's NATS grant has no consumer delete, and no release has a command that deletes this name yet; on fresh names the daemon does not start until the stream no longer holds it", name)
}

type freshNaming struct {
	*durableNames
	fixed *fixedNaming
}

func (f freshNaming) owner(name string) consumerNaming {
	if slices.Contains(f.fixed.always, name) {
		return f.fixed
	}
	return f.durableNames
}

func (f freshNaming) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return f.owner(config.Durable).open(ctx, config)
}

func (f freshNaming) info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	return f.owner(name).info(ctx, name)
}

func (f freshNaming) again(ctx context.Context, physical string) (jetstream.Consumer, error) {
	return f.owner(physical).again(ctx, physical)
}

func (f freshNaming) connection(physical string) *nats.Conn {
	return f.owner(physical).connection(physical)
}
