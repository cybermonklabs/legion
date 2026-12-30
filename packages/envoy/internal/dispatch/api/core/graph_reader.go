package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

func (s *Server) ActingReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return actor, true
}

func (s *Server) ActingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := s.ViewerAt(r.Context(), actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return actor, viewer, true
}

func (s *Server) ReadsProjectOf(w http.ResponseWriter, r *http.Request, resolve ProjectResolver, missing error) bool {
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return false
	}
	project, _, _, err := resolve(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return false
	}
	if project == "" || !viewer.Reads(project) {
		s.WriteHandlerError(w, r, missing)
		return false
	}
	return true
}

func (s *Server) CallerViewer(r *http.Request) (model.Viewer, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Viewer{}, ErrNoAdmittedCaller
	}
	return s.ViewerAt(r.Context(), caller)
}

func (s *Server) RequestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return nil, ErrNoAdmittedCaller
	}
	return access.CredentialArgument(caller)
}

func (s *Server) ViewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return access.Resolve(asof.WithoutCut(ctx), s.Deps.System.Pool, caller)
}

func (s *Server) ViewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return s.RequestViewer(WithRequestViewer(ctx, caller))
}

func (s *Server) GraphReader(ctx context.Context, caller model.Actor) (model.Actor, error) {
	ctx = WithRequestViewer(ctx, caller)
	if _, err := s.RequestViewer(ctx); err != nil {
		return model.Actor{}, err
	}
	viewer := ViewerFrom(ctx)
	caller.Viewer = &viewer
	return caller, nil
}

func SnapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	lazy, ok := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !ok {
		return ctx, model.Viewer{}, ErrNoRequestViewer
	}
	if lazy.Read.Load() && lazy.Err != nil {
		return ctx, model.Viewer{}, lazy.Err
	}
	tx, transaction := q.(pgx.Tx)
	var boundary context.Context
	if transaction {
		boundary = store.TransactionContext(tx)
	}
	if boundary != nil {
		if fresh, carried := boundary.Value(RequestViewerKey{}).(*LazyViewer); carried && fresh.snapshot {
			if !access.ResolvesAlike(lazy.Caller, fresh.Caller) {
				return ctx, model.Viewer{}, errViewerCallerMismatch
			}
			return withReadViewer(ctx, fresh), fresh.Viewer, nil
		}
	}
	if lazy.held {
		if transaction && boundary == nil {
			if err := store.SetViewer(ctx, tx, storeViewerOf(lazy.Viewer)); err != nil {
				return ctx, model.Viewer{}, err
			}
			raw := &LazyViewer{Caller: lazy.Caller, Viewer: lazy.Viewer, held: true}
			return withReadViewer(ctx, raw), raw.Viewer, nil
		}
		return ctx, lazy.Viewer, nil
	}
	read, err := access.Resolve(asof.WithoutCut(ctx), q, lazy.Caller)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	fresh := &LazyViewer{Caller: lazy.Caller, Viewer: read, latest: lazy.latest}
	if transaction && boundary == nil {
		if err := store.SetViewer(ctx, tx, storeViewerOf(fresh.Viewer)); err != nil {
			return ctx, model.Viewer{}, err
		}
	}
	fresh.recordLatest()
	return withReadViewer(ctx, fresh), read, nil
}

type RequestViewerKey struct{}

type LazyViewer struct {
	snapshot bool
	Caller   model.Actor `json:"-" dispatch:"private"`
	held     bool
	once     sync.Once
	Read     atomic.Bool  `json:"-" dispatch:"private"`
	Viewer   model.Viewer `json:"-" dispatch:"private"`
	Err      error        `json:"-" dispatch:"private"`
	hold     atomic.Pointer[model.Viewer]
	listed   atomic.Pointer[string]
	latest   *atomic.Pointer[model.Viewer]

	prepared, preparedHold atomic.Pointer[store.PreparedViewer]
}

func storeViewerOf(viewer model.Viewer) store.Viewer {
	return store.Viewer{
		Sees: viewer.Sees, EveryProject: viewer.EveryProject, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	}
}

func (v *LazyViewer) recordLatest() {
	if v.latest != nil {
		v.latest.Store(&v.Viewer)
	}
}

// RecordAnswerViewer has the answer of ctx's request judged by viewer, for a read that resolved its viewer outside the
// request's transactions.
func RecordAnswerViewer(ctx context.Context, viewer model.Viewer) {
	if gate, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer); carried && gate.latest != nil {
		gate.latest.Store(&viewer)
	}
}

func (v *LazyViewer) hidesNothing() bool {
	if v.latest != nil {
		if latest := v.latest.Load(); latest != nil {
			return access.SeesEveryRow(*latest)
		}
	}
	return v.Read.Load() && v.Err == nil && access.SeesEveryRow(v.Viewer)
}

