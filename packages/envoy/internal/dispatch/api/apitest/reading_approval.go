//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type ReadingFixture struct {
	IssueKey, ArtifactID string
	Approval             model.ArtifactReview
	Open, Declined       string
}

func ReadingAsksOpened(t *testing.T, handler http.Handler, issueKey string, questions map[string]string) map[string]string {
	t.Helper()
	ids := make(map[string]string, len(questions))
	return testwait.Until(t, fmt.Sprintf("settlement to open one ask on %s for each block of %v", issueKey, questions), func() (map[string]string, bool) {
		listed := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the asks of %s: status=%d body=%s", issueKey, listed.Code, listed.Body.String())
		}
		for _, ask := range DecodeBody[[]model.Ask](t, listed) {
			if ask.BlockID == nil {
				continue
			}
			if question, asked := questions[*ask.BlockID]; asked && ask.Question == question && ask.State == "open" {
				ids[*ask.BlockID] = ask.ID
			}
		}
		return ids, len(ids) == len(questions)
	})
}
