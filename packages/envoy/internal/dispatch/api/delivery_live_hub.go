package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

type deliveryLiveConn interface {
	Send(frame any) bool
}

type deliverySubscription struct {
	Sub         string
	View        DeliveryLiveView
	Resume      *DeliveryLiveResume
	Visible     []string
	Caller      model.Actor
	readerEpoch <-chan struct{}
}

func (h *deliveryHub) Subscribe(conn deliveryLiveConn, frame deliverySubscription) bool {
	spec, refusal := parseDeliveryLiveView(frame.View)
	if refusal == nil && spec.kind == legionBoardView {
		refusal = spec.seenBy(frame.Visible)
	}
	if refusal != nil {
		refusal.Sub = frame.Sub
		conn.Send(*refusal)
		return false
	}
	spec.forReader(frame.Caller, frame.readerEpoch)
	var held *DeliveryLiveRevs
	if frame.Resume != nil {
		seq, err := strconv.ParseInt(frame.Resume.Seq, 10, 64)
		if err != nil || seq < 0 {
			conn.Send(liveRefusal(frame.Sub, "INVALID_FRAME", "resume.seq must be a decimal change position"))
			return false
		}
		oldest, err := delivery.OldestChangeSeq(poolguard.WithTransactionTracking(h.lifetime), h.server.deps.Store.Pool)
		switch {
		case err != nil:
			slog.Warn("dispatch: delivery live resume answers a snapshot: read the oldest kept change", "error", err)
		case oldest > 0 && seq < oldest-1:
		default:
			held = &frame.Resume.Revs
		}
	}

	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.generation
	if g == nil {
		if h.lifetime.Err() != nil {
			return false
		}
		if g = h.startLocked(); g == nil {
			return false
		}
	}
	subs := g.conns[conn]
	if subs == nil {
		subs = map[string]*deliverySub{}
		g.conns[conn] = subs
	}
	if replaced := subs[frame.Sub]; replaced != nil {
		g.leaveLocked(replaced)
	}
	view := g.views[spec.key]
	if view == nil {
		view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
		g.views[spec.key] = view
	}
	sub := &deliverySub{id: frame.Sub, conn: conn, view: view, caller: frame.Caller, needsSnapshot: held == nil, needsVerdict: true}
	if held != nil {
		sub.revs = *held
	}
	view.subs[sub] = struct{}{}
	subs[frame.Sub] = sub
	switch {
	case view.body != nil && !view.dirty && !view.computing:
		h.answerLocked(g, sub)
	case view.computing || view.dirty:
	default:
		h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
	}
	return true
}

func (h *deliveryHub) Unsubscribe(conn deliveryLiveConn, sub string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(conn, sub)
}

func (h *deliveryHub) Close(conn deliveryLiveConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.generation == nil {
		return
	}
	for id := range h.generation.conns[conn] {
		h.dropLocked(conn, id)
	}
}

func (h *deliveryHub) dropLocked(conn deliveryLiveConn, id string) {
	g := h.generation
	if g == nil {
		return
	}
	subs := g.conns[conn]
	sub := subs[id]
	if sub == nil {
		return
	}
	delete(subs, id)
	if len(subs) == 0 {
		delete(g.conns, conn)
	}
	g.leaveLocked(sub)
	if len(g.conns) == 0 {
		g.stop()
		h.generation = nil
	}
}

func (g *hubGeneration) leaveLocked(sub *deliverySub) {
	delete(sub.view.subs, sub)
	if len(sub.view.subs) == 0 && g.views[sub.view.spec.key] == sub.view {
		delete(g.views, sub.view.spec.key)
	}
}

// The channels the delivery hub listens on, all on its listener's one connection (startLocked).
// delivery.ChangesChannel carries no payload and is notified as a delivery_changes row commits
// (migration 0100), and the delivery package declares it beside the row; delivery_freshness
// carries the settings row's freshness columns as JSON (0100); legion.StateChannel carries a
// project key and is notified by the Legion intake after each batch of state events it applied and
// each whole read of that project's Legion daemon, and after each write of its Legion setting
// (settings_legion.go), which with Dispatch's own events is all that moves a Legion board; and
// workflowstore.RunsChannel carries an issue key and is notified as a write of one of that issue's
// runs commits, which with the project's notifies on legion.StateChannel is all that moves the
// issue's legion_issue view.
const deliveryFreshnessChannel = "delivery_freshness"