func withAnswerViewer(ctx context.Context) context.Context {
	gate, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !carried || gate.latest == nil {
		return ctx
	}
	latest := gate.latest.Load()
	if latest == nil {
		return ctx
	}
	judge := &LazyViewer{Caller: gate.Caller, Viewer: *latest}
	if listed := gate.listed.Load(); listed != nil {
		HoldListed(judge, judge.Viewer, *listed)
	}
	return withReadViewer(ctx, judge)
}

func (v *LazyViewer) prepareForStore(write bool) (*store.PreparedViewer, error) {
	viewer, kept := v.Viewer, &v.prepared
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

var ErrNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

var errServerViewerOnRequest = errors.New("api: a statement of the server's own viewer was sent on the request store: send it on the system store")

var errViewerCallerMismatch = errors.New("api: the caller's projects were read on a request that carries another caller's")

func WithRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	if carried, ok := ctx.Value(RequestViewerKey{}).(*LazyViewer); ok {
		if access.ResolvesAlike(carried.Caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &LazyViewer{Caller: caller, Err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, RequestViewerKey{}, &LazyViewer{Caller: caller, latest: new(atomic.Pointer[model.Viewer])})
}

func WithHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &LazyViewer{Viewer: viewer, held: true})
}

// WithWriteViewer holds a write's reads to what its credential's listed project adds to the caller's sight.
func WithWriteViewer(ctx context.Context) context.Context {
	if lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer); carried {
		if hold := lazy.hold.Load(); hold != nil {
			return withReadViewer(ctx, &LazyViewer{Caller: lazy.Caller, Viewer: *hold, held: true})
		}
	}
	return ctx
}

func AsServer(ctx context.Context) context.Context {
	return WithHeldViewer(ctx, *model.ServerViewer)
}

func WithStepViewer(ctx context.Context, caller model.Actor, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &LazyViewer{Caller: caller, Viewer: viewer, held: true})
}

func withReadViewer(ctx context.Context, held *LazyViewer) context.Context {
	held.once.Do(func() { held.Read.Store(true) })
	return context.WithValue(ctx, RequestViewerKey{}, held)
}

func RequestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	if ctx := WithRequestViewer(r.Context(), caller); ctx != r.Context() {
		return r.WithContext(ctx)
	}
	return r
}

func (s *Server) RequestViewer(ctx context.Context) (model.Viewer, error) {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !carried {
		return model.Viewer{}, ErrNoRequestViewer
	}
	lazy.once.Do(func() {
		lazy.Viewer, lazy.Err = s.ViewerOf(ctx, lazy.Caller)
		lazy.Read.Store(true)
	})
	return lazy.Viewer, lazy.Err
}

func (s *Server) storeViewer(ctx context.Context) (*store.PreparedViewer, error) {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !carried {
		return noViewer, nil
	}
	if _, err := s.RequestViewer(ctx); err != nil {
		return nil, err
	}
	return lazy.prepareForStore(ctx.Value(admittedReadsKey{}) != nil)
}

type admittedReadsKey struct{}

func WithAdmittedReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, admittedReadsKey{}, true)
}

func (s *Server) TransactionViewer(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if options.IsoLevel != pgx.RepeatableRead && options.IsoLevel != pgx.Serializable {
		if !carried {
			return ctx, noViewer, nil
		}
		if _, err := s.RequestViewer(ctx); err != nil {
			return ctx, nil, err
		}
		write := (options.IsoLevel == "" || options.IsoLevel == pgx.ReadCommitted) && options.AccessMode != pgx.ReadOnly
		prepared, err := lazy.prepareForStore(write)
		return ctx, prepared, err
	}
	if !carried {
		return ctx, nil, ErrNoRequestViewer
	}
	if lazy.Read.Load() && lazy.Err != nil {
		return ctx, nil, lazy.Err
	}
	var read model.Viewer
	if lazy.held {
		read = lazy.Viewer
	} else {
		started := time.Now()
		var err error
		read, err = access.Resolve(asof.WithoutCut(ctx), tx, lazy.Caller)
		accesslog.TimingOf(ctx).AddAccessCheck(time.Since(started))
		if err != nil {
			return ctx, nil, err
		}
		if lazy.Read.Load() {
			if err := refuseChangedGrants(ctx, lazy.Viewer, read); err != nil {
				return ctx, nil, err
			}
		}
	}
	fresh := &LazyViewer{Caller: lazy.Caller, Viewer: read, held: lazy.held, snapshot: true, latest: lazy.latest}
	fresh.recordLatest()
	prepared, err := fresh.prepareForStore(false)
	return withReadViewer(ctx, fresh), prepared, err
}

var noViewer, _ = store.Prepare(store.Viewer{})

type viewerResolverKey struct{}

func (s *Server) RequestContext(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, viewerResolverKey{}, func(ctx context.Context) { _, _ = s.RequestViewer(ctx) })
	ctx = store.WithViewerSource(poolguard.WithTransactionTracking(ctx), s.storeViewer)
	return store.WithTransactionViewerSource(ctx, s.TransactionViewer)
}

func (s *Server) RequestReader(r *http.Request) model.Actor {
	actor, _, _ := AdmittedCallerOf(r)
	return actor
}

var EveryReader = model.Actor{}
