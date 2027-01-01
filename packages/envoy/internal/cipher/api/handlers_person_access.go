package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

type personAccessResponse = wire.PersonAccessResponse

func (s *server) personAccess(w http.ResponseWriter, r *http.Request, _ string) {
	person := record.CanonicalLogin(r.URL.Query().Get("person"))
	if !requirePerson(w, person) {
		return
	}
	logins, err := s.deps.Enroll.OwnLiveCredentials(r.Context(), person)
	if err != nil {
		writeInternal(w, "list a person's own machine logins", err)
		return
	}
	signIns, err := s.deps.Enroll.Store.LivePersonSignIns(r.Context(), person)
	if err != nil {
		writeInternal(w, "count a person's sign-ins", err)
		return
	}
	exchanges := s.deps.Enroll.Policy.EntriesNaming(person)
	if s.deps.OAuth != nil {
		bindings, err := s.deps.OAuth.CountLiveActorBindings(r.Context(), person)
		if err != nil {
			writeInternal(w, "count a person's live actor bindings", err)
			return
		}
		exchanges += bindings
	}
	mapped := 0
	for _, operator := range s.deps.Enroll.PodOperators {
		if record.CanonicalLogin(operator) == person {
			mapped++
		}
	}
	writeJSON(w, http.StatusOK, personAccessResponse{
		Person: person, MachineLogins: len(logins), SignIns: signIns,
		ExchangeEntries: exchanges, PodOperatorMappings: mapped,
	})
}
