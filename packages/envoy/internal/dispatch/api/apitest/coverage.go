//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const TwoRequirements = ":::requirement{#r1}\nThe issue page lists every open ask.\n:::\n\n" +
	":::requirement{#r2}\nAn answered ask leaves the list.\n:::\n"

func CheckServing(id, serves string) string {
	return ":::check{#" + id + " serves=\"" + serves + "\" surface=\"cli\" run=\"go test ./...\"}\n" +
		"The check that proves it.\n:::\n"
}

func PlanTaskServing(id, serves string) string {
	return ":::plan_task{#" + id + " serves=\"" + serves + "\"}\nDo the work.\n:::\n"
}

func ReadCoverage(t *testing.T, handler http.Handler, issueKey string) displaymodel.IssueCoverage {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/coverage", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the coverage of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return DecodeBody[displaymodel.IssueCoverage](t, response)
}

// OwedSlugs are the slugs of the documents that an answer names as behind in the block index.
func OwedSlugs(owed *displaymodel.IndexOwed) []string {
	slugs := []string{}
	if owed != nil {
		for _, document := range owed.Documents {
			slugs = append(slugs, document.Slug)
		}
	}
	return slugs
}

func RequirementOf(t *testing.T, coverage displaymodel.IssueCoverage, blockID string) displaymodel.RequirementCoverage {
	t.Helper()
	for _, requirement := range coverage.Requirements {
		if requirement.BlockID == blockID {
			return requirement
		}
	}
	t.Fatalf("the coverage read holds no requirement %s: %+v", blockID, coverage.Requirements)
	return displaymodel.RequirementCoverage{}
}

type approvalAnswer struct {
	Ask            *model.Ask              `json:"ask"`
	Coverage       []string                `json:"coverage"`
	CoverageUnread bool                    `json:"coverage_unread"`
	IndexOwed      *displaymodel.IndexOwed `json:"index_owed"`
}

func RequestSpecApproval(t *testing.T, handler http.Handler, artifactID string) approvalAnswer {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests",
		map[string]any{"actor": SessionActor()})
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[approvalAnswer](t, response)
}
