package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingResponseKey struct{}

type goingResponse struct {
	http.ResponseWriter
	request *http.Request
	server  *server
	tx      pgx.Tx
	before  func() error
	denied  bool
	stopped bool
	targets []releasedWorkerSource
}

func (s *server) serveGoingResponse(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := &goingResponse{ResponseWriter: w, server: s}
		out.request = r.WithContext(context.WithValue(r.Context(), goingResponseKey{}, out))
		defer func() {
			if out.tx != nil {
				_ = out.tx.Rollback(r.Context())
			}
		}()
		handler(out, out.request)
		if out.tx != nil {
			_ = http.NewResponseController(w).Flush()
		}
	}
}

func (out *goingResponse) Unwrap() http.ResponseWriter { return out.ResponseWriter }

func (out *goingResponse) WriteHeader(status int) {
	if status >= 200 && out.before != nil {
		check := out.before
		out.before = nil
		if status < 300 || status == http.StatusNotModified {
			if err := check(); err != nil {
				out.denied = true
				for _, name := range []string{"Content-Type", "Content-Length", "Content-Encoding", "ETag", "Preference-Applied", contracts.IdempotencyReplayedHeader} {
					out.Header().Del(name)
				}
				out.server.writeGoingReadError(out.ResponseWriter, out.request, err)
				return
			}
		}
	}
	out.ResponseWriter.WriteHeader(status)
}

func (out *goingResponse) Write(body []byte) (int, error) {
	if out.before != nil {
		out.WriteHeader(http.StatusOK)
	}
	if out.denied {
		return len(body), nil
	}
	return out.ResponseWriter.Write(body)
}

func goingResponseOf(r *http.Request) *goingResponse {
	out, _ := r.Context().Value(goingResponseKey{}).(*goingResponse)
	return out
}

func (s *server) holdGoingRun(r *http.Request, tx pgx.Tx, person model.Actor, id string, grant goingGrant) error {
	ctx := r.Context()
	if err := goingrun.HoldForRead(ctx, tx, id, model.CanonicalLogin(person.ID)); err != nil {
		return err
	}
	var targets []releasedWorkerSource
	if out := goingResponseOf(r); out != nil {
		targets = out.targets
	}
	if err := checkGoingInputs(ctx, tx, person, id, true, targets...); err != nil {
		return err
	}
	return s.releaseGoingReader(r, tx, grant)
}

func (s *server) releaseGoingReader(r *http.Request, tx pgx.Tx, grant goingGrant) error {
	if out := goingResponseOf(r); out != nil && r.Method == http.MethodGet {
		out.before = func() error { return s.holdGoingReader(r.Context(), tx, grant) }
		return nil
	}
	return s.holdGoingReader(r.Context(), tx, grant)
}

func (s *server) protectGoingWrite(r *http.Request, id string, actor model.Actor, grant goingGrant) {
	out := goingResponseOf(r)
	if out == nil {
		return
	}
	out.before = func() error {
		tx, err := s.deps.Store.Pool.Begin(out.request.Context())
		if err != nil {
			return err
		}
		out.tx = tx
		return s.holdGoingRun(out.request, tx, actor, id, grant)
	}
}

func finishGoingRead(r *http.Request, tx pgx.Tx) {
	if out := goingResponseOf(r); out != nil && r.Method == http.MethodGet {
		out.tx = tx
	} else {
		_ = tx.Rollback(r.Context())
	}
}

func (s *server) authorizeStoredGoingStop(w http.ResponseWriter, r *http.Request, body []byte) bool {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return false
	}
	if len(body) > 0 {
		var saved goingRunWithPlan
		if err := json.Unmarshal(body, &saved); err != nil || saved.ID != id {
			writeGoingRunNotFound(w, r)
			return false
		}
		if err := protectGoingPlan(r, saved.Plan); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
	}
	if err := s.checkGoingReplay(r, caller, id); err != nil {
		s.writeGoingReadError(w, r, err)
		return false
	}
	return true
}

func protectGoingPlan(r *http.Request, plan *goingplan.Plan) error {
	out := goingResponseOf(r)
	if out == nil || plan == nil {
		return nil
	}
	paths, err := goingPlanSources(plan)
	if err != nil {
		return err
	}
	for _, path := range paths {
		out.targets = append(out.targets, releasedWorkerSource{tool: agentwire.KindPlan, path: path})
	}
	return nil
}

func protectGoingReversal(ctx context.Context, keys []string) {
	out, _ := ctx.Value(goingResponseKey{}).(*goingResponse)
	if out != nil {
		for _, key := range keys {
			out.targets = append(out.targets, releasedWorkerSource{tool: agentwire.KindPlan, path: "/api/v2/issues/" + key})
		}
	}
}
