package api

import (
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
)

// GET /ws/live is a page's one live socket. The page sends subscribe and unsubscribe frames
// (LiveSubscribe, LiveUnsubscribe), each naming a subscription by a sub id of the page's own, and
// the socket starts each by its view's kind (live_subscriptions.go): a delivery view's goes to the
// delivery hub (LEGION-690), and an events or agent view's runs on a goroutine of its own. The
// socket writes every frame they send; it keeps no view state of its own.
//
// It keeps its caller and what that caller sees (model.Viewer), which the upgrade resolved
// (requestViewer), and each of its views sends the page only what that viewer sees. It resolves
// the viewer again on every heartbeat and every access notification (watchSight), at every
// relayed event that can move what a caller sees (movesSight), and as each subscription starts
// (subscribeLive); a resolution reads the database only where what the caller sees may have
// moved: past an access change this process heard of, and while no project is private only the
// one read of that the process shares (access.PrivateWatch), or, for a caller that does not see
// every row, as a subscription starts and once its last read has aged, and every socket of one
// caller shares a read past a change (refreshSightLocked). Once the caller sees otherwise
// (sightMoved), every subscription of the socket ends (behind), events, agent and delivery views
// alike, so the page subscribes each again and each is made again under the new viewer.
//
// It holds two queues. queue takes the hub's frames and the socket's own refusals, which never wait
// (Send); stream takes the frames an events or agent subscription waits for room to queue
// (SendWait). The writer drains queue before stream, so a busy subscription can neither hold back
// the hub's frames nor fill the hub's queue and close the socket.
//
// It closes with:
//   - 4001 (max age, contracts.LiveSocketMaxAgeClose) once it reaches its age, drawn as it opens
//     (liveSocketAge), or when the rotate test hook asks, so no socket holds one of the browser's
//     connections indefinitely: the page reopens at once and resumes every subscription. It closes
//     with 4001 too once the credential its upgrade carried expires, an Identity-Aware Proxy
//     assertion (whileCallerResolves, errCredentialExpired), and the reopened socket's fresh one is
//     judged again;
//   - 4002 (build retired, contracts.LiveSocketBuildRetiredClose) as it opens, when the page's build
//     (contracts.LiveSocketWebBuildParam) is retired (retiredBuild): the page stops reconnecting and
//     offers Reload, which a socket refused before the upgrade could not tell it;
//   - 1012 (service restart) when Dispatch shuts down (server.lifetime) or the disconnect test hook
//     asks, and as it opens once the shutdown waits for the open sockets (closeUnserved);
//   - 1008 (policy violation) once its caller no longer resolves (whileCallerResolves);
//   - 1013 (try again later) when the page falls liveSocketQueue of the hub's frames behind;
//   - 1009 (message too big) for a frame over liveSocketReadLimit, which gorilla writes;
//   - 1011 (internal error) for a frame Dispatch cannot encode, and once a read of what its caller
//     sees fails (refreshSight).
//
// A page that answers no ping for two heartbeats, or whose connection fails, has gone or stopped
// reading: its socket ends with no close frame, which the page reads as 1006.
//
// The page reconnects after each and resumes every subscription from what it applied, so what a
// close cut off reaches it as part of what changed since.

const (
	// liveSocketQueue is how many of the hub's frames and the socket's refusals a socket holds for
	// a page that is slow to read them.
	liveSocketQueue = 16
	// liveSocketStream is how many frames the events and agent subscriptions can queue ahead of the
	// writer before SendWait waits for room.
	liveSocketStream = 64
	// liveSocketReadLimit bounds one frame from the page. A resume frame carries the page's
	// revisions, one 16-digit revision per pull request, run, map entry and count it holds.
	liveSocketReadLimit = 8 << 20
	// liveSocketWriteWait bounds every write to the page.
	liveSocketWriteWait = 10 * time.Second
	// liveSocketCloseWait is how long a socket that sent its close frame waits for the page's.
	liveSocketCloseWait = time.Second
	// liveSocketReadBuffer is the socket's own read buffer, gorilla's default size. Setting one at
	// all is what matters: gorilla must read the raw connection through a reader of its own, which a
	// nonzero ReadBufferSize guarantees (with zero, "buffers allocated by the HTTP server are used").
	// A read through net/http's reader cancels the request's context on a read error, and the writer
	// reads that context's end as the caller no longer resolving (1008).
	liveSocketReadBuffer = 4096
	// liveSocketMaxAgeReason is the reason a close for the socket's age carries.
	liveSocketMaxAgeReason = "max age"
	// liveSocketCredentialExpiredReason is the reason a 4001 close carries when the credential the
	// socket's upgrade carried has expired rather than the socket's own age (errCredentialExpired).
	liveSocketCredentialExpiredReason = "credential expired"
	// liveSocketBuildRetiredReason is the reason a 4002 close carries (retiredBuild).
	liveSocketBuildRetiredReason = "build retired"
)

