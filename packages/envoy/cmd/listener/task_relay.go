package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/legiontasks"
)

// taskRelayInterval is how often the task relay reads the task bucket again while it has no watch
// of it, and repairs a watch that stopped or no longer follows the bucket: a bucket the Legion
// daemons have not created yet is looked up once an interval, and a grant that refuses the reads
// is reported once an interval. Thirty seconds is the self-health monitor's own interval and the
// session relays' prune interval, so a bucket a daemon creates is relayed from within that long.
// A listener whose grant lacks the reads pays for each interval with the lookup (one STREAM.INFO),
// the relay's ERROR line, the bus's "envoy nats async error" line, also at ERROR, for the server's
// permissions violation (internal/bus's connect.go), and one count in the hub's AuthErrors, which
// an aws:NatsService's auth-error metric filter takes from the server's Publish Violation line
// (infra/aws/rendering's metricfilters.go).
const taskRelayInterval = 30 * time.Second

// taskRelayReadInterval is how long after each whole read of the task bucket that completed the
// task relay's watcher reads the bucket whole again (kvwatch.WithScheduledRead): a minute, the
// interval the role claim watcher reads its own bucket again at (internal/store's
// roleClaimRepairInterval). The scheduled read is what takes a finished claim's record out of the
// relay: the bucket keeps one revision of each key, on file, with no TTL, so a delete marker stays
// until the bucket's writer purges it once it is old, and a purge sends a watch nothing, so only a
// whole read that no longer finds the key drops its record and what was relayed of it
// (taskCache.CompleteRead). Without it the relay would hold one record for each claim that ever
// had a task until a rewatch.
const taskRelayReadInterval = time.Minute

// taskRelayName labels the task relay's KV watcher and its lines (kvwatch.New).
const taskRelayName = "task relay"

// The lines the task relay writes that an operator, or a test, reads by their text.
const (
	// taskRelayOpenedLine: the bucket opened and its watch started (INFO).
	taskRelayOpenedLine = "task relay opened the task bucket; it relays each claim's task value to the session holding the claim's role"
	// taskRelayWaitLine: the bucket does not exist yet (INFO, once until it opens).
	taskRelayWaitLine = "task relay waits for the task bucket, which the Legion daemons create; it looks the bucket up again every interval, and relays no task value until it exists"
	// taskRelayRefusedLine: the server refused the listener's user a call on the bucket (ERROR, once
	// an interval), naming the subject refused (missing_subject).
	taskRelayRefusedLine = "task relay cannot read the task bucket: the listener's NATS user lacks the bucket's reads (natsgrant.Listener grants them), so no task value is relayed while every other route serves; it tries again every interval"
	// taskRelayFailedLine: any other failure to open or watch the bucket (WARN, once until it opens).
	taskRelayFailedLine = "task relay could not open or watch the task bucket, so no task value is relayed while every other route serves; it tries again every interval"
	// taskRelayRelayedLine: one task frame published (INFO).
	taskRelayRelayedLine = "task relay relayed a claim's task value"
	// taskRelayHeldLine: a value the rule of closing and private projects cannot decide yet, not
	// relayed until it can (DEBUG; sessionRelays.taskVerdict).
	taskRelayHeldLine = "task relay holds a claim's task value by the rule of closing and private projects: the view cannot yet tell the claim's project or the holder's limitation, or this replica has not admitted the holder; it relays the value once the view answers or at the claim's next change"
	// taskRelayWithheldLine: a value of a project the holder does not see, not relayed (INFO;
	// sessionRelays.taskVerdict).
	taskRelayWithheldLine = "task relay withheld a claim's task value of a closing or private project the holder does not see"
	// taskRelayEdgeBoundLine: a value not relayed to a holder bound to an agent token, whose relay
	// socket at the edge hands its client no task frame (INFO; sessionRelays.taskVerdict).
	taskRelayEdgeBoundLine = "task relay withheld a claim's task value from a holder bound to an agent token: its relay socket at the edge hands its client no task frame"
)

