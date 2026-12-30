//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func EvidenceOfKind(items []workflowstore.MissingEvidence, kind string) []workflowstore.MissingEvidence {
	var of []workflowstore.MissingEvidence
	for _, item := range items {
		if item.Kind == kind {
			of = append(of, item)
		}
	}
	return of
}
