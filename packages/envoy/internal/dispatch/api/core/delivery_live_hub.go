package core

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
	"sync/atomic"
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
	Sub           string
	View          DeliveryLiveView
	Resume        *DeliveryLiveResume
	Visible       []string
	Caller        model.Actor
	MissesProject bool
	ReaderEpoch   <-chan struct{} `json:"-" dispatch:"private"`
}

func (h *DeliveryHub) Subscribe(conn deliveryLiveConn, frame DeliverySubscription) bool {
	spec, refusal := parseDeliveryLiveView(frame.View)
	if refusal == nil && spec.kind == LegionBoardView {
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
			conn.Send(LiveRefusal(frame.Sub, apicode.InvalidFrame, "resume.seq must be a decimal change position"))
			return false
		}
		oldest, err := delivery.OldestChangeSeq(poolguard.WithTransactionTracking(h.Lifetime), h.Server.Deps.Store.Pool)
		switch {
		case err != nil:
			slog.Warn("dispatch: delivery live resume answers a snapshot: read the oldest kept change", "error", err)
		case oldest > 0 && seq < oldest-1:
		case answeredByAReadAlone(spec.kind, frame.MissesProject):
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
	view := g.viewLocked(spec)
	sub := &deliverySub{id: frame.Sub, conn: conn, view: view, caller: frame.Caller, epoch: frame.ReaderEpoch, missesProject: frame.MissesProject, needsSnapshot: held == nil, needsVerdict: true}
	if held != nil {
		sub.revs = *held
	}
	view.subs[sub] = struct{}{}
	subs[frame.Sub] = sub
	if sub.checksSight() && sub.epoch != h.Server.SocketAccess.Epoch() {
		h.awaitReadLocked(g, sub, now)
		return true
	}
	h.answerJoinedLocked(g, sub, now)
	return true
}

func (h *DeliveryHub) answerJoinedLocked(g *hubGeneration, sub *deliverySub, now time.Time) {
	switch view := sub.view; {
	case answeredByAReadAlone(view.spec.kind, sub.missesProject):
		h.awaitReadLocked(g, sub, now)
	case view.computing || view.immediate:
	case view.body != nil && !view.dirty:
		h.answerLocked(g, sub)
	default:
		h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
	}
}

func answeredByAReadAlone(kind string, missesProject bool) bool {
	return missesProject && !LegionLiveView(kind)
}

func (h *DeliveryHub) awaitReadLocked(g *hubGeneration, sub *deliverySub, now time.Time) {
	sub.awaitsRead = true
	h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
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
	freshnessRetry                                  atomic.Bool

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
	epoch         <-chan struct{}
	missesProject bool
	awaitsRead    bool
	revs          DeliveryLiveRevs
	needsSnapshot bool
	needsVerdict  bool
	told          apicode.Code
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

func (spec *deliveryLiveSpec) seenBy(visible []string) *dispatchwire.LiveError {
	if !slices.Contains(visible, spec.project) {
		return invalidLiveView(apicode.ProjectNotFound, "project not found")
	}
	spec.visible = visible
	spec.key += strings.Join(visible, ",")
	return nil
}

func (spec *deliveryLiveSpec) forReader(reader model.Actor) {
	spec.key, _, _ = strings.Cut(spec.key, "\x00")
	spec.reader = nil
	if reader.Viewer == nil || access.SeesEveryRow(*reader.Viewer) {
		return
	}
	if !LegionLiveView(spec.kind) {
		viewer := *reader.Viewer
		viewer.Person = ""
		reader = model.Actor{Viewer: &viewer}
	}
	key, _ := json.Marshal(reader.Viewer)
	spec.key += "\x00" + string(key) + access.CallerKey(reader)
	spec.reader = &reader
}

func (spec deliveryLiveSpec) readAs(caller model.Actor, viewer model.Viewer) deliveryLiveSpec {
	if spec.kind == LegionBoardView {
		spec.key, spec.visible = LegionBoardView+"|"+spec.project+"|", nil
		_ = spec.seenBy(viewer.Sees)
	}
	caller.Viewer = &viewer
	spec.forReader(caller)
	return spec
}

func (spec deliveryLiveSpec) heldTo(ctx context.Context) context.Context {
	if spec.reader == nil {
		return ctx
	}
	return WithHeldViewer(ctx, *spec.reader.Viewer)
}

const subViewerReads = 3

type subReader struct {
	viewer        model.Viewer
	missesProject bool
}

type checkedSubs struct {
	epoch   <-chan struct{}
	readers map[*deliverySub]subReader
}

func (sub *deliverySub) checksSight() bool {
	return LegionLiveView(sub.view.spec.kind) || sub.caller.Viewer != nil
}

func (checked checkedSubs) has(sub *deliverySub) bool {
	if _, read := checked.readers[sub]; read || !sub.checksSight() {
		return true
	}
	return !LegionLiveView(sub.view.spec.kind) && sub.epoch == checked.epoch
}

func (h *DeliveryHub) subViewers(g *hubGeneration, views ...*deliveryView) (checkedSubs, error) {
	for try := 1; ; try++ {
		epoch := h.Server.SocketAccess.Epoch()
		checked, err := h.readSubViewers(g, epoch, views...)
		if err != nil || try == subViewerReads || epoch == h.Server.SocketAccess.Epoch() {
			return checked, err
		}
	}
}

func (h *DeliveryHub) readSubViewers(g *hubGeneration, epoch <-chan struct{}, views ...*deliveryView) (checkedSubs, error) {
	checked := checkedSubs{epoch: epoch, readers: map[*deliverySub]subReader{}}
	listed := map[string][]*deliverySub{}
	h.mu.Lock()
	for _, view := range views {
		for sub := range view.subs {
			if !checked.has(sub) {
				key := access.CallerKey(sub.caller)
				listed[key] = append(listed[key], sub)
			}
		}
	}
	h.mu.Unlock()
	for _, subs := range listed {
		var reader subReader
		var err error
		if reader.viewer, err = h.Server.ViewerOf(g.readContext(), subs[0].caller); err == nil {
			reader.missesProject, err = MissesProject(g.readContext(), h.Server.Deps.Store.Pool, reader.viewer)
		}
		if err != nil {
			return checkedSubs{}, fmt.Errorf("read the projects a live view's subscriber sees: %w", err)
		}
		for _, sub := range subs {
			checked.readers[sub] = reader
		}
	}
	return checked, nil
}

func (h *DeliveryHub) holdSubs(g *hubGeneration, views ...*deliveryView) error {
	checked, err := h.subViewers(g, views...)
	if err != nil {
		return err
	}
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, view := range views {
		h.holdSubsLocked(g, view, checked, now)
		for sub := range view.subs {
			h.joinedUncheckedLocked(g, sub, checked, now)
		}
	}
	return nil
}

func (h *DeliveryHub) holdSubsLocked(g *hubGeneration, view *deliveryView, checked checkedSubs, now time.Time) {
	for sub := range view.subs {
		reader, read := checked.readers[sub]
		switch {
		case !read:
		case LegionLiveView(view.spec.kind) && !slices.Contains(reader.viewer.Sees, view.spec.project):
			code, message := apicode.ProjectNotFound, "project not found"
			if view.spec.kind == legionIssueView {
				code, message = apicode.NotFound, "not found"
			}
			if sub.told != code {
				sub.conn.Send(LiveRefusal(sub.id, code, message))
			}
			h.dropLocked(sub.conn, sub.id)
		case view.spec.readAs(sub.caller, reader.viewer).key != view.spec.key:
			checked.readers[h.moveSubLocked(g, sub, reader, checked.epoch, now)] = reader
		default:
			sub.epoch, sub.missesProject = checked.epoch, reader.missesProject
		}
	}
}

func (h *DeliveryHub) moveSubLocked(g *hubGeneration, sub *deliverySub, reader subReader, epoch <-chan struct{}, now time.Time) *deliverySub {
	view := g.viewLocked(sub.view.spec.readAs(sub.caller, reader.viewer))
	g.leaveLocked(sub)
	moved := &deliverySub{
		id: sub.id, conn: sub.conn, view: view, caller: sub.caller, epoch: epoch, missesProject: reader.missesProject,
		needsSnapshot: true, needsVerdict: true, told: sub.told,
	}
	view.subs[moved] = struct{}{}
	g.conns[sub.conn][sub.id] = moved
	h.answerJoinedLocked(g, moved, now)
	return moved
}

func (g *hubGeneration) viewLocked(spec deliveryLiveSpec) *deliveryView {
	view := g.views[spec.key]
	if view == nil {
		view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
		g.views[spec.key] = view
	}
	return view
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
	h.running.Go(func() { h.followAccess(ctx) })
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
	h.dirtyLegionProjectLocked(g, project, now, deliveryMarkLegionState)
}

func (h *DeliveryHub) dirtyLegionProjectLocked(g *hubGeneration, project string, now time.Time, mark string) {
	for _, view := range g.views {
		if LegionLiveView(view.spec.kind) && view.spec.project == project {
			h.markDirtyLocked(g, view, now, mark)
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
		if view.spec.classes().reads == viewReadsLegion {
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
