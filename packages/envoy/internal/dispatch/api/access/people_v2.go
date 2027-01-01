package access

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type personV2 struct {
	Email      string  `json:"email"`
	Name       *string `json:"name" description:"null until a sign-in gives a name."`
	MemberKind string  `json:"member_kind,omitempty" enum:"full,restricted" description:"full: sees every public project and each private one whose list names them. restricted: sees only the projects whose lists name them."`
}

type peopleV2 struct {
	dispatchwire.List[personV2]
	LeftOut []string `json:"left_out" enum:"member_kind" description:"What the caller may not see: member_kind, for a caller who is no administrator at their own sign-in."`
}

func (s *Server) listPeopleV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[routing.ListQuery](r)
	page, err := core.OpenListPage(r, access.PeopleOrder, query.Limit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	people, total, err := access.ListPeople(r.Context(), pool, page)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	people, next := keyset.Cut(page, people, access.Person.Place)
	leftOut := []string{}
	seesKinds := s.AdminReaches(r, viewer, "")
	if !seesKinds {
		leftOut = append(leftOut, "member_kind")
	}
	items := make([]personV2, len(people))
	for i, person := range people {
		items[i] = personV2{Email: person.Email, Name: person.Name}
		if seesKinds {
			items[i].MemberKind = person.MemberKind
		}
	}
	core.WriteJSON(w, http.StatusOK, peopleV2{List: routing.NewList(items, total, next), LeftOut: leftOut})
}

func (s *Server) patchPersonV2(w http.ResponseWriter, r *http.Request) {
	decoded, _ := core.DecodedV2(r)
	if others := core.UndeclaredMembers(memberInput{}, decoded.Raw); len(others) > 0 {
		core.WriteError(w, r, apicode.MemberInput, "a PATCH changes member_kind alone, and the body also names "+strings.Join(others, ", ")+": nothing was changed")
		return
	}
	s.writeMember(w, r, func(ctx context.Context, tx pgx.Tx, member model.Member) (any, error) {
		person := personV2{Email: member.Email, MemberKind: member.MemberKind}
		if err := tx.QueryRow(ctx, `select name from people where email = $1`, member.Email).Scan(&person.Name); err != nil {
			return nil, fmt.Errorf("read a person's name: %w", err)
		}
		return person, nil
	})
}