// liveSocket is one open GET /ws/live socket, the deliveryLiveConn the hub sends to.
type liveSocket struct {
	conn *gws.Conn
	// ctx is the socket's own, derived from its request's: it ends as the writer ends (ended), so
	// with the socket however it ends, and before that with the request once its caller no longer
	// resolves. Each events or agent subscription runs on a context derived from it.
	ctx    context.Context
	cancel context.CancelFunc
	// credential is the caller's credential as the upgrade resolved it, which is where every
	// socket's authorization is decided: a frame carries no credential of its own, so a view the
	// socket serves reads what the caller proved when it opened (holds).
	credential *model.Credential
	// caller is the caller the upgrade resolved (optionalActor), whose viewer the socket resolves
	// again (refreshSight).
	caller model.Actor
	// sight guards viewer, viewerEpoch, viewerAt and moved. viewer is what the caller sees as last
	// resolved: every events and agent subscription reads under it, and every delivery view is keyed
	// by it as it subscribes. A server with no store keeps model.ServerViewer, since it reads no row
	// at all. viewerEpoch and viewerAt are the access epoch and the moment the read that answered it
	// began at (liveViewerCache), which decide whether a resolution reads again
	// (refreshSightLocked). moved closes once the socket takes a viewer that sees otherwise
	// (sightMoved), which ends every subscription that started before it; a new channel stands for
	// the viewer taken.
	sight       sync.Mutex
	viewer      model.Viewer
	viewerEpoch uint64
	viewerAt    time.Time
	moved       chan struct{}
	// refreshing orders the socket's resolutions of its caller, so each compares its answer with
	// the viewer the one before it took, and a delivery view's subscribe with them, so the hub keys
	// every view by the viewer the socket holds as the view subscribes (subscribeLive). A move of
	// the viewer is whole under it: the viewer, sightGen, moved and the hub's end of the views.
	refreshing sync.Mutex
	// admit orders the writer's writes with a move of the viewer: the writer holds it across each
	// frame's stale check and its write (writeAdmitted), and a move takes it to install the viewer,
	// mark sightGen moving and close moved (takeSight). So once a move holds the new viewer, no frame
	// read under the one before reaches the page. Nothing waits under it but a write, which has
	// its deadline (liveSocketWriteWait); the hub's end of the views comes after it.
	admit sync.Mutex
	// sightGen counts each move of the socket's viewer twice: to an odd count as the move installs
	// the viewer, and on to an even one once the hub has ended the views of the viewer before. Each
	// frame on the queues carries the count it was read under, and the writer passes over a frame
	// of an earlier count or of an odd one, but an ended frame or a refusal (stale): a hub frame
	// sent while a move is ending the views is of a view the move ends, as no view subscribes while
	// refreshing is held.
	sightGen atomic.Uint64
	// recheck holds at most one ask that the socket resolve its caller again (watchSight): the
	// writer's at each heartbeat, and an access notification's (server.accessChanged).
	recheck chan struct{}
	// hubEnded holds at most one signal that a resolution had the hub end every delivery view the
	// socket holds (refreshSightLocked), whose subs the read loop then lets go of (letGoOfHubEnded).
	hubEnded chan struct{}
	// queue holds the hub's frames and the socket's own refusals (Send), each with the generation
	// it was sent under.
	queue chan liveQueued
	// stream holds the frames of the events and agent subscriptions (SendWait).
	stream chan liveStreamFrame
	// full closes the first time Send finds the queue full.
	full     chan struct{}
	fullOnce sync.Once
	// shut closes when a test hook asks the writer to close the socket, with shutCode and
	// shutReason; the first ask wins.
	shut       chan struct{}
	shutOnce   sync.Once
	shutCode   int
	shutReason string
	// closed closes once the writer has ended, so a subscription waiting for room in stream stops
	// waiting.
	closed chan struct{}
	// deadline orders the pong handler's extension of the read deadline with the last one the
	// writer sets once it has closed, or the drain of a frame past the read limit (endReads);
	// closing stops further extensions. readsDue is that deadline, on clock
	// (Deps.LiveSocketClock, clock.Real() where that is nil), and readsEnd the one timer that ends
	// the page's reads once it is due, by setting the connection's read deadline to now
	// (endReadsNow). Each awaitPong and endReads moves readsDue and the timer and lifts
	// any deadline the timer already set on the connection, as each SetReadDeadline replaces the
	// one before, expired or not: a pong already in the read buffer when the deadline fell due
	// renews it before the next network read, and that read then waits for the page. The timer's
	// function runs on a goroutine of its own and ends the reads only once the clock has reached
	// readsDue (endReadsIfDue), so a deadline that fell due just as a later one replaced it - a
	// drain's, or the close wait's - does not cut the later one short. A zero readsDue ends nothing.
	deadline sync.Mutex
	closing  bool
	clock    clock.Clock
	readsEnd clock.Timer
	readsDue time.Time
	// These ping measurements share the deadline lock with the reader's pong handler. The
	// socket keeps only the last ping's nonce and monotonic send time, and its latest RTT.
	pingTag   [8]byte
	pingSent  time.Time
	roundTrip time.Duration
	// The writer takes the relay wall time from the server clock, not the ping/deadline clocks.
	relayClock   clock.Clock
	relayLatency *metrics.Histogram
	// subs is every subscription the socket holds, by sub. Only the handler's goroutine touches it:
	// the read loop, then the cleanup once the loop has ended. A delivery view's leaves it when the
	// page unsubscribes or replaces it, or once the hub ended it (letGoOfHubEnded).
	subs map[string]*liveSub
	// ending counts the subscriptions stopping beside the read loop, which the socket waits for
	// once it ends.
	ending sync.WaitGroup
	// beforePick runs in the writer on every turn, between its look at the hub's queue and its
	// pick of the next frame, told whether that pick may take a stream frame. Nil outside tests; a
	// test holds the writer there to put a frame on each queue while it waits
	// (server.liveWriterBeforePick).
	beforePick func(socket *liveSocket, takesStream bool)
}

// liveQueued is one frame on a socket's hub queue, with the sight generation it was sent under.
type liveQueued struct {
	frame any
	gen   uint64
}

// stale reports whether the writer passes over frame, queued under sight generation gen: the
// socket's viewer moved since, or was moving as the frame was sent, and the frame may carry what
// the caller no longer sees. An ended frame and a refusal carry no row, and each tells the page to
// subscribe again, so it goes out whatever its generation.
func (socket *liveSocket) stale(frame any, gen uint64) bool {
	if gen == socket.sightGen.Load() && gen%2 == 0 {
		return false
	}
	switch frame.(type) {
	case LiveEnded, LiveError:
		return false
	}
	return true
}

