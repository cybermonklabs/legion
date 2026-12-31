package api

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

func (s *server) requireStoredCIAbsence(ctx context.Context, q core.Queryer, check apiissues.ResolvedCheck, tested core.CheckStateSubject) error {
	recorded, err := cievents.Read(ctx, q, tested.Repo, tested.Head)
	return (&apiissues.Server{Server: s.Server}).RequireEventCIAbsence(ctx, q, check, tested, recorded, err)
}
