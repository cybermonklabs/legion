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

// The daemon's durables on fresh names (ConsumerSpec.Names, consumernames.ModeFresh). Each of the
// four durables keeps its fixed name, legion-go-<project>-<kind>, as its logical name, and every
// creation of it is a physical name never made before, <logical>~<id>, its <id> a
// consumernames.FreshName suffix, which the logical name's selection record in the daemon's own
// Postgres selects (intake_consumers, pgstore.Store). A consumer state write that nats-server
// finishes after the consumer's delete then lands in a directory no consumer reads, never in the
// state of the next consumer of that name: on fixed names such a write can fail the next create
// (10012) or hand it the deleted consumer's state, and a restart then skips messages.
//
// The protocol is consumernames.Names: every call is refused until the operator's convert has
// written the cutover marker "done" into the database's sentinel, and a missing table, sentinel or
// record is a refusal, never a fall back to the fixed names. The daemon adds rules of its own. A
// logical name with a checkpoint (consumer_positions) and no record stops, since a lost record is
// not a new project (missingRecord). A durable whose name never existed starts at the next
// message, DeliverNew, as the fixed names start a consumer with no stored position, and once its
// create lands the record saves its own delivered sequence + 1 as the start a recovery creates at
// (first). Nothing here reads the stream: a last floor carries the stream identity the sentinel
// records (streamID). And the daemon deletes none of its fresh names: its NATS grant
// (natsgrant.Daemon) has no consumer delete, so a name it retires after a create nobody answered
// stays on the server until the operator's `envoy-infra consumer-names cleanup` deletes it
// (durableServer.Delete).

// nameNotSettledLine is the message of the ERROR line a failed name step writes (durableNames.failed).
const nameNotSettledLine = "intake: a durable consumer's physical name could not be settled"

// operationUpdate, operationConnect and operationInfo are the daemon's own steps beside
// consumernames' operations: the update of a selected consumer's configuration at each boot, each
// repositories change and each change of the rank projects, the dial of one fresh name's
// connection (durableNames.on), and a read of one fresh name's info on it (durableServer.Info).
const (
	operationUpdate  consumernames.Operation = "update"
	operationConnect consumernames.Operation = "connect"
	operationInfo    consumernames.Operation = "info"
)

// readFailure is a dial or an info read of one physical name that failed, which the ERROR line
// names by its own step (durableNames.failed) rather than by the call it failed under.
type readFailure struct {
	op       consumernames.Operation
	physical string
	err      error
}

func (r *readFailure) Error() string { return r.err.Error() }
func (r *readFailure) Unwrap() error { return r.err }

// errCheckpointWithoutRecord is a logical name whose checkpoint the daemon keeps and whose
// selection record is missing (missingRecord).
var errCheckpointWithoutRecord = errors.New("intake: a durable consumer has a checkpoint and no selection record")

// daemonStore is project's selection store on pool: the rows of the family daemon/<project>
// (consumernames.DaemonFamily), which no other project's daemon reads. A project no store keeps is
// refused, naming it.
func daemonStore(pool Pool, project string) (*pgstore.Store, error) {
	family, err := consumernames.DaemonFamily(project)
	if err != nil {
		return nil, fmt.Errorf("intake: the selection store of project %q: %w", project, err)
	}
	return pgstore.New(family, pool)
}

// durableNames is the daemon's side of the protocol for each of its durables on fresh names.
//
// Every call on a physical name, <logical>~<generation>, goes on a NATS connection of its own,
// named <logical>/<generation> (GenerationConnection), which carries that consumer's create,
// info, pull and acknowledgements alone, so a grant can hold a connection to the one consumer its
// name gives; the daemon's grant today (natsgrant.Daemon) admits each of them every call it admits
// the daemon's own connection. A create opens its candidate's connection once the protocol has
// reserved it (consumernames.Config.Reserved), before the create is sent; an info of a name opens
// that name's; and the consumer each durable delivers from is bound on its current's connection,
// which Run consumes on. The connection of a name the record no longer selects is closed once the
// open that settled the record ends. Nothing here reads the stream, so a first create keeps its
// native policy and saves the created consumer's own position (consumernames'
// NativeFirstCreate), and a last floor is tagged with the stream identity the operator recorded
// in the sentinel (streamID).
type durableNames struct {
	names *consumernames.Names
	// naming is the project's family's naming in the families' table (daemonNaming), which the
	// creator's Config and each create's metadata take.
	naming  consumernames.Naming
	store   *pgstore.Store
	pool    Pool
	project string
	logger  *slog.Logger
	connect func(ctx context.Context, name string) (*nats.Conn, error)
	// remade is the open failures of the logical names a create made again at a proven start in
	// this boot (remadeFailures, create), which the consumers' deliveries read.
	remade *remadeFailures
	// own is JetStream on the daemon's own connection: a fixed name, which no generation's
	// connection is named for, is read there (durableServer.Info).
	own jetstream.JetStream
	// toldOfGap tells the consumers' DispatchGap of a durable created at the next message
	// (ConsumerSpec.toldOfGap), as the fixed names tell it of one created with no stored position.
	toldOfGap func(durable string)
	githubGap func(context.Context) error

	mu sync.Mutex
	// generations is JetStream on each open connection, by the physical name the connection is
	// named for; Conn is that connection.
	generations map[string]jetstream.JetStream
	// opening counts the opens in flight of each logical name (open), which a reader's close of
	// retired names waits out (info): an open may still read on any of its name's connections,
	// and its own keep or drop closes them when it ends.
	opening map[string]int
}

