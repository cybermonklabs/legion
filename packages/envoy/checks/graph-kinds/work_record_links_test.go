package graphkinds

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestEachLinkOfTheWorkRecordsIsADeclaredLink(t *testing.T) {
	for constant, link := range map[string]string{
		"prioritystore.RelationAdvances": prioritystore.RelationAdvances,
		"workflowstore.RelationPartOf":   workflowstore.RelationPartOf,
		"workflowstore.RelationReports":  workflowstore.RelationReports,
	} {
		if _, declared := graphstore.DeclaredLink(link); !declared {
			t.Errorf("%s is the link %q, which the graph holds too, and internal/dispatch/graphstore/kinds.go declares no link of that name", constant, link)
		}
	}
}
