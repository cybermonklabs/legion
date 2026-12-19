package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// The document view is one document's text token and editor count
// on a page's live socket: {"kind":"document","artifact_id":...} is answered one document_start,
// then a document frame at each later change of the token or of the count, each carrying the
// token, unsettled and version the text read answers (GET /api/v1/artifacts/{id}/text, read for a
// reader of asks: both forms answer one token) and the count (docs.API.EditorCount), as the read
// that found the change gave them. The view takes no resume: a page that reconnects subscribes
// again and is sent a new start.
// A page whose document subscription is refused INVALID_FRAME treats that process as serving
// no document view, not as reporting that the document has no editors.
//
// Access is the by-id text read's (textDocument, textNotFound): a subscription is refused
// ARTIFACT_TEXT_NOT_FOUND for an id that names no artifact or is no id, a removed document among
// them, ARTIFACT_DELETED for a document an earlier build's delete marked, NOT_DOCUMENT for an
// artifact that is no document, and the code documentErrorCode gives for a document the service
// cannot read, else INTERNAL; every code is one of contracts.LiveDocumentRefusalCodes. It asks for
// no scope, as the text read asks for none.
//
// Each process keeps one watch per watched document (documentWatch), shared by every subscription
// of it on that process: the first subscription starts it and the last one stops it. The watch
// reads again when the document service wakes it (docs.API.WatchDocument: a notice of the
// document's head, its change, its removal or its editors, and the listener's LISTEN standing
// again), when a subscription joins, and every documentViewReread while it watches; wakes inside
// documentViewLinger are one read. The reread reads the artifact row, the document's stamp, the
// mark of this process's resident room of it (docs.API.ResidentRoomMark) and the count, and renders
// the text only when the stamp, the mark or whether a room is resident moved since the last render:
// an edit the resident room holds and has not stored yet moves no stamp. No subscription
// queues a frame value: the watch writes each read's state into every subscription's slot, a
// subscription whose state differs from what it last sent marks itself ready once on the socket's
// stream queue (a deferred entry), and the socket's writer asks it for its frame as it writes
// (documentViewSub.take). A state is fresh only while no wake has reached the watch since the read
// that made it; a stale slot answers nothing, and the read that wake started writes it fresh again.
// So a socket that is behind is sent the newest state once it has room, and a change the process
// reads undone before the writer reaches it sends nothing.
//
// A read that confirms the document is deleted, is gone, or is no longer a document ends every
// subscription of it with that refusal; any other failed read, which says nothing of the
// document, sends nothing and is logged, and the next wake reads again. The view makes no database
// read on the socket's write path.

// documentViewReread is how often a watch reads its document again while it has a subscription,
// whatever notice it heard or lost.
const documentViewReread = 5 * time.Second

// documentViewLinger is how long a watch waits after a wake before it reads, so the wakes of one
// moment - a write's head and change notices, an editor's join written beside its first keystroke
// - are one read.
const documentViewLinger = 50 * time.Millisecond

// documentViewState is what one read of a watched document gave: the text read's token,
// unsettled and version (documentText), and the editor count, nil while it is not known
// (docs.API.EditorCount).
type documentViewState struct {
	token     string
	unsettled bool
	version   *int
	editors   *int
}

func (state documentViewState) start(sub string) LiveDocumentStart {
	return LiveDocumentStart{
		Type: "document_start", Sub: sub, Token: state.token, Unsettled: state.unsettled,
		Version: state.version, Editors: state.editors,
	}
}

func (state documentViewState) change(sub string) LiveDocumentFrame {
	return LiveDocumentFrame{
		Type: "document", Sub: sub, Token: state.token, Unsettled: state.unsettled,
		Version: state.version, Editors: state.editors,
	}
}

// sends reports whether a subscription that last sent sent is sent a frame for state: a change of
// the token or of the editor count. Unsettled and version move with the text or with a settlement
// of the same text, and a settlement alone is no change a page reads.
func (state documentViewState) sends(sent documentViewState) bool {
	return state.token != sent.token || !intPointersEqual(state.editors, sent.editors)
}

