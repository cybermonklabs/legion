package routes

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/asks/compare"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type comparisonKit interface {
	MayOpen(r *http.Request, input CreateAskInput) error
	ViewerNow(r *http.Request) (now model.Viewer, refusal, err error)
	PostContext() context.Context
}

func (h *Routes) compare(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput) {
	verdict, err := h.verdict(r, owner, input, h.Clock.Now())
	accesslog.NoteComparison(r.Context(), verdict.Waited.Attrs())
	if errors.Is(err, compare.ErrStopped) {
		err = apicode.Refuse(apicode.ShuttingDown, "the server is shutting down")
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, verdict)
}

func (h *Routes) verdict(r *http.Request, owner Owner, input CreateAskInput, started time.Time) (compare.Verdict, error) {
	if err := h.Kit.MayOpen(r, input); err != nil {
		return compare.Verdict{}, h.unreadRefused(r.Context(), input.AskedOf, err)
	}
	ask, actor, err := h.newAsk(r, owner, input)
	if err != nil {
		return compare.Verdict{}, err
	}
	id, valid := access.CanonicalID(input.Comparison)
	if !valid {
		id = uuid.NewString()
	}
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return compare.Verdict{}, err
	}
	viewer, err := h.Kit.Viewer(r.Context(), caller.Actor)
	if err != nil {
		return compare.Verdict{}, err
	}
	return h.Asks.Compare(r.Context(), h.Kit.PostContext(), id, started, ask, actor, viewer, func(ctx context.Context) (now model.Viewer, refusal, err error) {
		return h.Kit.ViewerNow(r.WithContext(ctx))
	})
}
