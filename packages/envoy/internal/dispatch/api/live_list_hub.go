package api

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The list hub's side of GET /ws/live: the list views, each a list one reader holds (listKinds:
// the agents states, the reader's credential requests, the Inbox), sent in the delivery views'
// frames (a DeliveryLiveSnapshot, then DeliveryLiveDeltas) and resumed with a DeliveryLiveResume.
// The socket hands the hub each subscribe frame for a list view and each unsubscribe of one
// (Subscribe, Unsubscribe), and calls Close however it ends; the hub sends every frame through the
// socket's queue, as the delivery hub does.
//
// It is a hub of its own beside the delivery hub, since a list view differs from a delivery view
// in the two things that hub is built on. A delivery view is shared by every reader (its spec's
// key) and counts the delivery change log; a list view is one reader's, so it is keyed by that
// reader and by what the reader may see (listViewKey), and its cursor is each subscription's own
// count of its frames (listSub.seq), which reads no change log: a list view reads no
// delivery.OldestChangeSeq and moves no delivery change position. The encoding and the diff are
// the delivery views' own (encodeDeliveryBody, diffDeliveryBody), by the kind's classes.
//
// A view reads when something marks it (mark) and once as its first subscription comes, on a pool
// of at most listViewReaders reads at once, apart from the delivery hub's one worker, each read on
// a connection of its own (store.ForConcurrentRead): the reads of the views one event marks run
// beside each other, and neither hub's reads wait on the other's. When a marked view reads is the
// worker's rule (listView.dueAt, live_list_hub_worker.go).
//
// A kind plugs into the hub through its listKind: how its body is read for a view, the floor
// between two reads of one view, the members of a view it reads and what it refuses, and the
// source it starts with a view and stops with the view's last subscription (start). A source
// marks the views its changes can move (listHub.mark) and counts the reads it makes of its own
// (listHub.countRead). A kind an event can move takes the event stream relay's marks
// (listKind.marks), which the hub's mark intake hands it while one of its views stands
// (live_list_hub_marks.go).

// listViewReaders is how many list view reads run at once on a process: a read costs about half a
// second, and one ask event marks every reader who sees its project, so ten readers read one after
// another would take five seconds, the whole of an Inbox change's delay; four at once take about a
// second and a half. Each takes a connection of the request pool while it reads.
const listViewReaders = 4

// listViewRetry is how long a view whose read failed waits before it reads again.
const listViewRetry = deliveryLiveRetry

// The sources a list view's read counts its reads by (envoy_dispatch_list_view_reads_total): the
// Envoy listener's session list, the secrets broker, and Dispatch's own database.
const (
	listSourceListener = "listener"
	listSourceBroker   = "broker"
	listSourceDatabase = "database"
)

