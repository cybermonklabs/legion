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
	githubGap func(context.Context) error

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
		own: own, toldOfGap: spec.toldOfGap, githubGap: spec.GitHubGap, generations: map[string]jetstream.JetStream{}, opening: map[string]int{}}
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

func (d *durableNames) watch(context.Context) error { return nil }

func (d *durableNames) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for physical, open := range d.generations {
		open.Conn().Close()
		delete(d.generations, physical)
	}
}

func (d *durableNames) open(ctx context.Context, config jetstream.ConsumerConfig, checkExistingGap bool) (jetstream.Consumer, error) {
	logical := config.Durable
	defer d.opened(logical)()
	req := consumernames.CreateRequest{Create: d.create(config), First: d.first, InitialSequence: config.OptStartSeq}
	projectWake := logical == consumernames.ProjectWakeDurable(d.project)
	if projectWake {
		var limit uint64
		req.Lower = config.OptStartSeq
		req.First = func(ctx context.Context) (consumernames.Start, error) {
			if limit == 0 {
				start, err := projectWakeStart(ctx, d.own, d.pool, config)
				if err != nil {
					return consumernames.Start{}, err
				}
				limit = start
			}
			return consumernames.Start{Seq: limit}, nil
		}
		create := req.Create
		req.Create = func(ctx context.Context, name string, reserved consumernames.Start) (*jetstream.ConsumerInfo, error) {
			allowed, err := req.First(ctx)
			if err != nil {
				return nil, err
			}
			seq := min(allowed.Seq, max(reserved.Seq, config.OptStartSeq))
			return create(ctx, name, consumernames.Start{Seq: seq})
		}
	}
	sel, created, err := d.names.Ensure(ctx, logical, req)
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
	if created && info.Config.DeliverPolicy == jetstream.DeliverNewPolicy {
		d.toldOfGap(logical)
	}
	if checkExistingGap && !created && d.githubGap != nil && logical == githubConsumerName(d.project) {
		if err := recoverExistingGitHubGap(ctx, d.own, d.pool, logical, info, d.githubGap); err != nil {
			return nil, d.failed(logical, sel, operationUpdate, err)
		}
	}
	js, err := d.on(ctx, current)
	if err != nil {
		return nil, d.failed(logical, sel, operationUpdate, err)
	}
	if projectWake {
		update, refusal := projectWakeUpdate(info.Config, config)
		switch {
		case update != nil:
			consumer, err := js.UpdateConsumer(ctx, notificationStream, *update)
			if err != nil {
				err = d.failed(logical, sel, operationUpdate, err)
			}
			return consumer, errors.Join(refusal, err)
		case refusal != nil:
			return nil, refusal
		default:
			return js.Consumer(ctx, notificationStream, current)
		}
	}
	selected := d.physicalConfig(config, current)
	selected.DeliverPolicy, selected.OptStartSeq, selected.OptStartTime = info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime
	consumer, err := js.UpdateConsumer(ctx, notificationStream, selected)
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
	sel, err := d.names.Select(ctx, logical, nil)
	d.closeRetired(logical, sel.Record.Current, sel.Record.Retired)
	switch {
	case err != nil:
		return nil, d.failed(logical, sel, consumernames.OperationSelect, err)
	case sel.Record.Current == "":
		return nil, d.failed(logical, sel, consumernames.OperationSelect, fmt.Errorf("the selection record of %s selects no consumer", logical))
	case sel.Missing:
		return nil, d.failed(logical, sel, consumernames.OperationSelect, fmt.Errorf("the selection record of %s selects %s, which the stream does not hold", logical, sel.Record.Current))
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

func (d *durableNames) first(context.Context) (consumernames.Start, error) {
	return consumernames.Start{Native: consumernames.NativeNew}, nil
}

var errNoStreamID = errors.New("intake_consumers' sentinel records no stream identity (stream_id): the operator's convert or enroll writes it, with the identity of ENVOY_NOTIFICATIONS")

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
	return fmt.Errorf("%w: %s applied through stream sequence %d, and intake_consumers holds no row for it; the operator's `envoy-infra consumer-names replay` gives it a start",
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
		if d.githubGap != nil && config.Durable == githubConsumerName(d.project) {
			gap := start.Native == consumernames.NativeNew
			if start.Seq > 0 && start.Native == "" {
				stream, err := d.own.Stream(ctx, notificationStream)
				if err != nil {
					return nil, fmt.Errorf("read %s info before recreating the GitHub consumer: %w", notificationStream, err)
				}
				gap = start.Seq < stream.CachedInfo().State.FirstSeq
			}
			if gap {
				if err := d.githubGap(ctx); err != nil {
					return nil, err
				}
			}
		}
		consumer, err := js.CreateConsumer(ctx, notificationStream, physical)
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
	if fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone {
		return nil, fmt.Errorf("%w: %s", consumernames.ErrNotFound, name)
	}
	if err != nil {
		return nil, &readFailure{op: operationInfo, physical: name, err: err}
	}
	return consumer.CachedInfo(), nil
}

func (s durableServer) Delete(_ context.Context, name string) (bool, error) {
	return false, fmt.Errorf("delete consumer %s: the daemon's NATS grant has no consumer delete; `envoy-infra consumer-names cleanup` deletes a retired daemon name with the operator's credential", name)
}
