package events

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// LiveDeliveryMetric is the histogram of the time from an event's commit to its live delivery, by
// DeliveryPath.
const LiveDeliveryMetric = "envoy_dispatch_live_delivery_seconds"

// LiveDeliveryBeforeStartMetric counts, by path, the deliveries that LiveDeliveryMetric times from
// their event's created_at, because the event is older than this process's first LISTEN for commit
// stamps. A page that subscribed after such an event was created got a replay (UntimedReplay).
const LiveDeliveryBeforeStartMetric = "envoy_dispatch_live_delivery_before_start_total"

// LiveDeliveryUnstampedMetric counts, by path, the deliveries that LiveDeliveryMetric holds above every
// bucket because their event's commit time did not come.
const LiveDeliveryUnstampedMetric = "envoy_dispatch_live_delivery_unstamped_total"

// LiveDeliveryUntimedMetric counts, by path and UntimedReason, the deliveries that LiveDeliveryMetric
// lacks.
const LiveDeliveryUntimedMetric = "envoy_dispatch_live_delivery_untimed_total"

const abandonedStampsMetric = "envoy_dispatch_live_delivery_commit_stamps_abandoned_total"

// CommitStampsChannel is the Postgres channel on which each process tells every process when the
// events it wrote were committed. The notice that wakes the readers of the event log cannot carry
// that time: Postgres takes its payload before the commit.
const CommitStampsChannel = "dispatch_event_commits"

// DeliveryPath is where LiveDeliveryMetric observes a delivery.
type DeliveryPath string

const (
	// DeliveredSocket is the frame of an event that committed while its page was subscribed, written
	// to the page's live socket.
	DeliveredSocket DeliveryPath = "socket"
	// DeliveredBus is an event recorded as published, timed to the last answer of Envoy's bus.
	DeliveredBus DeliveryPath = "bus"
)

// DeliveryPaths is every path of LiveDeliveryMetric.
var DeliveryPaths = []DeliveryPath{DeliveredSocket, DeliveredBus}

// UntimedReason is why LiveDeliveryMetric lacks a delivery.
type UntimedReason string

const (
	// UntimedReplay is a frame of an event that committed before its page subscribed: one that the
	// new subscription read from the event log, or that a relay behind the log sent it. An event older
	// than the process's first LISTEN whose commit time did not come counts by its created_at.
	UntimedReplay UntimedReason = "replay"
	// UntimedNoBusAnswer is an event that the outbox recorded as published and whose last
	// acknowledgement has no known time: Envoy's bus refused its sends, an earlier batch made them, a
	// delivery intent settled with nothing sent, the batch that recorded the event did not account for
	// another, which may have settled already, or a copy of the event went through Envoy's role service,
	// which does not say when the bus acknowledged it.
	UntimedNoBusAnswer UntimedReason = "no_bus_answer"
	// UntimedBeforeCommit is a delivery earlier than its event's commit time by more than two clocks
	// that agree can differ.
	UntimedBeforeCommit UntimedReason = "before_commit"
)

const (
	stampWait         = 60 * time.Second
	stampSendEvery    = 100 * time.Millisecond
	stampSendRetry    = time.Second
	stampSendTimeout  = 5 * time.Second
	stampsPerNotice   = 140
	liveDeliveryBound = 1 << 18
	clockAllowance    = 10 * time.Millisecond
)

var unstampedSeconds = math.Nextafter(stampWait.Seconds(), math.Inf(1))

const notifyCommitStampsSQL = `select pg_notify('` + CommitStampsChannel + `', stamps) from unnest($1::text[]) as stamps`

