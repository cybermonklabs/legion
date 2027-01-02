package going

import (
	"context"
	"net/http"
	"strings"
)

func (s *Server) answersQuestions() bool {
	return s.PlansChanges() && s.AgentReads != nil
}

func (a *AgentListener) readPattern(ctx context.Context, path string) string {
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, a.S.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return ""
	}
	_, pattern := a.S.AgentReadRoutes.Handler(probe)
	return strings.TrimPrefix(pattern, http.MethodGet+" ")
}
