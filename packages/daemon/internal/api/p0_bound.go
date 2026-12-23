package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ProjectP0BoundRequest is the controller's POST /legion/v1/project/p0-bound: its grant, the bound
// to set, either `bound`, a whole number from 1 to 2147483647, or `unbounded`, true for no bound,
// exactly one of the two, and why.
type ProjectP0BoundRequest struct {
	GrantID   string `json:"grantId"`
	Bound     *int   `json:"bound,omitempty"`
	Unbounded bool   `json:"unbounded,omitempty"`
	Reason    string `json:"reason"`
}

// ProjectP0BoundClearRequest is the controller's POST /legion/v1/project/p0-bound/clear: its grant
// and why.
type ProjectP0BoundClearRequest struct {
	GrantID string `json:"grantId"`
	Reason  string `json:"reason"`
}

// OperatorP0BoundRequest is the operator's POST /legion/v1/operator/project/p0-bound: the bound to
// set, `bound` or `unbounded` as the controller's request names it, and why.
type OperatorP0BoundRequest struct {
	Bound     *int   `json:"bound,omitempty"`
	Unbounded bool   `json:"unbounded,omitempty"`
	Reason    string `json:"reason"`
}

// OperatorP0BoundClearRequest is the operator's POST /legion/v1/operator/project/p0-bound/clear:
// why.
type OperatorP0BoundClearRequest struct {
	Reason string `json:"reason"`
}

// P0BoundView is the P0 bound as the state's `admission.p0Bound` and the P0 bound routes' answer
// carry it: `bound`, the bound in force, how many P0 issues may hold a slot at once, or null for
// none; `configured`, legion.yaml's admission_p0_bound, null where the file gives none, which is the
// bound in force while no live value stands, read at the daemon's boot (`daemon.startedAt`); and
// `live`, the value the controller or the operator set while the daemon runs and that stands, with
// who set it, when and why, absent where none was set or the newest change cleared it.
type P0BoundView struct {
	Bound      *int             `json:"bound"`
	Configured *int             `json:"configured"`
	Live       *P0BoundLiveView `json:"live,omitempty"`
}

// P0BoundLiveView is a P0 bound set while the daemon runs that stands: `bound`, the number it set,
// or null where it set none; `setBy`, who set it, a pause's actor view; `setAt`, when; and
// `reason`, why.
type P0BoundLiveView struct {
	Bound  *int           `json:"bound"`
	SetBy  PauseActorView `json:"setBy"`
	SetAt  time.Time      `json:"setAt"`
	Reason string         `json:"reason"`
}

const (
	invalidP0Bound        = "INVALID_P0_BOUND"
	p0BoundReasonRequired = "P0_BOUND_REASON_REQUIRED"
	p0BoundUnavailable    = "P0_BOUND_UNAVAILABLE"
)

const (
	p0BoundRoute              = "/legion/v1/project/p0-bound"
	p0BoundClearRoute         = "/legion/v1/project/p0-bound/clear"
	operatorP0BoundRoute      = "/legion/v1/operator/project/p0-bound"
	operatorP0BoundClearRoute = "/legion/v1/operator/project/p0-bound/clear"
)

func (s *server) projectP0Bound(w http.ResponseWriter, r *http.Request) {
	var req ProjectP0BoundRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if by, ok := s.controllerActor(w, r, req.GrantID, "a change of the P0 bound requires a controller grant"); ok {
		s.setP0Bound(w, r, AnswerP0Bound, p0BoundRoute, req.Bound, req.Unbounded, by, req.Reason)
	}
}

func (s *server) projectP0BoundClear(w http.ResponseWriter, r *http.Request) {
	var req ProjectP0BoundClearRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if by, ok := s.controllerActor(w, r, req.GrantID, "a change of the P0 bound requires a controller grant"); ok {
		s.changeP0Bound(w, r, AnswerP0Bound, p0BoundClearRoute,
			store.P0BoundChange{Mode: store.P0BoundCleared, By: by, Reason: req.Reason})
	}
}

func (s *server) operatorProjectP0Bound(w http.ResponseWriter, r *http.Request) {
	var req OperatorP0BoundRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	s.setP0Bound(w, r, answerUnparsed, operatorP0BoundRoute, req.Bound, req.Unbounded,
		store.PauseActor{Kind: store.PauseByOperator}, req.Reason)
}