const deliveryHubFeedBuffer = 1024

// deliveryHub keeps every open Delivery page, and every open view of the Legion state of a project
// or an issue, current (LEGION-690). It learns of a delivery change from Postgres
// (LISTEN delivery_changes and delivery_freshness, on one connection of its own,
// pglisten.Listener), of a read of a Legion daemon and of a write of a run on the same connection
// (legion.StateChannel, workflowstore.RunsChannel), and of a committed event from the event stream
// relay's feed, the live paths' one reader of the event log; marks dirty only the views the change
// can touch; recomputes each dirty view once per burst, one recompute at a time, as the GET
// routes' population read and pure compute; re-runs the compute alone, reading nothing, when
// something leaves a preset window; and sends each subscriber only the keys whose revision
// differs from what it holds.
//
// Each run of the hub is a generation (hubGeneration): the first Subscribe of a hub with no sub
// starts one, and the drop of its last sub stops it, at once, with no grace period, so a process
// with no open page holds no connection for the hub and reads neither log for it. A generation
// runs three goroutines on a context of its own: the listener; the intake, which alone moves the
// change log's cursor, applies the relay's events and marks views dirty; and the worker, which
// alone recomputes, so one recompute runs at a time. Its relay subscription, which waits for a
// safe horizon, is taken on a fourth that ends once it has (seedEvents), at the start and after
// a feed closes. A generation owns its views and conns, and
// the drop of its last conn is what stops it, so a goroutine of a stopped generation reaches only
// its own empty maps, never the next generation's, and returns once its context ends.
type deliveryHub struct {
	server                  *server
	clock                   hubClock
	lifetime                context.Context
	dial                    func(ctx context.Context) (*pgx.Conn, error)
	listenIdle, pingTimeout time.Duration
	backoff                 func(attempt int) time.Duration
	observe                 func(deliveryHubNote)

	running duty.Work

	mu         sync.Mutex
	generation *hubGeneration
}

type hubGeneration struct {
	ctx                                             context.Context
	stop                                            context.CancelFunc
	ready                                           chan struct{}
	wakeWork, wakeChanges, wakeFreshness, connected chan struct{}
	barrier                                         chan chan struct{}
	// feeds hands the intake the relay subscription seedEvents took. It has no slot: a hand-over
	// completes only as the intake takes it, so a subscription is always either the intake's, which
	// it cancels as it returns, or still seedEvents', which cancels it once g has ended. A slot
	// could hold one the intake never took past g's end, which neither would cancel, and the relay
	// would keep its generation, its LISTEN connection and its reads of the event log for it.
	feeds chan relaySubscription

	views map[string]*deliveryView // by canonical view key
	conns map[deliveryLiveConn]map[string]*deliverySub

	// change is where the hub stands in the delivery change log (delivery.ChangeCursor): the last
	// change read and its at, to tell a reset log, and its ReadAt the hub's last read of the log to
	// its end, to tell one pruned past changes it never read; epoch counts the resets, so a
	// recompute that read across one stores no change position.
	change delivery.ChangeCursor
	epoch  int64
	// fresh is the freshness row as last heard, and sent the verdict last sent; known is false
	// until the first recompute sets them, silently. heard counts the freshness rows applied from a
	// notification or from the read after a LISTEN (hearFreshnessLocked), so a read that began
	// before one of them leaves the row it applied in place (readFreshness, recompute).
	fresh deliveryFreshnessHeard
	sent  deliveryFreshnessVerdict
	known bool
	heard int64
}

// hubClock is the hub's clock: what time it is, and a timer At arms, which waits from the clock's
// present, as At reads it, to at and then calls f, at once when the clock has already reached at.
// A clock that moves between At's read of it and the arm moves the timer on by as much, so a test
// moves its fake only once the timer is armed.
type hubClock interface {
	Now() time.Time
	At(at time.Time, f func()) hubTimer
}

type hubTimer interface{ Stop() bool }

type hubClockOf struct{ clock clock.Clock }

func (c hubClockOf) Now() time.Time { return c.clock.Now().UTC() }

func (c hubClockOf) At(at time.Time, f func()) hubTimer {
	return c.clock.AfterFunc(at.Sub(c.clock.Now()), f)
}

