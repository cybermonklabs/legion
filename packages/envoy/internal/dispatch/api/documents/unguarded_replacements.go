package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

const documentRepairsMetric = "envoy_dispatch_document_repairs_total"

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

const unguardedReplacementRefusedMessage = "dispatch: refused an upload that names no version of the document it replaces"

const documentRepairMessage = "dispatch: an upload repaired a document outside the Proof schema; a repair names no token"

func (s *Server) noteUnguardedReplacementRefused(artifact model.Artifact, actor model.Actor) {
	s.Log().Info(unguardedReplacementRefusedMessage, "artifact", artifact.ID, "document", artifact.RefKey,
		"caller_kind", actor.Kind, "caller", accesslog.ClipShown(actor.ID))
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