// listKind is one list view kind: everything the hub knows of it, and the seam each kind plugs
// into. A kind's behaviour is declared here and nowhere else, so the hub's code branches on no
// kind's name.
type listKind struct {
	// classes is how a delta sends the kind's body (its listLiveKinds entry), which
	// encodeDeliveryBody and diffDeliveryBody read.
	classes deliveryLiveClasses
	// members are the members of a view, beside its kind, that the kind reads, by their JSON names;
	// a view that names any other (listViewMembers), whatever it holds, is refused INVALID_FRAME,
	// naming it (unreadListMembers). Nil is a kind whose view names its kind and nothing else.
	members []string
	// floor is the least time from one read of a view to its next, past viewQuiet and viewMaxWait
	// (listView.dueAt): 0 for a kind whose source decides how often it moves, 2 s for the Inbox.
	floor time.Duration
	// parse, when set, reads what a view names beside its kind into the scope its views are held
	// under (listViewKey.scope: an agents view's sessions and roles, and whether it names seen),
	// or refuses the view for actor, the caller its socket's upgrade resolved, with the error
	// frame its kind answers (a credential that does not hold the scope the kind needs, say),
	// whose sub the hub sets. Nil is a kind with one view per reader, which refuses no caller.
	parse func(actor model.Actor, view LiveView) (scope string, refusal *LiveError)
	// read reads the view's body for its reader (listView's reader, actor and viewer), outside the
	// hub's lock, on ctx, a context of its own that ends with the view and is marked for the
	// pool (store.ForConcurrentRead), so it takes one connection. Its answer's body is encoded by
	// classes.
	read func(ctx context.Context, view *listView) (listViewAnswer, error)
	// start, when set, starts the kind's source for a view the hub has just made, outside the
	// hub's lock, and answers what stops it, which the hub calls once that view's last
	// subscription has ended, outside its lock too. A source that serves more than one view (one
	// broker reader for every view of a login, one roster refresher for every view of a process)
	// counts the views it serves itself.
	start func(view *listView) (stop func())
	// marks, when set, makes the kind's views take the relay's event marks (live_list_hub_marks.go):
	// the hub calls it, under its lock, for each view of the kind and each mark, and marks the
	// view where it answers true, which it does for an event that can move a row of that view for
	// its reader. It reads the view's own fields, or what the kind keeps of it (listView.state), and
	// calls nothing of the hub. A kind may append a mark to view.pendingMarks and answer false
	// while a read runs: the hub tests it again after that read installs its state. A failed read's
	// retry covers those marks. Nil is a kind no event moves.
	marks func(view *listView, mark listMark) bool
	// reresolve, when set, answers true for a mark that can move what a reader may see (an access
	// change): the hub then resolves again what the caller of each subscription of the kind's
	// views may see, moves each subscription whose viewer's fingerprint moved to the view of its
	// new key, which reads at once where it is new, and ends each subscription whose viewer it
	// cannot read again (moveViewers). Nil is a kind whose views keep the viewer they were made
	// with.
	reresolve func(mark listMark) bool
	// missed, when set, is told of each view of the kind, under the hub's lock and before the
	// intake marks it, each time the mark intake takes the relay's feed, the first time and again
	// after it closes (live_list_hub_marks.go): an event may have committed since the view's last
	// read began that no mark will name, so a kind that reads again only what a mark named reads
	// that view whole once. It reads and writes only what the kind keeps of the view and calls
	// nothing of the hub. Nil is a kind each of whose reads reads its view whole.
	missed func(view *listView)
}

// listViewAnswer is one read of a list view: body, the view's body; source, what the read read
// (listSourceListener, listSourceBroker or listSourceDatabase), which the hub counts, empty for a
// read that took its rows from a source that counts its own reads (listHub.countRead); and state,
// what the kind keeps of the read for its marks (listView.state), nil for a kind that keeps none.
type listViewAnswer struct {
	body   any
	source string
	state  any
}

// listViewKey is what one list view is held under: its kind, its scope as the kind reads it from
// the view (listKind.parse), its reader (listReader) and the fingerprint of what that reader may
// see (listViewerFingerprint). So the tabs of one reader on a process share one view, and one
// person's cookie and a narrower token of theirs, which may see different rows, hold a view each.
type listViewKey struct {
	kind, scope, reader, viewer string
}

// listView is one list view, shared by every subscription of its key. key, kind, scope, reader,
// actor, viewer, view and ctx are set once as the hub makes it, and a kind reads them (its read,
// its start, a mark's which); the rest is the hub's own, under its lock.
type listView struct {
	key    listViewKey
	kind   string
	scope  string
	reader string
	// actor is the caller of the view's first subscription, as its socket's upgrade resolved it,
	// and viewer what that caller may see (listViewer), which every subscription of the view
	// shares, since its key holds that viewer's fingerprint.
	actor  model.Actor
	viewer model.Viewer
	// view is the view the first subscription named, whose members its kind reads (parse).
	view LiveView
	// ctx ends once the view's last subscription has (cancel), and every read of it with it.
	ctx    context.Context
	cancel context.CancelFunc

	subs map[*listSub]struct{}
	// stop stops the kind's source for the view (listKind.start), nil when it started none or not
	// yet; dropped is set once the view's last subscription has ended.
	stop    func()
	dropped bool
	// body is the last read's answer, nil until the first, and state what the kind kept of that
	// read (listViewAnswer.state), which its marks read under the hub's lock.
	body  *deliveryLiveEncoded
	state any
	// pendingMarks holds dependency marks the kind must test against the running read's completed
	// state. Only kind.marks appends, under the hub's lock; read rechecks and clears it.
	pendingMarks []listMark
	// marked is set when something can have moved the view's rows since its last read began, at
	// firstMark, and lastMark is the latest of those marks; immediate is set for the view's first
	// read, which no quiet delays. reading is set while a read of it runs, which began at
	// lastRead, and notBefore holds a failed read's retry back.
	marked, immediate   bool
	firstMark, lastMark time.Time
	reading             bool
	lastRead            time.Time
	notBefore           time.Time
}

