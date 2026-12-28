package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

var errSearchWithoutViewer = errors.New("search: caller's viewer was not resolved")

func requireSearchViewer(viewer model.Viewer) error {
	if viewer.Open == viewer.Restricted {
		return errSearchWithoutViewer
	}
	return nil
}

func (s *server) actingReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return actor, true
}

func (s *server) actingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := s.viewerAt(r.Context(), actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return actor, viewer, true
}

func (s *server) readsProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, missing error) bool {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return false
	}
	project, _, _, err := resolve(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return false
	}
	if project == "" || !viewerReads(viewer, project) {
		s.writeHandlerError(w, r, missing)
		return false
	}
	return true
}

func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, hidden http.HandlerFunc) (*http.Request, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return r, false
	}
	project, _, _, err := resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return r, false
	}
	if project == "" {
		return r, true
	}
	r = requestWithViewer(r, caller)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	if !viewerReads(viewer, project) {
		hidden(w, r)
		return r, false
	}
	return r, true
}

func viewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || slices.Contains(viewer.Sees, project)
}

func (s *server) callerViewer(r *http.Request) (model.Viewer, error) {
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return model.Viewer{}, errNoAdmittedCaller
	}
	return s.viewerAt(r.Context(), caller)
}

func (s *server) requestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return nil, errNoAdmittedCaller
	}
	return access.CredentialArgument(caller)
}

func (s *server) viewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	ctx = asof.WithoutCut(ctx)
	viewer, err := access.Resolve(ctx, s.deps.System.Pool, caller)
	if err != nil || !viewer.SessionTuplesMarked {
		return viewer, err
	}
	if err := s.followSessionTuples(ctx, viewer.Session); err != nil {
		return model.Viewer{}, err
	}
	return viewer, nil
}

func (s *server) viewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return s.requestViewer(withRequestViewer(ctx, caller))
}

func (s *server) graphReader(ctx context.Context, caller model.Actor) (model.Actor, error) {
	ctx = withRequestViewer(ctx, caller)
	if _, err := s.requestViewer(ctx); err != nil {
		return model.Actor{}, err
	}
	viewer := viewerFrom(ctx)
	caller.Viewer = &viewer
	return caller, nil
}

func snapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	lazy, ok := requestViewerIn(ctx)
	if !ok {
		return ctx, model.Viewer{}, errNoRequestViewer
	}
	if lazy.read.Load() && lazy.err != nil {
		return ctx, model.Viewer{}, lazy.err
	}
	tx, transaction := q.(pgx.Tx)
	var boundary context.Context
	if transaction {
		boundary = store.TransactionContext(tx)
	}
	if boundary != nil {
		if fresh, carried := requestViewerIn(boundary); carried && fresh.snapshot {
			if !access.ResolvesAlike(lazy.caller, fresh.caller) {
				return ctx, model.Viewer{}, errViewerCallerMismatch
			}
			return withReadViewer(ctx, fresh), fresh.viewer, nil
		}
	}
	if lazy.held {
		if transaction && boundary == nil {
			if err := store.SetViewer(ctx, tx, storeViewerOf(lazy.viewer)); err != nil {
				return ctx, model.Viewer{}, err
			}
			raw := &lazyViewer{caller: lazy.caller, viewer: lazy.viewer, held: true}
			return withReadViewer(ctx, raw), raw.viewer, nil
		}
		return ctx, lazy.viewer, nil
	}
	read, err := lazy.resolve(ctx, q)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	fresh := &lazyViewer{caller: lazy.caller, viewer: read, shared: lazy.shared, latest: lazy.latest}
	if transaction && boundary == nil {
		if err := store.SetViewer(ctx, tx, storeViewerOf(fresh.viewer)); err != nil {
			return ctx, model.Viewer{}, err
		}
	}
	fresh.recordLatest()
	return withReadViewer(ctx, fresh), read, nil
}

type requestViewerKey struct{}

