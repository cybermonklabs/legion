package access

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/people"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// PeopleOperations binds the operations on people to handlers that run on the server that server answers.
func PeopleOperations(server func() *core.Server) []routing.Binding {
	handle := peopleHandlers{server}
	return []routing.Binding{routing.Bind(people.List, handle.list, routing.Hooks{})}
}

type peopleHandlers struct{ server func() *core.Server }

func (h peopleHandlers) list(ctx context.Context, in *people.ListInput) (*people.ListAnswer, error) {
	page, err := people.Pages.Open(in.Page())
	if err != nil {
		return nil, err
	}
	s := h.server()
	seesKinds, err := administersHere(ctx, s, in.Callers())
	if err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	rows, total, err := access.ListPeople(ctx, pool, page)
	if err != nil {
		return nil, err
	}
	found := make([]people.Person, len(rows))
	for i, row := range rows {
		found[i] = people.Person(row)
	}
	leftOut := []string{}
	if !seesKinds {
		leftOut = append(leftOut, "member_kind")
		for i := range found {
			found[i].MemberKind = model.MemberNone
		}
	}
	items, next := keyset.Cut(page.Page, found, people.Person.Place)
	return &people.ListAnswer{Body: people.People{
		List:    dispatchwire.List[people.Person]{Items: items, Total: total, Next: next},
		LeftOut: leftOut,
	}}, nil
}

func administersHere(ctx context.Context, s *core.Server, callers routing.Callers) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, err
	}
	caller, ownSignIn, err := callers.Admitted()
	if err != nil {
		return false, err
	}
	return core.AdminReachesCaller(viewer, caller.(model.Actor), ownSignIn, "", s.Deps.Admins), nil
}
