package inbox

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/askcounts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AskCountOperations binds the counts of a person's asks to a handler that runs on the server that
// server answers.
func AskCountOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(askcounts.BySession, askCountHandlers{server}.bySession, routing.Hooks{}),
	}
}

type askCountHandlers struct{ server func() *core.Server }

func (h askCountHandlers) bySession(ctx context.Context, in *askcounts.BySessionInput) (*askcounts.BySessionAnswer, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	counts, err := s.sessionAskCountsOf(ctx, person.(model.Actor), inboxCountRowsOfSessions)
	if err != nil {
		return nil, err
	}
	return &askcounts.BySessionAnswer{Body: askcounts.SessionAskCountsRead{Sessions: counts}}, nil
}
