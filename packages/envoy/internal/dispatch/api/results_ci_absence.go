package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

type resultCIReceiptReaderKey struct{}

var errResultReceiptSnapshot = errors.New("verify CI receipt coverage outside the capability check's transaction")

func (s *server) prepareResultCIAbsence(ctx context.Context) context.Context {
	reader, _ := s.Deps.StoredCIReader()
	var bounded cievents.StoreReader
	if s.Deps.StagedCI {
		bounded, _, _ = reader.AtStagedReceiptBoundary(ctx)
	} else {
		bounded, _, _ = reader.AtReceiptBoundary(ctx)
	}
	return context.WithValue(ctx, resultCIReceiptReaderKey{}, bounded)
}

func (s *server) requireStoredCIAbsence(ctx context.Context, q core.Queryer, reader cievents.StoreReader, check apiissues.ResolvedCheck, tested core.CheckStateSubject) error {
	if bounded, prepared := ctx.Value(resultCIReceiptReaderKey{}).(cievents.StoreReader); prepared {
		reader = bounded
	} else if reader.NeedsReceiptCoverage() {
		return errResultReceiptSnapshot
	}
	reader.Queryer = q
	recorded, err := reader.Read(ctx, tested.Repo, tested.Head)
	return (&apiissues.Server{Server: s.Server}).RequireEventCIAbsence(ctx, q, check, tested, recorded, err)
}