type deliveryView struct {
	spec                  deliveryLiveSpec
	subs                  map[*deliverySub]struct{}
	dirty, immediate      bool
	firstDirty, lastDirty time.Time
	notBefore             time.Time
	cause                 string
	computing             bool
	// marks counts every mark of the view since a recompute's read last took them over, by what
	// made it (countMark), for that recompute's line to name (finishRecompute); nil while none.
	marks map[string]int
	// reading is set once recompute's read holds its change position and takes the view's marks
	// over, and until it installs that read's answer. heardIssues and heardSessions record what
	// the events applied meanwhile acted on (applyEventLocked): each issue, and each writing
	// session with its newest title. The read may have passed a row before its event committed,
	// so recompute checks them against the answer it installs (recheckHeardLocked).
	reading       bool
	heardIssues   map[string]struct{}
	heardSessions map[string]string
	// settings and pop are as of the last read, and readFrom the window start pop was read for:
	// an expiry narrows them without a read.
	settings delivery.DeliverySettings
	pop      deliveryPopulation
	readFrom time.Time
	// body is the last answer, nil until the first and while delivery is not configured; seq the
	// change position it reflects and changedAt when that change was recorded; and readingSeq the
	// position a read under way reflects, so a change at or before it marks nothing.
	body       *deliveryLiveEncoded
	seq        int64
	readingSeq int64
	changedAt  *time.Time
	// from is the window start the last answer resolved; expiry is the next moment something
	// leaves it, zero for a custom range.
	from   time.Time
	expiry time.Time
	// issues are the issue keys the population names, ancestors theirs, and sessions each
	// session the population names with the title it shows.
	issues, ancestors map[string]struct{}
	sessions          map[string]string
}

// deliverySub is one page's subscription to a view.
type deliverySub struct {
	id            string
	conn          deliveryLiveConn
	view          *deliveryView
	caller        model.Actor
	revs          DeliveryLiveRevs
	needsSnapshot bool
	needsVerdict  bool
	told          bool
}

// deliveryLiveSpec is a subscribed view, resolved: its kind, its window (a preset's length in days,
// or a custom range), its query without from and to, a Legion view's project, a legion_issue
// view's issue, and the canonical key identical views share.
type deliveryLiveSpec struct {
	kind     string
	preset   int
	from, to time.Time
	query    url.Values
	// project is the project whose daemon a Legion view (viewReadsLegion) reads: the one a legion
	// view's board shows, and the one a legion_issue view's key names (parseLegionIssueLiveView).
	// A delivery view names none.
	project string
	// visible is the projects a legion view's subscribers see, whose numbers its board reads
	// (readLegionBoard), part of its key, so subscribers who see different projects hold views of
	// their own; every other kind names none (seenBy).
	visible []string
	// issue is the issue a legion_issue view shows (DeliveryLiveView.Issue), which a write of one
	// of its runs marks (dirtyLegionIssue); every other kind names none.
	issue       string
	key         string
	reader      *model.Actor
	readerEpoch <-chan struct{}
}

// seenBy holds a legion view to its subscriber's projects, visible: a project visible does not
// name is refused PROJECT_NOT_FOUND, as GET /api/v2/projects/{key}/legion/board answers it
// (telemetryScope), so a hidden project's board and its numbers reach no subscriber; otherwise the
// view reads its board's numbers for visible, under a key that names them.
func (spec *deliveryLiveSpec) seenBy(visible []string) *LiveError {
	if !slices.Contains(visible, spec.project) {
		return invalidLiveView(apicode.ProjectNotFound.V1Name(), "project not found")
	}
	spec.visible = visible
	spec.key += strings.Join(visible, ",")
	return nil
}

func (spec *deliveryLiveSpec) forReader(reader model.Actor, epoch <-chan struct{}) {
	spec.reader, spec.readerEpoch = nil, nil
	viewer := reader.Viewer
	if viewer == nil || (viewer.Open && !viewer.AnyPrivate) {
		return
	}
	key, _ := json.Marshal(viewer)
	spec.key += "\x00" + string(key)
	spec.reader, spec.readerEpoch = &reader, epoch
}

type legionSubCheck struct {
	sub    *deliverySub
	viewer model.Viewer
}