// writeAdmitted writes frame, queued under sight generation gen, unless it is stale, holding admit
// across the check and the write, so a move (takeSight) falls wholly before the check or after the
// write. It answers false once the socket is done (writeFrame).
func (socket *liveSocket) writeAdmitted(frame any, gen uint64) bool {
	socket.admit.Lock()
	defer socket.admit.Unlock()
	if socket.stale(frame, gen) {
		return true
	}
	return socket.writeFrame(frame)
}

func newLiveSocket(ctx context.Context, conn *gws.Conn, credential *model.Credential, deadlines clock.Clock) *liveSocket {
	ctx, cancel := context.WithCancel(ctx)
	return &liveSocket{
		conn:       conn,
		ctx:        ctx,
		cancel:     cancel,
		credential: credential,
		queue:      make(chan liveQueued, liveSocketQueue),
		stream:     make(chan liveStreamFrame, liveSocketStream),
		full:       make(chan struct{}),
		shut:       make(chan struct{}),
		closed:     make(chan struct{}),
		moved:      make(chan struct{}),
		recheck:    make(chan struct{}, 1),
		hubEnded:   make(chan struct{}, 1),
		subs:       map[string]*liveSub{},
		clock:      cmp.Or[clock.Clock](deadlines, clock.Real()),
	}
}

// holds reports whether the caller's credential holds scope: the socket's own test of what the
// caller may watch, which is model.Credential.Holds over the credential the upgrade kept.
func (socket *liveSocket) holds(scope string) bool {
	return socket.credential.Holds(scope)
}

// currentSight is the viewer the socket holds now, and the channel that closes once the socket
// takes one that sees otherwise.
func (socket *liveSocket) currentSight() (model.Viewer, <-chan struct{}) {
	socket.sight.Lock()
	defer socket.sight.Unlock()
	return socket.viewer, socket.moved
}

// takeSight installs next, read at epoch and at, as the viewer the socket holds. A move does so
// under admit, and there marks the sight generation moving (odd) and closes moved, so the writer,
// which checks and writes each frame under admit, writes no frame read under the viewer before
// once next is held. The caller holds refreshing, and settles the generation once the hub has ended
// the views of the viewer before (refreshSightLocked).
func (socket *liveSocket) takeSight(next model.Viewer, epoch uint64, at time.Time, moved bool) {
	if moved {
		socket.admit.Lock()
		defer socket.admit.Unlock()
	}
	socket.sight.Lock()
	defer socket.sight.Unlock()
	socket.viewer, socket.viewerEpoch, socket.viewerAt = next, epoch, at
	if moved {
		socket.sightGen.Add(1)
		close(socket.moved)
		socket.moved = make(chan struct{})
	}
}

// startingSightLocked is the sight generation and the moved channel of a subscription that starts
// now. The caller holds refreshing, under which a move is whole, so both are of one viewer: a
// subscription never holds a moved channel still open beside a generation already passed over.
func (socket *liveSocket) startingSightLocked() (uint64, <-chan struct{}) {
	_, moved := socket.currentSight()
	return socket.sightGen.Load(), moved
}

// sightAfresh is the within a subscription's start resolves with (refreshSightLocked): a caller
// that does not see every row is read again whatever read of it there is, so each view starts on
// what its caller sees as it starts, and one that sees every row is read only past an access change.
const sightAfresh time.Duration = -1

// livePings is the clock a live socket's heartbeat runs on (Deps.LiveSocketPingClock), on which
// the age of a read of what a caller sees is measured too, so a heartbeat and the read it may take
// in place of reading are judged on one clock.
func (s *server) livePings() clock.Clock {
	return cmp.Or[clock.Clock](s.deps.LiveSocketPingClock, clock.Real())
}

// refreshSight resolves the socket's caller again and takes the viewer it answers
// (refreshSightLocked). event is the relayed event that asked, nil for a heartbeat, a notification
// or a subscription's start; within says what a resolution may take in place of reading
// (refreshSightLocked).
func (s *server) refreshSight(ctx context.Context, socket *liveSocket, event *model.Event, within time.Duration) error {
	socket.refreshing.Lock()
	defer socket.refreshing.Unlock()
	_, err := s.refreshSightLocked(ctx, socket, event, within)
	return err
}

// refreshSightLocked is refreshSight with socket.refreshing held, answering the viewer it took.
//
// It reads only where what the caller sees may have moved. While no project is private, an open
// viewer (one that is not a restricted member's) sees every row (R9), and only a project made
// private takes that from it. So past an access change this process heard of (the epoch moved
// since the socket's read), an open viewer asks the private watch first (Deps.PrivateWatch: one
// read for each change, shared by the process), and while it answers none is private no caller is
// read: a viewer that sees every row is kept as it is, at the new epoch, and one that saw less
// because some project was private is widened here to see every row, as the last private project
// turned public. Past an access change a restricted viewer, whose lists decide what it sees with
// or without a private project, and an open one once a project is private, read what the caller
// sees at the new epoch, one read for every socket of the caller (liveViewerCache). While the
// epoch stands, a viewer that sees every row is kept as it is, and any other is read again once
// its read is within old or older, taking a read of the caller that any socket began less than
// within ago where there is one: the backstop for a change no notification told this process of.
// A within of zero reads only past an access change; one below zero (sightAfresh) reads afresh
// every viewer that does not see every row, past the watch's answer.
//
// A read that fails closes the socket (1011), unless ctx ended first: then what asked is ending
// anyway.
func (s *server) refreshSightLocked(ctx context.Context, socket *liveSocket, event *model.Event, within time.Duration) (model.Viewer, error) {
	socket.sight.Lock()
	held, heldEpoch, heldAt := socket.viewer, socket.viewerEpoch, socket.viewerAt
	socket.sight.Unlock()
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return held, nil
	}
	failed := func(err error) (model.Viewer, error) {
		if ctx.Err() == nil {
			s.log().Warn("dispatch: live socket closed: reading what its caller sees failed", "error", err)
			socket.shutWith(gws.CloseInternalServerErr, "")
		}
		return model.Viewer{}, err
	}
	epoch, now := s.liveViewers.epoch.Load(), s.livePings().Now()
	if heldEpoch != epoch && held.Open {
		private, err := s.deps.PrivateWatch.AnyPrivate(asof.WithoutCut(ctx))
		if err != nil {
			return failed(err)
		}
		if !private {
			if viewerSeesEveryRow(held) {
				socket.sight.Lock()
				socket.viewerEpoch = epoch
				socket.sight.Unlock()
				return held, nil
			}
			widened := held
			widened.AnyPrivate = false
			return s.takeViewer(socket, held, widened, epoch, now, event), nil
		}
	}
	var since time.Time
	switch {
	case within < 0 && !viewerSeesEveryRow(held):
		since = now
	case heldEpoch != epoch:
	case within <= 0 || viewerSeesEveryRow(held) || now.Sub(heldAt) < within:
		return held, nil
	default:
		since = now.Add(-within)
	}
	read, err := s.liveViewers.viewer(ctx, socket.caller, epoch, since, now, 2*s.deps.StreamHeartbeat, func(ctx context.Context) (model.Viewer, error) {
		return access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, socket.caller)
	})
	if err != nil {
		return failed(err)
	}
	return s.takeViewer(socket, held, read.viewer, read.epoch, read.at, event), nil
}