// LiveDelivery times this process's live deliveries of events that any process committed. The
// committing process stamps each event with its clock (Broker.Committed) and Run sends the stamps on
// CommitStampsChannel, each with its event's id and created_at, since a reset log reuses ids. So a
// delivery is timed across two processes' clocks, which must agree. A commit also reaches its readers
// before its writer has stamped it. So a delivery up to 10 ms before its event's stamp counts as one
// that took no time, and LiveDeliveryUntimedMetric counts an earlier one.
//
// A delivery waits for its event's stamp. When none comes within a minute, or before the process's last
// send ends, created_at stands for the commit time of an event created before the process first
// listened: the delivery is a replay or is timed from it. Any other delivery is observed above every
// limit: a lost stamp can fail a limit and never pass one. A stamp that came is kept until newer
// events need its room, so a delivery later than a minute is timed too. A process holds at most 262144
// unsent stamps, as many events and as many waiting deliveries.
//
// A nil LiveDelivery times nothing.
type LiveDelivery struct {
	clock       clock.Clock
	seconds     map[DeliveryPath]*metrics.HistogramSeries
	beforeStart *metrics.Counter
	unstamped   *metrics.Counter
	untimed     *metrics.Counter
	abandoned   *metrics.Counter
	bound       int

	mu        sync.Mutex
	listening time.Time
	unsent    [][3]int64
	events    map[eventKey]*timedEvent
	mentioned []eventKey
	timed     []eventKey
	waiting   int
}

type eventKey struct{ id, created int64 }

func keyOf(id int64, created time.Time) eventKey {
	return eventKey{id: id, created: created.UnixMicro()}
}

type timedEvent struct {
	mentioned time.Time
	committed time.Time
	waiting   []liveDelivery
}

type liveDelivery struct {
	path                           DeliveryPath
	created, subscribed, at, since time.Time
}

// NewLiveDelivery registers the live delivery series on registry.
func NewLiveDelivery(registry *metrics.Registry, c clock.Clock) *LiveDelivery {
	histogram := registry.NewHistogram(LiveDeliveryMetric,
		"Time from an event's commit to its live delivery, by path: socket, its frame written to the live socket of a page that was subscribed when it committed, or bus, the last answer of Envoy's bus for an event recorded as published. A delivery whose event's commit time did not come within 60 s is above every bucket, and "+LiveDeliveryUnstampedMetric+" counts it, unless "+LiveDeliveryBeforeStartMetric+" does. "+LiveDeliveryUntimedMetric+" counts the deliveries that are not here.",
		metrics.LimitBuckets)
	d := &LiveDelivery{
		clock:   c,
		seconds: map[DeliveryPath]*metrics.HistogramSeries{},
		beforeStart: registry.NewCounter(LiveDeliveryBeforeStartMetric,
			"Live deliveries, by path, of events older than this process's first LISTEN for commit times, whose commit time did not come: "+LiveDeliveryMetric+" times each from the event's created_at. A frame of such an event created before its page subscribed is a replay in "+LiveDeliveryUntimedMetric+"."),
		unstamped: registry.NewCounter(LiveDeliveryUnstampedMetric,
			"Live deliveries, by path, that "+LiveDeliveryMetric+" holds above every bucket because their event's commit time did not come within 60 s or before this process stopped: they can have been fast."),
		untimed: registry.NewCounter(LiveDeliveryUntimedMetric,
			"Live deliveries that "+LiveDeliveryMetric+" lacks, by path and reason: replay, a frame of an event that committed while its page was not subscribed; no_bus_answer, an event recorded as published whose last acknowledgement by the bus has no known time (the bus refused its sends, an earlier batch made them, a delivery intent settled with nothing sent, the batch that recorded the event did not account for another, which may have settled already, or a copy went through Envoy's role service); or before_commit, a delivery more than 10 ms earlier than its event's commit time."),
		abandoned: registry.NewCounter(abandonedStampsMetric,
			"Commit times of events that this process did not send to the others, by reason: backlog_full, too many were unsent, or shutdown, the last send failed. Their deliveries are above every bucket of "+LiveDeliveryMetric+"."),
		bound:  liveDeliveryBound,
		events: map[eventKey]*timedEvent{},
	}
	for _, path := range DeliveryPaths {
		d.seconds[path] = histogram.Series([2]string{"path", string(path)})
		histogram.Declare([2]string{"path", string(path)})
		d.beforeStart.Declare([2]string{"path", string(path)})
		d.unstamped.Declare([2]string{"path", string(path)})
		d.untimed.Declare([2]string{"path", string(path)}, [2]string{"reason", string(UntimedBeforeCommit)})
	}
	d.untimed.Declare([2]string{"path", string(DeliveredSocket)}, [2]string{"reason", string(UntimedReplay)})
	d.untimed.Declare([2]string{"path", string(DeliveredBus)}, [2]string{"reason", string(UntimedNoBusAnswer)})
	d.abandoned.Declare([2]string{"reason", "backlog_full"})
	d.abandoned.Declare([2]string{"reason", "shutdown"})
	return d
}

