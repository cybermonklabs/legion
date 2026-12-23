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

// The delivery hub's side of GET /ws/live (LEGION-690). The socket keeps no view state of its own.
// It hands each subscribe frame for a delivery view and each unsubscribe of one to the hub
// (Subscribe, Unsubscribe), calls Close however it ends, and writes every frame the hub sends it
// through its deliveryLiveConn.

// deliveryLiveConn is one socket as the hub sees it. Send queues one frame (a DeliveryLiveSnapshot,
// DeliveryLiveDelta, DeliveryLiveFreshness or LiveError) and never blocks: false means the
// socket's queue is full, and the socket then closes itself (1013), so the page reconnects and
// resumes.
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
		// Read before the hub's lock, which no database read is made under.
		oldest, err := delivery.OldestChangeSeq(poolguard.WithTransactionTracking(h.lifetime), h.server.deps.Store.Pool)
		switch {
		case err != nil:
			slog.Warn("dispatch: delivery live resume answers a snapshot: read the oldest kept change", "error", err)
		case oldest > 0 && seq < oldest-1:
			// The page applied nothing since before the oldest kept change: it reads its window once.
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
		// conn keeps a sub, so the generation runs on.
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
		// The recompute under way, or the one the view already waits for, answers it; for a
		// legion view the one under way marks the view again instead, and the next answers it,
		// once it has read the sub's caller's projects (sendCheckedLocked).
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

// dropLocked drops conn's sub id, the view it leaves without a sub, and conn once it holds none. The
// drop that leaves the hub no conn stops its generation: its listener closes its connection, its
// intake cancels its relay subscription, and nothing reads either log until the next Subscribe.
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

// leaveLocked takes sub out of its view, and drops the view it leaves without a sub.
func (g *hubGeneration) leaveLocked(sub *deliverySub) {
	delete(sub.view.subs, sub)
	if len(sub.view.subs) == 0 && g.views[sub.view.spec.key] == sub.view {
		delete(g.views, sub.view.spec.key)
	}
}

// The channels the delivery hub listens on, all on its listener's one connection (startLocked).
// delivery.ChangesChannel carries no payload and is notified as a delivery_changes row commits
// (migration 0100), as a pending change row of the change log's outbox commits (20261117100001),
// whose drain the hub runs before it reads, and as a drain that moved rows commits, and the
// delivery package declares it beside the row; delivery_freshness carries the settings row's
// freshness columns as JSON (0100); legion.StateChannel carries a project key and is notified by
// the Legion intake after each batch of state events it applied and each whole read of that
// project's Legion daemon, and after each write of its Legion setting (settings_legion.go), which
// with Dispatch's own events and the project's stored facts (delivery.ChangeKindIssueFacts) is all
// that moves a Legion board; and workflowstore.RunsChannel carries an issue key and is notified as
// a write of one of that issue's runs commits, which with the project's notifies on
// legion.StateChannel is all that moves the issue's legion_issue view.
const deliveryFreshnessChannel = "delivery_freshness"

// deliveryHubFeedBuffer is the hub's slots on the relay's feed: more than one relay page
// (maxEventReplay), which the relay publishes at once, so a page never overflows an intake that
// was busy when it came.
const deliveryHubFeedBuffer = 1024

// deliveryHub keeps every open Delivery and Pipeline page, and every open view of the Legion state
// of a project or an issue, current (LEGION-690). It learns of a delivery change from Postgres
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
	server   *server
	clock    hubClock
	lifetime context.Context
	// dial, listenIdle, pingTimeout and backoff are the listener's (pglisten.Listener); dial is the
	// shared pool's Listener, read from the server when the listener dials, and a test sets them
	// otherwise before the first Subscribe.
	dial                    func(ctx context.Context) (*pgx.Conn, error)
	listenIdle, pingTimeout time.Duration
	backoff                 func(attempt int) time.Duration
	// observe, when set, is told of each recompute, connection and event; tests set it.
	observe func(deliveryHubNote)

	// running counts every generation's goroutines, and refuses once wait has stopped it, so no
	// generation and no seed worker starts after. startLocked begins a generation's workers under
	// mu, the lock wait stops it under, so a generation either starts whole or not at all.
	running duty.Work

	mu sync.Mutex
	// generation is the running generation, nil while no conn holds a sub.
	generation *hubGeneration
}