// taskRecord is a key's newest record as the task bucket's watch delivered it: a put of value, or a
// delete (a purge reads as one), at revision.
type taskRecord struct {
	op       string
	value    []byte
	revision uint64
}

// taskRelayed is what the relay last relayed of one key: the session it went to, and the record's
// epoch and revision; withheld marks a record the rule of closing and private projects kept from
// that session (sessionRelays.taskVerdict), whose line is written once.
type taskRelayed struct {
	session  string
	epoch    string
	revision uint64
	withheld bool
}

// taskRelay relays each claim's task value from the Legion task bucket (legiontasks.Bucket) to the
// session that holds the claim's role, as a core frame on that session's relay subject
// (bus.DeliverSubject), beside the session relays (sessionRelays) that relay the session's
// messages on the same subject: the value reaches the session as a core message from the listener,
// not from the session's durable consumer (bus.SessionConsumerName), which never holds it, and as no
// retry of a role message: it is the delivered copy of the Legion daemon's record of the claim's
// task (legiontasks), which the daemon alone writes and repairs, so the relay keeps nothing that
// record does not. A key of the bucket is a claim token, and a claim token is the role its
// worker's session claims, so the session to relay key K to is the holder of role K. That holder
// is read from role K's claim record, through the role lane's bounded claim read
// (roleLaneClaims.RoleClaim), as every listener act that turns on who holds a role reads it, and
// never from the registry's watched copy of the role bucket, which can lack a claim the bucket
// holds or keep one the bucket dropped.
//
// It relays from the listener that relays the holder's own consumer (sessionRelays.wanted): the
// one whose machine id the session's entry names, holding its machine's durable binding, for a
// session on consumer delivery. Every other listener watches the same bucket and relays nothing to
// that session. It relays a key's record when the watch delivers a newer one (each put and delete,
// and every key of a first read), and the key's current record when the role's entry changes in the
// role claim copy (store.Registry.OnRoleHolderChange) and the claim record then names a holder it
// has not relayed that record to, so a role claimed after its value was written gets the value
// then. The copy's change only wakes the relay; the record decides where the value goes. A claim's
// renewal, which every registration writes, is such a change too, so a session that becomes this
// listener's after its claim was written gets its value at its next registration at the latest,
// and so is each whole read of the role bucket the copy's repair makes once a minute
// (store.Registry.RoleClaimRepair), which stores every claim the bucket holds again and takes out
// each one it no longer holds, so a claim change the copy missed reaches the relay within that
// minute. A record superseded before the relay reached it is not sent: a worker takes only its
// claim's current value.
//
// A value names an issue of its claim's project (roleProject of the token), so it reaches the
// holder only as that project's other messages reach it (sessionRelays.taskVerdict, the rule
// privateVerdict gives every frame of a session's consumer): a value of a closing or private
// project goes only to a holder this replica admitted on a token that lists the project and whose
// person the project's value names, and to a limited member only for a project it is held to. A
// value the rule cannot decide yet - the view of envoy_private_projects cannot tell the project or
// the person's limitation, or this replica has not admitted the holder since its start - is held:
// nothing is published, and it is relayed once the view can tell the project
// (privateProjects.whenAnswered) or at the claim's next change, which the holder's next
// registration here writes. A value of a project the holder does not see is relayed to no one,
// its line written once for each record, until a change of the claim finds a holder that sees it.
// A holder whose record binds it to an agent token is relayed no value of any project, its own
// line written once for each record: its relay socket at the edge hands its client only a frame
// that carries its session's receipt subject, which a task frame never does.
// The frame is a core message on the holder's relay subject and is stored nowhere, so it has no
// private form of its own; the rule is its only gate.
//
// It runs only on a listener that gives its sessions consumer delivery: it opens the bucket once a
// session consumer call of this listener has succeeded (sessionDelivery.consumerGrantHeld), which is
// how the listener learns its NATS user holds the session consumers' calls. Only the grants of the
// listeners no session shares a user with hold those calls, and they hold the task bucket's reads
// beside them (natsgrant.Listener and natsgrant.ListenerHost), so a listener connecting as a host
// or Dispatch user never opens the bucket, and logs nothing of it. A task frame of a session bound
// to an agent token goes out on that session's own relay subject (deliverySubjectOf) with no reply,
// and the edge's relay socket forwards only a frame whose reply is a receipt naming its session and
// its token (edgeReceiptOf), so it reaches no edge session.
//
// It opens the bucket and never creates it (bus.OpenKeyValue): the Legion daemons create it. A
// bucket that does not exist yet is waited for quietly, looked up again every interval, with one
// INFO line; a lookup or watch the server refuses under the listener's grant is an ERROR once an
// interval naming the subject refused; any other failure is a WARN once until the watch is up
// again. None of them is in the self-health set that ends the process (listenerCaches), /healthz
// reads none of them, and every other route serves through them all.
type taskRelay struct {
	// client is the main bus connection, which opens and watches the bucket.
	client *bus.Client
	// relays are the session relays: which sessions this listener relays (owned, wanted), whether
	// it gives consumer delivery (delivery.consumerGrantHeld), and the publish of a task frame on a
	// session's relay subject (publishTaskFrame).
	relays   *sessionRelays
	registry *store.Registry
	logger   *logging.Logger
	// interval is taskRelayInterval, readInterval taskRelayReadInterval, and openWait the
	// JetStream wait of each lookup of the bucket (bus.RequestTimeout); a test shortens them. Set
	// before run starts and read-only after.
	interval     time.Duration
	readInterval time.Duration
	openWait     time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	// reconnected wakes run to watch the bucket again on the connection a reconnect brought, and
	// wake to relay the keys pending.
	reconnected chan struct{}
	wake        chan struct{}

	// eventsMu guards pending, the keys whose record or role holder changed since run last relayed.
	eventsMu sync.Mutex
	pending  map[string]struct{}

	// mu guards the fields below it, which the watch's hooks (taskCache) and run share.
	mu sync.Mutex
	// watcher is the bucket's one watcher, made at the first open and repaired by its Rewatch after
	// that; nil until the bucket opened. stopped is set by stop and end, after which no watcher is
	// made. stopRoles unregisters the role change hook the first open registered.
	watcher   *kvwatch.Watcher
	stopped   bool
	stopRoles func()
	// epoch is the bucket's epoch the current read's records belong to (legiontasks.Epoch of its
	// stream's creation time). reading is set from a read's start until it completes, and seen
	// holds the keys that read delivered, so its completion drops the records it found no evidence
	// of (taskCache.CompleteRead).
	epoch   string
	reading bool
	seen    map[string]struct{}
	// records is each key's newest record in the bucket, and relayed what was last relayed of each,
	// held only for a key records holds (relayedTo), so dropping a record drops it too.
	records map[string]taskRecord
	relayed map[string]taskRelayed

	// What run has logged of the failures since the watch was last up, so each is logged as its
	// kind is meant to be: waitLogged and failLogged once until the watch is up again, and
	// refusalLogged once an interval (run clears it at each tick). Only run reads or writes them.
	waitLogged    bool
	failLogged    bool
	refusalLogged bool
}

