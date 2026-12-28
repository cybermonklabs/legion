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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const restrictedDeliveryViewMessage = "this live view holds deployment-wide delivery rows, so it answers no restricted member"

const unreadLiveViewMessage = "this live view could not be read; it is read again until it can be"

func callerIsRestricted(caller model.Actor) bool {
	return caller.Viewer != nil && caller.Viewer.Restricted
}

func (h *deliveryHub) Subscribe(conn deliveryLiveConn, frame deliverySubscription) bool {
	spec, refusal := parseDeliveryLiveView(frame.View)
	if refusal == nil && spec.classes().reads == viewReadsDelivery && callerIsRestricted(frame.Caller) {
		refusal = invalidLiveView(apicode.RestrictedMember.V1Name(), restrictedDeliveryViewMessage)
	}
	if refusal == nil && spec.kind == legionBoardView {
		refusal = spec.seenBy(frame.Visible)
	}
	if refusal != nil {
		refusal.Sub = frame.Sub
		conn.Send(*refusal)
		return false
	}
	spec.forReader(frame.Caller)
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
		case oldest > 0 && seq < oldest-1, spec.classes().reads == viewReadsLegion:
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
	sub := &deliverySub{id: frame.Sub, conn: conn, view: view, caller: frame.Caller, readerEpoch: frame.readerEpoch, needsSnapshot: held == nil, needsVerdict: true}
	if held != nil {
		sub.revs = *held
	}
	view.subs[sub] = struct{}{}
	subs[frame.Sub] = sub
	switch {
	case view.answers():
		h.answerLocked(g, sub)
	case view.computing || view.dirty:
		// A dirty view without a present reader has no wake of its own, and this subscriber can be its reader.
		signal(g.wakeWork)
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

const deliveryFreshnessChannel = "delivery_freshness"

const deliveryHubFeedBuffer = 1024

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
	feeds                                           chan hubEventFeed

	views map[string]*deliveryView
	conns map[deliveryLiveConn]map[string]*deliverySub

	change  delivery.ChangeCursor
	epoch   int64
	p0      map[string]struct{}
	p0Heard map[string]bool
	fresh   deliveryFreshnessHeard
	sent    deliveryFreshnessVerdict
	known   bool
	heard   int64
}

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
	marks                 map[string]int
	reading               bool
	heardIssues           map[string]bool
	heardSessions         map[string]string
	settings              delivery.DeliverySettings
	pop                   deliveryPopulation
	pipe                  pipelinePopulation
	readFrom              time.Time
	body                  *deliveryLiveEncoded
	bodyReader            string
	seq                   int64
	readingSeq            int64
	changedAt             *time.Time
	from, at              time.Time
	expiry                time.Time
	issues, ancestors     map[string]struct{}
	sessions              map[string]string
}

type deliverySub struct {
	id            string
	conn          deliveryLiveConn
	view          *deliveryView
	caller        model.Actor
	revs          DeliveryLiveRevs
	needsSnapshot bool
	needsVerdict  bool
	told          bool
	toldUnread    bool
	readerEpoch   <-chan struct{}
	rereadAt      time.Time
	snapshotEpoch <-chan struct{}
}

type deliveryLiveSpec struct {
	kind     string
	preset   int
	from, to time.Time
	query    url.Values
	at       *time.Time
	project  string
	visible  []string
	issue    string
	key      string
	reader   *model.Actor
}

func (spec *deliveryLiveSpec) seenBy(visible []string) *LiveError {
	if !slices.Contains(visible, spec.project) {
		return invalidLiveView(apicode.ProjectNotFound.V1Name(), "project not found")
	}
	spec.visible = visible
	spec.key += strings.Join(visible, ",")
	return nil
}