// takeViewer installs next, as of epoch and at, as the viewer the socket holds in place of held,
// and answers it. A viewer that sees otherwise than held, past what event explains (sightMoved),
// moves the socket's sight (takeSight): once the socket holds it, no frame read under what the
// caller saw before reaches the page; moved closes, which ends every events and agent subscription
// the socket runs (behind); and the hub ends every delivery view the socket holds (behind), so the
// page subscribes each again. A delivery view ends too when only the part of the viewer its key
// holds changed, since the hub shares a view among the subscribers of one key. The caller holds
// refreshing.
func (s *server) takeViewer(socket *liveSocket, held, next model.Viewer, epoch uint64, at time.Time, event *model.Event) model.Viewer {
	moved := sightMoved(held, next, event)
	socket.takeSight(next, epoch, at, moved)
	if moved || deliverySightKey(held) != deliverySightKey(next) {
		s.deliveryHub.End(socket, liveEndedBehind)
		signal(socket.hubEnded)
	}
	if moved {
		// The hub has dropped every view of the viewer before, under the lock it sends under, so a
		// frame it sends from here on is of a view subscribed since: the generation settles.
		socket.sightGen.Add(1)
	}
	return next
}

// letGoOfHubEnded drops the sub of every delivery view the socket holds once a resolution had the
// hub end them (hubEnded), so none holds a place under the cap from here on. The hub ends every
// delivery view the socket holds at once, under refreshing, and a delivery view's subscribe takes
// the signal under refreshing before the hub takes the view (subscribeLive), so each delivery view
// the socket holds while a signal waits is one the hub ended. Only the read loop calls it, which
// alone touches subs.
func (socket *liveSocket) letGoOfHubEnded() {
	select {
	case <-socket.hubEnded:
	default:
		return
	}
	for sub, held := range socket.subs {
		if held.streamed == nil {
			delete(socket.subs, sub)
		}
	}
}

// watchSight resolves the socket's caller again at each ask (recheck), on every heartbeat and on
// every access notification, until the socket ends or a resolution fails, which closes it; a
// heartbeat reads only as refreshSightLocked says, at most once a heartbeat for each caller. It
// rides the writer's heartbeat rather than a timer of its own, so the server's clock holds one
// heartbeat a socket, the caller check's (whileCallerResolves). It reads on a pool mark of its own,
// beside the socket's read loop and its subscriptions.
func (s *server) watchSight(socket *liveSocket) {
	ctx := store.ForConcurrentWorker(socket.ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-socket.recheck:
		}
		err := s.refreshSight(ctx, socket, nil, s.deps.StreamHeartbeat)
		if s.liveSightRechecked != nil {
			s.liveSightRechecked(socket)
		}
		if err != nil {
			return
		}
	}
}

// accessChanged moves the access epoch and asks every open live socket to resolve its caller again
// now (watchSight), so each caller of them is read once past the change. The process's shared
// listener calls it (Background.AccessChanged) on its own goroutine, which must not wait, having
// moved the private watch first (access.PrivateWatch.Moved), so no socket takes its answer from
// before the change.
func (s *server) accessChanged() {
	s.liveViewers.epoch.Add(1)
	for _, socket := range s.liveSockets.all() {
		signal(socket.recheck)
	}
}

// relayedSightMoves moves the private watch (Deps.PrivateWatch) and the access epoch before the
// relay publishes a page that holds an event that can move what a viewer sees (movesSight), so each
// events subscription that resolves its caller at that event (live_events.go) reads past it, one
// read for every socket of the caller. A change of a project's access or of a group asks every open
// socket too, as a notification does (accessChanged). A project.created asks none: the events view
// that carries it resolves at the event, which tells a project a full member comes to see as it is
// made from a change of what it sees (sightMoved), where a socket asked first would read the same
// viewer with no event and end every subscription. Every other socket reads past it at its next
// heartbeat or subscription.
func (s *server) relayedSightMoves(page []relayedEvent) {
	moves, asks := false, false
	for _, event := range page {
		if movesSight(event.Event.Type) {
			moves = true
			asks = asks || event.Event.Type != projectCreatedEvent
		}
	}
	if !moves {
		return
	}
	s.deps.PrivateWatch.Moved()
	if asks {
		s.accessChanged()
		return
	}
	s.liveViewers.epoch.Add(1)
}