// startTaskRelay starts the task relay of the listener beside relays, the relays of its session
// consumers, on the main bus connection of their configuration (relays.cfg.client), reading each
// role's holder from its registry. It opens nothing until the listener gives consumer delivery
// (sessionDelivery.consumerGrantHeld), and then reads the bucket again every interval while it has
// no watch of it, each lookup waiting openWait; once the watch is up, its watcher reads the bucket
// whole again readInterval after each whole read that completed. It ties itself to that
// connection: a disconnect stops its copy following the bucket, a reconnect watches the bucket
// again on the new connection in the background, and the connection's drain ends its watcher
// (end).
func startTaskRelay(relays *sessionRelays, interval, readInterval, openWait time.Duration) *taskRelay {
	client := relays.cfg.client
	r := &taskRelay{
		client:       client,
		relays:       relays,
		registry:     relays.cfg.registry,
		logger:       relays.cfg.logger,
		interval:     interval,
		readInterval: readInterval,
		openWait:     openWait,
		reconnected:  make(chan struct{}, 1),
		wake:         make(chan struct{}, 1),
		pending:      map[string]struct{}{},
		records:      map[string]taskRecord{},
		relayed:      map[string]taskRelayed{},
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	client.AddDisconnectHook(r.disconnected)
	client.AddReconnectHook(r.reconnect)
	client.AddDrainHook(r.end)
	go r.run()
	return r
}

// run waits until the listener gives consumer delivery, then opens and watches the bucket,
// repairs the watch every interval and after each reconnect, and relays the keys pending whenever
// a record or a role's holder changes, until stop.
func (r *taskRelay) run() {
	select {
	case <-r.ctx.Done():
		return
	case <-r.relays.delivery.consumerGrantHeld():
	}
	r.repair(false)
	tick := time.NewTicker(r.interval)
	defer tick.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
			r.refusalLogged = false
			r.repair(false)
		case <-r.reconnected:
			r.repair(true)
		case <-r.wake:
		}
		r.relayPending()
	}
}

