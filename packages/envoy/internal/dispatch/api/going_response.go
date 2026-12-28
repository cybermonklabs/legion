package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const goingSendLimit = 5 * time.Second

func beginGoingSend(w http.ResponseWriter) func() {
	control := http.NewResponseController(w)
	if err := control.SetWriteDeadline(time.Now().Add(goingSendLimit)); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			return func() {}
		}
		panic(http.ErrAbortHandler)
	}
	return func() { _ = control.SetWriteDeadline(time.Time{}) }
}

type goingResponseKey struct{}

type goingResponse struct {
	http.ResponseWriter
	request       *http.Request
	server        *server
	tx            pgx.Tx
	before        func() error
	resetDeadline func()
	denied        bool
	stopped       bool
	targets       []releasedWorkerSource
	documents     []goingDocumentTarget
}

func (s *server) serveGoingResponse(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := &goingResponse{ResponseWriter: w, server: s}
		out.request = r.WithContext(context.WithValue(r.Context(), goingResponseKey{}, out))
		defer func() {
			if out.tx != nil {
				_ = out.tx.Rollback(r.Context())
			}
			if out.resetDeadline != nil {
				out.resetDeadline()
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
	if status < 200 {
		out.ResponseWriter.WriteHeader(status)
		return
	}
	if out.resetDeadline != nil {
		return
	}
	var err error
	if out.before != nil {
		check := out.before
		out.before = nil
		if status < 300 || status == http.StatusNotModified {
			err = check()
		}
	}
	out.resetDeadline = beginGoingSend(out.ResponseWriter)
	if err != nil {
		out.denied = true
		for _, name := range []string{"Content-Type", "Content-Length", "Content-Encoding", "ETag", "Preference-Applied", contracts.IdempotencyReplayedHeader, goingHistoryRevision} {
			out.Header().Del(name)
		}
		out.server.writeGoingReadError(out.ResponseWriter, out.request, err)
		return
	}
	out.ResponseWriter.WriteHeader(status)
}

func (out *goingResponse) Write(body []byte) (int, error) {
	if out.resetDeadline == nil {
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

type goingDocumentTarget struct {
	issue, artifact string
}

func (out *goingResponse) holdDocuments(ctx context.Context, tx pgx.Tx) error {
	if len(out.documents) == 0 {
		return nil
	}
	owners := make([]store.Owner, len(out.documents))
	issues := make([]string, len(out.documents))
	artifacts := make([]string, len(out.documents))
	for i, target := range out.documents {
		owners[i] = store.IssueOwner(target.issue)
		issues[i], artifacts[i] = target.issue, target.artifact
	}
	if err := store.LockOwnersShared(ctx, tx, owners...); err != nil {
		return err
	}
	var one int
	return tx.QueryRow(ctx, `select 1 where not exists (
		select from unnest($1::text[], $2::text[]) as wanted(issue, artifact)
		left join artifacts a on a.id = wanted.artifact::uuid and a.issue_key = wanted.issue and a.kind = 'doc'
		where a.id is null or exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		or exists (select from artifact_retirements r where r.artifact_id = a.id)
	)`, issues, artifacts).Scan(&one)
}

func (s *server) holdGoingRun(r *http.Request, tx pgx.Tx, person model.Actor, id string, grant goingGrant) error {
	ctx := r.Context()
	if err := goingrun.HoldForRead(ctx, tx, id, model.CanonicalLogin(person.ID)); err != nil {
		return err
	}
	var targets []releasedWorkerSource
	if out := goingResponseOf(r); out != nil {
		if err := out.holdDocuments(ctx, tx); err != nil {
			return err
		}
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
	for _, row := range plan.Rows {
		if row.Class == goingtools.DocumentEdit || row.Class == goingtools.DocumentReview {
			out.documents = append(out.documents, goingDocumentTarget{issue: row.Issue, artifact: row.Item})
		}
	}
	for _, path := range paths {
		out.targets = append(out.targets, releasedWorkerSource{tool: agentwire.KindPlan, path: path})
	}
	return nil
}

func protectGoingEffect(ctx context.Context, effect *goingplan.Effect) {
	out, _ := ctx.Value(goingResponseKey{}).(*goingResponse)
	if out == nil {
		return
	}
	if effect.Kind == "answer" {
		out.targets = append(out.targets, releasedWorkerSource{tool: agentwire.KindPlan, path: "/api/v2/asks/" + effect.Item})
	}
	if effect.Kind == "document" || effect.Kind == "suggestion" || effect.Kind == "review" {
		out.documents = append(out.documents, goingDocumentTarget{issue: effect.Item, artifact: effect.Artifact})
	}
}

func protectGoingReversal(ctx context.Context, keys []string) {
	out, _ := ctx.Value(goingResponseKey{}).(*goingResponse)
	if out != nil {
		for _, key := range keys {
			out.targets = append(out.targets, releasedWorkerSource{tool: agentwire.KindPlan, path: "/api/v2/issues/" + key})
		}
	}
}
