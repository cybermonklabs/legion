package bus_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestTheFirstConfirmationSettlesBeforeDialReturns(t *testing.T) {
	t.Parallel()
	const machine = "host-1"
	seed, public := testnats.User(t)
	dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: dispatch.Publish, Deny: dispatch.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: dispatch.Subscribe, Deny: dispatch.SubscribeDeny},
	}})
	rp, err := bus.DialReplyPath([]string{server.URL()}, natsgrant.DispatchOutboxInbox(machine), nil,
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithName(t.Name()), bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("dial the reply path: %v", err)
	}
	t.Cleanup(rp.Close)
	status := rp.Status()
	if _, settled := status.Settled.(bus.ConfirmedOutcome); !settled || status.State != bus.ReplyConfirmed || !status.Up || !status.Ready() || !rp.Connected() {
		t.Fatalf("under Dispatch's grant the reply path reads %+v, fence %t, once DialReplyPath returned; want ConfirmedOutcome settled in a live, confirmed life with the fence open", status, rp.Connected())
	}
}