// listSub is one page's subscription to a list view. actor is the caller its socket's upgrade
// resolved, whose viewer the hub resolves again on an access change (moveViewers). seq counts the
// frames it was sent: 1 at its snapshot, a resume's seq plus 1 at the delta that answers the
// resume, and 1 more at each later frame. revs is what the page holds; answered is set once it
// has had its first answer, which is a snapshot unless it resumed, and the delta against the
// revisions it resumed with if it did, sent even when nothing differs.
type listSub struct {
	id       string
	conn     deliveryLiveConn
	actor    model.Actor
	view     *listView
	revs     DeliveryLiveRevs
	seq      int64
	resumed  bool
	answered bool
}

// listHubNote is one thing the hub did, for a test's observe.
type listHubNote struct {
	what string // "read begin", "read end", "pool full", "wait", "marks taken", "marks closed", "mark"
	view listViewKey
	// at is the moment a "wait" note's worker armed its timer for, zero when it armed none
	// because no view is due.
	at time.Time
	// event is the event a "mark" note's mark carried, once every view it marked is marked
	// (marked) and every subscription it moved to a view of its new viewer is moved (moved).
	event         int64
	marked, moved int
}

// listHub keeps every open list view current: the views of a process's sockets, and the
// subscriptions that share each. Nothing runs until the first Subscribe, which starts its worker
// (live_list_hub_worker.go) on the server's lifetime; the worker starts each read on the pool.
type listHub struct {
	server   *server
	clock    hubClock
	lifetime context.Context
	// kinds is every list view kind the hub serves, by name; a test adds its own before any
	// socket opens.
	kinds    map[string]listKind
	counters listViewCounters
	// observe, when set, is told of each read and each wait; tests set it.
	observe func(listHubNote)
	// wake holds at most one pending signal for the worker: a view made, marked or read.
	wake chan struct{}
	// running counts the worker and the reads it started. Add runs under mu and only while closed
	// is false, so no Add follows the Wait in wait.
	running sync.WaitGroup

	mu sync.Mutex
	// closed is set by wait: the lifetime has ended and the worker starts no more.
	closed  bool
	working bool
	// reading counts the reads running now, at most listViewReaders.
	reading int
	views   map[listViewKey]*listView
	conns   map[deliveryLiveConn]map[string]*listSub
	// marking counts the views whose kind takes marks (listKind.marks); while it is above 0 the
	// mark intake runs (intakeMarks), and stopMarks ends it.
	marking   int
	stopMarks context.CancelFunc
	// resolved counts the marks for which the hub resolved its views' viewers again
	// (moveViewers): a Subscribe whose own resolution a pass began after does not see its view
	// moved, so it resolves again.
	resolved int
}

// newListHub is the list hub of s's sockets, on clock, serving kinds. Nothing runs until the first
// Subscribe.
func newListHub(s *server, lifetime context.Context, clock hubClock, kinds map[string]listKind) *listHub {
	return &listHub{
		server: s, clock: clock, lifetime: lifetime, kinds: kinds,
		counters: registerListViewCounters(s.deps.Metrics, s.deps.TestHooksEnabled),
		wake:     make(chan struct{}, 1),
		views:    map[listViewKey]*listView{},
		conns:    map[deliveryLiveConn]map[string]*listSub{},
	}
}

