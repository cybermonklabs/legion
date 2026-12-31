//go:build testhooks

package testserver

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func E4Lease(t *testing.T, served *api.ServerForTest, id string) (agentwire.Client, agentwire.CallRequest) {
	t.Helper()
	client, run := E4Claim(t, served, id)
	return client, agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan}
}

func E4Claim(t *testing.T, served *api.ServerForTest, id string) (agentwire.Client, agentwire.ClaimedRun) {
	t.Helper()
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "e4-plan-store"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("lease = %+v, %v; want run %s", claim.Run, err, id)
	}
	return client, *claim.Run
}
