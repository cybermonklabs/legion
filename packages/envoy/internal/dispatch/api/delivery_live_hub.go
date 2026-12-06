package api

import (
	"context"
	"log/slog"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/pglisten"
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

// deliverySubscription is a subscribe frame for a delivery view as the socket hands it to the hub,
// its resume decoded as a delivery view's.
type deliverySubscription struct {
	Sub    string
	View   DeliveryLiveView
	Resume *DeliveryLiveResume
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
	if refusal != nil {
		refusal.Sub = frame.Sub
		conn.Send(*refusal)
		return false
	}
	var held *DeliveryLiveRevs
	if frame.Resume != nil {
		seq, err := strconv.ParseInt(frame.Resume.Seq, 10, 64)
		if err != nil || seq < 0 {
			conn.Send(liveRefusal(frame.Sub, "INVALID_FRAME", "resume.seq must be a decimal change position"))
			return false
		}
		// Read before the hub's lock, which no database read is made under.
		oldest, err := delivery.OldestChangeSeq(store.WithTransactionTracking(h.lifetime), h.server.deps.Store.Pool)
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
		if h.closed || h.lifetime.Err() != nil {
			return false
		}
		g = h.startLocked()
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
	sub := &deliverySub{id: frame.Sub, conn: conn, view: view, needsSnapshot: held == nil, needsVerdict: true}
	if held != nil {
		sub.revs = *held
	}
	view.subs[sub] = struct{}{}
	subs[frame.Sub] = sub
	switch {
	case view.body != nil && !view.dirty && !view.computing:
		h.answerLocked(g, sub)
	case view.computing || view.dirty:
		// The recompute under way, or the one the view already waits for, answers it.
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

// leaveLocked takes sub out of its view, and drops the view it leaves without a sub, with the
// project-timeline read the view held (dropHoldLocked), whose bytes the generation counts.
func (g *hubGeneration) leaveLocked(sub *deliverySub) {
	delete(sub.view.subs, sub)
	if len(sub.view.subs) == 0 && g.views[sub.view.spec.key] == sub.view {
		delete(g.views, sub.view.spec.key)
		g.dropHoldLocked(sub.view)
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
// can touch; recomputes each dirty view once per burst, as the GET routes' population read and
// pure compute, one at a time but for the evals and items views, up to evalsRecomputes of which run
// at once beside them; re-runs the compute alone, reading nothing, when something leaves a preset window;
// and sends each subscriber only the keys whose revision differs from what it holds.
//
// Each run of the hub is a generation (hubGeneration): the first Subscribe of a hub with no sub
// starts one, and the drop of its last sub stops it, at once, with no grace period, so a process
// with no open page holds no connection for the hub and reads neither log for it. A generation
// runs three goroutines on a context of its own: the listener; the intake, which alone moves the
// change log's cursor, applies the relay's events and marks views dirty; and the worker, which
// alone starts a recompute, each on a goroutine of its own, and waits for none (runDue): each
// recompute of a delivery view or a Legion view, and each delivery view's expiry, on the serial
// lane, one at a time, and each recompute of an evals or items view, its expiry's among them, up to
// evalsRecomputes at once (besideSerial). Its relay
// subscription, which waits for a safe horizon, is taken on another goroutine that ends once it
// has (seedEvents), at the start and after a feed closes. A generation owns its views and conns,
// and the drop of its last conn is what stops it, so a goroutine of a stopped generation reaches
// only its own empty maps, never the next generation's, and returns once its context ends.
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
	// heldCap is the most bytes the project-timeline views of one generation hold between them
	// (installHoldLocked), projectTimelineHeldCap; a test sets it before the first Subscribe.
	heldCap int64

	// running counts every generation's goroutines. A generation's own are added under mu and only
	// while closed is false, so no such Add can follow the Wait in wait; a recompute's is added by
	// the worker (runDue), a goroutine running already counts, so its Add starts while the count is
	// above zero, which sync.WaitGroup allows at any moment.
	running sync.WaitGroup

	mu sync.Mutex
	// closed is set by wait: the lifetime has ended and no generation starts again.
	closed bool
	// generation is the running generation, nil while no conn holds a sub.
	generation *hubGeneration
}

// evalsRecomputes is the most recomputes of evals and items views (besideSerial) a generation runs
// at once (runDue). One rewrite of a delivery settings change marks every evals view of each
// project whose rows it moves, and each recompute is one snapshot read of the shared pool, so a
// lane that answers them one after another sends the last of them past the 2 s R14 gives a
// settings write; eight at once answer them in a few rounds (dispatch://INFRA-2916). Each
// recompute's read holds one connection (readContext), so that lane's recomputes hold at most
// eight of the shared pool's 64 connections (store's sharedPoolSize), beside the serial lane's
// one, as many as a Delivery timeline request holds for its reads side by side
// (readDeliveryRows) and twice the four a broadcast's delivery holds for the same reason
// (broadcastDeliveryWorkers). Evals and items views alone run beside each other: they judge no
// freshness, where the delivery views' reads set the one verdict in the order they run, one at a
// time on the serial lane.
//
// Neither lane waits for the other: an evals view that falls due while the serial lane runs a
// recompute begins at once, not once that recompute ends (dispatch://INFRA-2918, T33).
const evalsRecomputes = 8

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
	// evalsRunning counts the recomputes of evals and items views under way (besideSerial), at most
	// evalsRecomputes, and serialBusy is set while the serial lane runs a recompute or an expiry
	// (runDue).
	evalsRunning int
	serialBusy   bool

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
	// over what the read found. Only a view that shows the unowned P0 list reads them, and those
	// recompute on the serial lane one at a time (runDue), so one record serves the generation.
	p0Heard map[string]bool
	// fresh is the deploy sources' freshness as last heard, and sent the verdict last sent; known
	// is false until the first recompute sets them, silently. heard counts the freshness rows
	// applied from a notification or from the read after a LISTEN (hearFreshnessLocked,
	// readFreshness), so a read that began before one of them leaves the rows it applied in place
	// (readFreshness, recompute).
	fresh deliveryFreshnessHeard
	sent  deliveryFreshnessVerdict
	known bool
	heard int64
	// heldBytes is how many bytes the generation's views hold in their project-timeline holds
	// (deliveryView.holdBytes), which projectTimelineHeldCap bounds.
	heldBytes int64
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
	// dirty is set when a change can have moved the view's answer; immediate when the mark waits
	// for no quiet: a sub waits for its first answer, or a settings rewrite's, a rebuild's or a
	// publishing of the defaults' day rows arrived (markDirtyLocked); paced when the refresher's
	// page's write of its days arrived (delivery.EvalDaysPaced, markChangesLocked), which waits for
	// no quiet but holds viewPace after lastRead, when the last recompute's read took the view's
	// marks over (dirtyDue). firstDirty and lastDirty time the coalescing, and notBefore holds a
	// failed read's retry back. A recompute clears dirty, immediate and paced once its read holds
	// its change position (deliveryHub.read, takeMarksLocked), not when it begins: whatever marked
	// the view until then was committed before the reads that follow, which answer it.
	dirty, immediate, paced bool
	firstDirty, lastDirty   time.Time
	notBefore, lastRead     time.Time
	cause                   string
	computing               bool
	// marks counts every mark of the view since a recompute's read last took them over, by what
	// made it (countMark), for that recompute's line to name (finishRecompute); nil while none.
	marks map[string]int
	// reading is set once recompute's read holds its change position and takes the view's marks
	// over, and until it installs that read's answer. heardIssues, heardSessions,
	// heardArchitecture and heardFeed record what the events applied meanwhile acted on
	// (deliveryView.hearLocked): each issue with whether it was a P0 before or after one of them,
	// each writing session with its newest title, whether an architecture import was among them,
	// and whether a feed was taken meanwhile (applyFeed), whose head can hold an event the read
	// missed. The read may have passed a row before its event committed, so recompute checks them
	// against the answer it installs (recheckHeardLocked).
	reading           bool
	heardIssues       map[string]bool
	heardSessions     map[string]string
	heardArchitecture bool
	heardFeed         bool
	// rules, pop and pipe are as of the last read, rules those the stored day rows stand built
	// under (readDeliveryRules), and readFrom the window start pop was read for: an expiry narrows
	// them without a read.
	rules    *delivery.SourceRules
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
	// the next moment something leaves it, zero for a custom range or a pinned at, and of an evals
	// view the moment the refresher's age its answer states moves a step (readEvalsView), zero
	// where it states none.
	from, at time.Time
	expiry   time.Time
	// through is, of an evals view, the end of the days its last answer folded: the later of its
	// window's end and its compare range's (the midnight after each one's last day). An eval change
	// of a day at or past it can move the answer whatever evals it lists (listsChanged).
	through time.Time
	// issues are the issue keys the population names, ancestors theirs, and sessions each
	// session the population names with the title it shows. components is whether the answer read
	// the component model an architecture import rewrites, the components of the issues the
	// population names and of their projects (readDeliveryLabels with the issues' facts), which a
	// population read with its labels reads (nameShown) and so does a narrowed evals view's
	// narrowing that selects by priority or component (evalNarrowing.components).
	issues, ancestors map[string]struct{}
	sessions          map[string]string
	components        bool
	// itemsRuns is what a pr-ci items view's query reads at one moment that a change of a
	// pull-request checks run can move (itemsRunScopeAt): every change of a page of the change
	// log is judged at one moment (markChangesLocked), so the query is read once a page.
	itemsRuns *itemsRunScope
	// hold is what a project-timeline view of a preset window keeps of its last read to answer a
	// burst of job changes without reading the window again (projectTimelineHold); nil for every
	// other view, before its first read, after a refusal, and where the cap dropped it (capped,
	// whose next read is the full read). holdBytes is what the generation counts it at
	// (hubGeneration.heldBytes). outsideMark is whether a mark since the view's last read took
	// its marks over came from anywhere but the change log (deliveryHub.markDirtyLocked: an event,
	// the hub's own rules, a retry after a failed read), which no patched read may answer
	// (fallbackOutside); takeMarksLocked clears it with the marks.
	hold        *projectTimelineHold
	holdBytes   int64
	capped      bool
	outsideMark bool
}

// deliverySub is one page's subscription to a view.
type deliverySub struct {
	id   string
	conn deliveryLiveConn
	view *deliveryView
	// revs is what the page holds; needsSnapshot is set until its first answer; needsVerdict is set
	// until its first answer too, which the verdict the hub knows follows; told is set once it was
	// told delivery is not configured, so it is told once.
	revs          DeliveryLiveRevs
	needsSnapshot bool
	needsVerdict  bool
	told          bool
}

// deliveryLiveSpec is a subscribed view, resolved: its kind, its window (a preset's length in days,
// or a custom range), its query without from and to, a pipeline view's pinned at, a Legion,
// evals or items view's project, a legion_issue view's issue, an items view's eval, and the
// canonical key identical views share.
type deliveryLiveSpec struct {
	kind     string
	preset   int
	from, to time.Time
	query    url.Values
	at       *time.Time
	// project is the project whose daemon a Legion view (viewReadsLegion) reads, or whose evals an
	// evals or items view reads: the one a legion view's board shows, the one whose daemon's read
	// a legion-read view shows, the one a legion_issue view's key names
	// (parseLegionIssueLiveView), the one an evals view names, the one an items view's eval is of,
	// and the one a project-timeline view's rows count for. Every other delivery view names none.
	project string
	// issue is the issue a legion_issue view shows (DeliveryLiveView.Issue), which a write of one
	// of its runs marks (dirtyLegionIssue); every other kind names none.
	issue string
	// slug is the eval, of project, whose rows an items view shows; every other kind names none.
	slug string
	// narrowed is whether an evals view's query sets a facet of the delivery timeline but the
	// repository, or its search (parseEvalNarrowing): its evals that count pull requests are
	// built from the delivery rows when it is read, so a change of one marks it
	// (touchedByDeliveryRow). Every other view is not narrowed.
	narrowed bool
	// freshness is whether an evals view's answer carries its project's deploy sources'
	// freshness (delivery_freshness: its query keeps the delivery kind, readProjectEvalList), which
	// a write of one of those sources' bookkeeping moves, and the change log does not carry: the
	// write's delivery_freshness notification marks it (applyFreshness). Every other view does not.
	freshness bool
	// leader is the key of the view whose read answers this one while that view is held, and ""
	// for a view that reads for itself: an evals-layout view names the evals view of its own query
	// (parseEvalsLayoutLiveView). A view that follows a held leader is never recomputed by itself
	// (runDue): its marks mark the leader (markDirtyLocked), whose read answers it too (read,
	// recompute); once the leader is dropped it reads alone.
	leader string
	key    string
}

// deliveryFreshnessHeard is the freshness of the delivery reads' sources as the hub last heard it,
// and the population's unfetchable count as the last recompute computed it. sources is each source
// repository's rule with its bookkeeping as last heard, by delivery.RuleKey: seeded from a read's
// rules, and moved by each delivery_freshness notification of a source the rules hold; rules is the
// last read's, by which a notification of a source that names no repository is found under its
// project's default repository. lastEventAt, lastReconcileAt and lastError are the sources' together
// (delivery.FreshnessOf), what the verdict and its frame state.
type deliveryFreshnessHeard struct {
	lastEventAt, lastReconcileAt *time.Time
	lastError                    *string
	unfetchable                  int
	sources                      map[string]delivery.DeliverySettings
	rules                        *delivery.SourceRules
}

// heardRules takes rules, a delivery read's: a source repository the hub has heard nothing of yet
// is taken as the read found it, its error cut as a notification cuts it (freshnessError), and one
// the rules no longer hold is forgotten. A repository it has heard of keeps what it heard, which a
// notification committed after the read may have moved past the read's.
func (f *deliveryFreshnessHeard) heardRules(rules *delivery.SourceRules) {
	held := make(map[string]delivery.DeliverySettings, len(rules.All()))
	for _, rule := range rules.All() {
		key := delivery.RuleKey(rule.DeployRepo)
		if heard, ok := f.sources[key]; ok {
			rule.LastEventAt, rule.LastReconcileAt, rule.LastError = heard.LastEventAt, heard.LastReconcileAt, heard.LastError
		} else {
			rule.LastError = freshnessError(rule.LastError)
		}
		held[key] = rule
	}
	f.sources, f.rules = held, rules
	f.combine()
}

// combine states the sources' freshness together (delivery.FreshnessOf), in the rules' order, the
// order the GET routes state it in (deliveryPopulation.derive), so a page reads one last error from
// both.
func (f *deliveryFreshnessHeard) combine() {
	rules := f.rules.All()
	all := make([]delivery.DeliverySettings, 0, len(rules))
	for _, rule := range rules {
		all = append(all, f.sources[delivery.RuleKey(rule.DeployRepo)])
	}
	freshness := delivery.FreshnessOf(all, f.unfetchable)
	f.lastEventAt, f.lastReconcileAt, f.lastError = freshness.LastEventAt, freshness.LastReconcileAt, freshness.LastError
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
	// read is which read a project-timeline view's recompute ran, readKindPatched or readKindFull,
	// and fallback, for a full read of a view that held a read, the case that sent it there
	// (fallbackEpoch to fallbackEarlier, fallbackCap): a "recompute read" note and a "recompute
	// end" note carry them, and name neither for a view of another kind or an expiry's narrowing.
	read, fallback string
	// channel and payload are the notification a "notified" note's onNotify routed.
	channel, payload string
}

const (
	// A dirty view is recomputed once no change has marked it for viewQuiet, or viewMaxWait after
	// the first did (evalsViewMaxWait for an evals view no facet narrows), whichever comes first,
	// but for a mark that waits for no quiet (markDirtyLocked). The quiet coalesces a burst of marks
	// into one recompute. viewMaxWait bounds what marks that keep coming less than viewQuiet apart
	// can hold a view back: under a stream of changes the refresher answers each at once
	// (evals.RefresherGap), so its passes and their echoes mark a view every few hundred
	// milliseconds, and R14 gives a change 2 s from its commit to every view, which its passes and
	// the recompute itself share.
	//
	// A delivery view, and an evals view a facet narrows, which a delivery row's change marks
	// itself (touchedByDeliveryRow), is marked as the change commits, and a second leaves the
	// recompute the other second. An evals view no facet narrows is marked only once the refresher
	// has rewritten its day rows (touchedBy), and that pass is most of the 2 s
	// (dispatch://INFRA-2918, T33). So such a view waits evalsViewMaxWait at most, a quarter of a
	// second, which leaves its recompute, its frame and the page's presentation the rest; a burst
	// of its marks less than that apart costs a recompute each quarter second.
	viewQuiet        = 250 * time.Millisecond
	viewMaxWait      = time.Second
	evalsViewMaxWait = 250 * time.Millisecond
	// viewPace is the least time between two recomputes' reads of a view that the refresher's
	// page's writes of their days mark (delivery.EvalDaysPaced): such a mark is due at once, as a
	// rebuild's is, where no read of the view took its marks over in the last viewPace, and else
	// viewPace after the last one did (dirtyDue), so a burst of them costs a recompute each quarter
	// second, as the quiet holds a burst of other marks to. Each such write holds every day a page
	// names of one family in one transaction, so the quarter second the quiet waited after it
	// gathered nothing of it: replayed through the hub's rules, the eval_days changes a bench seed
	// at a quarter of INFRA's rate logged under the Evals tab bench's phases A to D recomputed the
	// delivery view 1.5 to 2 times as often under this pace as under the quiet (phase A 113 times
	// in 55 s where the quiet made 64), at most 4 times in any second under either, and its
	// slowest write showed about 250 ms sooner (phase A 1,169 ms after its commit where the quiet
	// took 1,419, phase C 1,008 where it took 1,233); due at once with no pace, the same bursts
	// made up to 16 recomputes in a second (dispatch://INFRA-2918, T33).
	viewPace = 250 * time.Millisecond
	// deliveryLiveRetry is how long a view whose read failed waits before the next.
	deliveryLiveRetry = 5 * time.Second
	// deliveryLivePage is how many changes one catch-up read takes.
	deliveryLivePage = 1000
	// deliveryStaleAfter is how long the reconciled sources go without a pass before the verdict
	// names them stale: freshness.ts's three missed five-minute intervals.
	deliveryStaleAfter = 3 * delivery.ReconcileInterval

	deliveryCauseSubscribe       = "subscribe"
	deliveryCauseChange          = "change"
	deliveryCauseSettingsRewrite = "settings-rewrite"
	deliveryCauseRebuild         = "rebuild"
	deliveryCauseDefaults        = "defaults"
	deliveryCauseExpiry          = "expiry"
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
		server: s, clock: clock, lifetime: lifetime, heldCap: projectTimelineHeldCap,
		dial: func(ctx context.Context) (*pgx.Conn, error) {
			return s.deps.Store.Pool.Listener(ctx)
		},
	}
}

// startLocked runs a new generation's listener, intake, worker and first relay subscribe, with mu
// held.
func (h *deliveryHub) startLocked() *hubGeneration {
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
	h.running.Add(3)
	go func() { defer h.running.Done(); listener.Run(ctx) }()
	go func() { defer h.running.Done(); h.intake(g) }()
	go func() { defer h.running.Done(); h.work(g) }()
	h.seedEvents(g)
	h.generation = g
	return g
}

// wait marks the hub closed, so no generation starts again, then returns once every generation's
// goroutines have. It is called after the lifetime ended, which ends them all.
func (h *deliveryHub) wait() {
	h.mu.Lock()
	h.closed = true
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
	return store.WithTransactionTracking(g.ctx)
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
// named or removed: its board, its daemon's read (legion-read), and the legion_issue view of each
// of its issues. The intake announces every whole read, failed or not: the header, the daemon's
// read and an issue's read carry the read itself, so a view whose daemon stopped answering moves
// as surely as one whose issues did. A setting's write moves every such view too: the board and
// the daemon's read appear or are refused, and an issue's view says whether the project names a
// daemon (configured). The Legion views are the ones that show a daemon's state: a view that
// names the project and shows none (an evals view, its legion kind's among them) is left, since
// the intake records each daemon at every batch of its state events and nothing such a view
// shows moves with that record.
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

// dirtyLegionViews marks every Legion view (viewReadsLegion), the boards, the daemons' reads and
// the legion_issue views alike, at each connection of g's listener, the first included (intake).
// What a Legion view shows of a daemon's state and of an issue's runs reaches the hub on a
// notification alone (legion.StateChannel, workflowstore.RunsChannel), which Postgres sends only
// to a connection that listens: one sent while the listener was down, or before its first LISTEN
// while a view's first read ran, is lost, and the catch-up of the change log marks a Legion view
// only for what the log carries, a write of a board's stored facts (touchedBy), never for a
// daemon's read or a run's write. So each is read again, and its read answers whatever the lost
// notification announced; one that finds nothing moved sends nothing, since the board's
// computed_at is in no delta, nor are the values of its issues that only grew with the clock, and
// neither an issue's body nor a daemon's read has a computed time.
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

// equalPointers is whether a and b are both nil, or point at equal values.
func equalPointers[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
