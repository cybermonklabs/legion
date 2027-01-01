package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const unguardedReplacementsMetric = "envoy_dispatch_document_replacements_unguarded_total"

const documentRepairsMetric = "envoy_dispatch_document_repairs_total"

func RegisterUnguardedReplacements(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(unguardedReplacementsMetric,
		"Whole-document uploads that replaced an existing document Dispatch can read naming no token for the version they replace, taken unchecked; a repair of a document outside the Proof schema counts in "+documentRepairsMetric+" instead")
	counter.Declare()
	return counter
}

func RegisterDocumentRepairs(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(documentRepairsMetric,
		"Whole-document uploads that repaired an existing document outside the Proof schema, which has no token to name")
	counter.Declare()
	return counter
}

const unguardedFileReplacementsMetric = "envoy_dispatch_file_replacements_unguarded_total"

func RegisterUnguardedFileReplacements(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(unguardedFileReplacementsMetric,
		"File and picture uploads that replaced an existing file or picture naming no token for the version they replace, taken unchecked")
}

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