func (d *LiveDelivery) committed(at time.Time, committed []model.Event) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, event := range committed {
		if len(d.unsent) == d.bound {
			d.abandoned.Inc([2]string{"reason", "backlog_full"})
			continue
		}
		d.unsent = append(d.unsent, [3]int64{at.UnixMicro(), event.ID, event.CreatedAt.UnixMicro()})
	}
}

// Listening tells d that the process's LISTEN on CommitStampsChannel was answered.
func (d *LiveDelivery) Listening() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.listening.IsZero() {
		d.listening = d.clock.Now()
	}
}

var errCommitStamp = errors.New("a commit stamp is a commit time after 1970, an event id and a created_at, each an integer")

func commitStamps(payload string) ([][3]int64, error) {
	var notice [][]*int64
	if err := json.Unmarshal([]byte(payload), &notice); err != nil {
		return nil, err
	}
	stamps := make([][3]int64, len(notice))
	for i, stamp := range notice {
		if len(stamp) != len(stamps[i]) || slices.Contains(stamp, nil) || *stamp[0] <= 0 {
			return nil, errCommitStamp
		}
		stamps[i] = [3]int64{*stamp[0], *stamp[1], *stamp[2]}
	}
	return stamps, nil
}

// Heard takes the payload of one notice on CommitStampsChannel, this process's own included. It takes
// nothing of a notice that holds a malformed stamp: the first stamp of an event is the one that counts,
// so a wrong one would stand against the event's own.
func (d *LiveDelivery) Heard(payload string) {
	stamps, err := commitStamps(payload)
	if err != nil {
		slog.Warn("dispatch: a notice of commit times is not readable", "error", err)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	overdue := d.clock.Now().Add(-stampWait)
	for _, stamp := range stamps {
		event := d.eventLocked(eventKey{id: stamp[1], created: stamp[2]})
		if !event.committed.IsZero() {
			continue
		}
		event.committed = time.UnixMicro(stamp[0])
		d.giveUpWaitingLocked(event, overdue)
		for _, delivery := range event.waiting {
			d.observe(delivery, event.committed)
		}
		d.waiting -= len(event.waiting)
		event.waiting = nil
	}
}

// Delivered observes the delivery at at, on path, of the event id that was created at created. The
// delivery of an event that committed before subscribed is a replay (UntimedReplay): a socket passes
// the time its page subscribed, and the bus, which reads every event, zero. An event that the database
// stored beside the event that caused it goes by the id of its cause: both have one commit and one
// created_at, and only the cause's writer can stamp them.
func (d *LiveDelivery) Delivered(path DeliveryPath, id int64, created, subscribed, at time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	event := d.eventLocked(keyOf(id, created))
	delivery := liveDelivery{path: path, created: created, subscribed: subscribed, at: at}
	switch {
	case !event.committed.IsZero():
		d.observe(delivery, event.committed)
	case d.waiting == d.bound:
		d.giveUpLocked(delivery)
	default:
		delivery.since = d.clock.Now()
		event.waiting = append(event.waiting, delivery)
		d.waiting++
	}
}

// Untimed counts a delivery on path that is not observed, for reason.
func (d *LiveDelivery) Untimed(path DeliveryPath, reason UntimedReason) {
	if d == nil {
		return
	}
	d.untimed.Inc([2]string{"path", string(path)}, [2]string{"reason", string(reason)})
}

func (d *LiveDelivery) eventLocked(key eventKey) *timedEvent {
	event := d.events[key]
	if event == nil {
		if len(d.events) == d.bound {
			d.forgetOldestLocked()
		}
		event = &timedEvent{mentioned: d.clock.Now()}
		d.events[key] = event
		d.mentioned = append(d.mentioned, key)
	}
	return event
}

func (d *LiveDelivery) forgetOldestLocked() {
	if len(d.timed) > 0 {
		d.forgetFirstLocked(&d.timed)
		return
	}
	d.forgetFirstLocked(&d.mentioned)
}

func (d *LiveDelivery) forgetFirstLocked(keys *[]eventKey) {
	key := (*keys)[0]
	*keys = (*keys)[1:]
	d.giveUpWaitingLocked(d.events[key], d.clock.Now())
	delete(d.events, key)
}

func (d *LiveDelivery) giveUpWaitingLocked(event *timedEvent, by time.Time) {
	event.waiting = slices.DeleteFunc(event.waiting, func(delivery liveDelivery) bool {
		if delivery.since.After(by) {
			return false
		}
		d.giveUpLocked(delivery)
		d.waiting--
		return true
	})
}

func (d *LiveDelivery) giveUpLocked(delivery liveDelivery) {
	if delivery.created.Before(d.listening) {
		if delivery.created.Before(delivery.subscribed) {
			d.Untimed(delivery.path, UntimedReplay)
			return
		}
		d.seconds[delivery.path].Observe(max(delivery.at.Sub(delivery.created), 0).Seconds())
		d.beforeStart.Inc([2]string{"path", string(delivery.path)})
		return
	}
	d.seconds[delivery.path].Observe(unstampedSeconds)
	d.unstamped.Inc([2]string{"path", string(delivery.path)})
}

func (d *LiveDelivery) observe(delivery liveDelivery, committed time.Time) {
	took := delivery.at.Sub(committed)
	switch {
	case committed.Before(delivery.subscribed):
		d.Untimed(delivery.path, UntimedReplay)
	case took < -clockAllowance:
		d.Untimed(delivery.path, UntimedBeforeCommit)
	default:
		d.seconds[delivery.path].Observe(max(took, 0).Seconds())
	}
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Run sends the process's commit stamps on db, and gives up on the deliveries whose stamps did not
// come, until ctx ends. A send in flight ends with ctx.
func (d *LiveDelivery) Run(ctx context.Context, db execer) {
	for wait := stampSendEvery; ; {
		select {
		case <-ctx.Done():
			return
		case <-d.clock.After(wait):
		}
		err := d.send(ctx, db)
		if err != nil && ctx.Err() == nil && wait == stampSendEvery {
			slog.Warn("dispatch: could not send commit times; trying again each second", "error", err)
		}
		wait = stampSendEvery
		if err != nil {
			wait = stampSendRetry
		}
		d.giveUpOverdue()
	}
}

// SendLast sends the stamps that are unsent, once and within ctx, and then gives up on the deliveries
// that still wait for a stamp. The caller makes it after Run returned and after the process's last
// commit.
func (d *LiveDelivery) SendLast(ctx context.Context, db execer) {
	err := d.send(ctx, db)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, event := range d.events {
		d.giveUpWaitingLocked(event, d.clock.Now())
	}
	if err == nil {
		return
	}
	d.abandoned.Add(int64(len(d.unsent)), [2]string{"reason", "shutdown"})
	slog.Warn("dispatch: stopped with commit times unsent", "events", len(d.unsent), "error", err)
}

func (d *LiveDelivery) giveUpOverdue() {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock.Now()
	overdue := now.Add(-stampWait)
	for len(d.mentioned) > 0 {
		key := d.mentioned[0]
		event := d.events[key]
		if event.mentioned.After(overdue) {
			return
		}
		d.mentioned = d.mentioned[1:]
		if !event.committed.IsZero() {
			d.timed = append(d.timed, key)
			continue
		}
		d.giveUpWaitingLocked(event, overdue)
		if len(event.waiting) == 0 {
			delete(d.events, key)
			continue
		}
		event.mentioned = now
		d.mentioned = append(d.mentioned, key)
	}
}

func (d *LiveDelivery) send(ctx context.Context, db execer) error {
	d.mu.Lock()
	stamps := d.unsent
	d.mu.Unlock()
	if len(stamps) == 0 {
		return nil
	}
	var payloads []string
	for from := 0; from < len(stamps); from += stampsPerNotice {
		payload, err := json.Marshal(stamps[from:min(from+stampsPerNotice, len(stamps))])
		if err != nil {
			return err
		}
		payloads = append(payloads, string(payload))
	}
	ctx, cancel := d.clock.WithTimeout(ctx, stampSendTimeout)
	defer cancel()
	if _, err := db.Exec(ctx, notifyCommitStampsSQL, payloads); err != nil {
		return err
	}
	d.mu.Lock()
	d.unsent = d.unsent[len(stamps):]
	d.mu.Unlock()
	return nil
}
