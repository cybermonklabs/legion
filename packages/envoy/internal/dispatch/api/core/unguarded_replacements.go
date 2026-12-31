package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const unguardedReplacementMessage = "dispatch: an upload replaced a document naming no token for the version it replaces; taken unchecked until every client sends one (INFRA-4980)"

const documentRepairMessage = "dispatch: an upload repaired a document outside the Proof schema; a repair names no token (INFRA-4980)"

func (s *Server) noteUnguardedReplacement(artifact model.Artifact) {
	s.UnguardedReplacements.Inc()
	s.Log().Info(unguardedReplacementMessage, "kind", "replacement", "artifact", artifact.ID, "document", artifact.RefKey)
}

func (s *Server) noteDocumentRepair(artifact model.Artifact) {
	s.DocumentRepairs.Inc()
	s.Log().Info(documentRepairMessage, "kind", "repair", "artifact", artifact.ID, "document", artifact.RefKey)
}

const unguardedFileReplacementMessage = "dispatch: an upload replaced a file naming no token for the version it replaces; taken unchecked until every client sends one"

func (s *Server) noteUnguardedFileReplacement(artifact model.Artifact) {
	s.UnguardedFileReplacements.Inc()
	s.Log().Info(unguardedFileReplacementMessage, "artifact", artifact.ID, "file", artifact.RefKey)
}