type lazyViewer struct {
	snapshot bool
	caller   model.Actor
	held     bool
	shared   *sharedAccess
	once     sync.Once
	read     atomic.Bool
	viewer   model.Viewer
	err      error
	hold     atomic.Pointer[model.Viewer]
	listed   atomic.Pointer[string]
	latest   *atomic.Pointer[model.Viewer]
	epoch    <-chan struct{}
	renews   bool
	renewed  atomic.Pointer[lazyViewer]

	prepared, preparedHold atomic.Pointer[store.PreparedViewer]
}

// requestViewerIn is the viewer that ctx carries, in the last form that the request read (renewViewer).
func requestViewerIn(ctx context.Context) (*lazyViewer, bool) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if carried {
		if renewed := lazy.renewed.Load(); renewed != nil {
			lazy = renewed
		}
	}
	return lazy, carried
}

func storeViewerOf(viewer model.Viewer) store.Viewer {
	return store.Viewer{
		Sees: viewer.Sees, EveryProject: viewer.EveryProject, Person: viewer.Person, Session: viewer.Session,
		HeldTo: viewer.HeldTo, Open: viewer.Open,
	}
}

func (v *lazyViewer) recordLatest() {
	if v.latest != nil {
		v.latest.Store(&v.viewer)
	}
}

func recordAnswerViewer(ctx context.Context, viewer model.Viewer) {
	if gate, carried := requestViewerIn(ctx); carried && gate.latest != nil {
		gate.latest.Store(&viewer)
	}
}

func (v *lazyViewer) hidesNothing() bool {
	if v.latest != nil {
		if latest := v.latest.Load(); latest != nil {
			return access.SeesEveryRow(*latest)
		}
	}
	return v.read.Load() && v.err == nil && access.SeesEveryRow(v.viewer)
}

func withAnswerViewer(ctx context.Context) context.Context {
	gate, carried := requestViewerIn(ctx)
	if !carried || gate.latest == nil {
		return ctx
	}
	latest := gate.latest.Load()
	if latest == nil {
		return ctx
	}
	judge := &lazyViewer{caller: gate.caller, viewer: *latest}
	if listed := gate.listed.Load(); listed != nil {
		holdListed(judge, judge.viewer, *listed)
	}
	return withReadViewer(ctx, judge)
}

func (v *lazyViewer) forStore() (*store.PreparedViewer, error) {
	return v.prepareForStore(false)
}

func (v *lazyViewer) prepareForStore(write bool) (*store.PreparedViewer, error) {
	viewer, kept := v.viewer, &v.prepared
	if write {
		if hold := v.hold.Load(); hold != nil {
			viewer, kept = *hold, &v.preparedHold
		}
	}
	if prepared := kept.Load(); prepared != nil {
		return prepared, nil
	}
	if viewer.All {
		return nil, errServerViewerOnRequest
	}
	prepared, err := store.Prepare(storeViewerOf(viewer))
	if err == nil {
		kept.Store(prepared)
	}
	return prepared, err
}

var errNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

var errServerViewerOnRequest = errors.New("api: a statement of the server's own viewer was sent on the request store: send it on the system store")

var errViewerCallerMismatch = errors.New("api: the caller's projects were read on a request that carries another caller's")

func withRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	if caller.Act != nil && goingMutation(ctx) != nil {
		caller = goingVisibilityActor(caller)
	}
	if carried, ok := requestViewerIn(ctx); ok {
		if access.ResolvesAlike(carried.caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &lazyViewer{caller: caller, err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, requestViewerKey{}, &lazyViewer{caller: caller, latest: new(atomic.Pointer[model.Viewer])})
}

// sharedAccess is the access that readers of one answer have in common. A read for the answer is made as one of them.
type sharedAccess struct {
	model.Viewer
	short atomic.Bool
}

// isShort says that the reader had lost some of the shared access when the answer was read.
func (a *sharedAccess) isShort() bool { return a != nil && a.short.Load() }

var errSharedReaderChanged = errors.New("api: the reader of a shared answer is no longer the one that it is shared with")

// resolve reads the caller's present access, less what the shared access does not hold.
func (v *lazyViewer) resolve(ctx context.Context, q store.Queryer) (model.Viewer, error) {
	read, err := access.Resolve(asof.WithoutCut(ctx), q, v.caller)
	if err != nil || v.shared == nil {
		return read, err
	}
	shared := v.shared.Viewer
	if read.Person != shared.Person || read.Session != shared.Session || read.HeldTo != shared.HeldTo {
		return model.Viewer{}, errSharedReaderChanged
	}
	read.Sees = slices.DeleteFunc(slices.Clone(read.Sees), func(project string) bool { return !slices.Contains(shared.Sees, project) })
	if len(read.Sees) < len(shared.Sees) || shared.Open && !read.Open || read.Restricted && !shared.Restricted {
		v.shared.short.Store(true)
	}
	read.EveryProject = read.EveryProject && shared.EveryProject
	read.Open = read.Open && shared.Open
	read.Restricted = read.Restricted || shared.Restricted
	read.AnyPrivate = read.AnyPrivate || shared.AnyPrivate
	return read, nil
}

func withHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &lazyViewer{viewer: viewer, held: true})
}

func withWriteViewer(ctx context.Context) context.Context {
	if lazy, carried := requestViewerIn(ctx); carried {
		if hold := lazy.hold.Load(); hold != nil {
			return withReadViewer(ctx, &lazyViewer{caller: lazy.caller, viewer: *hold, held: true})
		}
	}
	return ctx
}

func asServer(ctx context.Context) context.Context {
	return withHeldViewer(ctx, *model.ServerViewer)
}

func withReadViewer(ctx context.Context, held *lazyViewer) context.Context {
	held.once.Do(func() { held.read.Store(true) })
	return context.WithValue(ctx, requestViewerKey{}, held)
}

func requestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	if ctx := withRequestViewer(r.Context(), caller); ctx != r.Context() {
		return r.WithContext(ctx)
	}
	return r
}

func (s *server) requestViewer(ctx context.Context) (model.Viewer, error) {
	lazy, carried := requestViewerIn(ctx)
	if !carried {
		return model.Viewer{}, errNoRequestViewer
	}
	return s.readViewer(ctx, lazy)
}

func (s *server) readViewer(ctx context.Context, lazy *lazyViewer) (model.Viewer, error) {
	lazy.once.Do(func() {
		lazy.epoch = s.socketAccess.Epoch()
		lazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)
		lazy.read.Store(true)
	})
	return lazy.viewer, lazy.err
}

// renewWithBody has a write read its caller's access again where it changed after the gates in front of the body: at the
// body's end, since a body can take minutes to arrive, and before each statement and transaction (storeViewer). A read
// keeps one access for its whole answer.
func (s *server) renewWithBody(r *http.Request) *http.Request {
	lazy, carried := r.Context().Value(requestViewerKey{}).(*lazyViewer)
	if !carried || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return r
	}
	lazy.renews = true
	if r.Body == nil || r.Body == http.NoBody {
		return r
	}
	ctx := r.Context()
	r = r.WithContext(ctx)
	r.Body = &endingBody{ReadCloser: r.Body, ended: func() { s.renewViewer(ctx) }}
	return r
}

type endingBody struct {
	io.ReadCloser
	ended func()
}

func (b *endingBody) Read(into []byte) (int, error) {
	read, err := b.ReadCloser.Read(into)
	if errors.Is(err, io.EOF) {
		b.ended()
	}
	return read, err
}

// renewViewer replaces the viewer of a write, with all that is derived from it, where the access epoch that it was read
// in has ended. While nothing is restricted, and while no access changes, it sends no statement. The caller holds no
// connection.
func (s *server) renewViewer(ctx context.Context) {
	first, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried || !first.renews {
		return
	}
	lazy, _ := requestViewerIn(ctx)
	if !lazy.read.Load() || lazy.err != nil || s.nothingRestricted() || !epochEnded(lazy.epoch) {
		return
	}
	fresh := &lazyViewer{caller: lazy.caller, latest: lazy.latest}
	viewer, err := s.readViewer(ctx, fresh)
	if listed := lazy.listed.Load(); listed != nil && err == nil {
		holdListed(fresh, viewer, *listed)
	}
	if fresh.latest != nil {
		fresh.latest.Store(nil)
	}
	first.renewed.Store(fresh)
}