// GenerationConnection is the name of the NATS connection the daemon makes every call on physical,
// <logical>~<generation>, on: <logical>/<generation>. The logical name's project and kind, and the
// generation, read back from it.
func GenerationConnection(physical string) string {
	logical := consumernames.LogicalOf(physical)
	return logical + "/" + strings.TrimPrefix(physical, logical+"~")
}

// daemonNaming is the naming of project's daemon family (daemon/<project>) in the families' table,
// the one consumernames.FamilyNaming gives each of the daemon's logical names: fresh names
// <logical>~<id>, each <id> a consumernames.FreshName suffix, the fixed name the logical name, the
// metadata every consumer of a logical name carries, and the key rule that takes only
// legion-go-<project>-<kind> of this project and its hand-off consumer's legion-go-<token>-answers.
// The creator's Config and each create's metadata take it from there, never by hand, so the
// creator and an operator's reader (consumernames.CheckFamily, consumernames.OwnsFamily) judge a
// key, a record and a consumer alike. It is the same for each of the project's keys; the Dispatch
// durable's is asked for.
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
		// The daemon's grant has no consumer delete (durableServer.Delete), so at a full cap it
		// reads no retired name for a delete it cannot make: the operator's cleanup frees them.
		NoDelete: true,
		Owner:    fmt.Sprintf("legion daemon %s, pid %d", spec.Project, os.Getpid()),
		Now:      spec.Clock.Now,
		// One create runs at most as long as the boot attempt that sends it (the daemon's
		// bootTimeout, 30 s), so the record names its candidate until no create can land.
		CreateBound: createBound,
		Reserved: func(ctx context.Context, _ string, op consumernames.Op) error {
			_, err := d.on(ctx, op.Candidate)
			return err
		},
	})
	return d, nil
}

// createBound is the longest one create of a fresh name can run (consumernames.Config.CreateBound):
// the daemon's boot attempt, bootTimeout in internal/daemon, 30 s, which bounds every open's
// create today, so the create wait does not change. A shorter bound would end creates a loaded
// server answers late, which the rig already sees take 10 s.
const createBound = 30 * time.Second

// on is JetStream on physical's connection, opened now if it is not open. The dial runs outside
// the lock, so a reader of another name never waits on it; of two dials of one name at once, the
// later closes its own and takes the first's.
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

// dial opens the connection named name with ConsumerSpec.Connect, and stops waiting for it when
// ctx ends, since a dialer may ignore its context (natsauth's connect is bounded only by nats.go's
// own timeout): a connection that arrives after that is closed by the dial's own goroutine, never
// kept. The handoff is unbuffered, so a connection is either taken by the caller or closed.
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

// keep closes the connection of every name of logical but current's.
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

// drop closes the connections of the names record retired and of its open operation's candidate,
// which a failed Ensure leaves: a create the server refused, at the stream's max_consumers, leaves
// its candidate open for Step 0, and each try reserves and dials another. None of them is a consumer
// Run reads. The record's current keeps its connection, and so does every name the record does not
// name, since what a failed read of the record selects is not known.
func (d *durableNames) drop(record consumernames.Record) {
	names := slices.Clone(record.Retired)
	if record.Op != nil {
		names = append(names, record.Op.Candidate)
	}
	d.closeNames(record.Current, names)
}