// sightMoved reports whether next sees otherwise than held, past what event explains. Two viewers
// that each see every row see alike however many projects were made between them, since each new
// project's events reach a feed from its project.created on. The project.created of the one
// project a new set of projects adds moves nothing either: a full member comes to see a public
// project as it is made, and that event is what tells the page the project is there.
func sightMoved(held, next model.Viewer, event *model.Event) bool {
	if viewerSeesEveryRow(held) && viewerSeesEveryRow(next) {
		return false
	}
	if held.Open != next.Open || held.Person != next.Person || held.Session != next.Session ||
		held.AnyPrivate != next.AnyPrivate || !slices.Equal(held.Lists, next.Lists) {
		return true
	}
	if slices.Equal(held.Sees, next.Sees) {
		return false
	}
	if event == nil || event.Type != projectCreatedEvent {
		return true
	}
	// Sees is sorted (model.Viewer), so the one project added stands at the same place in both.
	at, added := slices.BinarySearch(next.Sees, event.Project)
	return !added || len(next.Sees) != len(held.Sees)+1 ||
		!slices.Equal(next.Sees[:at], held.Sees[:at]) || !slices.Equal(next.Sees[at+1:], held.Sees[at:])
}

// The event types that can move what a viewer sees: a change of a project's access list, owner
// or visibility, a change of an access group, and a new project.
const (
	projectAccessChangedEvent = "project.access_changed"
	accessGroupChangedEvent   = "access_group.changed"
	projectCreatedEvent       = "project.created"
)

func movesSight(eventType string) bool {
	return eventType == projectAccessChangedEvent || eventType == accessGroupChangedEvent || eventType == projectCreatedEvent
}

// liveSocketAge is how long a socket opening now lives: Deps.LiveSocketAge's, or
// randomLiveSocketAge's.
func (s *server) liveSocketAge() time.Duration {
	if s.deps.LiveSocketAge != nil {
		return s.deps.LiveSocketAge()
	}
	return randomLiveSocketAge()
}

// randomLiveSocketAge draws a socket's age uniformly from [contracts.LiveSocketMinAge,
// contracts.LiveSocketMaxAge), so the sockets a deploy opened together do not all close together.
func randomLiveSocketAge() time.Duration {
	return contracts.LiveSocketMinAge + rand.N(contracts.LiveSocketMaxAge-contracts.LiveSocketMinAge)
}

// Send queues frame for the page without blocking, under the sight generation it is sent in. A
// full queue answers false and closes the socket with 1013, since a page that far behind reads a
// delta of what changed since sooner by resuming than by reading every frame it missed.
func (socket *liveSocket) Send(frame any) bool {
	select {
	case socket.queue <- liveQueued{frame: frame, gen: socket.sightGen.Load()}:
		return true
	default:
		socket.fullOnce.Do(func() { close(socket.full) })
		return false
	}
}

// overflowed reports whether a Send has found the queue full.
func (socket *liveSocket) overflowed() bool {
	select {
	case <-socket.full:
		return true
	default:
		return false
	}
}

// ended marks the socket ended once its writer has: a subscription waiting for room in stream
// stops waiting (errLiveSocketClosed), and then every subscription's context ends, before the
// socket waits for each to return (endLiveSubscriptions).
func (socket *liveSocket) ended() {
	close(socket.closed)
	socket.cancel()
}

// shutWith asks the writer to close the socket with code and reason.
func (socket *liveSocket) shutWith(code int, reason string) {
	socket.shutOnce.Do(func() {
		socket.shutCode, socket.shutReason = code, reason
		close(socket.shut)
	})
}

// awaitPong gives the page wait to answer the next ping, unless the socket is closing.
func (socket *liveSocket) awaitPong(wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if !socket.closing {
		socket.endReadsInLocked(wait)
	}
}

// ping sends one control ping and returns the heartbeat that goes with it. Take the latest
// completed sample before sending, so the first heartbeat never races its own pong.
func (socket *liveSocket) ping(pings clock.Clock) (LiveHeartbeat, error) {
	var tag [8]byte
	_, _ = cryptorand.Read(tag[:])
	socket.deadline.Lock()
	socket.pingTag, socket.pingSent = tag, pings.Now()
	beat := liveHeartbeat
	beat.RoundTripMS = float64(socket.roundTrip) / float64(time.Millisecond)
	socket.deadline.Unlock()
	return beat, socket.conn.WriteControl(gws.PingMessage, tag[:], time.Now().Add(liveSocketWriteWait))
}

func (socket *liveSocket) receivePong(payload string, at time.Time, wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if socket.closing {
		return
	}
	if !socket.pingSent.IsZero() && payload == string(socket.pingTag[:]) {
		if elapsed := at.Sub(socket.pingSent); elapsed > 0 {
			socket.roundTrip = elapsed
		}
		socket.pingSent = time.Time{}
	}
	// Even an unsolicited pong keeps a healthy connection alive. Only an exact
	// match measures RTT.
	socket.endReadsInLocked(wait)
}

// endReads ends the page's reads within wait: the time its close frame has to arrive once the
// socket sent its own, or none when the connection failed, or the time the rest of a frame past
// the read limit has to arrive (serveLiveSocket's drain). Its deadline replaces the pong
// deadline, as a SetReadDeadline replaces the one before, so a pong deadline that falls due inside
// the wait does not cut it short, and one the pong deadline's timer already set on the connection
// is lifted with it (endReadsInLocked).
func (socket *liveSocket) endReads(wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	socket.closing = true
	socket.endReadsInLocked(wait)
}