// repair opens the bucket and starts its watch while there is none, and watches it again on the
// current connection when the watcher ended, its copy needs a read nothing is making
// (kvwatch.Watcher.NeedsRead), or reconnected says a reconnect brought a new connection. Both are
// made under run's context, which stop ends (bus.OpenKeyValue, kvwatch.Watcher.Rewatch). A failure
// is logged as its kind is (failed), and the next interval or reconnect tries again.
func (r *taskRelay) repair(reconnected bool) {
	conn := r.client.Connection()
	r.mu.Lock()
	w := r.watcher
	r.mu.Unlock()
	var err error
	switch {
	case w == nil:
		err = r.open(conn)
	case reconnected || w.Err() != nil || w.NeedsRead():
		err = w.Rewatch(r.ctx, conn)
	default:
		return
	}
	if err != nil {
		r.failed(err)
		return
	}
	r.waitLogged, r.failLogged = false, false
}

// open opens the bucket on conn, never creating it, makes its watcher, registers the role change
// hook and starts the watch, whose first read delivers every key the bucket holds, and which
// reads the bucket whole again readInterval after each read that completed.
func (r *taskRelay) open(conn *nats.Conn) error {
	js, err := conn.JetStream(nats.MaxWait(r.openWait))
	if err != nil {
		return err
	}
	kv, err := bus.OpenKeyValue(r.ctx, conn, js, legiontasks.Bucket)
	if err != nil {
		return err
	}
	w := kvwatch.New(taskRelayName, kv, taskCache{r}, kvwatch.WithLogger(r.logger.Slog()), kvwatch.WithScheduledRead(r.readInterval))
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil
	}
	r.watcher = w
	r.stopRoles = r.registry.OnRoleHolderChange(r.enqueue)
	r.mu.Unlock()
	w.Start()
	r.logger.Info(taskRelayOpenedLine,
		slog.String("bucket", legiontasks.Bucket))
	return nil
}