// closeNames closes the connection of each of names the daemon holds one for, but current's.
func (d *durableNames) closeNames(current string, names []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closeNamesLocked(current, names)
}

// closeNamesLocked is closeNames, with d.mu held.
func (d *durableNames) closeNamesLocked(current string, names []string) {
	for _, physical := range names {
		if open, ok := d.generations[physical]; ok && physical != current {
			open.Conn().Close()
			delete(d.generations, physical)
		}
	}
}

// closeRetired closes the connections of the names logical's record retired, as a reader's Select
// leaves them (info), unless an open of logical is in flight: that open may still read on them,
// its Step 0 reading a candidate the reader abandoned, or launch reading its own candidate again,
// and a close would end that read on "nats: connection closed", which Ensure does not retry. The
// count is read and the connections closed under one hold of d.mu, so an open that starts after
// the check dials anew; the open in flight closes them itself when it ends (keep, drop).
func (d *durableNames) closeRetired(logical, current string, retired []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.opening[logical] > 0 {
		return
	}
	d.closeNamesLocked(current, retired)
}

// opened counts an open of logical in flight (opening) until the func it returns is called.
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

// watch has nothing to watch beside Run: the fresh names read no cutover marker once open, since
// a store converted to them is the one they run on.
func (d *durableNames) watch(context.Context) error { return nil }

// close closes every generation's connection.
func (d *durableNames) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for physical, open := range d.generations {
		open.Conn().Close()
		delete(d.generations, physical)
	}
}

// open settles config's durable, whose Durable is its logical name, and returns the consumer the
// record selects, with this boot's configuration (config's filters and acknowledgement window),
// bound on that consumer's own connection: it creates one when the record selects none, or the one
// selected is gone (consumernames.Names.Ensure), and updates the one selected otherwise, keeping
// the start it was created with, as openConsumer does for a fixed name. A Dispatch durable it
// creates at the next message tells the consumers' DispatchGap, as createConsumer does for a
// fixed name with no stored position. It then writes the consumer's floor as the record's last
// floor, and closes the connections of the logical name's other generations. A failed Ensure
// closes only the connections of the names the record retired and of its open candidate (drop):
// what the record selects is not known then, and the consumer Run reads from stays bound to its
// own connection, so a failed repositories change or rank-projects change stops nothing and its
// caller retries it.
func (d *durableNames) open(ctx context.Context, config jetstream.ConsumerConfig, checkExistingGap bool) (jetstream.Consumer, error) {
	logical := config.Durable
	// Counted first, so its keep or drop closes before the count falls: a reader's close waits
	// for both (closeRetired).
	defer d.opened(logical)()
	sel, created, err := d.names.Ensure(ctx, logical, consumernames.CreateRequest{Create: d.create(config), First: d.first})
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
	selected := d.physicalConfig(config, current)
	selected.DeliverPolicy, selected.OptStartSeq, selected.OptStartTime = info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime
	consumer, err := js.UpdateConsumer(ctx, notificationStream, selected)
	if err != nil {
		return nil, d.failed(logical, sel, operationUpdate, fmt.Errorf("update %s: %w", current, err))
	}
	if err := d.recordLastFloor(ctx, logical, current, consumer.CachedInfo()); err != nil {
		// The last floor only narrows what a missing current replays; without it the record's
		// start, which is lower, governs. The line is the operator's, and the boot goes on.
		d.failed(logical, sel, consumernames.OperationLastFloor, err)
	}
	return consumer, nil
}

// recordLastFloor writes info's ack floor as logical's last floor, read from current on this
// stream.
func (d *durableNames) recordLastFloor(ctx context.Context, logical, current string, info *jetstream.ConsumerInfo) error {
	id, err := d.streamID(ctx)
	if err != nil {
		return err
	}
	return d.names.RecordLastFloor(ctx, logical, current, info.AckFloor.Stream, id)
}

// info is the info of the consumer logical's record selects, read fresh on its own connection, for
// a reader: the reconcile's position (Consumers.DispatchPosition, Consumers.ReconcilePosition),
// the state route (Consumers.Lag) and the failure sweep (failureSweep.sweepConsumer). It creates
// nothing. Its Step 0 may abandon a create left open, reading the candidate on the candidate's own
// connection and retiring it, so it then closes the connections of the names the record retired,
// and no others, never the current's (closeRetired). It closes none while an open of the same
// logical name is in flight, such as a repositories change: that open may still read on the
// candidate's connection, its Step 0 reading the candidate this read abandoned, or launch reading
// its own candidate again after a create that outlived the settle age, and a close would end that
// read on "nats: connection closed", which Ensure does not retry. The open closes those
// connections itself when it ends (keep, drop).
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

