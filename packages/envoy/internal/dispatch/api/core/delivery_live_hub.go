package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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

type DeliverySubscription struct {
	Sub         string
	View        DeliveryLiveView
	Resume      *DeliveryLiveResume
	Visible     []string
	Caller      model.Actor
	ReaderEpoch <-chan struct{} `json:"-" dispatch:"private"`
}

const (
	limitedDeliveryViewMessage = "this live view holds deployment-wide delivery rows, so it answers no restricted member"
	unreadLiveViewMessage      = "this live view could not be read; it is read again until it can be"
)

func (h *DeliveryHub) Subscribe(conn deliveryLiveConn, frame DeliverySubscription) bool {
	spec, refusal := parseDeliveryLiveView(frame.View)
	switch {
	case refusal != nil:
	case spec.classes().Reads == viewReadsDelivery && isLimited(frame.Caller):
		refusal = invalidLiveView(apicode.RestrictedMember, limitedDeliveryViewMessage)
	case spec.kind == LegionBoardView:
		refusal = spec.seenBy(frame.Visible)
	}
	if refusal != nil {
		refusal.Sub = frame.Sub
		conn.Send(*refusal)
		return false
	}
	spec.forReader(frame.Caller, frame.ReaderEpoch)
	var held *DeliveryLiveRevs
	if frame.Resume != nil {
		seq, err := strconv.ParseInt(frame.Resume.Seq, 10, 64)
		if err != nil || seq < 0 {
			conn.Send(LiveRefusal(frame.Sub, apicode.InvalidFrame, "resume.seq must be a decimal change position"))
			return false
		}
		oldest, err := delivery.OldestChangeSeq(poolguard.WithTransactionTracking(h.Lifetime), h.Server.Deps.Store.Pool)
		switch {
		case err != nil:
			slog.Warn("dispatch: delivery live resume answers a snapshot: read the oldest kept change", "error", err)
		case oldest > 0 && seq < oldest-1, spec.reader != nil && spec.classes().Reads == ViewReadsLegion:
		default:
			held = &frame.Resume.Revs
		}
	}

	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.generation
	if g == nil {
		if h.Lifetime.Err() != nil {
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
	sub := &deliverySub{
		id: frame.Sub, conn: conn, caller: frame.Caller, readerEpoch: frame.ReaderEpoch, needsSnapshot: held == nil, needsVerdict: true,
	}
	if held != nil {
		sub.revs = *held
	}
	subs[frame.Sub] = sub
	g.joinLocked(sub, spec)
	if sub.view.staleEpoch() {
		h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
	} else {
		h.answerOwedLocked(g, sub, now)
	}
	return true
}

func (h *DeliveryHub) Unsubscribe(conn deliveryLiveConn, sub string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(conn, sub)
}

func (h *DeliveryHub) Close(conn deliveryLiveConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.generation == nil {
		return
	}
	for id := range h.generation.conns[conn] {
		h.dropLocked(conn, id)
	}
}

func (h *DeliveryHub) dropLocked(conn deliveryLiveConn, id string) {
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
		delete(g.told, conn)
	}
	g.leaveLocked(sub)
	if len(g.conns) == 0 {
		g.stop()
		h.generation = nil
	}
}

func (h *DeliveryHub) refuseLocked(sub *deliverySub, code apicode.Code, message string) {
	sub.conn.Send(LiveRefusal(sub.id, code, message))
	h.dropLocked(sub.conn, sub.id)
}

func (g *hubGeneration) joinLocked(sub *deliverySub, spec deliveryLiveSpec) {
	view := g.views[spec.key]
	if view == nil {
		view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
		g.views[spec.key] = view
	}
	sub.view = view
	view.subs[sub] = struct{}{}
}

func (g *hubGeneration) leaveLocked(sub *deliverySub) {
	delete(sub.view.subs, sub)
	if len(sub.view.subs) == 0 && g.views[sub.view.spec.key] == sub.view {
		delete(g.views, sub.view.spec.key)
	}
}

const deliveryFreshnessChannel = "delivery_freshness"

const deliveryHubFeedBuffer = 1024

type DeliveryHub struct {
	Server                  *Server                                      `json:"-" dispatch:"private"`
	Clock                   HubClock                                     `json:"-" dispatch:"private"`
	Lifetime                context.Context                              `json:"-" dispatch:"private"`
	Dial                    func(ctx context.Context) (*pgx.Conn, error) `json:"-" dispatch:"private"`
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
	told    map[deliveryLiveConn]*deliveryFreshnessVerdict
	known   bool
	heard   int64
	reads   int64
	proveAt time.Time
}

type HubClock interface {
	Now() time.Time
	At(at time.Time, f func()) HubTimer
}

type HubTimer interface{ Stop() bool }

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
	bodyEpoch             <-chan struct{}
	readOrder             int64
	seq, wireSeq          int64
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

func (spec *deliveryLiveSpec) seenBy(visible []string) *dispatchwire.LiveError {
	if !slices.Contains(visible, spec.project) {
		return invalidLiveView(apicode.ProjectNotFound, "project not found")
	}
	spec.visible = visible
	spec.key += strings.Join(visible, ",")
	return nil
}

func (spec *deliveryLiveSpec) forReader(reader model.Actor, epoch <-chan struct{}) {
	spec.key, _, _ = strings.Cut(spec.key, "\x00")
	spec.reader, spec.readerEpoch = nil, nil
	if key := liveReaderKey(reader); key != "" {
		spec.key += "\x00" + key
		spec.reader, spec.readerEpoch = &reader, epoch
	}
}

func (spec deliveryLiveSpec) readerKey() string {
	_, key, _ := strings.Cut(spec.key, "\x00")
	return key
}

type legionSubCheck struct {
	sub    *deliverySub
	viewer model.Viewer
}

func (view *deliveryView) legionSubsLocked() []legionSubCheck {
	if view.spec.classes().Reads != ViewReadsLegion {
		return nil
	}
	checks := make([]legionSubCheck, 0, len(view.subs))
	for sub := range view.subs {
		checks = append(checks, legionSubCheck{sub: sub})
	}
	return checks
}

func (h *DeliveryHub) recheckLegionSubs(ctx context.Context, checks []legionSubCheck) error {
	for index := range checks {
		viewer, err := h.Server.ViewerOf(ctx, checks[index].sub.caller)
		if err != nil {
			return fmt.Errorf("read the projects a legion view's subscriber sees: %w", err)
		}
		checks[index].viewer = viewer
	}
	return nil
}

func (h *DeliveryHub) holdLegionSubsLocked(g *hubGeneration, view *deliveryView, checks []legionSubCheck, now time.Time) {
	for _, check := range checks {
		sub := check.sub
		if _, held := view.subs[sub]; !held || g.conns[sub.conn][sub.id] != sub {
			continue
		}
		switch {
		case view.spec.kind == LegionBoardView && !slices.Contains(check.viewer.Sees, view.spec.project):
			h.Server.SocketAccess.Invalidate()
			h.refuseLocked(sub, apicode.ProjectNotFound, "project not found")
		case !view.spec.answers(sub.caller, check.viewer):
			h.Server.SocketAccess.Invalidate()
			h.moveLegionSubLocked(g, sub, check.viewer, now)
		}
	}
}

func (spec deliveryLiveSpec) answers(caller model.Actor, viewer model.Viewer) bool {
	if spec.reader == nil && access.SeesEveryRow(viewer) {
		return true
	}
	return spec.readAs(caller, viewer, nil).key == spec.key
}

func (spec deliveryLiveSpec) readAs(caller model.Actor, viewer model.Viewer, epoch <-chan struct{}) deliveryLiveSpec {
	if spec.kind == LegionBoardView {
		spec.key, spec.visible = LegionBoardView+"|"+spec.project+"|", nil
		_ = spec.seenBy(viewer.Sees)
	}
	caller.Viewer = &viewer
	spec.forReader(caller, epoch)
	return spec
}

func (h *DeliveryHub) moveLegionSubLocked(g *hubGeneration, sub *deliverySub, viewer model.Viewer, now time.Time) {
	spec := sub.view.spec.readAs(sub.caller, viewer, sub.readerEpoch)
	g.leaveLocked(sub)
	reader := sub.caller
	reader.Viewer = &viewer
	moved := &deliverySub{id: sub.id, conn: sub.conn, caller: reader, readerEpoch: sub.readerEpoch, needsSnapshot: true, needsVerdict: true}
	g.conns[sub.conn][sub.id] = moved
	g.joinLocked(moved, spec)
	h.answerOwedLocked(g, moved, now)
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

func (h *DeliveryHub) startLocked() *hubGeneration {
	if !h.running.Begin(3) {
		return nil
	}
	ctx, stop := context.WithCancel(h.Lifetime)
	g := &hubGeneration{
		ctx: ctx, stop: stop,
		ready:    make(chan struct{}),
		wakeWork: make(chan struct{}, 1), wakeChanges: make(chan struct{}, 1), wakeFreshness: make(chan struct{}, 1), connected: make(chan struct{}, 1),
		barrier: make(chan chan struct{}),
		feeds:   make(chan hubEventFeed),
		views:   map[string]*deliveryView{},
		conns:   map[deliveryLiveConn]map[string]*deliverySub{},
		told:    map[deliveryLiveConn]*deliveryFreshnessVerdict{},
		p0:      map[string]struct{}{},
	}
	listener := &pglisten.Listener{
		Owner:       "dispatch",
		Dial:        h.Dial,
		Channels:    []string{delivery.ChangesChannel, deliveryFreshnessChannel, legion.StateChannel, workflowstore.RunsChannel},
		ListenIdle:  h.listenIdle,
		PingTimeout: h.pingTimeout,
		Backoff:     h.backoff,
		OnConnected: func() { Signal(g.connected) },
		OnNotify:    func(channel, payload string) { h.onNotify(g, channel, payload) },
	}
	go func() { defer h.running.Done(); listener.Run(ctx) }()
	go func() { defer h.running.Done(); h.intake(g) }()
	go func() { defer h.running.Done(); h.work(g) }()
	h.seedEvents(g)
	h.generation = g
	return g
}

func (h *DeliveryHub) Wait() {
	h.mu.Lock()
	h.running.Stop()
	h.mu.Unlock()
	h.running.Wait()
}

func Signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (g *hubGeneration) readContext() context.Context {
	return poolguard.WithTransactionTracking(g.ctx)
}

func (h *DeliveryHub) note(n deliveryHubNote) {
	if h.observe != nil {
		h.observe(n)
	}
}

func (h *DeliveryHub) onNotify(g *hubGeneration, channel, payload string) {
	switch channel {
	case delivery.ChangesChannel:
		Signal(g.wakeChanges)
	case deliveryFreshnessChannel:
		h.applyFreshness(g, payload)
	case legion.StateChannel:
		h.dirtyLegionProject(g, payload)
	case workflowstore.RunsChannel:
		h.dirtyLegionIssue(g, payload)
	}
	h.note(deliveryHubNote{what: "notified", channel: channel, payload: payload})
}

func (h *DeliveryHub) dirtyLegionProject(g *hubGeneration, project string) {
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range g.views {
		if view.spec.classes().Reads == ViewReadsLegion && view.spec.project == project {
			h.markDirtyLocked(g, view, now, deliveryMarkLegionState)
		}
	}
}

func (h *DeliveryHub) dirtyLegionIssue(g *hubGeneration, issue string) {
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range g.views {
		if view.spec.issue != "" && view.spec.issue == issue {
			h.markDirtyLocked(g, view, now, deliveryMarkLegionRun)
		}
	}
}

func (h *DeliveryHub) dirtyLegionViews(g *hubGeneration) {
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range g.views {
		if view.spec.classes().Reads == ViewReadsLegion {
			h.markDirtyLocked(g, view, now, deliveryMarkConnected)
		}
	}
}

func (h *DeliveryHub) catchUpNow() {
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

func LiveRefusal(sub string, code apicode.Code, message string) dispatchwire.LiveError {
	return apirefusal.LiveError(sub, code, message)
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func EqualStringPointers(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