// hubGeneration is one run of the hub. ctx, stop and the channels are set once at its start; the
// rest is guarded by the hub's mu. views and conns are emptied by the drops that stop it, and no
// sub joins it once stopped.
type hubGeneration struct {
	ctx  context.Context
	stop context.CancelFunc
	// ready closes once the intake has read where the change log stands, which the worker waits
	// for. The relay subscription is taken apart (seedEvents), so neither waits on the horizon.
	ready chan struct{}
	// Each wake holds at most one pending signal: what it asks for covers every signal before it.
	// wakeFreshness asks the intake to read the freshness row again once a read of it after a
	// LISTEN failed (readFreshness).
	wakeWork, wakeChanges, wakeFreshness, connected chan struct{}
	barrier                                         chan chan struct{}
	// feeds hands the intake the relay subscription seedEvents took. It has no slot: a hand-over
	// completes only as the intake takes it, so a subscription is always either the intake's, which
	// it cancels as it returns, or still seedEvents', which cancels it once g has ended. A slot
	// could hold one the intake never took past g's end, which neither would cancel, and the relay
	// would keep its generation, its LISTEN connection and its reads of the event log for it.
	feeds chan hubEventFeed

	views map[string]*deliveryView // by canonical view key
	conns map[deliveryLiveConn]map[string]*deliverySub

	// change is where the hub stands in the delivery change log (delivery.ChangeCursor): the last
	// change read and its at, to tell a reset log, and its ReadAt the hub's last read of the log to
	// its end, to tell one pruned past changes it never read; epoch counts the resets, so a
	// recompute that read across one stores no change position.
	change delivery.ChangeCursor
	epoch  int64
	// p0 is the open P0 issues, the issues not done whose resolved priority is 0
	// (delivery.OpenP0Keys), which decide the marks of the views that show the unowned P0 list
	// (showsIssue): as the read made with each feed found them (applyFeed), then as each recompute
	// of such a view found them (installP0Locked), and between those reads kept current from the
	// issue events' payloads (applyEventLocked).
	p0 map[string]struct{}
	// p0Heard is, while a recompute's read of the open P0 issues is under way, from the moment it
	// took its change position until recompute installs what it found, the P0 state each issue
	// event heard meanwhile decided, by issue; nil at every other time, and from a feed taken
	// during that read on (applyFeed), so the set read with the feed stands. The read may have
	// passed an issue's row before that issue's event committed, so the event's state is applied
	// over what the read found. One recompute runs at a time (work), so one record serves the
	// generation.
	p0Heard map[string]bool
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

// hubClockOf is a clock.Clock as the hub's clock: Now in UTC, where the hub counts its days and
// their midnights, and At an AfterFunc of at less Now. Register builds the server's hub on the
// server's clock (Deps.Clock) through it.
type hubClockOf struct{ clock clock.Clock }

func (c hubClockOf) Now() time.Time { return c.clock.Now().UTC() }

func (c hubClockOf) At(at time.Time, f func()) hubTimer {
	return c.clock.AfterFunc(at.Sub(c.clock.Now()), f)
}

// deliveryView is one view the open pages show, shared by every sub that names it.
type deliveryView struct {
	spec deliveryLiveSpec
	subs map[*deliverySub]struct{}
	// dirty is set when a change can have moved the view's answer; immediate when a sub waits for
	// its first answer, which no quiet delays. firstDirty and lastDirty time the coalescing, and
	// notBefore holds a failed read's retry back. A recompute clears dirty and immediate once its
	// read holds its change position (deliveryHub.read), not when it begins: whatever marked the
	// view until then was committed before the reads that follow, which answer it.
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
	// the events applied meanwhile acted on (applyEventLocked): each issue with whether it was a
	// P0 before or after one of them, and each writing session with its newest title. The read
	// may have passed a row before its event committed, so recompute checks them against the
	// answer it installs (recheckHeardLocked).
	reading       bool
	heardIssues   map[string]bool
	heardSessions map[string]string
	// settings, pop and pipe are as of the last read, and readFrom the window start pop was read
	// for: an expiry narrows them without a read.
	settings delivery.DeliverySettings
	pop      deliveryPopulation
	pipe     pipelinePopulation
	readFrom time.Time
	// body is the last answer, nil until the first and while delivery is not configured; seq the
	// change position it reflects and changedAt when that change was recorded; and readingSeq the
	// position a read under way reflects, so a change at or before it marks nothing.
	body       *deliveryLiveEncoded
	seq        int64
	readingSeq int64
	changedAt  *time.Time
	// from and at are the window start and the pipeline clock the last answer resolved; expiry is
	// the next moment something leaves it, zero for a custom range or a pinned at.
	from, at time.Time
	expiry   time.Time
	// issues are the issue keys the population names, ancestors theirs, and sessions each
	// session the population names with the title it shows.
	issues, ancestors map[string]struct{}
	sessions          map[string]string
}

// deliverySub is one page's subscription to a view.
type deliverySub struct {
	id   string
	conn deliveryLiveConn
	view *deliveryView
	// caller is the page's caller, as the socket resolved it (deliverySubscription.Caller), whose
	// projects a legion view reads again before each recompute answers the sub (recheckLegionSubs).
	caller model.Actor
	// revs is what the page holds; needsSnapshot is set until its first answer; needsVerdict is set
	// until its first answer too, which the verdict the hub knows follows; told is set once it was
	// told delivery is not configured, so it is told once.
	revs          DeliveryLiveRevs
	needsSnapshot bool
	needsVerdict  bool
	told          bool
}

// deliveryLiveSpec is a subscribed view, resolved: its kind, its window (a preset's length in days,
// or a custom range), its query without from and to, a pipeline view's pinned at, a Legion view's
// project, a legion_issue view's issue, and the canonical key identical views share.
type deliveryLiveSpec struct {
	kind     string
	preset   int
	from, to time.Time
	query    url.Values
	at       *time.Time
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
	// The key names grants, not credentials. The viewer contains only scalar
	// fields and strings, all of which JSON encodes without error.
	key, _ := json.Marshal(viewer)
	spec.key += "\x00" + string(key)
	spec.reader, spec.readerEpoch = &reader, epoch
}

// legionSubCheck is one sub of a legion view with the projects its caller sees as a recompute read
// them again (recheckLegionSubs).
type legionSubCheck struct {
	sub    *deliverySub
	viewer model.Viewer
}

// legionSubsLocked is every sub of a legion view, whose callers' projects the recompute reads again
// before it answers any of them; none for every other kind of view.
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

// recheckLegionSubs reads the projects each sub's caller sees now (viewerOf, access.Resolve),
// outside the hub's lock: a member's grant removed, a project made private, a group's members
// changed or a person's member kind narrowed all change what the caller sees with no frame of the
// page's, and the view reads its board's numbers for the projects its subs saw when they
// subscribed (deliveryLiveSpec.visible). It answers the first read that failed.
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

// holdLegionSubsLocked holds each checked sub of view, a legion view, to the projects its caller
// sees now, before the recompute answers any sub: a sub whose caller no longer sees the view's
// project is refused PROJECT_NOT_FOUND, as a fresh subscribe is refused (seenBy), and dropped, so
// the page is sent nothing more of the board; a sub whose caller no longer sees another project
// the view reads numbers of is moved to the view of the projects it sees now (moveLegionSubLocked);
// a sub whose caller sees every project the view reads, and maybe more, stays. A sub that left
// while the recompute read is passed over.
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

// seesAll is whether sees holds every project of visible.
func seesAll(sees, visible []string) bool {
	for _, project := range visible {
		if !slices.Contains(sees, project) {
			return false
		}
	}
	return true
}

// moveLegionSubLocked moves sub, a sub of a legion view whose caller still sees its project, to the
// view of the same board read for the projects that caller sees now: the view held under
// that key, or a new one, which answers the sub a snapshot as a fresh subscribe is answered.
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

// deliveryFreshnessHeard is the freshness row as the hub last heard it, and the population's
// unfetchable count as the last recompute computed it.
type deliveryFreshnessHeard struct {
	lastEventAt, lastReconcileAt *time.Time
	lastError                    *string
	unfetchable                  int
}

// deliveryFreshnessVerdict is what a freshness frame is sent for: the last error, the sources past
// their threshold and the unfetchable count.
type deliveryFreshnessVerdict struct {
	lastError   *string
	stale       []string
	unfetchable int
}

// deliveryHubNote is one thing the hub did, for a test's observe.
type deliveryHubNote struct {
	what  string // "recompute begin", "recompute position", "recompute read", "recompute end", "connected", "feed ready", "events seeded", "event", "feed closed", "notified"
	view  string // the view's key
	cause string
	sent  int
	// through is the newest change position a recompute's read took, which a "recompute position"
	// note makes as the read takes it and a "recompute read" note carries on.
	through int64
	// eventID is the event an "event" note applied, or the head a "feed ready" or "events seeded"
	// note's feed began at.
	eventID int64
	// channel and payload are the notification a "notified" note's onNotify routed.
	channel, payload string
}

const (
	// A dirty view is recomputed once no change has marked it for viewQuiet, or viewMaxWait after
	// the first did, whichever comes first.
	viewQuiet   = 250 * time.Millisecond
	viewMaxWait = 2 * time.Second
	// deliveryLiveRetry is how long a view whose read failed waits before the next.
	deliveryLiveRetry = 5 * time.Second
	// deliveryLivePage is how many changes one catch-up read takes.
	deliveryLivePage = 1000
	// deliveryStaleAfter is how long the reconciled sources go without a pass before the verdict
	// names them stale: freshness.ts's three missed five-minute intervals.
	deliveryStaleAfter = 3 * delivery.ReconcileInterval

	deliveryCauseSubscribe = "subscribe"
	deliveryCauseChange    = "change"
	deliveryCauseExpiry    = "expiry"
)

// What marked a view, as a recompute's line counts it (deliveryView.marks), beside a subscribe
// (deliveryCauseSubscribe) and a delivery change, which counts by its own kind (delivery.Change's
// Kind, issue_facts among them): an event the relay delivered (applyEventLocked, and the events a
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

// deliveryLivePresets are the preset windows a page offers, in days.
var deliveryLivePresets = []int{7, 14, 28, 84}

// deliveryReconciledSources are the sources a missed reconcile leaves stale; the events, which
// arrive irregularly, never are.
var deliveryReconciledSources = []string{"prs", "runs", "ci"}

// newDeliveryHub is the hub of s's open pages, on s's event stream relay. Nothing runs until the
// first Subscribe, which starts a generation on lifetime.
func newDeliveryHub(s *server, lifetime context.Context, clock hubClock) *deliveryHub {
	return &deliveryHub{
		server: s, clock: clock, lifetime: lifetime,
		dial: func(ctx context.Context) (*pgx.Conn, error) {
			return s.deps.Store.Pool.Listener(ctx)
		},
	}
}

// startLocked runs a new generation's listener, intake, worker and first relay subscribe, with mu
// held, and answers nil, starting nothing, once wait has stopped the hub's count.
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

// wait stops the hub's count, so no generation and no seed worker starts again, then returns once
// every generation's goroutines have. It stops the count under mu and waits after releasing it: a
// generation's last subscriber takes mu to stop it. It is called after the lifetime ended, which
// ends them all.
func (h *deliveryHub) wait() {
	h.mu.Lock()
	h.running.Stop()
	h.mu.Unlock()
	h.running.Wait()
}

// signal leaves one signal on wake unless one is already there.
func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// readContext is a context for one of g's reads of the shared pool, which ends with g and is marked
// so the pool refuses it a second connection.
func (g *hubGeneration) readContext() context.Context {
	return poolguard.WithTransactionTracking(g.ctx)
}

func (h *deliveryHub) note(n deliveryHubNote) {
	if h.observe != nil {
		h.observe(n)
	}
}

// onNotify routes one notification to g, on the listener's goroutine: a change wakes the intake's
// catch-up of the change log, a freshness row is applied at once, reading nothing, a read of a
// Legion daemon or a write of its setting marks that project's Legion views, and a write of a run
// marks the legion_issue views of its issue. Once it has, it notes the notification ("notified")
// for a test's observe, with no lock held; the note does nothing in production, where observe is
// nil. A Legion notification's marks are made by then; a change's are the intake's to make later.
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

// dirtyLegionProject marks every Legion view of the project whose Legion daemon Dispatch just
// recorded, a batch of its state events or a whole read, or whose Legion setting a write just
// named or removed: its board, and the legion_issue view of each of its issues. The intake
// announces every whole read, failed or not: the header and an issue's
// read carry the read itself, so a view whose daemon stopped answering moves as surely as one
// whose issues did. A setting's write moves every such view too: the board appears or is refused,
// and an issue's view says whether the project names a daemon (configured).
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

// dirtyLegionIssue marks the legion_issue views of the issue a write of one of its runs just
// committed for, and nothing else: no other view shows an issue's runs, and a run's write appends
// no event the intake would hear (workflowstore.RunsChannel).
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

// dirtyLegionViews marks every Legion view (viewReadsLegion), the boards and the legion_issue
// views alike, at each connection of g's listener, the first included (intake). What a Legion
// view shows of a daemon's state and of an issue's runs reaches the hub on a notification alone
// (legion.StateChannel, workflowstore.RunsChannel), which Postgres sends only to a connection that
// listens: one sent while the listener was down, or before its first LISTEN while a view's first
// read ran, is lost, and the catch-up of the change log marks only the views a delivery change
// touches, which no Legion view is (touchedBy). So each is read again, and its read answers
// whatever the lost notification announced; one that finds nothing moved sends nothing, since the
// board's computed_at is in no delta and an issue's body has no computed time.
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

// catchUpNow catches the change log up and returns once it has, or once the running generation
// ended; with no generation running it returns at once.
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

// liveRefusal is the error frame refusing sub with code. The live socket is no /api route, so a
// frame names a code apicode declares by the name /api/v1 gives it (Code.V1Name), and a refusal
// of the socket's own, which no /api route answers and apicode declares no constant for, by its
// own name: INVALID_FRAME and TOO_MANY_SUBSCRIPTIONS.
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
