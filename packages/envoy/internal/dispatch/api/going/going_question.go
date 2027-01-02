package going

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func (s *Server) answersQuestions() bool {
	return s.PlansChanges() && s.AgentReads != nil
}

func (s *Server) readPattern(ctx context.Context, target string) string {
	method, address, _ := goingapi.ReadAddress(target)
	probe, err := http.NewRequestWithContext(ctx, method, s.Deps.Origins.Canonical()+address, nil)
	if err != nil {
		return ""
	}
	_, pattern := s.AgentReadRoutes.Handler(probe)
	return strings.TrimPrefix(pattern, method+" ")
}