// failed logs err, a failed open or watch of the bucket, as its kind is logged: a bucket that does
// not exist yet with one INFO line until the watch is up, a refusal under the listener's grant with
// one ERROR an interval naming the subject refused, anything else with one WARN until the watch is
// up. The refusal is read from err alone: each request of an open or a watch that the server can
// refuse ends at once with bus.ErrPublishDenied naming the subject refused, the bucket's lookup
// (bus.OpenKeyValue), the watch's stream read (bus.KeyValue.ReadStreamState) and its consumer
// create (bus.KeyValue.WatchKeys) alike, so err names a subject of the task bucket exactly when
// the server refused the call that failed.
// A failure an open still in flight at stop brings back is logged by nobody.
func (r *taskRelay) failed(err error) {
	if r.ctx.Err() != nil {
		return
	}
	if bus.BucketMissing(err) {
		if !r.waitLogged {
			r.waitLogged = true
			r.logger.Info(taskRelayWaitLine,
				slog.String("bucket", legiontasks.Bucket),
				slog.String("interval", r.interval.String()))
		}
		return
	}
	if subject, refused := bus.RefusedPublishSubject(err); refused && taskBucketSubject(subject) {
		if !r.refusalLogged {
			r.refusalLogged = true
			r.logger.Error(taskRelayRefusedLine,
				slog.String("bucket", legiontasks.Bucket),
				slog.String("missing_subject", subject),
				slog.String("interval", r.interval.String()),
				slog.String("error", err.Error()))
		}
		return
	}
	if !r.failLogged {
		r.failLogged = true
		r.logger.Warn(taskRelayFailedLine,
			slog.String("bucket", legiontasks.Bucket),
			slog.String("interval", r.interval.String()),
			slog.String("error", err.Error()))
	}
}

// taskBucketSubject reports whether subject is one a call on the task bucket sends: an API call on
// its stream, a flow-control reply of its watch, or one of its keys.
func taskBucketSubject(subject string) bool {
	return strings.Contains(subject, legiontasks.Stream) || strings.HasPrefix(subject, "$KV."+legiontasks.Bucket+".")
}

