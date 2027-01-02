//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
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