// serves reports whether kind is a list view kind the hub serves.
func (h *listHub) serves(kind string) bool {
	_, served := h.kinds[kind]
	return served
}

// Subscribe answers one subscribe frame for a list view on conn, for actor, the caller conn's
// upgrade resolved, and reports whether conn's sub now follows the view. The socket has refused a
// frame with no sub and one past its cap (subscribeLive). A view that names a member its kind
// does not read, whatever the member holds, is INVALID_FRAME naming it, and one its kind refuses
// for actor is the frame its kind answers (listKind.parse); each starts nothing. Otherwise conn's
// sub follows the view, held under its key (listViewKey) with every other subscription of that
// key: it is answered a snapshot with seq 1, or, on a resume it can read (readListResume), exactly
// one delta against the revisions the page holds, at the resume's seq plus 1, which is empty when
// nothing differs; a resume it cannot read is answered a snapshot with seq 1, so the page reads
// that view again and every other view of its socket goes on. A view with an answer and nothing
// marked answers at once; any other answers with its next read, at once for a view just made. ctx
// is the socket's, which the read of what actor may see runs on (listViewer). A resolution that an
// access change's pass of the views (moveViewers) began after, which that pass could not move, is
// made again.
func (h *listHub) Subscribe(ctx context.Context, conn deliveryLiveConn, actor model.Actor, frame LiveSubscribe) bool {
	kind := h.kinds[frame.View.Kind]
	if unread := unreadListMembers(frame.View, kind.members); len(unread) > 0 {
		conn.Send(liveRefusal(frame.Sub, "INVALID_FRAME",
			"a "+frame.View.Kind+" view names "+strings.Join(unread, ", ")+", which its kind does not read"))
		return false
	}
	var scope string
	if kind.parse != nil {
		var refusal *LiveError
		if scope, refusal = kind.parse(actor, frame.View); refusal != nil {
			refusal.Sub = frame.Sub
			conn.Send(*refusal)
			return false
		}
	}
	resume := readListResume(frame.Resume)
	h.mu.Lock()
	resolved := h.resolved
	h.mu.Unlock()
	var viewer model.Viewer
	for {
		var err error
		if viewer, err = h.server.listViewer(ctx, actor); err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: list view could not resolve what its reader may see", "kind", frame.View.Kind, "error", err)
			}
			conn.Send(liveRefusal(frame.Sub, apicode.InternalError.V1Name(), "the subscription could not start: what its reader may see could not be read"))
			return false
		}
		h.mu.Lock()
		if h.resolved == resolved {
			break
		}
		resolved = h.resolved
		h.mu.Unlock()
	}
	// The hub's lock is held from here.
	key := listViewKey{kind: frame.View.Kind, scope: scope, reader: listReader(actor), viewer: listViewerFingerprint(viewer)}
	if h.closed || h.lifetime.Err() != nil {
		h.mu.Unlock()
		return false
	}
	if !h.working {
		h.working = true
		h.running.Add(1)
		go h.work()
	}
	// A sub conn holds is replaced: the socket ends it before it subscribes again (subscribeLive),
	// so only a caller of the hub's own reaches this.
	var stops []func()
	if h.conns[conn][frame.Sub] != nil {
		stops = h.dropLocked(conn, frame.Sub, stops)
	}
	subs := h.conns[conn]
	if subs == nil {
		subs = map[string]*listSub{}
		h.conns[conn] = subs
	}
	sub := &listSub{id: frame.Sub, conn: conn, actor: actor}
	if resume != nil {
		sub.seq, sub.revs, sub.resumed = resume.seq, resume.revs, true
	}
	subs[frame.Sub] = sub
	made := h.attachLocked(sub, key, viewer, frame.View, h.clock.Now(), nil)
	h.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	h.startMade(made)
	return true
}

