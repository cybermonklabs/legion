package documents

import (
	"context"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func owedDocuments(ctx context.Context, q store.Queryer, targets []refs.Target) ([]string, error) {
	documents := make([]string, 0, len(targets))
	for _, target := range targets {
		if document, _, addressed := strings.Cut(target.ID, "#"); addressed && !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	if len(documents) == 0 {
		return nil, nil
	}
	return refs.OwedDocuments(ctx, q, documents)
}
