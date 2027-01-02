package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) referencesCase(r *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
	to, from := sent.Text("to"), sent.Text("from")
	if to != "" && from != "" {
		return "between", nil
	}
	edges, ref, err := askedReference(to, from, nil, s.Deps.Origins)
	switch {
	case err != nil:
		return "", err
	case ref.Kind == graphstore.KindIssue && edges.Direction == "in":
		return "issue", nil
	case ref.Kind != graphstore.KindArtifact:
		return "thing", nil
	}
	sees, err := viewer()
	if err != nil {
		return "", err
	}
	caller, _ := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller)
	who := caller.Actor
	who.Viewer = &sees
	document, found, err := graphkit.DocumentAtAddress(r.Context(), s.Deps.Store.Pool, who, edges.ID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", core.Errorf(missingNodeCodes[ref.Kind], "no document at %s", edges.ID)
	}
	sent.Find("id", document.ID)
	return "document", nil
}