// failed writes the ERROR line of a failed name step on logical and returns err. A failed dial or
// info read names its own step and name (readFailure); otherwise the step and the physical name are
// the protocol's own when err names them (consumernames.StepError); a refusal before anything was
// read is the admission's; otherwise they are call's and the name sel's record names.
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

// first is the daemon's first-create rule: a durable whose logical name never existed starts at
// the next message, DeliverNew, as the fixed names start a consumer with no stored position
// (createConsumer), whatever boundary the sentinel holds, so a new kind of durable is never handed
// the events since the cutover. It reads nothing: NativeFirstCreate saves the created consumer's
// own delivered sequence + 1 as the record's start for a recovery, and a create that never
// reached the server is made natively again, as the fixed names make it a moment later.
func (d *durableNames) first(context.Context) (consumernames.Start, error) {
	return consumernames.Start{Native: consumernames.NativeNew}, nil
}

// errNoStreamID is a sentinel that records no stream identity: a store the operator's convert or
// enroll did not write, on which a last floor could not be tagged (streamID).
var errNoStreamID = errors.New("intake_consumers' sentinel records no stream identity (stream_id): the operator's convert or enroll writes it, with the identity of ENVOY_NOTIFICATIONS")

// requireStreamID refuses a boot on fresh names whose sentinel says the cutover is done and records
// no stream identity (errNoStreamID), with the ERROR line, before any consumer call. A sentinel the
// protocol itself refuses (no store, no sentinel, no cutover) is left to its admission, which names
// its own reason.
func (d *durableNames) requireStreamID(ctx context.Context, logical string) error {
	state, err := d.store.State(ctx)
	if err != nil || state.Cutover != consumernames.CutoverDone || state.StreamID != "" {
		return nil
	}
	return d.failed(logical, consumernames.Selection{Logical: logical}, consumernames.OperationSelect, errNoStreamID)
}

// missingRecord refuses logical when the daemon keeps a checkpoint for it (consumer_positions,
// keyed by the logical name) and no selection record: the record was lost, and taking the name
// for a new project would start it at the next message and skip what it had not applied. A name
// with no checkpoint is a new project's. The checkpoint is read in one read-only transaction
// (store.ReadOnly).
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

// streamID is the identity of ENVOY_NOTIFICATIONS as the operator recorded it in the sentinel
// (convert, enroll, and every operator command that makes the stream again), which each last floor
// carries and must match to count, since the daemon reads nothing of the stream itself. A sentinel
// that records none refuses (errNoStreamID).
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

// create is the consumernames.CreateFunc of config's durable: a create of the physical name, on
// that name's own connection, with config's filters and window, the logical name in its metadata,
// at start: its native policy for a new project's first create, else by start sequence. A refusal
// at the stream's max_consumers is consumernames.ErrConsumerLimit. A create at any start but the
// next message makes the durable again: it delivers again, each with a delivery count of 1, the
// messages after its start, so the open failures of its logical name are read into remade first,
// as createConsumer reads a fixed name's (remadeFailures).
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

// physicalConfig is config, whose Durable is a logical name, for the physical consumer name: its
// Durable the physical name, and its metadata carrying every pair the daemon family's consumers of
// that logical name carry (the naming's Metadata), the ones the owner check requires.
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

// durableServer is the daemon's consumers as its own NATS grant reaches them: a fresh name's on its
// own connection (durableNames.on), a fixed name's on the daemon's own: info, and no delete.
type durableServer struct{ d *durableNames }

// Info reads consumer name through a handle of its own, as the readers of a fixed name do: a fresh
// name on its own connection, and a fixed name on the daemon's own connection, whose grant holds
// the fixed names' info. A fixed name reaches here only as a convert's replace's predecessor, which
// Step 0 reads before it closes the replace (consumernames' finishFixedDelete).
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

// Delete refuses: the daemon's grant has no consumer delete (natsgrant.Daemon), so the request
// would draw no answer. A retired daemon name is the operator's cleanup's to delete.
func (s durableServer) Delete(_ context.Context, name string) error {
	return fmt.Errorf("delete consumer %s: the daemon's NATS grant has no consumer delete; `envoy-infra consumer-names cleanup` deletes a retired daemon name with the operator's credential", name)
}
