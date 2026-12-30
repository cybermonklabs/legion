package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func (s *server) requireStoredCIAbsence(ctx context.Context, q core.Queryer, check issues.ResolvedCheck, tested core.CheckStateSubject) error {
	recorded, err := cievents.Read(ctx, q, tested.Repo, tested.Head)
	return (&issues.Server{Server: s.Server}).RequireEventCIAbsence(ctx, q, check, tested, recorded, err)
}
