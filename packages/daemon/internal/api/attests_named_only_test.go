package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A need alone attests nothing (R24): an integration task that needs a and b and names no attests
// list reads their joined work, and its testing step attests neither. It uses only what main
// already had, so it fails on a daemon that attests each need.
func TestANeedAloneAttestsNothing(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	integration := needing(taskBlock("integration", "tester"), childRef("a")+" "+childRef("b"))
	w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer"), integration)
	if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register plan = %d: %s", answer.Code, answer.Body)
	}
	var p *record.StoredPlan
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, "LEGION-209", 1, "LEGION-208", time.Now(), true); err != nil {
			return err
		}
		var err error
		p, err = records.Plan(ctx, tx, "LEGION-209", 1)
		return err
	}); err != nil || p == nil {
		t.Fatalf("read the registered plan: %v, err %v", p, err)
	}
	if !p.TaskAttestations {
		t.Fatal("the run did not start with task attestations")
	}
	if got := p.AttestedInputs("integration", 1); len(got) != 0 {
		t.Errorf("the integration task's tester attests %q, want nothing: it names no attests list", got)
	}
}