// documentViewRefusal is the error frame refusing a document view for err, as the by-id text read
// would refuse it: an id it does not hold by textNotFound's 404 ARTIFACT_TEXT_NOT_FOUND, another
// *apiError by its code (NOT_DOCUMENT), a deleted document by artifactDeletedError's code and
// message, a document the service cannot read by documentErrorCode's code, with the message
// writeHandlerError writes for it, and anything else INTERNAL. A code
// contracts.LiveDocumentRefusalCodes does not hold is INTERNAL too.
// The socket sets its sub.
func documentViewRefusal(err error) LiveError {
	err = textNotFound(err)
	code, message := apicode.InternalError, "the document's text could not be read"
	var apiErr *apiError
	var deleted *artifactDeletedRefusal
	documentCode, documentMessage, documentError := documentErrorAnswer(err)
	switch {
	case errors.As(err, &apiErr):
		code, message = apiErr.code, apiErr.message
	case errors.As(err, &deleted):
		code, message = apicode.ArtifactDeleted, deleted.Error()
	case documentError:
		code, message = documentCode, documentMessage
	}
	if !slices.Contains(contracts.LiveDocumentRefusalCodes, code.V1Name()) {
		code, message = apicode.InternalError, "the document's text could not be read"
	}
	return liveRefusal("", code.V1Name(), message)
}

// confirmsGone reports whether a read's err is an answer that the document is deleted, is gone,
// or is no longer a document: the refusals that end a started subscription.
func confirmsGone(err error) bool {
	var apiErr *apiError
	var deleted *artifactDeletedRefusal
	return errors.As(err, &deleted) ||
		(errors.As(err, &apiErr) && (apiErr.code == apicode.ArtifactNotFound || apiErr.code == apicode.NotDocument))
}

// deferredStreamer is the stream a document view writes through: a liveStreamer that also queues
// deferred entries (liveStreamFrame.take) and names who its socket's upgrade resolved, whom the
// view holds to the document's project (documentReadBy). The stream the socket gives every kind it
// serves (liveSubscriptionStream) is one.
type deferredStreamer interface {
	liveStreamer
	SendDeferred(ctx context.Context, take func() any) error
	Caller() model.Actor
}

// startDocumentView checks a document view and starts its subscription. It refuses session_id,
// window, query, at and project; a member no view declares is ignored, as every client frame
// ignores one. An artifact_id that is no string is no id, ARTIFACT_TEXT_NOT_FOUND as the text read
// answers one. The subscription's goroutine reads the access the text read reads (textDocument)
// with the socket's own context, and then joins the document's watch.
func (s *server) startDocumentView(ctx context.Context, stream liveStreamer, sub string, view LiveView, _ *EventsLiveResume) (liveSubscription, *LiveError) {
	if view.SessionID != nil || view.Window != nil || view.Query != nil || view.At != nil || view.Project != nil {
		refusal := liveRefusal(sub, "INVALID_FRAME", "a document view names its kind and its artifact_id and nothing else")
		return nil, &refusal
	}
	if len(view.ArtifactID) == 0 || bytes.Equal(view.ArtifactID, []byte("null")) {
		refusal := liveRefusal(sub, "INVALID_FRAME", "a document view names its artifact_id")
		return nil, &refusal
	}
	var artifactID string
	if err := json.Unmarshal(view.ArtifactID, &artifactID); err != nil {
		refusal := documentViewRefusal(errorf(apicode.ArtifactNotFound, "artifact not found"))
		refusal.Sub = sub
		return nil, &refusal
	}
	deferred, ok := stream.(deferredStreamer)
	if !ok || s.deps.Docs == nil || s.deps.Store == nil || s.documentViews == nil {
		refusal := liveRefusal(sub, apicode.InternalError.V1Name(), "this server serves no document view")
		return nil, &refusal
	}
	subscription := newDocumentViewSub(sub)
	return runSubscription(ctx, func(ctx context.Context) {
		s.runDocumentView(ctx, deferred, subscription, artifactID)
	}), nil
}