// endReadsInLocked moves the read deadline to wait from now on the socket's clock, in place of
// the one before; a wait of zero or less ends the reads here. A positive wait lifts the deadline
// an earlier timer set on the connection (endReadsNow), so a renewal after the reads were ended
// gives the page the whole wait, as SetReadDeadline does over an expired deadline.
func (socket *liveSocket) endReadsInLocked(wait time.Duration) {
	if wait <= 0 {
		socket.readsDue = time.Time{}
		if socket.readsEnd != nil {
			socket.readsEnd.Stop()
		}
		socket.endReadsNow()
		return
	}
	_ = socket.conn.SetReadDeadline(time.Time{})
	socket.readsDue = socket.clock.Now().Add(wait)
	if socket.readsEnd == nil {
		socket.readsEnd = socket.clock.AfterFunc(wait, socket.endReadsIfDue)
		return
	}
	socket.readsEnd.Reset(wait)
}

// endReadsIfDue is the read deadline's timer firing: it ends the reads once the clock has reached
// readsDue, and does nothing when a later arm moved readsDue on, or stopReadDeadline cleared it,
// since the timer fired.
func (socket *liveSocket) endReadsIfDue() {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if !socket.readsDue.IsZero() && !socket.clock.Now().Before(socket.readsDue) {
		socket.endReadsNow()
	}
}

// endReadsNow is the read deadline passing: a read in progress returns a timeout at once, and so
// does every read after it. The caller holds deadline.
func (socket *liveSocket) endReadsNow() {
	_ = socket.conn.SetReadDeadline(time.Now())
}

// stopReadDeadline stops the read deadline's timer once the page's reads are over, so none
// outlives its socket, and a timer that has fired already ends nothing.
func (socket *liveSocket) stopReadDeadline() {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	socket.readsDue = time.Time{}
	if socket.readsEnd != nil {
		socket.readsEnd.Stop()
	}
}

// close sends the page a close frame with code and reason, and waits for its reply.
func (socket *liveSocket) close(code int, reason string) {
	err := socket.conn.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(code, reason), time.Now().Add(liveSocketWriteWait))
	if err != nil {
		socket.endReads(0)
		return
	}
	socket.endReads(liveSocketCloseWait)
}

// closeUnserved ends a socket Dispatch accepted and does not serve, closing it with code and reason
// as it opens: with 1012 once Dispatch's shutdown is already waiting for the open sockets
// (liveSocketSet.wait), as every open socket closes at shutdown, so the page reconnects to a server
// that is not stopping; and with 4002 for a page of a retired build (retiredBuild). It reads off
// whatever the page sent until the page's close arrives or liveSocketCloseWait passes, so the
// connection ends with a FIN behind the close frame rather than a reset that can overtake it.
func (socket *liveSocket) closeUnserved(code int, reason string) {
	defer socket.cancel()
	defer socket.conn.Close()
	defer socket.stopReadDeadline()
	socket.close(code, reason)
	for {
		if _, _, err := socket.conn.NextReader(); err != nil {
			return
		}
	}
}

// write sends the page each queued frame, the hub's queue ahead of the stream, and every heartbeat
// a ping beside a heartbeat frame (a browser shows the page no ping), until the reader ends,
// something closes the socket, or the socket reaches its age, which aged receives. No stream frame
// goes out ahead of a hub frame queued before it: a sub the read loop replaces has every frame the
// hub sends it queued before the replacement starts (Unsubscribe takes the hub's lock, which the
// hub sends under), so the replacement's frames follow the replaced view's last answer.
func (socket *liveSocket) write(ctx context.Context, lifetime <-chan struct{}, heartbeat time.Duration, pings clock.Clock, aged <-chan time.Time, readerDone <-chan struct{}) {
	ticker := clock.NewTicker(pings, heartbeat, false)
	defer ticker.Stop()
	// taken is a stream frame the pick took while a hub frame waited; its from is nil while it
	// holds none. It goes out once the hub's queue is empty.
	var taken liveStreamFrame
	for {
		// A full queue wins over the frames still in it: the page resumes from what it applied.
		if socket.overflowed() {
			slog.Info("dispatch: live socket closed: its page fell behind", "queued", liveSocketQueue)
			socket.close(gws.CloseTryAgainLater, "")
			return
		}
		// Every frame from the queues goes out through the one write below (writeAdmitted), so none
		// reaches the page by a path that skips the stale check.
		var frame any
		var gen uint64
		if taken.from != nil && len(socket.queue) == 0 {
			queued := taken
			taken = liveStreamFrame{}
			if queued.from.stopped.Load() {
				continue // its subscription has stopped, and what replaced it may already have written
			}
			frame, gen = queued.frame, queued.from.gen
		} else {
			// While a frame waits on the hub's queue, the stream waits, and so does a frame taken from
			// it.
			stream := socket.stream
			if len(socket.queue) > 0 || taken.from != nil {
				stream = nil
			}
			if socket.beforePick != nil {
				socket.beforePick(socket, stream != nil)
			}
			select {
			case <-readerDone:
				return
			case <-socket.full:
				continue
			case <-socket.shut:
				socket.close(socket.shutCode, socket.shutReason)
				return
			case <-aged:
				socket.close(contracts.LiveSocketMaxAgeClose, liveSocketMaxAgeReason)
				return
			case <-lifetime:
				socket.close(gws.CloseServiceRestart, "")
				return
			case <-ctx.Done():
				if errors.Is(context.Cause(ctx), errCredentialExpired) {
					socket.close(contracts.LiveSocketMaxAgeClose, liveSocketCredentialExpiredReason)
				} else {
					socket.close(gws.ClosePolicyViolation, "")
				}
				return
			case <-ticker.C():
				ticker.Took()
				signal(socket.recheck)
				beat, err := socket.ping(pings)
				if err != nil {
					socket.endReads(0)
					return
				}
				if !socket.writeFrame(beat) {
					return
				}
				ticker.Next()
				continue
			case held := <-socket.queue:
				frame, gen = held.frame, held.gen
			case queued := <-stream:
				if queued.taken != nil {
					// A mark carries no frame: the stream is first in, first out, so every frame queued
					// before it has gone out to the page or been passed over.
					close(queued.taken)
					continue
				}
				// The look above found the hub's queue empty, but a hub frame can arrive before the
				// pick, and the pick then chooses between the two at random. One queued before this
				// frame goes first, so this one waits until the hub's queue is empty.
				if len(socket.queue) > 0 {
					taken = queued
					continue
				}
				if queued.from.stopped.Load() {
					continue // its subscription has stopped, and what replaced it may already have written
				}
				frame, gen = queued.frame, queued.from.gen
			}
		}
		if !socket.writeAdmitted(frame, gen) {
			return
		}
	}
}

