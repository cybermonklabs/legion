package api

import (
	"context"
	"errors"
	"fmt"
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
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

func (s *server) actingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
	r = s.withResolvedCaller(r)
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return model.Viewer{}, err
	}
	return s.viewerAt(r.Context(), caller)
}

func (s *server) requestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return nil, err
	}
	return access.CredentialArgument(caller)
}

func (s *server) viewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	ctx = asof.WithoutCut(ctx)
	viewer, err := access.Resolve(ctx, s.deps.System.Pool, caller)
	if err != nil || !viewer.SessionTuplesMarked {
		return viewer, err
	}
	ctx, cancel := boundedTransaction(ctx)
	defer cancel()
	if !s.knownPublic(ctx, s.deps.System.Pool) {
		if err := s.drainSessionTuples(ctx, viewer.Session); err != nil {
			return model.Viewer{}, err
		}
	}
	return viewer, nil
}

func (s *server) viewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return s.requestViewer(withRequestViewer(ctx, caller))
}

func snapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	lazy, ok := ctx.Value(requestViewerKey{}).(*lazyViewer)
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
		if fresh, carried := boundary.Value(requestViewerKey{}).(*lazyViewer); carried && fresh.snapshot {
			if !access.ResolvesAlike(lazy.caller, fresh.caller) {
				return ctx, model.Viewer{}, errViewerCallerMismatch
			}
			return withReadViewer(ctx, fresh), fresh.viewer, nil
		}
	}
	if lazy.held {
		if transaction && boundary == nil {
			if err := store.SetViewer(ctx, tx, lazy.storeViewer()); err != nil {
				return ctx, model.Viewer{}, err
			}
			raw := &lazyViewer{caller: lazy.caller, viewer: lazy.viewer, held: true}
			return withReadViewer(ctx, raw), raw.viewer, nil
		}
		return ctx, lazy.viewer, nil
	}
	read, err := access.Resolve(asof.WithoutCut(ctx), q, lazy.caller)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	fresh := &lazyViewer{caller: lazy.caller, viewer: read, latest: lazy.latest}
	if transaction && boundary == nil {
		if err := store.SetViewer(ctx, tx, fresh.storeViewer()); err != nil {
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
	once     sync.Once
	read     atomic.Bool
	viewer   model.Viewer
	err      error
	hold     atomic.Pointer[model.Viewer]
	listed   atomic.Pointer[string]
	// latest is the viewer of the last snapshot that the request opened. Each viewer that the request resolves for its
	// own caller shares it. A held viewer, and one of another caller, has none.
	latest *atomic.Pointer[model.Viewer]

	prepared, preparedHold atomic.Pointer[store.PreparedViewer]
}

func (v *lazyViewer) storeViewer() store.Viewer {
	return store.Viewer{
		Sees: v.viewer.Sees, Person: v.viewer.Person, Session: v.viewer.Session,
		HeldTo: v.viewer.HeldTo, Open: v.viewer.Open,
	}
}

func (v *lazyViewer) recordLatest() {
	if v.latest != nil {
		v.latest.Store(&v.viewer)
	}
}

// hidesNothing reports whether the finished answer can hold nothing that its reader may not see.
func (v *lazyViewer) hidesNothing() bool {
	if v.latest != nil {
		if latest := v.latest.Load(); latest != nil {
			return viewerSeesEveryRow(*latest)
		}
	}
	return v.read.Load() && v.err == nil && viewerSeesEveryRow(v.viewer)
}

// withAnswerViewer gives ctx the viewer that judges the finished answer. Where the request opened a snapshot, that is the
// viewer of the last one and not the gate's, since the rows came from there: a session of a project that the caller lost
// since the gate stays hidden, and one of a project that they gained may appear. The project that the gate listed for a
// write stays.
func withAnswerViewer(ctx context.Context) context.Context {
	gate, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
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
	prepared, err := store.Prepare(store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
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
	if carried, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok {
		if access.ResolvesAlike(carried.caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &lazyViewer{caller: caller, err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, requestViewerKey{}, &lazyViewer{caller: caller, latest: new(atomic.Pointer[model.Viewer])})
}

func withHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &lazyViewer{viewer: viewer, held: true})
}

// withWriteViewer gives ctx the viewer that a write's own transaction runs under (prepareForStore),
// for what the write reads before that transaction and compares inside it.
func withWriteViewer(ctx context.Context) context.Context {
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
		if hold := lazy.hold.Load(); hold != nil {
			return withReadViewer(ctx, &lazyViewer{caller: lazy.caller, viewer: *hold, held: true})
		}
	}
	return ctx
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
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return model.Viewer{}, errNoRequestViewer
	}
	lazy.once.Do(func() {
		lazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)
		lazy.read.Store(true)
	})
	return lazy.viewer, lazy.err
}

func (s *server) storeViewer(ctx context.Context) (*store.PreparedViewer, error) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return noViewer, nil
	}
	if _, err := s.requestViewer(ctx); err != nil {
		return nil, err
	}
	return lazy.forStore()
}

func (s *server) transactionViewer(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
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
		read, err = access.Resolve(asof.WithoutCut(work), tx, lazy.caller)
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
	}
	fresh := &lazyViewer{caller: lazy.caller, viewer: read, held: lazy.held, snapshot: true, latest: lazy.latest}
	fresh.recordLatest()
	prepared, err := fresh.forStore()
	return withReadViewer(ctx, fresh), prepared, err
}

var noViewer, _ = store.Prepare(store.Viewer{})

func (s *server) requestContext(ctx context.Context) context.Context {
	ctx = store.WithViewerSource(poolguard.WithTransactionTracking(ctx), s.storeViewer)
	return store.WithTransactionViewerSource(ctx, s.transactionViewer)
}

func (s *server) viewRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
			r = s.withResolvedCaller(r)
		}
		if caller, _, err := s.optionalActor(r); err == nil && caller.Credential != nil {
			r = requestWithViewer(r, caller)
		}
		next(w, r)
	}
}

func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}
	}
	return actor
}

var everyReader = model.Actor{}