// runDocumentView is one document view's whole life: it refuses the view the access the text read
// refuses (documentViewRefusal), a document of a project its caller does not read among them,
// answered as a document that does not exist (documentReadBy), or joins the document's watch, and
// then queues the subscription's deferred entry each time it is ready, until ctx ends or the
// subscription has been refused.
func (s *server) runDocumentView(ctx context.Context, stream deferredStreamer, subscription *documentViewSub, artifactID string) {
	artifact, err := textDocument(loadLiveArtifactRowByID(ctx, s.deps.Store.Pool, artifactID))
	if err == nil {
		err = s.documentReadBy(ctx, stream.Caller(), artifact.ID)
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		subscription.refuse(documentViewRefusal(err))
		subscription.relay(ctx, stream)
		return
	}
	watch := s.documentViews.join(artifact.ID, subscription)
	defer s.documentViews.leave(watch, subscription)
	subscription.relay(ctx, stream)
}

// documentViewSub is one document subscription's slot: the newest state the watch wrote into it,
// whether that state is fresh, what it last sent, and its refusal once it has one. The watch writes
// it (offer, stale, refuse), and the socket's writer reads it (take).
type documentViewSub struct {
	sub string
	// ready holds a token while the subscription has marked itself ready and its goroutine has not
	// yet queued the deferred entry; ended closes once it is refused.
	ready chan struct{}
	ended chan struct{}

	mu      sync.Mutex
	current documentViewState
	// read is whether a read of the watch has written current at all, fresh or not.
	read  bool
	fresh bool
	sent  *documentViewState
	// queued is whether a deferred entry of the subscription waits for the writer, queued or about
	// to be: a later state marks it ready again only once the writer has taken that one.
	queued  bool
	refusal *LiveError
	refused bool
}

func newDocumentViewSub(sub string) *documentViewSub {
	return &documentViewSub{sub: sub, ready: make(chan struct{}, 1), ended: make(chan struct{})}
}

// markReadyLocked marks the subscription ready, once until the writer takes its entry.
func (v *documentViewSub) markReadyLocked() {
	if v.queued {
		return
	}
	v.queued = true
	select {
	case v.ready <- struct{}{}:
	default:
	}
}

// offer writes a read's state into the slot, fresh when no wake reached the watch since that read
// began, and marks the subscription ready when it has a frame to send.
func (v *documentViewSub) offer(state documentViewState, fresh bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.refusal != nil {
		return
	}
	v.current, v.read, v.fresh = state, true, fresh
	if fresh && (v.sent == nil || state.sends(*v.sent)) {
		v.markReadyLocked()
	}
}

// stale marks the slot stale: a wake reached the watch, and the state it holds may not stand.
func (v *documentViewSub) stale() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fresh = false
}

// hasRead reports whether a read of the watch has written the slot.
func (v *documentViewSub) hasRead() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.read
}

// refuse ends the subscription with refusal, which the writer sends next and nothing after it.
func (v *documentViewSub) refuse(refusal LiveError) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.refusal != nil {
		return
	}
	refusal.Sub = v.sub
	v.refusal = &refusal
	v.markReadyLocked()
	close(v.ended)
}

// take is the subscription's deferred entry, which the socket's writer calls as it writes it: the
// refusal, once; the start, at the first fresh state; a document frame, at a fresh state that
// sends; and nil otherwise - a stale slot, or a state equal to the one last sent.
func (v *documentViewSub) take() any {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.queued = false
	if v.refusal != nil {
		if v.refused {
			return nil
		}
		v.refused = true
		return *v.refusal
	}
	if !v.fresh {
		return nil
	}
	if v.sent == nil {
		sent := v.current
		v.sent = &sent
		return sent.start(v.sub)
	}
	if !v.current.sends(*v.sent) {
		return nil
	}
	sent := v.current
	v.sent = &sent
	return sent.change(v.sub)
}

// relay queues the subscription's deferred entry each time it is ready, until ctx ends or the
// subscription is refused, whose entry it queues before it returns where none waits already.
func (v *documentViewSub) relay(ctx context.Context, stream deferredStreamer) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.ready:
			if stream.SendDeferred(ctx, v.take) != nil {
				return
			}
		case <-v.ended:
			// refuse marked the subscription ready before it closed ended, so a token it left is
			// here already; without one, the entry that answers the refusal is on the stream.
			select {
			case <-v.ready:
				_ = stream.SendDeferred(ctx, v.take)
			default:
			}
			return
		}
	}
}

