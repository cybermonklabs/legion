package asks

import (
	"context"
	"net/http"
	"net/url"

	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// AskOperations binds the operations on asks to handlers that run on the server that server answers.
func AskOperations(server func() *core.Server) []routing.Binding {
	handle := askHandlers{server}
	return []routing.Binding{
		routing.Bind(askops.List, handle.list, routing.Hooks{}),
		routing.Bind(askops.Read, handle.read, routing.Hooks{ID: handle.wholeID}),
		routing.Bind(askops.Change, handle.change, routing.Hooks{ID: handle.wholeID, Project: handle.project}),
		routing.Bind(askops.Create, handle.create, routing.Hooks{AuthorizeStoredSuccess: handle.keptFor}),
	}
}

type askHandlers struct{ server func() *core.Server }

func (h askHandlers) routes() *askroutes.Routes { return Of(h.server()).AskRoutes() }

func (h askHandlers) list(ctx context.Context, in *askops.ListInput) (*askops.ListAnswer, error) {
	answer, err := h.routes().ListV2(requestOf(ctx, askops.List.Huma.Method, in.Address()), in)
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	request.Writer().Header().Set(contracts.DispatchAsOfHeader, answer.AsOf)
	return &askops.ListAnswer{Body: answer}, nil
}

func (h askHandlers) read(ctx context.Context, in *askops.ReadInput) (*askops.ReadAnswer, error) {
	answer, err := h.routes().GetV2(requestOf(ctx, askops.Read.Huma.Method, in.Address()), in, !core.JudgeCalls(ctx))
	if err != nil {
		return nil, err
	}
	return &askops.ReadAnswer{Body: answer}, nil
}

func (h askHandlers) change(ctx context.Context, in *askops.ChangeInput) (*askops.ChangeAnswer, error) {
	answer, err := h.routes().EditV2(requestOf(ctx, askops.Change.Huma.Method, in.Address()), in.Body)
	if err != nil {
		return nil, err
	}
	return &askops.ChangeAnswer{Body: answer}, nil
}

func (h askHandlers) wholeID(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
	s := h.server()
	caller, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		return "", core.ErrNoAdmittedCaller
	}
	person, session := refs.DirectPostReader(caller)
	return core.WholeID(ctx, s.Database(), "ask", refs.Scope{}, prefix, caller,
		refs.Viewer{Human: person, Session: session, Origins: s.Deps.Origins, Projects: viewer.(model.Viewer), Documents: true})
}

func (h askHandlers) project(ctx context.Context, path routing.PathValues) (string, bool, error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfAsk(ctx, s.Database(), path)
}

func requestOf(ctx context.Context, method string, address *url.URL) *http.Request {
	given, _ := routing.RequestOf(ctx)
	r := (&http.Request{Method: method, URL: address, Header: given.Headers}).WithContext(ctx)
	r.SetPathValue("id", given.PathValue("id"))
	return r
}
