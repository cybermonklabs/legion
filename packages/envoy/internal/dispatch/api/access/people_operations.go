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
	if _, err := s.ReadyPool(); err != nil {
		return nil, err
	}
	behind, place := page.Behind(2)
	found, total, err := access.ListPeople(ctx, s.StoreOf(ctx).Pool, page.Fetch(), behind, place)
	if err != nil {
		return nil, err
	}
	found, next := keyset.Cut(page.Page, found, access.Person.Place)
	answer := people.People{List: dispatchwire.List[people.Person]{Items: make([]people.Person, len(found)), Total: total, Next: next}, LeftOut: []string{}}
	if !seesKinds {
		answer.LeftOut = append(answer.LeftOut, "member_kind")
	}
	for i, person := range found {
		answer.Items[i] = people.Person(person)
		if !seesKinds {
			answer.Items[i].MemberKind = model.MemberNone
		}
	}
	return &people.ListAnswer{Body: answer}, nil
}

// administersHere is whether the caller is an administrator at their own sign-in. An agent of an administrator is not.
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