// documentViewHub is every document watch of this process, by the document's id.
type documentViewHub struct {
	server  *server
	mu      sync.Mutex
	watches map[string]*documentWatch
}

func newDocumentViewHub(s *server) *documentViewHub {
	return &documentViewHub{server: s, watches: map[string]*documentWatch{}}
}

// join adds subscription to artifactID's watch, starting the watch where the document has none, and
// asks the watch to read, so the subscription's start is a read made since it joined.
func (hub *documentViewHub) join(artifactID string, subscription *documentViewSub) *documentWatch {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	watch := hub.watches[artifactID]
	if watch == nil {
		watch = hub.startWatch(artifactID)
		hub.watches[artifactID] = watch
	}
	watch.add(subscription)
	return watch
}

// leave takes subscription off its watch, and stops the watch, returning once it has, when that was
// the watch's last subscription.
func (hub *documentViewHub) leave(watch *documentWatch, subscription *documentViewSub) {
	hub.mu.Lock()
	last := watch.remove(subscription)
	if last && hub.watches[watch.artifactID] == watch {
		delete(hub.watches, watch.artifactID)
	}
	hub.mu.Unlock()
	if last {
		watch.cancel()
		<-watch.done
	}
}

// startWatch starts artifactID's watch. It registers with the document service before its first
// read, so a change committed while the watch starts wakes it and is read.
func (hub *documentViewHub) startWatch(artifactID string) *documentWatch {
	s := hub.server
	ctx, cancel := context.WithCancel(s.lifetime)
	wake, stop := s.deps.Docs.WatchDocument(artifactID)
	watch := &documentWatch{
		hub: hub, artifactID: artifactID, subs: map[*documentViewSub]struct{}{},
		pending: make(chan struct{}, 1), cancel: cancel, done: make(chan struct{}),
	}
	go func() {
		defer close(watch.done)
		defer stop()
		forwarded := make(chan struct{})
		go func() {
			defer close(forwarded)
			for {
				select {
				case <-ctx.Done():
					return
				case <-wake:
					watch.woken(true)
				}
			}
		}()
		defer func() { <-forwarded }()
		watch.run(ctx)
	}()
	return watch
}

// documentWatch is one document's watch on this process: the subscriptions it writes, and the
// loop that reads the document for them.
type documentWatch struct {
	hub        *documentViewHub
	artifactID string
	cancel     context.CancelFunc
	done       chan struct{}
	// pending holds a token while a read is owed: a wake, or a subscription that joined.
	pending chan struct{}

	mu   sync.Mutex
	subs map[*documentViewSub]struct{}
	// wakes counts the wakes that reached the watch: a read's state is fresh when none came while
	// it read. render says a wake since the last read asks for the text, not the stamp alone.
	wakes  uint64
	render bool

	// The loop's own, read and written by it alone: the last rendered state, and the stamp and
	// the resident room's mark and residency it was rendered at.
	rendered bool
	last     documentViewState
	stamp    docs.DocumentStamp
	room     docs.RoomMark
	resident bool
}

func (w *documentWatch) add(subscription *documentViewSub) {
	w.mu.Lock()
	w.subs[subscription] = struct{}{}
	w.render = true
	w.mu.Unlock()
	w.owe()
}

// remove takes subscription off the watch and reports whether it was the last.
func (w *documentWatch) remove(subscription *documentViewSub) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.subs, subscription)
	return len(w.subs) == 0
}

// owe asks the loop for a read.
func (w *documentWatch) owe() {
	select {
	case w.pending <- struct{}{}:
	default:
	}
}

// woken is a wake reaching the watch: every subscription's slot is stale at once, and a read is
// owed. A notice asks for the text (render); the reread's timer reads the stamp first.
func (w *documentWatch) woken(render bool) {
	w.mu.Lock()
	w.wakes++
	w.render = w.render || render
	for subscription := range w.subs {
		subscription.stale()
	}
	w.mu.Unlock()
	w.owe()
}