func (view *deliveryView) legionSubsLocked() []legionSubCheck {
	if view.spec.kind != legionBoardView {
		return nil
	}
	checks := make([]legionSubCheck, 0, len(view.subs))
	for sub := range view.subs {
		checks = append(checks, legionSubCheck{sub: sub})
	}
	return checks
}

func (h *deliveryHub) recheckLegionSubs(ctx context.Context, checks []legionSubCheck) error {
	for index := range checks {
		viewer, err := h.server.viewerOf(ctx, checks[index].sub.caller)
		if err != nil {
			return fmt.Errorf("read the projects a legion view's subscriber sees: %w", err)
		}
		checks[index].viewer = viewer
	}
	return nil
}

func (h *deliveryHub) holdLegionSubsLocked(g *hubGeneration, view *deliveryView, checks []legionSubCheck, now time.Time) {
	for _, check := range checks {
		sub := check.sub
		if _, held := view.subs[sub]; !held || g.conns[sub.conn][sub.id] != sub {
			continue
		}
		switch {
		case !slices.Contains(check.viewer.Sees, view.spec.project):
			sub.conn.Send(liveRefusal(sub.id, apicode.ProjectNotFound.V1Name(), "project not found"))
			h.dropLocked(sub.conn, sub.id)
		case !seesAll(check.viewer.Sees, view.spec.visible):
			h.moveLegionSubLocked(g, sub, check.viewer, now)
		}
	}
}

func seesAll(sees, visible []string) bool {
	for _, project := range visible {
		if !slices.Contains(sees, project) {
			return false
		}
	}
	return true
}

func (h *deliveryHub) moveLegionSubLocked(g *hubGeneration, sub *deliverySub, viewer model.Viewer, now time.Time) {
	spec := sub.view.spec
	spec.key, spec.visible = legionBoardView+"|"+spec.project+"|", nil
	_ = spec.seenBy(viewer.Sees)
	reader := sub.caller
	reader.Viewer = &viewer
	spec.forReader(reader, nil)
	g.leaveLocked(sub)
	view := g.views[spec.key]
	if view == nil {
		view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
		g.views[spec.key] = view
	}
	moved := &deliverySub{id: sub.id, conn: sub.conn, view: view, caller: sub.caller, needsSnapshot: true, needsVerdict: true}
	view.subs[moved] = struct{}{}
	g.conns[sub.conn][sub.id] = moved
	switch {
	case view.body != nil && !view.dirty && !view.computing:
		h.answerLocked(g, moved)
	case view.computing || view.dirty:
	default:
		h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
	}
}

type deliveryFreshnessHeard struct {
	lastEventAt, lastReconcileAt *time.Time
	lastError                    *string
	unfetchable                  int
}

type deliveryFreshnessVerdict struct {
	lastError   *string
	stale       []string
	unfetchable int
}

type deliveryHubNote struct {
	what             string
	view             string
	cause            string
	sent             int
	through          int64
	eventID          int64
	channel, payload string
}

const (
	viewQuiet          = 250 * time.Millisecond
	viewMaxWait        = 2 * time.Second
	deliveryLiveRetry  = 5 * time.Second
	deliveryLivePage   = 1000
	deliveryStaleAfter = 3 * delivery.ReconcileInterval

	deliveryCauseSubscribe = "subscribe"
	deliveryCauseChange    = "change"
	deliveryCauseExpiry    = "expiry"
)

// What marked a view, as a recompute's line counts it (deliveryView.marks), beside a subscribe
// (deliveryCauseSubscribe) and a delivery change, which counts by its own kind (delivery.Change's
// Kind): an event the relay delivered (applyEventLocked, and the events a
// read heard, recheckHeardLocked); a record the Legion intake made of a project's daemon, a batch
// of its state events or a whole read, or a write of the project's Legion setting
// (dirtyLegionProject); a write of an issue's run (dirtyLegionIssue); a connection of the listener
// (dirtyLegionViews); the event feed taken (applyFeed); a lost change cursor (catchUpChanges); and
// the retry of a read that failed (recompute).
const (
	deliveryMarkEvent       = "event"
	deliveryMarkLegionState = "legion_state"
	deliveryMarkLegionRun   = "legion_run"
	deliveryMarkConnected   = "connected"
	deliveryMarkFeed        = "feed"
	deliveryMarkCursorLost  = "cursor_lost"
	deliveryMarkRetry       = "retry"
)

