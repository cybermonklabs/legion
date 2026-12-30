//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func Reads(w core.QuestionWorkForTest, t *testing.T, path, held string) {
	t.Helper()
	read, err := w.Get(t.Context(), "Read "+path, path)
	if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), held) {
		t.Fatalf("read %s: status %d (%v), want %q in %s", path, read.Status, err, held, read.Body)
	}
}

func (w CommandWitness) DuringEachReadOf(path string, then func()) {
	reads := (*api.ServerAgentReadsForTest(w.Server))
	(*api.ServerAgentReadsForTest(w.Server)) = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		reads.ServeHTTP(out, r)
		if r.URL.Path == path {
			then()
		}
	})
}

func (w CommandWitness) PlanFromTheVault(t *testing.T, summary, title string) string {
	t.Helper()
	CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode)
	run := w.Claimed(t, w.Bob, "change the ferry title from the vault")
	Reads(run, t, "/api/v2/issues/VAULT-1", apitest.HarbourCode)
	request := core.QuestionWorkRequestForTest(&run, agentwire.KindPlan)
	request.Proposal = &agentwire.PlanProposal{Summary: summary, Changes: []agentwire.PlanChange{apitest.E4Rename(t, "FERRY-1", title)}}
	if _, refusal := core.QuestionWorkRetriedForTest(&run, t.Context(), request); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := core.AgentListenerEndForTest(core.QuestionWorkAForTest(&run), t.Context(), agentwire.EndRequest{Run: core.QuestionWorkRunForTest(&run).ID, LeaseToken: core.QuestionWorkRunForTest(&run).LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	return apitest.CommandBarRuns + "/" + core.QuestionWorkRunForTest(&run).ID
}
