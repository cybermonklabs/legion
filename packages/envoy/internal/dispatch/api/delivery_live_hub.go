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

	"github.com/sjawhar/envoy/internal/clock"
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

// deliverySubscription carries the authenticated caller and the projects
// checked by the Legion board's existing guard (Visible).
type deliverySubscription struct {
	Sub         string
	View        DeliveryLiveView
	Resume      *DeliveryLiveResume
	Visible     []string
	Caller      model.Actor
	readerEpoch <-chan struct{}
}

// Subscribe answers one subscribe frame on conn, and reports whether conn's sub now follows the
// frame's view. The socket has refused a frame with no sub (subscribeLive). A view the matching GET
// route would refuse is an error frame naming the sub and carrying the code that route answers; a
// malformed view, or a resume seq that is not a decimal change position, is INVALID_FRAME; and a
// sub id conn already holds is then left as it was. Otherwise conn's sub follows the view from now
// on: it is answered a snapshot, or, on a resume, the delta against the revisions the page holds
// (a snapshot when the page applied nothing since before the oldest kept change,
// OldestChangeSeq() - 1), and later only the deltas.
// Right after that first answer, or where it would be for a resume with nothing to catch up, conn
// is sent the freshness verdict the hub knows: the hub sends its open pages a verdict only when it
// changes, and a page keeps the last one it was sent, so a socket that was down at a change, or a
// page that held no delivery view then, would otherwise show the old one for good. Nothing follows
// before the hub knows a verdict: the first is set silently, from the read that answers the first
// snapshot, and the verdict of a freshness row the hub heard while that read ran follows it when
// the two differ (recompute).
// While delivery is not configured the sub is told DELIVERY_NOT_CONFIGURED once and stays open,
// and the settings' first save answers its snapshot. A sub id conn already holds is replaced. The
// first sub of a hub with none starts a generation (deliveryHub); once the server's lifetime has
// ended no generation starts and the frame is answered nothing, as the socket closes with 1012.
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

// Unsubscribe drops conn's sub; a view's last sub drops the view, and the hub's last its generation.
func (h *deliveryHub) Unsubscribe(conn deliveryLiveConn, sub string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(conn, sub)
}

// Close drops every sub conn holds. The socket calls it however it ends: shutdown (1012), its
// caller no longer resolving (1008), a full queue (1013), a read error.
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
}

type deliveryLiveSpec struct {
	kind        string
	preset      int
	from, to    time.Time
	query       url.Values
	at          *time.Time
	project     string
	visible     []string
	issue       string
	key         string
	reader      *model.Actor
	readerEpoch <-chan struct{}
}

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
	// The key names grants, not credentials. The viewer contains only scalar
	// fields and strings, all of which JSON encodes without error.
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
