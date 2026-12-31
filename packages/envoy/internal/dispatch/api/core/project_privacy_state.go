package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	ProjectPrivacyStatePattern = "/projects/{key}/privacy-state"
	ProjectPrivacyStorePath    = "store"
	ProjectPrivacyAckPattern   = ProjectPrivacyStatePattern + "/acks/{" + ProjectPrivacyStorePath + "}"
)

// PrivacyStores assigns each verified issuer and subject pair to the store it represents.
type PrivacyStores map[ServiceSubject]string

func (s *Server) PrivacyStoreOf(caller model.Actor) string {
	subject, proved := ServiceSubjectOf(caller)
	if !proved {
		return ""
	}
	return s.Deps.PrivacyStores[subject]
}

const privacyStoreMessage = "only a listed privacy store can read privacy state or acknowledge for its own store"
