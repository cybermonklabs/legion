package inbox

import (
	"context"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// MarkOperations binds the operations of a person's marks to handlers that run on the server that
// server answers.
func MarkOperations(server func() *core.Server) []routing.Binding {
	handle := markHandlers{server}
	return []routing.Binding{
		routing.Bind(markops.List, handle.list, routing.Hooks{}),
		routing.Bind(markops.Write, handle.write, routing.Hooks{}),
	}
}

type markHandlers struct{ server func() *core.Server }

func (h markHandlers) list(ctx context.Context, in *markops.ListInput) (*markops.ListOutput, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	marks, total := []markops.MarkV2{}, 0
	for _, kind := range listedKinds(in.Kind, in.Has) {
		page, held, err := s.listedMarks(ctx, person.(model.Actor), kind, in, in.Limit-len(marks), max(in.Offset-total, 0))
		if err != nil {
			return nil, err
		}
		marks, total = append(marks, page...), total+held
	}
	return &markops.ListOutput{Body: core.NewPage(marks, total, in.Query())}, nil
}

func (h markHandlers) write(ctx context.Context, in *markops.WriteInput) (*markops.WriteOutput, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	if len(in.Body.Items) == 0 && sendsItems(request.Raw) {
		return nil, core.Errorf(apicode.InvalidInput, "items names no mark: name one or more, or leave items out to send a filter with set")
	}
	ctx, writes, err := s.marksOfItems(ctx, in)
	if err == nil {
		err = s.requireMarks(ctx, writes)
	}
	if err != nil {
		return nil, err
	}
	var updated markops.MarkUpdatesV2
	switch {
	case len(writes) > 0:
		updated, err = s.writeMarks(ctx, person.(model.Actor), writes)
	case in.Body.Set == nil:
		err = core.Errorf(apicode.InvalidInput, "name items, or a filter with set: set is what the narrowing's threads take")
	default:
		updated.Updated, err = s.writeMarksByFilter(ctx, person.(model.Actor), in.Type, in.Body.Filter, *in.Body.Set)
	}
	if err != nil {
		return nil, err
	}
	return &markops.WriteOutput{Body: updated}, nil
}
