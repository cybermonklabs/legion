package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) PrivacyStoreOf(caller model.Actor) string {
	subject, proved := ServiceSubjectOf(caller)
	if !proved {
		return ""
	}
	return s.Deps.PrivacyStores[subject]
}

const privacyStoreMessage = "only a listed privacy store can read privacy state"