func (spec *deliveryLiveSpec) forReader(reader model.Actor) {
	spec.key, _, _ = strings.Cut(spec.key, "\x00")
	spec.reader = &reader
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	if reader.Viewer == nil || viewerSeesEveryRow(*reader.Viewer) {
=======
	if spec.shared() {
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
		return
	}
	key, _ := json.Marshal(reader.Viewer)
	spec.key += "\x00" + string(key) + access.CallerKey(reader)
}

func (spec deliveryLiveSpec) readerKey() string {
	_, key, _ := strings.Cut(spec.key, "\x00")
	return key
}

// answers reports whether a subscriber can be sent the view's body as it is. The hub resolves a reader again for each
// read, so a body that was read while access changed can be of another access than the view's.
func (view *deliveryView) answers() bool {
	return view.body != nil && !view.dirty && !view.computing && view.bodyReader == view.spec.readerKey()
}

// presentReader answers a subscriber whose access was read in an epoch that still lasts, for whom the view may be made.
// A view with no such subscriber is not due, so the worker reads its readers again first: a view made for an access that
// has ended is refused by its sockets and asked for again, and two such views would keep the worker busy for ever.
func (view *deliveryView) presentReader() *deliverySub {
	for sub := range view.subs {
		if !epochEnded(sub.readerEpoch) {
			return sub
		}
	}
	return nil
}

type legionSubCheck struct {
	sub    *deliverySub
	viewer model.Viewer
}

func (view *deliveryView) legionSubsLocked() []legionSubCheck {
	if view.spec.classes().reads != viewReadsLegion {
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
		viewer, err := h.server.resolveSocketViewer(ctx, checks[index].sub.caller)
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
		case view.spec.kind == legionBoardView && !slices.Contains(check.viewer.Sees, view.spec.project):
			sub.conn.Send(liveRefusal(sub.id, apicode.ProjectNotFound.V1Name(), "project not found"))
			h.dropLocked(sub.conn, sub.id)
		case !view.spec.answers(sub.caller, check.viewer):
			h.moveLegionSubLocked(g, sub, check.viewer, now)
		}
	}
}

func (spec deliveryLiveSpec) shared() bool {
	return spec.reader == nil || spec.reader.Viewer == nil || access.SeesEveryRow(*spec.reader.Viewer)
}

func (spec deliveryLiveSpec) answers(caller model.Actor, viewer model.Viewer) bool {
	if spec.shared() && access.SeesEveryRow(viewer) {
		return true
	}
	return spec.readAs(caller, viewer).key == spec.key
}

func (spec deliveryLiveSpec) readAs(caller model.Actor, viewer model.Viewer) deliveryLiveSpec {
	if spec.kind == legionBoardView {
		spec.key, spec.visible = legionBoardView+"|"+spec.project+"|", nil
		_ = spec.seenBy(viewer.Sees)
	}
	caller.Viewer = &viewer
	spec.forReader(caller)
	return spec
}

func (view *deliveryView) takeReaderLocked(checks []legionSubCheck) {
	for _, check := range checks {
		if _, held := view.subs[check.sub]; held {
			reader := check.sub.caller
			reader.Viewer = &check.viewer
			view.spec.reader = &reader
			return
		}
	}
}

func (h *deliveryHub) moveLegionSubLocked(g *hubGeneration, sub *deliverySub, viewer model.Viewer, now time.Time) {
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	spec := sub.view.spec
	spec.key, spec.visible = legionBoardView+"|"+spec.project+"|", nil
	_ = spec.seenBy(viewer.Sees)
	reader := sub.caller
	reader.Viewer = &viewer
	spec.forReader(reader)
=======
	spec := sub.view.spec.readAs(sub.caller, viewer)
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	g.leaveLocked(sub)
	view := g.views[spec.key]
	if view == nil {
		view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
		g.views[spec.key] = view
	}
	moved := &deliverySub{id: sub.id, conn: sub.conn, view: view, caller: *spec.reader, readerEpoch: sub.readerEpoch, needsSnapshot: true, needsVerdict: true}
	view.subs[moved] = struct{}{}
	g.conns[sub.conn][sub.id] = moved
	switch {
	case view.answers():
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
			return s.deps.System.Pool.Dedicated(ctx, store.DeliveryHubListenerApplicationName)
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
		feeds:   make(chan hubEventFeed),
		views:   map[string]*deliveryView{},
		conns:   map[deliveryLiveConn]map[string]*deliverySub{},
		p0:      map[string]struct{}{},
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