var deliveryLivePresets = []int{7, 14, 28, 84}

var deliveryReconciledSources = []string{"prs", "runs", "ci"}

func newDeliveryHub(s *server, lifetime context.Context, clock hubClock) *deliveryHub {
	return &deliveryHub{
		server: s, clock: clock, lifetime: lifetime,
		dial: func(ctx context.Context) (*pgx.Conn, error) {
			return s.deps.Store.Pool.Listener(ctx)
		},
	}
}

func (h *deliveryHub) startLocked() *hubGeneration {
	if !h.running.Begin(3) {
		return nil
	}
	ctx, stop := context.WithCancel(h.lifetime)
	g := &hubGeneration{
		ctx: ctx, stop: stop,
		ready:    make(chan struct{}),
		wakeWork: make(chan struct{}, 1), wakeChanges: make(chan struct{}, 1), wakeFreshness: make(chan struct{}, 1), connected: make(chan struct{}, 1),
		barrier: make(chan chan struct{}),
		feeds:   make(chan relaySubscription),
		views:   map[string]*deliveryView{},
		conns:   map[deliveryLiveConn]map[string]*deliverySub{},
	}
	listener := &pglisten.Listener{
		Owner:       "dispatch",
		Dial:        h.dial,
		Channels:    []string{delivery.ChangesChannel, deliveryFreshnessChannel, legion.StateChannel, workflowstore.RunsChannel},
		ListenIdle:  h.listenIdle,
		PingTimeout: h.pingTimeout,
		Backoff:     h.backoff,
		OnConnected: func() { signal(g.connected) },
		OnNotify:    func(channel, payload string) { h.onNotify(g, channel, payload) },
	}
	go func() { defer h.running.Done(); listener.Run(ctx) }()
	go func() { defer h.running.Done(); h.intake(g) }()
	go func() { defer h.running.Done(); h.work(g) }()
	h.seedEvents(g)
	h.generation = g
	return g
}

func (h *deliveryHub) wait() {
	h.mu.Lock()
	h.running.Stop()
	h.mu.Unlock()
	h.running.Wait()
}

func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (g *hubGeneration) readContext() context.Context {
	return poolguard.WithTransactionTracking(g.ctx)
}

func (h *deliveryHub) note(n deliveryHubNote) {
	if h.observe != nil {
		h.observe(n)
	}
}

func (h *deliveryHub) onNotify(g *hubGeneration, channel, payload string) {
	switch channel {
	case delivery.ChangesChannel:
		signal(g.wakeChanges)
	case deliveryFreshnessChannel:
		h.applyFreshness(g, payload)
	case legion.StateChannel:
		h.dirtyLegionProject(g, payload)
	case workflowstore.RunsChannel:
		h.dirtyLegionIssue(g, payload)
	}
	h.note(deliveryHubNote{what: "notified", channel: channel, payload: payload})
}

func (h *deliveryHub) dirtyLegionProject(g *hubGeneration, project string) {
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range g.views {
		if view.spec.classes().reads == viewReadsLegion && view.spec.project == project {
			h.markDirtyLocked(g, view, now, deliveryMarkLegionState)
		}
	}
}

func (h *deliveryHub) dirtyLegionIssue(g *hubGeneration, issue string) {
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range g.views {
		if view.spec.issue != "" && view.spec.issue == issue {
			h.markDirtyLocked(g, view, now, deliveryMarkLegionRun)
		}
	}
}

func (h *deliveryHub) dirtyLegionViews(g *hubGeneration) {
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range g.views {
		if view.spec.classes().reads == viewReadsLegion {
			h.markDirtyLocked(g, view, now, deliveryMarkConnected)
		}
	}
}

func (h *deliveryHub) catchUpNow() {
	h.mu.Lock()
	g := h.generation
	h.mu.Unlock()
	if g == nil {
		return
	}
	done := make(chan struct{})
	select {
	case g.barrier <- done:
		<-done
	case <-g.ctx.Done():
	}
}

func liveRefusal(sub, code, message string) LiveError {
	return LiveError{Type: "error", Sub: sub, Code: code, Message: message}
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func equalStringPointers(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
