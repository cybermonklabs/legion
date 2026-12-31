package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func (s *server) requireStoredCIAbsence(ctx context.Context, q core.Queryer, check apiissues.ResolvedCheck, tested apiissues.CIResultSubject) error {
	return (&apiissues.Server{Server: s.Server}).RequireStoredCIAbsence(ctx, q, check, tested)
}