// writeFrame writes frame to the page, and answers false once the socket is done: a frame that did
// not encode closes it, and a failed write ends its reads.
func (socket *liveSocket) writeFrame(frame any) bool {
	var relayMillis int64
	var measured bool
	if agent, ok := frame.(LiveAgentFrame); ok && agent.timing.closing != 0 {
		agent.Data, relayMillis, measured = agent.timing.relay(agent.Data, socket.relayClock.Now())
		frame = agent
	}
	data, err := json.Marshal(frame)
	if err != nil {
		slog.Error("dispatch: live socket closed: a frame did not encode", "frame", fmt.Sprintf("%T", frame), "error", err)
		socket.close(gws.CloseInternalServerErr, "")
		return false
	}
	_ = socket.conn.SetWriteDeadline(time.Now().Add(liveSocketWriteWait))
	if err := socket.conn.WriteMessage(gws.TextMessage, data); err != nil {
		socket.endReads(0)
		return false
	}
	if measured && socket.relayLatency != nil {
		socket.relayLatency.Observe(float64(relayMillis) / 1000)
	}
	return true
}

// serveLiveSocket serves GET /ws/live to a signed-in person or an agent's bearer, keeping what
// that caller's credential may do: a frame carries no credential, so the credential the caller
// proved here is what each of its views is answered against (liveSocket.credential). It keeps the
// caller and the viewer resolved for it here, which it resolves again for as long as it is open
// (watchSight). The upgrade keeps gorilla's same-origin check, so another site's page cannot open
// the socket with a person's cookie.
func (s *server) serveLiveSocket(w http.ResponseWriter, r *http.Request) {
	// Stamped before the read, so a change counted while it runs is read again (refreshSightLocked).
	pings := s.livePings()
	epoch, resolvedAt := s.liveViewers.epoch.Load(), pings.Now()
	r, viewer, resolved, err := s.requestViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, signedIn, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !resolved && (s.deps.Store == nil || s.deps.Store.Pool == nil) {
		viewer = *model.ServerViewer
	}
	build := r.URL.Query().Get(contracts.LiveSocketWebBuildParam)
	if signedIn && build == "" {
		writeError(w, r, apicode.WebBuildRequired, "a signed-in page must name its build in web_build")
		return
	}
	live, retired, err := s.retiredBuild(r.Context(), build)
	if err != nil {
		// A read that fails retires nothing: the socket is served as it was before pages named a build.
		s.log().Warn("dispatch: live socket: could not read whether its page's build is retired", "error", err)
	}
	upgrader := gws.Upgrader{EnableCompression: true, ReadBufferSize: liveSocketReadBuffer}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // the upgrader has answered the request
	}
	aged := s.clock().NewTimer(s.liveSocketAge())
	defer aged.Stop()
	socket := newLiveSocket(r.Context(), conn, actor.Credential, s.deps.LiveSocketClock)
	socket.beforePick = s.liveWriterBeforePick
	socket.relayClock, socket.relayLatency = s.clock(), s.agentFrameRelayLatency
	socket.caller, socket.viewer, socket.viewerEpoch, socket.viewerAt = actor, viewer, epoch, resolvedAt
	if retired {
		// web_build is cut as the request's own line cuts it (accesslog.Clip), so this line's bound
		// does not rest on retiredBuild's, which retires no value longer than pageBuildMaxBytes.
		s.log().Info("dispatch: live socket closed: its page's build is retired", "live_entry", live, "web_build", accesslog.Clip(build))
		socket.closeUnserved(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
		return
	}
	if !s.liveSockets.add(socket) {
		socket.closeUnserved(gws.CloseServiceRestart, "")
		return
	}
	defer s.liveSockets.remove(socket)
	defer conn.Close()
	defer socket.stopReadDeadline()
	defer s.deliveryHub.Close(socket)
	defer s.endLiveSubscriptions(socket)

	pongWait := 2 * s.deps.StreamHeartbeat
	conn.SetReadLimit(liveSocketReadLimit)
	socket.awaitPong(pongWait)
	conn.SetPongHandler(func(payload string) error {
		socket.receivePong(payload, pings.Now(), pongWait)
		return nil
	})
	readerDone := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer socket.ended()
		socket.write(r.Context(), s.lifetime.Done(), s.deps.StreamHeartbeat, pings, aged.C(), readerDone)
	}()
	sightDone := make(chan struct{})
	go func() {
		defer close(sightDone)
		s.watchSight(socket)
	}()
	// The writer's end ends the socket's context, and with it the watcher, which may still end the
	// socket's delivery views; the socket lets go of nothing it holds before the watcher returns.
	defer func() { <-sightDone }()

	var readErr error
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			readErr = err
			break
		}
		// The subs of the delivery views the hub ended since the last frame go first, so each frees
		// its place under the cap as the page reads its end.
		socket.letGoOfHubEnded()
		if kind != gws.TextMessage {
			socket.Send(liveRefusal("", "INVALID_FRAME", "a frame is one JSON object in a text message"))
			continue
		}
		s.liveSocketFrame(socket, data)
	}
	close(readerDone)
	<-writerDone
	if errors.Is(readErr, gws.ErrReadLimit) {
		// The rest of the frame past the limit is still arriving. Reading it off before closing makes
		// the close a FIN behind the 1009 gorilla wrote, not a reset that can overtake it.
		socket.endReads(liveSocketCloseWait)
		_, _ = io.Copy(io.Discard, conn.NetConn())
	}
}

