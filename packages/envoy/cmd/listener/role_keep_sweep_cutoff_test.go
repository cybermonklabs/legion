package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheListenerSweepTakesNoCutoffForACopyOfARole stores the cutoffs of both groups of a move among the kept
// copies of a role: the newest kept message, where the walk of the sweep ends, is one of them.
func TestTheListenerSweepTakesNoCutoffForACopyOfARole(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const role = "sweep-cutoff-role"
	ctx := testwait.Context(t)
	cutoff := func(group contracts.CutoffGroup) bus.KeptPosition {
		t.Helper()
		ack, err := client.PublishRetained(ctx, contracts.KeptCutoffSubject(group, 0), []byte(`{"v":1}`), "cutoff-"+string(group))
		if err != nil {
			t.Fatalf("store the cutoff of %s: %v", group, err)
		}
		end, _, err := client.NewestKeptPosition(ctx)
		if err != nil || end.Sequence != ack.Sequence {
			t.Fatalf("the newest kept message is at %d (%v), want the cutoff at %d", end.Sequence, err, ack.Sequence)
		}
		return end
	}
	first := cutoff(contracts.CutoffSmall)
	kept := keepUnended(t, client, role)
	last := cutoff(contracts.CutoffRest)

	cfg := listenerDeliveryHandlerConfig{client: client, roleKeepDrains: newRoleKeepGuards()}
	walk := beginKeptWalk(t, cfg)
	if err := walkKeptCopies(ctx, cfg, walk, first.Sequence); err != nil {
		t.Fatal(err)
	}
	copies := walk.lanes[role][0]
	if walk.through != last.Sequence || walk.copies != 1 || walk.last.Sequence != kept || len(walk.lanes) != 1 || len(copies) != 1 || copies[0].Sequence != kept {
		t.Errorf("the walk ends at %d with %d copies on the lanes %+v, want the end %d and only the copy of %s at %d", walk.through, walk.copies, walk.lanes, last.Sequence, role, kept)
	}
	for _, at := range []bus.KeptPosition{first, last} {
		if _, stands, err := client.KeptMessageAt(ctx, at); err != nil || !stands {
			t.Errorf("the cutoff at %d stands %t after the walk (%v), want it to stand", at.Sequence, stands, err)
		}
	}
}
