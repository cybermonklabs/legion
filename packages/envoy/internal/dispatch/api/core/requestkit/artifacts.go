package requestkit

import (
	"context"

	"errors"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RefuseUploadToAClosedIssue answers an upload to an issue that is closed, or missing, with the
// answers. A request whose run WithinGoingRun refused and left to its key (GoingRunRefused) goes on
func (s *Server) RefuseUploadToAClosedIssue(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		if _, refused := r.Context().Value(GoingRunRefusedKey{}).(GoingRunRefused); refused {
			handler(w, r)
			return
		}
		requestKey, keyed, err := core.RequestKeyHeader(r)
		if keyed && err != nil {
			handler(w, r)
			return
		}
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		pool, err := s.ReadyPool()
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		readable, refusal := s.closedOwnerRefusal(r.Context(), pool, func(ctx context.Context) (model.Viewer, error) { return s.ViewerAt(ctx, actor) }, &mounted, r)
		if refusal == nil && !readable {
			refusal = pgx.ErrNoRows
		}
		if refusal == nil {
			handler(w, r)
			return
		}
		if core.RequestAPIVersion(r) == core.ApiV2 && errors.Is(refusal, pgx.ErrNoRows) {
			key, _ := uploadedIssue(r.Context(), r)
			refusal = core.Errorf(apicode.IssueNotFound, "no issue %s", key)
		}
		var ownerRefusal *apicode.Refused
		if keyed && errors.As(refusal, &ownerRefusal) && refusedStatus(ownerRefusal, r) < http.StatusInternalServerError {
			invocation, err := ParseInvocation(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			login := core.RequestKeyLogin(actor, human)
			storageKey, found, err := s.ResolveInvocationKey(r.Context(), login, invocation, requestKey.Logical)
			if err != nil {
				requestKey.Echo(w)
				s.WriteHandlerError(w, r, err)
				return
			}
			answers, failed := false, false
			if found {
				answers, failed = s.LookUpRequestKeyAnswers(r.Context(), w, r, login, storageKey, requestKey)
			}
			if failed {
				return
			}
			if answers {
				handler(w, r)
				return
			}
		}
		s.WriteHandlerError(w, r, refusal)
	}
}

func (s *Server) closedOwnerRefusal(ctx context.Context, q core.Queryer, viewer func(context.Context) (model.Viewer, error), route *core.ApiRoute, path core.PathValues) (readable bool, err error) {
	key, ofIssue := uploadedIssue(ctx, path)
	if !route.RefusesClosedOwner || !ofIssue {
		return true, nil
	}
	project, _, err := core.IssueProject(asof.WithoutCut(ctx), q, key)
	if err != nil {
		return false, err
	}
	if project != "" {
		reads, err := viewer(ctx)
		if err != nil {
			return false, err
		}
		if !reads.Reads(project) {
			return false, nil
		}
	}
	_, open, err := core.OwnerStatus(ctx, core.IssueOwner(key), core.PooledOwnerRead(q), core.RefusesDeleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, core.RefuseClosed(open, core.RefusedWhenClosed)
}

func uploadedIssue(ctx context.Context, path core.PathValues) (key string, ofIssue bool) {
	if owner := routing.OwnerIn(ctx); owner != nil {
		return owner.ID, owner.Of == routing.ProjectPathIssue
	}
	return path.PathValue("key"), true
}

func VaryOnAsks(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", contracts.DispatchAsksHeader)
		handler(w, r)
	}
}
