package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/people", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/people"),
		Description: fmt.Sprintf("List signed-in people, ordered by email, in {items, total, limit, offset}. "+
			"Any authenticated credential permitted to read the present can use this global directory without the person scope. "+
			"There is no project filter. limit is 1 to 200, default 50, and offset is non-negative. "+
			"A page beyond the end retains the exact total. Each item has email and nullable name. "+
			"Name is null until a sign-in supplies a name claim. A stored name keeps at most %d Unicode code points "+
			"after control characters and invisible format characters other than the zero-width joiner and non-joiner are removed. "+
			"A later sign-in without a name keeps the stored name for the same account.", peoplestore.MaxPersonNameRunes),
		Handler:  s.listPeopleV2,
		Resource: "people", Kind: kindCollection,
		Query:    peopleV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[directoryPerson]{}},
		List:     listBounds{Default: defaultListLimit, Max: maxListLimit},
		Refusals: listRefusals(),
	}
})

type peopleV2Query struct {
	pageQuery
}

func (s *server) listPeopleV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	people, err := s.directoryPeople(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(people, v2Query[peopleV2Query](r).pageQuery))
}
