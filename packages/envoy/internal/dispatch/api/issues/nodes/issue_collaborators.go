package nodes

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type issueCollaborators struct {
	IssueKey       string                        `json:"issue_key"`
	People         []issuekit.CollaboratorPerson `json:"people"`
	Agents         []issuekit.CollaboratorAgent  `json:"agents"`
	LegionRegistry string                        `json:"legion_registry" enum:"ok,unavailable"`
}

func (s *Server) getIssueCollaborators(w http.ResponseWriter, r *http.Request) {
	collaborators, err := s.issueCollaboratorsOf(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, collaborators)
}

func (s *Server) issueCollaboratorsOf(ctx context.Context, key string) (issueCollaborators, error) {
	var part issuekit.IssueCollaboratorsPart
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		part, err = issuekit.Of(s.Server).CollaboratorsPart(ctx, tx, key)
		return err
	})
	return issueCollaborators{IssueKey: key, People: part.People, Agents: part.Agents, LegionRegistry: part.LegionRegistry}, err
}