// attachLocked makes sub follow the view of key, with the hub's lock held: the view held under
// key, which answers sub at once where it has an answer and nothing marked and with its next read
// otherwise, or else a view it makes for sub's caller, whose viewer is viewer, as liveView names
// it, marked at now for its first read, which no quiet delays, and appends to made. Its caller
// starts each view made (startMade) once it has let go of the lock.
func (h *listHub) attachLocked(sub *listSub, key listViewKey, viewer model.Viewer, liveView LiveView, now time.Time, made []*listView) []*listView {
	view := h.views[key]
	if view == nil {
		viewCtx, cancel := context.WithCancel(h.lifetime)
		view = &listView{
			key: key, kind: key.kind, scope: key.scope, reader: key.reader, actor: sub.actor, viewer: viewer, view: liveView,
			ctx: viewCtx, cancel: cancel, subs: map[*listSub]struct{}{},
			marked: true, immediate: true, firstMark: now, lastMark: now,
		}
		h.views[key] = view
		if h.kinds[key.kind].marks != nil {
			h.takeMarksLocked()
		}
		made = append(made, view)
	}
	sub.view = view
	view.subs[sub] = struct{}{}
	if view.body != nil && !view.marked && !view.reading {
		h.answerLocked(sub)
	}
	return made
}

// startMade wakes the worker for the views attachLocked made, once the hub's lock is let go, and
// starts the source of each (startSource).
func (h *listHub) startMade(made []*listView) {
	if len(made) == 0 {
		return
	}
	signal(h.wake)
	for _, view := range made {
		h.startSource(h.kinds[view.kind], view)
	}
}