// liveSocketFrame reads one frame from the page and hands it on (subscribeLive, unsubscribeLive),
// or answers the error frame refusing it, which names the frame's sub when it has one Dispatch can
// send back. Every frame passes the input layer's checks first: a U+0000 anywhere in its JSON
// (unstorableJSON), and a delivery view's query as the GET routes' wrapper checks theirs
// (unstorableQuery).
func (s *server) liveSocketFrame(socket *liveSocket, data []byte) {
	var head struct {
		Type string `json:"type"`
		Sub  string `json:"sub"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		socket.Send(liveRefusal("", "INVALID_FRAME", "a frame is one JSON object with a string type and sub: "+err.Error()))
		return
	}
	sub := head.Sub
	if refusal := unstorableJSON("", data); refusal != nil {
		if !text.Storable(sub) {
			sub = ""
		}
		socket.Send(liveRefusal(sub, refusal.code.V1Name(), refusal.message))
		return
	}
	switch head.Type {
	case "subscribe":
		var frame LiveSubscribe
		if err := decodeSocketClientFrame(data, &frame); err != nil {
			socket.Send(liveRefusal(sub, "INVALID_FRAME", "a subscribe frame: "+err.Error()))
			return
		}
		if frame.View.Query != nil {
			if refusal := unstorableQuery(*frame.View.Query); refusal != nil {
				socket.Send(liveRefusal(sub, refusal.code.V1Name(), refusal.message))
				return
			}
		}
		s.subscribeLive(socket, frame)
	case "unsubscribe":
		var frame LiveUnsubscribe
		if err := decodeSocketClientFrame(data, &frame); err != nil {
			socket.Send(liveRefusal(sub, "INVALID_FRAME", "an unsubscribe frame: "+err.Error()))
			return
		}
		if frame.Sub == "" {
			socket.Send(liveRefusal("", "INVALID_FRAME", "an unsubscribe frame names its sub"))
			return
		}
		s.unsubscribeLive(socket, frame.Sub)
	default:
		socket.Send(liveRefusal(sub, "INVALID_FRAME", "type must be subscribe or unsubscribe"))
	}
}

// decodeSocketClientFrame decodes one frame from the page into its struct. A member the struct
// does not declare is ignored, as decodeJSON ignores one in a body, since a page of a newer build
// can reach this build while a release rolls out. A frame type or a view kind this build cannot
// serve is still refused (liveSocketFrame, the hub's view check), so that page reconnects until it
// reaches a process that serves it.
func decodeSocketClientFrame(data []byte, frame any) error {
	return json.Unmarshal(data, frame)
}

// disconnectLiveSockets closes every open GET /ws/live socket on every process with 1012, as a
// restart does, so a test can drive the page's reconnect, its resume and its refresh of what the
// socket does not keep live, and answers once every process has (runTestHookEverywhere).
// Test-only: mounted only under Deps.TestHooksEnabled.
func (s *server) disconnectLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookDisconnectSockets)
}

// rotateLiveSockets closes every open GET /ws/live socket on every process with 4001 (max age),
// as its age does, so a test can drive the page's quiet reopen without waiting half an hour, and
// answers once every process has. Test-only: mounted only under Deps.TestHooksEnabled.
func (s *server) rotateLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookRotateSockets)
}

func (s *server) shutLiveSockets(w http.ResponseWriter, r *http.Request, hook string) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hook})
}

// shutAllLiveSockets is the local half of those hooks: every socket this process holds, closed
// with code and reason.
func (s *server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.liveSockets.all() {
		socket.shutWith(code, reason)
	}
}

// liveSocketSet is every open GET /ws/live socket: the test hooks close them, and the shutdown
// (server.waitBackground) waits for every socket's handler to return before the database pool
// closes. A handler waits for its events subscriptions and, until the exit deadline, its agent
// subscriptions. http.Server.Shutdown counts no hijacked connection, so an upgrade still in flight
// at the signal can reach add after that wait has begun. The set takes no socket from then on: a
// socket taken after the wait returned would serve on while the pool closes.
type liveSocketSet struct {
	mu   sync.Mutex
	open map[*liveSocket]struct{}
	// serving counts every open socket's handler, and refuses once wait has stopped it. wait
	// stops it under mu, the lock add counts a socket and puts it in open under, so a socket is
	// either counted and in open, where shutAllLiveSockets finds it, or refused.
	serving duty.Work
}

// add counts socket among the open sockets, and answers false, counting nothing, once wait has
// begun.
func (set *liveSocketSet) add(socket *liveSocket) bool {
	set.mu.Lock()
	defer set.mu.Unlock()
	if !set.serving.Begin(1) {
		return false
	}
	if set.open == nil {
		set.open = map[*liveSocket]struct{}{}
	}
	set.open[socket] = struct{}{}
	return true
}

func (set *liveSocketSet) remove(socket *liveSocket) {
	set.mu.Lock()
	delete(set.open, socket)
	set.mu.Unlock()
	set.serving.Done()
}

// all is every socket open now.
func (set *liveSocketSet) all() []*liveSocket {
	set.mu.Lock()
	defer set.mu.Unlock()
	sockets := make([]*liveSocket, 0, len(set.open))
	for socket := range set.open {
		sockets = append(sockets, socket)
	}
	return sockets
}

// wait closes the set to new sockets and returns once every socket's handler has returned. It
// stops the count under mu and waits after releasing it: a handler's remove takes mu on its way
// out.
func (set *liveSocketSet) wait() {
	set.mu.Lock()
	set.serving.Stop()
	set.mu.Unlock()
	set.serving.Wait()
}
