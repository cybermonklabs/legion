//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ReadingFixture struct {
	IssueKey, ArtifactID string
	Approval             model.ArtifactReview
	Open, Declined       string
}

func ReadingAsksOpened(t *testing.T, handler http.Handler, issueKey string, questions map[string]string) map[string]string {
	t.Helper()
	ids := make(map[string]string, len(questions))
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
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
		if len(ids) == len(questions) {
			return ids
		}
		if time.Now().After(deadline) {
			t.Fatalf("settlement opened the asks %v on %s, want one for each block of %v", ids, issueKey, questions)
		}
	}
}
