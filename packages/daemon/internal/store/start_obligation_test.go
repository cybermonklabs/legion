package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAClaimKeepsItsOriginalStartObligationAcrossReload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.State, want.Generation, want.Locator = supervise.StateLaunching, 3, nil
	want.Start = supervise.StartWork{Phase: phase.Testing, Generation: 3, PlanTask: "a", Obligation: supervise.StartObligation{
		Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/2/tester/4", Episode: 17,
	}}
	want.Start.KeptDeliveryID = "kept-message-with-obligation"
	if err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	got := onlyClaim(t, st)
	if got.Start != want.Start {
		t.Fatalf("reloaded start = %+v, want %+v", got.Start, want.Start)
	}
	partial := want
	partial.Start.Obligation.Subject = ""
	if err := st.PutClaim(ctx, partial); err == nil {
		t.Fatal("a partial original obligation was accepted")
	}
	if got := onlyClaim(t, st); got.Start != want.Start {
		t.Fatalf("a rejected partial identity changed the start: %+v", got.Start)
	}
	// Clearing a finished start must clear its identity too, not let a later start inherit it.
	want.Start = supervise.StartWork{}
	if err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got := onlyClaim(t, st); got.Start != want.Start {
		t.Fatalf("cleared start = %+v, want zero", got.Start)
	}
	want.Start.KeptDeliveryID = "kept-message-without-obligation"
	if err := st.PutClaim(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got := onlyClaim(t, st); got.Start != want.Start {
		t.Fatalf("reloaded kept-only start = %+v, want %+v", got.Start, want.Start)
	}
}