// run is the watch's loop: it reads whenever a read is owed or the reread's timer fires, a linger
// after the wake, until ctx ends. The reread is armed on the server's documentViewClock.
func (w *documentWatch) run(ctx context.Context) {
	s := w.hub.server
	ctx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		slog.Error("dispatch: a document view's watch could not mark its context for the pool", "artifact", w.artifactID, "error", err)
		return
	}
	rereads := s.documentViewClock
	if rereads == nil {
		rereads = clock.Real()
	}
	reread := rereads.NewTimer(documentViewReread)
	defer reread.Stop()
	linger := time.NewTimer(documentViewLinger)
	linger.Stop()
	defer linger.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.pending:
		case <-reread.C():
			w.woken(false)
			<-w.pending
		}
		linger.Reset(documentViewLinger)
		select {
		case <-ctx.Done():
			return
		case <-linger.C:
		}
		w.readOnce(ctx)
		reread.Reset(documentViewReread)
	}
}

// readOnce makes one read and writes it into every subscription's slot: its state, fresh when no
// wake came while it read; or, for a read that failed, the refusal of each subscription not yet
// started and, where the read confirms the document gone, of every one.
func (w *documentWatch) readOnce(ctx context.Context) {
	w.mu.Lock()
	wakes, render := w.wakes, w.render || !w.rendered
	w.render = false
	w.mu.Unlock()
	state, err := w.read(ctx, render)
	if ctx.Err() != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.render = w.render || render
		w.failed(err)
		return
	}
	fresh := w.wakes == wakes
	for subscription := range w.subs {
		subscription.offer(state, fresh)
	}
}

// failed answers a read that failed: each subscription not yet started is refused, as the text read
// refuses the reader, and every one is ended where err confirms the document gone. Any other
// failure says nothing of the document, so a started subscription is sent nothing; the line names
// the document, and the next wake reads again. The caller holds w.mu.
func (w *documentWatch) failed(err error) {
	refusal, gone := documentViewRefusal(err), confirmsGone(err)
	kept := false
	for subscription := range w.subs {
		if gone || !subscription.hasRead() {
			subscription.refuse(refusal)
			continue
		}
		kept = true
	}
	if kept {
		slog.Warn("dispatch: a document view's read failed; its next wake reads again", "artifact", w.artifactID, "error", err)
	}
}

// read is one read of the document: through the server's beforeDocumentViewRead where a test set
// one, the access the text read reads (textDocument), the document's stamp and the mark of this
// process's resident room of it, the text where render asks for it or the stamp, the mark or the
// room's residency moved since the last render, and the editor count. The stamp and the mark are
// read before the text, so a change after them moves them past what the render records.
func (w *documentWatch) read(ctx context.Context, render bool) (documentViewState, error) {
	s := w.hub.server
	if before := s.beforeDocumentViewRead; before != nil {
		if err := before(ctx, w.artifactID); err != nil {
			return documentViewState{}, err
		}
	}
	if _, err := textDocument(loadLiveArtifactRowByID(ctx, s.deps.Store.Pool, w.artifactID)); err != nil {
		return documentViewState{}, err
	}
	stamp, err := s.deps.Docs.DocumentStamp(ctx, w.artifactID)
	if err != nil {
		return documentViewState{}, err
	}
	room, resident := s.deps.Docs.ResidentRoomMark(w.artifactID)
	state := w.last
	if render || !w.rendered || stamp != w.stamp || room != w.room || resident != w.resident {
		text, err := s.documentText(ctx, w.artifactID, false, false)
		if err != nil {
			return documentViewState{}, err
		}
		state = documentViewState{token: text.Token, unsettled: text.Unsettled, version: text.Version}
		w.rendered, w.last, w.stamp, w.room, w.resident = true, state, stamp, room, resident
	}
	editors, err := s.deps.Docs.EditorCount(ctx, w.artifactID)
	if err != nil {
		return documentViewState{}, err
	}
	state.editors = editors
	return state, nil
}
