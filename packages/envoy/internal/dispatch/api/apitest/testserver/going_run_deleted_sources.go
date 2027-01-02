//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func (w ClaimedQuestion) Finishes(t *testing.T, reply string) {
	t.Helper()
	if err := w.Show(t.Context(), question.FrameReply, map[string]string{"text": reply}); err != nil {
		t.Fatal(err)
	}
	if _, refusal := going.AgentListenerEndForTest(w.Listener, t.Context(), agentwire.EndRequest{Run: w.RunField.ID, LeaseToken: w.RunField.LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
}

func (w ClaimedQuestion) Reads(t *testing.T, path, held string) {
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

func (w CommandWitness) RefuseTheNextReadOf(path string, refuse http.HandlerFunc) {
	reads := (*api.ServerAgentReadsForTest(w.Server))
	refused := new(atomic.Bool)
	(*api.ServerAgentReadsForTest(w.Server)) = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path && refused.CompareAndSwap(false, true) {
			refuse(out, r)
			return
		}
		reads.ServeHTTP(out, r)
	})
}

func (w CommandWitness) PlanFromTheVault(t *testing.T, summary, title string) string {
	t.Helper()
	CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode)
	run := w.Claimed(t, w.Bob, "change the ferry title from the vault")
	run.Reads(t, "/api/v2/issues/VAULT-1", apitest.HarbourCode)
	var step int
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, run.RunField.ID).Scan(&step); err != nil {
		t.Fatal(err)
	}
	request := agentwire.CallRequest{Run: run.RunField.ID, LeaseToken: run.RunField.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindPlan,
		Proposal: &agentwire.PlanProposal{Summary: summary, Changes: []agentwire.PlanChange{apitest.E4Rename(t, "FERRY-1", title)}}}
	if _, refusal := going.AgentListenerCallForTest(run.Listener, t.Context(), request); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := going.AgentListenerEndForTest(run.Listener, t.Context(), agentwire.EndRequest{Run: run.RunField.ID, LeaseToken: run.RunField.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	return apitest.CommandBarRuns + "/" + run.RunField.ID
}
