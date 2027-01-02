package scratchhandlers

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/app/scratch/scratchops"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func recallPaint(ctx context.Context, in *scratchops.RecallPaintInput) (*scratchops.RecallOutput, error) {
	return &scratchops.RecallOutput{Body: recall(ctx, in.Project)}, nil
}

func recallPaintRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	routing.WriteJSON(w, http.StatusOK, recall(r.Context(), request.PathValue("key")))
}

func recall(ctx context.Context, project string) scratchops.Recall {
	routing.LeaveOut(ctx, "/viewers")
	recalled := scratchops.Recall{Name: project + " red", Viewers: 2}
	if cut, past := asof.CutFrom(ctx); past {
		recalled.At = cut.String()
	}
	return recalled
}