// startSource starts kind's source for view, which the hub has just made, outside the hub's lock,
// and keeps what stops it; when the view's last subscription ended meanwhile, it stops the source
// at once.
func (h *listHub) startSource(kind listKind, view *listView) {
	if kind.start == nil {
		return
	}
	stop := kind.start(view)
	if stop == nil {
		return
	}
	h.mu.Lock()
	if !view.dropped {
		view.stop, stop = stop, nil
	}
	h.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// Unsubscribe drops conn's sub; a view's last subscription drops the view and stops its source.
func (h *listHub) Unsubscribe(conn deliveryLiveConn, sub string) {
	h.mu.Lock()
	stops := h.dropLocked(conn, sub, nil)
	h.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

// Close drops every sub conn holds. The socket calls it however it ends.
func (h *listHub) Close(conn deliveryLiveConn) {
	h.mu.Lock()
	var stops []func()
	for id := range h.conns[conn] {
		stops = h.dropLocked(conn, id, stops)
	}
	h.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

// dropLocked drops conn's sub id, conn once it holds none, and the view the sub leaves without a
// subscription (releaseViewLocked), whose stop is appended to stops.
func (h *listHub) dropLocked(conn deliveryLiveConn, id string, stops []func()) []func() {
	subs := h.conns[conn]
	sub := subs[id]
	if sub == nil {
		return stops
	}
	delete(subs, id)
	if len(subs) == 0 {
		delete(h.conns, conn)
	}
	delete(sub.view.subs, sub)
	return h.releaseViewLocked(sub.view, stops)
}

// releaseViewLocked drops view once it holds no subscription: its context ends, which ends a read
// of it under way, whose answer is then sent nowhere, and what stops its source is appended to
// stops, for the caller to call once it has let go of the lock.
func (h *listHub) releaseViewLocked(view *listView, stops []func()) []func() {
	if len(view.subs) > 0 {
		return stops
	}
	if h.views[view.key] == view {
		delete(h.views, view.key)
	}
	view.dropped = true
	view.cancel()
	if h.kinds[view.kind].marks != nil {
		h.leaveMarksLocked()
	}
	if view.stop != nil {
		stops = append(stops, view.stop)
		view.stop = nil
	}
	return stops
}

// markWhere marks every view for which which answers true, given the view and its kind, and
// answers how many it marked, waking the worker when it marked any. Each marked view reads as its
// due time comes (listView.dueAt). which runs under the hub's lock, so it reads the view's own
// fields (its reader, actor, viewer and scope, or what the kind keeps of it) and calls nothing of
// the hub.
func (h *listHub) markWhere(which func(view *listView, kind listKind) bool) int {
	now := h.clock.Now()
	h.mu.Lock()
	marked := 0
	for _, view := range h.views {
		if which(view, h.kinds[view.kind]) {
			view.markLocked(now)
			marked++
		}
	}
	h.mu.Unlock()
	if marked > 0 {
		signal(h.wake)
	}
	return marked
}

// mark marks every view of kind that which answers true for (markWhere): a source's word that
// something its views show may have moved.
func (h *listHub) mark(kind string, which func(view *listView) bool) int {
	return h.markWhere(func(view *listView, _ listKind) bool { return view.kind == kind && which(view) })
}

// markLocked marks the view at now: the first mark since its last read began starts its wait.
func (view *listView) markLocked(now time.Time) {
	if !view.marked {
		view.marked, view.firstMark = true, now
	}
	view.lastMark = now
}

// countRead counts one read of kind's rows from source for reader, which a source that serves
// several views counts itself (one broker read for every view of a login), and the hub counts for
// each view read that names its source (listViewAnswer).
func (h *listHub) countRead(kind, source, reader string) {
	h.counters.reads.Inc([2]string{"kind", kind}, [2]string{"source", source})
	h.counters.readerReads.Inc([2]string{"kind", kind}, [2]string{"source", source}, [2]string{"reader", reader})
}

// wait marks the hub closed, so its worker does not start again, then returns once the worker,
// every read it started and the mark intake have. It is called after the lifetime ended, which
// ends them all.
func (h *listHub) wait() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.running.Wait()
}

func (h *listHub) note(n listHubNote) {
	if h.observe != nil {
		h.observe(n)
	}
}

// listResume is a list view's resume as the hub reads it: the page's seq and the revisions it
// holds.
type listResume struct {
	seq  int64
	revs DeliveryLiveRevs
}

// readListResume reads a subscribe frame's resume for a list view, nil when the frame carries none
// or one the hub cannot use: a seq that is no decimal of at least 1, or revs that do not read as
// DeliveryLiveRevs whose every revision is 16 lowercase hex digits (deliveryLiveRevision). Such a
// resume is answered a snapshot, so it costs the page that one view, never its socket.
func readListResume(raw []byte) *listResume {
	if !hasLiveResume(raw) {
		return nil
	}
	var resume DeliveryLiveResume
	if err := decodeSocketClientFrame(raw, &resume); err != nil {
		return nil
	}
	seq, err := strconv.ParseInt(resume.Seq, 10, 64)
	if err != nil || seq < 1 || !liveRevsReadable(resume.Revs) {
		return nil
	}
	return &listResume{seq: seq, revs: resume.Revs}
}

// liveRevsReadable reports whether every revision revs holds is one deliveryLiveRevision makes:
// 16 lowercase hex digits.
func liveRevsReadable(revs DeliveryLiveRevs) bool {
	for _, items := range revs.Items {
		for _, rev := range items {
			if !liveRevisionReadable(rev) {
				return false
			}
		}
	}
	for _, entries := range revs.Maps {
		for _, rev := range entries {
			if !liveRevisionReadable(rev) {
				return false
			}
		}
	}
	for _, facets := range revs.Counts {
		for _, values := range facets {
			for _, rev := range values {
				if !liveRevisionReadable(rev) {
					return false
				}
			}
		}
	}
	for _, rev := range revs.Fields {
		if !liveRevisionReadable(rev) {
			return false
		}
	}
	return true
}

func liveRevisionReadable(rev string) bool {
	if len(rev) != 16 {
		return false
	}
	for index := range len(rev) {
		if c := rev[index]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// unreadListMembers is every member view names beside its kind (LiveView.named) that read does not
// hold, as the page spelled it. A member is named whatever it holds, false and null among them,
// and one no view declares, such as a login, is never read.
func unreadListMembers(view LiveView, read []string) []string {
	var unread []string
	for _, member := range view.named {
		if !strings.EqualFold(member, "kind") && !slices.ContainsFunc(read, func(name string) bool { return strings.EqualFold(name, member) }) {
			unread = append(unread, member)
		}
	}
	return unread
}

// names reports whether the view's frame names member (LiveView.named), whatever it holds. A
// member is matched as encoding/json matches it to a field, ignoring case, as unreadListMembers
// matches it. Only a list view's frame is read for its members, so it is false on any other view.
func (view LiveView) names(member string) bool {
	return slices.ContainsFunc(view.named, func(name string) bool { return strings.EqualFold(name, member) })
}

// listReader is the reader a list view is read for, one string whose prefix names its form, so
// no two forms are one string: `person:<canonical login>` for a credential that holds the person
// scope, the person a route reads for it (actingPersonOf); otherwise, since the agents kind serves
// a credential without that scope, `<kind>:<id>` for an actor with an id (a session a broker token
// proved), `service:<subject>` for a service-account token, `owner:<canonical login>` for a
// personal token without the person scope, and `shared` for the deployment's shared token, which
// names none of them.
func listReader(actor model.Actor) string {
	if person, err := actingPersonOf(actor); err == nil {
		return "person:" + person.ID
	}
	switch {
	case actor.ID != "":
		return actor.Kind + ":" + actor.ID
	case actor.Service != nil:
		return "service:" + *actor.Service
	case actor.Owner != nil:
		return "owner:" + model.CanonicalLogin(*actor.Owner)
	}
	return "shared"
}

// listViewer is what actor may see, as every list view of that caller binds it: the one place
// the list views resolve a viewer (access.Resolve).
func (s *server) listViewer(ctx context.Context, actor model.Actor) (model.Viewer, error) {
	return access.Resolve(store.WithTransactionTracking(ctx), s.deps.Store.Pool, actor)
}

// listViewerFingerprint is viewer as one string, which two viewers share exactly when every
// clause binds them alike: its visibility argument's revision (access.VisibilityArgument, whose
// projects come sorted).
func listViewerFingerprint(viewer model.Viewer) string {
	return deliveryLiveRevision(access.VisibilityArgument(viewer))
}

// The list views' counters on /metrics. The reader-labelled one is registered only under
// Deps.TestHooksEnabled, since its series grow with the readers a process serves: a check counts
// one reader's reads by it.
const (
	listViewReadsMetric       = "envoy_dispatch_list_view_reads_total"
	listViewFramesMetric      = "envoy_dispatch_list_view_frames_total"
	listViewFrameBytesMetric  = "envoy_dispatch_list_view_frame_bytes_total"
	listViewReaderReadsMetric = "envoy_dispatch_list_view_reader_reads_total"
)

// listViewCounters are the list hub's counters; a nil one counts nothing (metrics.Counter.Add).
type listViewCounters struct {
	reads, frames, frameBytes, readerReads *metrics.Counter
}

// registerListViewCounters adds the list views' counters to registry, the reader-labelled one only
// where testHooks is set, and answers them. A nil registry, as most of this package's tests run,
// adds none and answers counters that count nothing.
func registerListViewCounters(registry *metrics.Registry, testHooks bool) listViewCounters {
	if registry == nil {
		return listViewCounters{}
	}
	counters := listViewCounters{
		reads: registry.NewCounter(listViewReadsMetric,
			"List view reads, by view kind and by source: listener (the Envoy listener's session list), broker (the secrets broker) or database."),
		frames: registry.NewCounter(listViewFramesMetric,
			"Frames the list views sent, by view kind and by frame: snapshot or delta."),
		frameBytes: registry.NewCounter(listViewFrameBytesMetric,
			"Bytes of the frames the list views sent, as JSON, by view kind and by frame: snapshot or delta."),
	}
	if testHooks {
		counters.readerReads = registry.NewCounter(listViewReaderReadsMetric,
			"List view reads, by view kind, source and reader (person:<login>, <kind>:<id>, service:<subject>, owner:<login> or shared); only a process with the test hooks counts it.")
	}
	return counters
}

// The list views' settings a test sets at run time on every process (PUT
// /api/v1/live/_test/list-settings), which a browser suite's row changes through the hook rather
// than at the server's start, since one stack serves every row of a worker; each row's reset sets
// them back (DELETE). Each is held in an atomic of this process's own, whose zero is its default.
const (
	// listInboxBound is how many rows an inbox view holds whole by default.
	listInboxBound = 500
	// listOpenGapLimit is how many open gaps the read ahead keeps by default.
	listOpenGapLimit = 1000
)

// listSettings is one process's list view settings. inboxBound and openGapLimit are 0 for their
// defaults; rosterStored is 0 for the boot setting (Deps.ListenerRosterUncached), 1 for the stored
// listener answer, as production reads it, and 2 for a read of the listener at every read.
type listSettings struct {
	inboxBound, openGapLimit atomic.Int64
	rosterStored             atomic.Int32
}

// listSettingsInput is the list settings hook's body: each value it names, and none it leaves out.
type listSettingsInput struct {
	// InboxBound is how many rows an inbox view holds whole, at least 1; 500 by default.
	InboxBound *int64 `json:"inbox_bound,omitempty"`
	// OpenGapLimit is how many open gaps the read ahead keeps, at least 1; 1,000 by default.
	OpenGapLimit *int64 `json:"open_gap_limit,omitempty"`
	// RosterStored is whether a read of the listener's session list reads and stores the answer
	// every process shares, as production does, whatever DISPATCH_TEST_ROSTER_UNCACHED set at
	// boot; the boot setting by default.
	RosterStored *bool `json:"roster_stored,omitempty"`
}

// set stores each value input names.
func (settings *listSettings) set(input *listSettingsInput) {
	if input == nil {
		return
	}
	if input.InboxBound != nil {
		settings.inboxBound.Store(*input.InboxBound)
	}
	if input.OpenGapLimit != nil {
		settings.openGapLimit.Store(*input.OpenGapLimit)
	}
	if input.RosterStored != nil {
		stored := int32(2)
		if *input.RosterStored {
			stored = 1
		}
		settings.rosterStored.Store(stored)
	}
}

// reset sets every value back to its default.
func (settings *listSettings) reset() {
	settings.inboxBound.Store(0)
	settings.openGapLimit.Store(0)
	settings.rosterStored.Store(0)
}

// listInboxBound is how many rows an inbox view holds whole on this process.
func (s *server) listInboxBound() int64 {
	if bound := s.listSettings.inboxBound.Load(); bound > 0 {
		return bound
	}
	return listInboxBound
}

// listOpenGapLimit is how many open gaps the read ahead keeps on this process.
func (s *server) listOpenGapLimit() int64 {
	if limit := s.listSettings.openGapLimit.Load(); limit > 0 {
		return limit
	}
	return listOpenGapLimit
}

// rosterStored is whether a read of the listener's session list on this process reads and stores
// the answer every process shares (readRouteRoster): the list settings hook's word where it set
// one, else the boot setting, which only DISPATCH_TEST_ROSTER_UNCACHED turns off.
func (s *server) rosterStored() bool {
	switch s.listSettings.rosterStored.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	return !s.deps.ListenerRosterUncached
}

// putListSettings is PUT /api/v1/live/_test/list-settings: it sets each value its body names on
// every process (runTestHookEverywhere), and answers once every process has. Test-only: mounted
// only under Deps.TestHooksEnabled.
func (s *server) putListSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input listSettingsInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if (input.InboxBound != nil && *input.InboxBound < 1) || (input.OpenGapLimit != nil && *input.OpenGapLimit < 1) {
		writeError(w, r, apicode.InvalidBody,
			"want {inbox_bound: at least 1, open_gap_limit: at least 1, roster_stored: true or false}, each optional")
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookListSettings, Settings: &input})
}

// resetListSettings is DELETE /api/v1/live/_test/list-settings: it sets every value back to its
// default on every process, and answers once every process has. Test-only: mounted only under
// Deps.TestHooksEnabled.
func (s *server) resetListSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookListSettingsReset})
}
