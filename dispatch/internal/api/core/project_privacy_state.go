package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

const (
	ProjectPrivacyStorePath = "store"
)

func (s *Server) PrivacyStoreOf(caller model.Actor) string {
	subject, proved := ServiceSubjectOf(caller)
	if !proved {
		return ""
	}
	return s.Deps.PrivacyStores[subject]
}

const privacyStoreMessage = "only a listed privacy store can read privacy state or acknowledge for its own store"
