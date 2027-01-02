package delivery

import (
	"context"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// MergeBotOperations binds the reads of the merge bot's records to handlers that run on the server
// that server answers.
func MergeBotOperations(server func() *core.Server) []routing.Binding {
	handle := mergeBotHandlers{server}
	return []routing.Binding{
		routing.Bind(mergebotops.Shadow, handle.shadow, routing.Hooks{}),
	}
}

type mergeBotHandlers struct{ server func() *core.Server }

func (h mergeBotHandlers) shadow(ctx context.Context, in *mergebotops.DayInput) (*mergebotops.ShadowAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	httpanswer.DeclareReadBound(request.Writer(), mergeBotShadowReadBound)
	caller, err := admittedActor(in.Callers())
	if err != nil {
		return nil, err
	}
	report, err := (&Server{Server: h.server()}).mergeBotShadowOfDay(ctx, caller, in.Repo, in.Day)
	if err != nil {
		return nil, err
	}
	return &mergebotops.ShadowAnswer{Body: report}, nil
}

func admittedActor(callers routing.Callers) (model.Actor, error) {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	return admitted.(model.Actor), nil
}