func (s *server) operatorProjectP0BoundClear(w http.ResponseWriter, r *http.Request) {
	var req OperatorP0BoundClearRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	s.changeP0Bound(w, r, answerUnparsed, operatorP0BoundClearRoute,
		store.P0BoundChange{Mode: store.P0BoundCleared, By: store.PauseActor{Kind: store.PauseByOperator}, Reason: req.Reason})
}

func (s *server) setP0Bound(w http.ResponseWriter, r *http.Request, answer AnswerID, route string, bound *int, unbounded bool,
	by store.PauseActor, why string,
) {
	switch {
	case bound != nil && unbounded:
		s.writeFailure(w, r, http.StatusBadRequest, invalidP0Bound,
			"a set of the P0 bound names bound, "+store.P0BoundRange+", or unbounded, for no bound, and this one names both; nothing changed")
	case bound == nil && !unbounded:
		s.writeFailure(w, r, http.StatusBadRequest, invalidP0Bound,
			"a set of the P0 bound names bound, "+store.P0BoundRange+", or unbounded, for no bound, and this one names neither; a clear, which returns to legion.yaml's admission_p0_bound, is its own route; nothing changed")
	case unbounded:
		s.changeP0Bound(w, r, answer, route, store.P0BoundChange{Mode: store.P0BoundUnbounded, By: by, Reason: why})
	case !store.ValidP0Bound(*bound):
		s.writeFailure(w, r, http.StatusBadRequest, invalidP0Bound, fmt.Sprintf(
			"bound is how many P0 issues may hold a slot at once, %s, and %d is not; unbounded sets no bound; nothing changed", store.P0BoundRange, *bound))
	default:
		s.changeP0Bound(w, r, answer, route, store.P0BoundChange{Mode: store.P0BoundSet, Bound: *bound, By: by, Reason: why})
	}
}

func (s *server) changeP0Bound(w http.ResponseWriter, r *http.Request, answer AnswerID, route string, change store.P0BoundChange) {
	if strings.TrimSpace(change.Reason) == "" {
		s.writeFailure(w, r, http.StatusBadRequest, p0BoundReasonRequired,
			"a change of the P0 bound needs a reason: say in reason why the bound changes; nothing changed")
		return
	}
	if s.pool == nil || len(s.handlers) == 0 {
		s.writeFailure(w, r, http.StatusConflict, p0BoundUnavailable,
			"this daemon cannot change its P0 bound: it runs no workflow (legion.yaml names no dispatch_url), so it admits nothing; nothing changed")
		return
	}
	change.At = s.now().UTC()
	if _, err := s.apply(r.Context(), "api", requestFactID(route), intake.P0BoundChanged{Change: change}); err != nil {
		s.logRequestFailure(r, err, "api: the change of the P0 bound failed", "mode", string(change.Mode), "bound", change.Bound,
			"by", string(change.By.Kind), "by_session", change.By.Session)
		s.writeFailure(w, r, http.StatusInternalServerError, "P0_BOUND_FAILED", "the change of the P0 bound failed: "+err.Error())
		return
	}
	var view P0BoundView
	if err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = P0BoundStateTx(ctx, tx, s.dispatchProject, s.p0BoundConfigured)
		return err
	}); err != nil {
		s.logRequestFailure(r, err, "api: read the P0 bound after its change")
		s.writeFailure(w, r, http.StatusInternalServerError, "P0_BOUND_FAILED",
			"the change of the P0 bound was applied, and reading the bound back failed: "+err.Error())
		return
	}
	s.writeAnswer(w, r, answer, http.StatusOK, view)
}

// P0BoundStateTx is, through tx, the state's `admission.p0Bound` and a P0 bound route's answer:
// the bound in force, legion.yaml's, and the live value that stands, where one does. configured is
// legion.yaml's admission_p0_bound, nil where the file gives none, and project the Dispatch key.
// The bound in force is store.EffectiveP0Bound of the project's newest change, the reading every
// admission pass makes (admit's p0BoundAt), so the state says the bound the passes admit under and
// no other.
func P0BoundStateTx(ctx context.Context, tx pgx.Tx, project string, configured *int) (P0BoundView, error) {
	newest, found, err := store.P0BoundTx(ctx, tx, project)
	if err != nil {
		return P0BoundView{}, err
	}
	view := P0BoundView{Bound: store.EffectiveP0Bound(configured, newest, found), Configured: configured}
	if found && newest.Stands() {
		live := &P0BoundLiveView{SetBy: pauseActorViewOf(newest.By), SetAt: newest.At.UTC(), Reason: newest.Reason}
		if newest.Mode == store.P0BoundSet {
			live.Bound = new(newest.Bound)
		}
		view.Live = live
	}
	return view, nil
}