// enqueue has run relay key's current record: its record changed, or its role's claim did
// (store.Registry.OnRoleHolderChange, which hands it every role, and a role that is no key of the
// bucket is passed over at once).
func (r *taskRelay) enqueue(key string) {
	r.eventsMu.Lock()
	r.pending[key] = struct{}{}
	r.eventsMu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// relayPending relays the current record of every key pending, until stop.
func (r *taskRelay) relayPending() {
	r.eventsMu.Lock()
	if len(r.pending) == 0 {
		r.eventsMu.Unlock()
		return
	}
	keys := r.pending
	r.pending = map[string]struct{}{}
	r.eventsMu.Unlock()
	for key := range keys {
		if r.ctx.Err() != nil {
			return
		}
		r.relayKey(key)
	}
}

// relayKey relays key's current record to the holder of role key, when the bucket holds a record
// of key, role key's claim record names a holder this listener relays (sessionRelays.wanted), that
// record has not already been relayed to that holder, and the rule of closing and private projects
// passes it to that holder (sessionRelays.taskVerdict, for the claim's project, roleProject). The
// claim is read from the role bucket within listenerClaimReadTimeout (roleLaneClaims.RoleClaim),
// only for a key the bucket holds and only while this listener holds its machine's durable
// binding, without which it relays no session. A claim that could not be read, or a frame that
// could not be published, is relayed again at the key's next record or the role's next change in
// the copy (a renewal, or the copy's repair).
func (r *taskRelay) relayKey(key string) {
	r.mu.Lock()
	record, held := r.records[key]
	epoch, last := r.epoch, r.relayed[key]
	r.mu.Unlock()
	if !held || !r.relays.owned.Load() {
		return
	}
	claim, err := roleLaneClaims{r.registry, r.relays.cfg.clk()}.RoleClaim(r.ctx, key)
	if err != nil {
		if r.ctx.Err() != nil {
			return
		}
		r.logger.Warn("task relay could not read who holds a claim's role, so it relays the claim's task value at the key's next write or the role's next claim",
			slog.String("claim", key),
			slog.String("error", err.Error()))
		return
	}
	holder := claim.HolderSessionID
	if holder == "" {
		return
	}
	if ours, _ := r.relays.wanted(holder); !ours {
		return
	}
	sent := taskRelayed{session: holder, epoch: epoch, revision: record.revision}
	if last == sent {
		return
	}
	// The value names an issue of the claim's project, so it reaches the holder only as that
	// project's other messages do (sessionRelays.taskVerdict): one the rule cannot decide yet is
	// relayed once the view can tell the project, a wait registered on the answer the verdict was
	// weighed on, or at the claim's next change, which the holder's next registration here writes;
	// one of a project the holder does not see is relayed at the claim's next change that finds the
	// holder sees it, its line written once.
	// The record is read once, from this listener's copy of the session bucket, and both the rule
	// and the frame's subject take it (sessionRelays.taskVerdict, publishTaskFrame).
	entry, _ := r.relays.sessions.Get(holder)
	project := roleProject(key)
	verdict, answer := r.relays.taskVerdict(holder, entry, project)
	switch verdict {
	case privateFrameHold:
		if answer.unknown() {
			r.relays.delivery.privateProjects.whenAnswered(answer.project, "task."+key, func() { r.enqueue(key) })
		}
		r.logger.LogEvent(slog.LevelDebug, taskRelayHeldLine,
			slog.String("claim", key),
			slog.String("session_id", holder),
			slog.String("project", project))
		return
	case privateFrameDrop:
		withheld := sent
		withheld.withheld = true
		if last == withheld {
			return
		}
		r.relayedTo(key, withheld)
		line := taskRelayWithheldLine
		if entry.Edge != nil {
			line = taskRelayEdgeBoundLine
		}
		r.logger.Info(line,
			slog.String("claim", key),
			slog.String("session_id", holder),
			slog.String("project", project),
			slog.String("epoch", epoch),
			slog.Uint64("revision", record.revision))
		return
	}
	if err := r.publish(key, holder, entry, epoch, record); err != nil {
		if r.ctx.Err() != nil {
			return
		}
		r.logger.Warn("task relay could not publish a claim's task value, so it relays it at the key's next write or the role's next claim",
			slog.String("claim", key),
			slog.String("session_id", holder),
			slog.String("error", err.Error()))
		return
	}
	r.relayedTo(key, sent)
	r.logger.Info(taskRelayRelayedLine,
		slog.String("claim", key),
		slog.String("session_id", holder),
		slog.String("op", record.op),
		slog.String("epoch", epoch),
		slog.Uint64("revision", record.revision))
}

// relayedTo records sent as what was last relayed of key, unless a read dropped key's record while
// its frame was out (taskCache): what was relayed is kept only of a key whose record the relay
// holds, so it goes with that record and never outlives it.
func (r *taskRelay) relayedTo(key string, sent taskRelayed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.records[key]; held {
		r.relayed[key] = sent
	}
}

// publish publishes record, key's record of epoch, to holder as a task frame
// (sessionRelays.publishTaskFrame): a core message on the holder's relay subject, spelled from
// entry, the holder's record the value was weighed on, carrying the four legiontasks headers and
// the value's bytes as the bucket holds them, empty for a delete, and no reply subject, since the
// relay asks nothing of the session.
func (r *taskRelay) publish(key, holder string, entry session.SessionEntry, epoch string, record taskRecord) error {
	header := nats.Header{}
	header.Set(legiontasks.HeaderClaim, key)
	header.Set(legiontasks.HeaderEpoch, epoch)
	header.Set(legiontasks.HeaderRevision, strconv.FormatUint(record.revision, 10))
	header.Set(legiontasks.HeaderOp, record.op)
	ctx, cancel := context.WithTimeout(r.ctx, sessionConsumerCallTimeout)
	defer cancel()
	return r.relays.publishTaskFrame(ctx, holder, entry, header, record.value)
}

// disconnected is the relay's disconnect hook: its copy stops following the bucket
// (kvwatch.Watcher.Disconnected), so a record delivered during the outage waits for the read the
// reconnect's watch makes.
func (r *taskRelay) disconnected() {
	r.mu.Lock()
	w := r.watcher
	r.mu.Unlock()
	if w != nil {
		w.Disconnected()
	}
}

// reconnect is the relay's reconnect hook. It only wakes run, which watches the bucket again on
// the new connection, or opens it there, in the background: so a bucket that is missing or refused
// holds up no other hook and fails no hook run, which the bus would retry without end and /healthz
// would report (bus.Client.HookStall). It waits on nothing, so it reads nothing of the run's
// context.
func (r *taskRelay) reconnect(context.Context, *nats.Conn) error {
	select {
	case r.reconnected <- struct{}{}:
	default:
	}
	return nil
}

// stop ends run and retires the watcher for the shutdown (kvwatch.Watcher.Stop), before the
// session-consumer connection the frames go out on drains; the drain of the main connection ends
// the watcher (end). It does not wait for run, whose open and watch of the bucket are made under
// run's context, which stop ends: the bucket's lookup, which nats.go gives no context and which
// could otherwise wait out its whole JetStream wait, ten seconds, is waited for only until then,
// its answer dropped (bus.OpenKeyValue). An open whose lookup was answered first installs no
// watcher once stop has run (open reads stopped), a frame run was publishing is cut by run's
// context, and nothing either brings back is logged.
func (r *taskRelay) stop() {
	if r == nil {
		return
	}
	r.cancel()
	r.mu.Lock()
	r.stopped = true
	w, stopRoles := r.watcher, r.stopRoles
	r.mu.Unlock()
	if stopRoles != nil {
		stopRoles()
	}
	if w != nil {
		w.Stop()
	}
}

// end is the relay's drain hook: it ends the watcher within ctx while the connection still carries
// the delete of its consumer (kvwatch.Watcher.End).
func (r *taskRelay) end(ctx context.Context) {
	r.mu.Lock()
	r.stopped = true
	w := r.watcher
	r.mu.Unlock()
	if w != nil {
		w.End(ctx)
	}
}

// taskCache is the relay as the cache its watcher feeds (kvwatch.Cache): the newest record of each
// key, which it hands run to relay. The hooks are its own type's, so nothing but the watcher calls
// them.
type taskCache struct{ r *taskRelay }

// BeginRead starts a read of the bucket: its epoch is the bucket's as the read reads it, and a
// recreated bucket's revisions number from 1 again, so the records of the earlier one, and what
// was relayed of them, are dropped and every record the new one holds is relayed.
func (c taskCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	if read.Recreated {
		clear(r.records)
		clear(r.relayed)
	}
	r.epoch = legiontasks.Epoch(read.Stream)
	r.reading = true
	r.seen = map[string]struct{}{}
}

// Apply takes one record the watch delivered: one newer than the key's record is the key's record
// now, and run relays it. A record a read already held (a read of the bucket again) relays nothing.
// A record delivered once the copy has stopped following the bucket after a read completed (a
// disconnect, a bucket recreated or deleted under the watch) is passed over: the read that follows
// such a stop delivers it, from the bucket the copy follows then, and only it can say which epoch
// the record's revision belongs to.
func (c taskCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	if !r.reading && !r.watcher.Following() {
		r.mu.Unlock()
		return
	}
	if r.reading {
		r.seen[entry.Key] = struct{}{}
	}
	if held, ok := r.records[entry.Key]; ok && entry.Revision <= held.revision {
		r.mu.Unlock()
		return
	}
	record := taskRecord{op: legiontasks.OpPut, value: entry.Value, revision: entry.Revision}
	if entry.Op != kvwatch.OpPut {
		record = taskRecord{op: legiontasks.OpDelete, revision: entry.Revision}
	}
	r.records[entry.Key] = record
	r.mu.Unlock()
	r.enqueue(entry.Key)
}

// CompleteRead drops the record, and what was relayed, of every key the read delivered nothing
// of: the bucket no longer holds the key at all, which is how a delete marker the daemon purged
// leaves the relay (taskRelayReadInterval).
func (c taskCache) CompleteRead(kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.records {
		if _, ok := r.seen[key]; !ok {
			delete(r.records, key)
			delete(r.relayed, key)
		}
	}
	r.reading = false
	r.seen = nil
}