func (s *server) currentViewer(ctx context.Context) (model.Viewer, error) {
	if _, err := s.requestViewer(ctx); err != nil {
		return model.Viewer{}, err
	}
	return viewerFrom(ctx), nil
}

func (s *server) storeViewer(ctx context.Context) (*store.PreparedViewer, error) {
	lazy, carried := requestViewerIn(ctx)
	if !carried {
		return noViewer, nil
	}
	if _, err := s.requestViewer(ctx); err != nil {
		return nil, err
	}
	s.renewViewer(ctx)
	if lazy, _ = requestViewerIn(ctx); lazy.err != nil {
		return nil, lazy.err
	}
	// Only a write by a credential that lists a project holds one (holdToSight), and what it reads
	// outside a transaction is judged by that list as its transaction is.
	return lazy.prepareForStore(true)
}

func (s *server) transactionViewer(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
	lazy, carried := requestViewerIn(ctx)
	if options.IsoLevel != pgx.RepeatableRead && options.IsoLevel != pgx.Serializable {
		if !carried {
			return ctx, noViewer, nil
		}
		if _, err := s.requestViewer(ctx); err != nil {
			return ctx, nil, err
		}
		write := (options.IsoLevel == "" || options.IsoLevel == pgx.ReadCommitted) && options.AccessMode != pgx.ReadOnly
		prepared, err := lazy.prepareForStore(write)
		return ctx, prepared, err
	}
	if !carried {
		return ctx, nil, errNoRequestViewer
	}
	if lazy.read.Load() && lazy.err != nil {
		return ctx, nil, lazy.err
	}
	var read model.Viewer
	if lazy.held {
		read = lazy.viewer
	} else {
		work := store.TransactionViewerWorkContext(ctx)
		started := time.Now()
		var err error
		read, err = lazy.resolve(work, tx)
		accesslog.TimingOf(ctx).AddAccessCheck(time.Since(started))
		if err != nil {
			return ctx, nil, err
		}
		if read.SessionTuplesMarked {
			deadline := time.Now().Add(serverTransactionBound)
			if !s.knownPublic(asof.WithoutCut(work), tx) {
				return ctx, nil, &store.TransactionViewerRestartError{
					Deadline: deadline, Expired: sessionTuplesTimeout(),
					AfterRollback: func(ctx context.Context) error {
						return s.drainSessionTuples(ctx, read.Session)
					},
				}
			}
		}
		if lazy.read.Load() {
			if err := refuseChangedGrants(ctx, lazy.viewer, read); err != nil {
				return ctx, nil, err
			}
		}
	}
	fresh := &lazyViewer{caller: lazy.caller, viewer: read, shared: lazy.shared, held: lazy.held, snapshot: true, latest: lazy.latest}
	fresh.recordLatest()
	prepared, err := fresh.forStore()
	return withReadViewer(ctx, fresh), prepared, err
}

var noViewer, _ = store.Prepare(store.Viewer{})

type viewerResolverKey struct{}

func (s *server) requestContext(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, viewerResolverKey{}, func(ctx context.Context) { _, _ = s.requestViewer(ctx) })
	ctx = store.WithViewerSource(poolguard.WithTransactionTracking(ctx), s.storeViewer)
	return store.WithTransactionViewerSource(ctx, s.transactionViewer)
}

func (s *server) viewRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller, _, admitted := admittedCallerOf(r); admitted && caller.Credential != nil {
			r = s.renewWithBody(requestWithViewer(r, caller))
		}
		next(w, r)
	}
}

func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, _ := admittedCallerOf(r)
	return actor
}

var everyReader = model.Actor{}
