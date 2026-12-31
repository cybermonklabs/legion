//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

func BenchmarkSignIn(b *testing.B) {
	now := time.Now()
	inventory := fixtureInventory(b)
	pair, err := nkeys.CreateUser()
	if err != nil {
		b.Fatal(err)
	}
	userKey, _ := pair.PublicKey()
	_ = testnats.User
	for _, kind := range []config.NATSServiceKind{config.NATSListener, config.NATSDispatch, config.NATSRoleService} {
		entry := config.NATSService{Kind: kind, Account: inCluster(listenerAccount), AllProjects: true, MachineID: "example-machine"}
		if kind == config.NATSRoleService {
			entry.MachineID = ""
		}
		deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{"listed": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)}})}
		req := Request{User: entry.User(), Password: "listed", Received: now, UserNkey: userKey}
		decide := func(b *testing.B) Decision {
			decision, err := Decide(b.Context(), deps, []config.NATSService{entry}, req)
			if err != nil {
				b.Fatal(err)
			}
			return decision
		}
		b.Run(string(kind)+"/decide", func(b *testing.B) {
			for range b.N {
				decide(b)
			}
		})
		decision := decide(b)
		b.Run(string(kind)+"/families", func(b *testing.B) {
			for range b.N {
				natsgrant.FamilyDeny(decision.Grant, decision.Families)
			}
		})
		b.Run(string(kind)+"/admit", func(b *testing.B) {
			for range b.N {
				if _, refused := admit(config.GlobalNATSAccount, inventory, natslevel.Newest(), req, decision, nil, now, nil); refused != nil {
					b.Fatal(refused)
				}
			}
		})
	}
}
